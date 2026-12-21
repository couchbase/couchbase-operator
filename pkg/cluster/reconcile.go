/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package cluster

import (
	"context"
	goerrors "errors"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/cluster/persistence"
	"github.com/couchbase/couchbase-operator/pkg/errors"
	"github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/diff"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	"github.com/couchbase/couchbase-operator/pkg/util/scheduler"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const (
	// extendedRetryPeriod is an extended amount of time to wait for slow
	// API operations to report success.
	extendedRetryPeriod = 3 * time.Minute

	// asyncAddNodeRetryPeriod is a shorter retry window for CBS addNode in the
	// async pod initialization flow.
	asyncAddNodeRetryPeriod = 10 * time.Second

	// silentReAddRetryPeriod is the retry window for the cancel+re-add sequence
	// in attemptSilentReAdd (FailedAdd recovery). Longer than asyncAddNodeRetryPeriod
	// because CBS must complete internal CancelAddNode cleanup before the re-add.
	silentReAddRetryPeriod = 30 * time.Second

	// externalConnectionRetryPeriod is an even longer amount of time to wait for
	// operations that are known to take a very long time.
	// For example operations that need to wait for DNS caches to update.
	externalConnectionRetryPeriod = 20 * time.Minute

	// secretSyncTimePeriod is approximately how long it takes for secret
	// updates to take effect in pod file systems.  Note, there is a race
	// because TLS updates aren't atomic.  It's possible for the shadow
	// secret to skip being updated, but the certs to be spotted as changed
	// and a futile reload cycle entered.  Setting this too high will cause
	// test failures.  I guess we need to check TLS at the start of the
	// loop and cache the certs/keys.  Better but not perfect.
	secretSyncTimePeriod = 2 * time.Minute
)

// reconcileFunc is a stable and consistent interface to a reconcile function.
// Where there is consistency, then there is peace, happiness and unicorns.
type reconcileFunc func(*Cluster) error

// reconcileFuncList wraps up reconcile functions into an ordered list of
// execution.
type reconcileFuncList []reconcileFunc

// run executes each reconcile function, in-order, and bombs out if anything
// goes wrong.
func (l reconcileFuncList) run(c *Cluster) error {
	for _, f := range l {
		if err := f(c); err != nil {
			return err
		}
	}

	return nil
}

// reconcileHibernation puts the cluster to sleep, wakes it (on the new image
// if spec.image changed while asleep), or starts an offline upgrade by putting
// it to sleep. Afterwards the Hibernating condition says whether it is asleep.
func (c *Cluster) reconcileHibernation() error {
	switch {
	case c.cluster.Spec.Hibernate:
		return c.hibernate()

	case c.cluster.HasCondition(couchbasev2.ClusterConditionHibernating):
		// The saved password may have changed while the cluster was asleep, a snapshot restore puts
		// the backup's one there, so we load it again before talking to the cluster.
		if err := c.reloadSavedPassword(); err != nil {
			return err
		}

		// Waking: move to the new image if it changed while hibernated.
		c.raiseEvent(k8sutil.HibernationEndedEvent(c.cluster))

		if err := c.applyPendingHibernationUpgrade(); err != nil {
			return err
		}

		c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionHibernating)
		c.cluster.Status.HibernatedWithMemcachedBuckets = nil

	case c.cluster.GetUpgradeProcess() == couchbasev2.OfflineUpgrade:
		// Upgrade by hibernating now and waking on the new image next cycle.
		candidates, blocked, err := c.offlineUpgradeCandidates()
		if err != nil {
			return err
		}

		if len(candidates) > 0 && !blocked {
			// A wake rebuilds members from their volumes, so without them it
			// builds an empty cluster. Leave it to the online upgrade.
			if !c.cluster.IsSupportable() {
				c.log.Info("[WARN] Offline upgrade needs volumes on every server class, upgrading online", "cluster", c.namespacedName())
				return nil
			}

			// A node that can't boot the target leaves nothing up after the wake.
			if blockers, err := c.getUpgradeBlockers(); err != nil || len(blockers) > 0 {
				c.log.Info("[WARN] Cluster can't be upgraded", "cluster", c.namespacedName(), "blockers", blockers, "error", err)
				return nil
			}

			// hibernate() waits for a stable cluster: only stop once it has
			// hibernated, or the reconcilers that settle it never run.
			return c.hibernate()
		}
	}

	return nil
}

// reconcile is the main function for the whole cluster lifecycle.  It works like this:
//
//   - Deletes any completed pods, these are not considered as members, but do pollute the
//     namespace and will prevent clusters from being resurrected.  Pods typically enter this
//     state when Kubernetes comes back from the dead.
//   - Setup any networking, this is essential for the Operator to be able to contact any
//     pods to perform initialization or reconciliation actions.
//   - Create an initial member if there are no members, this handles creation and recovery
//     if an in-memory cluster has vanished.
//   - Fix up TLS, we will be completely unable to communicate with the cluster if this is
//     not performed first.
//   - Topology and feature updates.
func (c *Cluster) reconcile() error {
	c.log.V(1).Info("Reconciliation starting", "cluster", c.namespacedName())
	defer c.log.V(1).Info("Reconciliation completed", "cluster", c.namespacedName())

	pods := c.getClusterPods()

	// Initialize the scheduler each time around, this saves us having to update
	// internal state in all the cases when a pod fails to be created, deleted,
	// or disappears.
	scheduler, err := scheduler.New(pods, c.cluster, c.log)
	if err != nil {
		return err
	}

	c.scheduler = scheduler

	// Hibernation trumps all: an asleep cluster has no pods to reconcile.
	if err := c.reconcileHibernation(); err != nil {
		return err
	}

	if c.cluster.HasCondition(couchbasev2.ClusterConditionHibernating) {
		return nil
	}

	// Run pre-creation reconcilers.  These are all the things we need to correctly
	// provision a Couchbase pod such as requisite services or any secrets/configmaps
	// that may be mounted in the container.
	preCreationReconcilers := reconcileFuncList{
		(*Cluster).reconcileStatus,
		(*Cluster).reconcileCompletedPods,
		(*Cluster).reconcilePeerServices,
		(*Cluster).reconcileAdminService,
		(*Cluster).initTLSCache,
		(*Cluster).refreshTLSShadowCASecret,
		(*Cluster).refreshTLSShadowSecret,
		(*Cluster).refreshTLSClientSecret,
		(*Cluster).refreshTLSPassphraseResources,
		(*Cluster).reconcileLogConfig,
		(*Cluster).reconcileCloudNativeGatewayConfig,
		(*Cluster).refreshCNGTLSShadowSecret,
		(*Cluster).refreshKeyShadowSecret,
	}

	if err := preCreationReconcilers.run(c); err != nil {
		return err
	}

	// Pod recovery has precedence over cluster creation.  If cluster creation happened
	// first, there would actually be a pod, but the initial condition would be none
	// and weird could happen.
	if len(pods) == 0 {
		// Change to an unhealthy condition as soon as we detect it, otherwise
		// to the ourside world, we will look available and balanced until we
		// hit the node topology code.
		c.cluster.Status.SetCreatingCondition()

		if err := c.updateCRStatus(); err != nil {
			return err
		}

		// Always return, this allows the member and callable member set to be
		// correctly populated, whereas if we continued here, then the member
		// set wouldn't know about any ephemeral pods in the cluster, that
		// information comes from Couchbase Server.
		recovered, err := c.recoverClusterDown()
		if err != nil {
			return err
		}

		if recovered {
			return nil
		}
	}

	// Create/recreate the cluster.
	if c.members.Empty() {
		if err := c.create(); err != nil {
			return err
		}
		// create() flags the initial pod with PendingInitializationCondition and returns.
		// RunReconcile will not call reconcile() again until the pod is CBS-initialized
		// (the pendingInitPods + readyMembers().Empty() guard in RunReconcile returns early).
		// Once CBS-initialized, c.members will be non-empty and we won't re-enter this branch.
		return nil
	}

	// Run pre-topology change reconcilers.  These are the things that need
	// a running cluster, but must be performed before any pods are modified.
	// These should not use c.members, preferring c.callableMembers to avoid
	// log spam until the cluster is repaired.
	preTopologyReconcilers := reconcileFuncList{
		(*Cluster).reconcilePodServerVersions,
		(*Cluster).reconcileVersionBaseline,
		(*Cluster).reconcilePersistentStatus,
		(*Cluster).reconcileAdminPassword,
		(*Cluster).reconcileTLSPreTopologyChange,
		(*Cluster).reconcilePVCImages,
		(*Cluster).reconcilePVCJoined,
	}

	if err := preTopologyReconcilers.run(c); err != nil {
		return err
	}

	fsm, err := c.newReconcileMachine()
	if err != nil {
		return err
	}

	if aborted, err := c.reconcileMembers(fsm); err != nil {
		return err
	} else if aborted {
		return nil
	}

	// Update the status and ready list to reflect any new members added.
	if err := c.updateMembers(); err != nil {
		return err
	}

	if err := c.reportMixedMode(); err != nil {
		return err
	}

	if err := c.reportUpgradeComplete(fsm.couchbase); err != nil {
		return err
	}

	if err := c.reconcileReadiness(); err != nil {
		return err
	}

	// If the cluster is upgrading, then don't interfere with anything else
	// as the data returned from Couchbase will vary depending on the version
	// leading to some very strange and possibly dangerous behaviour.
	// If we're actively upgrading but we are also waiting for the stabalization period, we can run the postTopology reconcilers.
	// Settings should only be set if allowed by the lowest member version (c.SupportsVersionFeatures())
	upgrading, err := c.isUpgrading()
	if (err == nil && upgrading) && !c.cluster.HasCondition(couchbasev2.ClusterConditionWaitingBetweenUpgrades) {
		return nil
	}

	//  If we're not upgrading, then we can clear the upgrading condition.
	c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionUpgrading)

	// Run post-topology reconcilers.  These typically manage Couchbase
	// features, and we are guaranteed that the cluster is in a stable
	// and happy state (most of the time, races can still occur).
	postTopologyReconcilers := reconcileFuncList{
		(*Cluster).reconcilePersistentStatus,
		(*Cluster).reconcileClusterNetworking,
		(*Cluster).reconcilePeerServicesFinalize,
		(*Cluster).reconcileTLSPostTopologyChange,
		(*Cluster).reconcilePods,
		(*Cluster).reconcileClusterSettings,
		(*Cluster).reconcileScopesAndCollections,
		(*Cluster).reconcileSynchronizeBuckets,
		(*Cluster).reconcileCredentials,
		(*Cluster).reconcileBuckets,
		(*Cluster).reconcileDeferredDataQuota,
		(*Cluster).removeCredentials,
		(*Cluster).reconcileXDCRGlobalSettings,
		(*Cluster).reconcileXDCR,
		(*Cluster).reconcilePDB,
		(*Cluster).reconcileAdminServiceFinalize,
		(*Cluster).reconcilePodServices,
		(*Cluster).reconcileUnmanagedBucketsBackends,
		(*Cluster).reconcilePasswordPolicy,
		(*Cluster).reconcileRBAC,
		(*Cluster).reconcileBackup,
		(*Cluster).reconcileSnapshotBackup,
		(*Cluster).reconcileBackupRestore,
		(*Cluster).reconcileAutoscalers,
		(*Cluster).reconcileCloudNativeGatewayService,
		(*Cluster).reconcileEncryptionKeys,
		(*Cluster).reconcileEncryptionAtRest,
		(*Cluster).reconcileEncryptionStatus,
		(*Cluster).reconcileMasterPassword,
	}

	if err := postTopologyReconcilers.run(c); err != nil {
		return err
	}

	c.clearFailedSchedulingServerGroupsIfReady()
	c.updateFinalReconcileStatus()

	return nil
}

// updateFinalReconcileStatus sets status.size (excluding pending-init pods) and the
// balanced/ready conditions. It clears the scaling and rebalancing conditions, but
// keeps Scaling/ScalingUp set while async node additions are still pending, and
// Scaling/ScalingDown set while a server class is still oversized.
func (c *Cluster) updateFinalReconcileStatus() {
	// Count only CBS-initialized members for status.size.  Pods with
	// PendingInitializationCondition are Running in Kubernetes but have not yet
	// been added to Couchbase Server.  Including them would make status.size reach
	// spec.size prematurely — before all async CBS-adds complete — causing
	// WaitClusterStatusHealthy (and any observer of status.size) to fire too early.
	cbsInitializedSize := 0
	for name := range c.members {
		pod, exists := c.k8s.Pods.Get(name)
		if exists && k8sutil.HasPendingInitializationCondition(pod) {
			continue
		}
		cbsInitializedSize++
	}
	c.cluster.Status.Size = cbsInitializedSize

	// Pending-init pods are being added in the background,
	// so a scale up isn't really done yet. Keep the scaling conditions
	// until they're gone, otherwise the cluster would report "not scaling"
	// while nodes are still being added. ScalingDown and Rebalancing
	// aren't driven by pending async adds.
	pendingInitPods := c.getPendingInitPods()
	if len(pendingInitPods) == 0 {
		c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionScalingUp)
	}

	// Only clear ScalingDown if no server class is still oversized. This is needed as
	// member removal may not occur in a single reconcile loop if rebalances are blocked
	// (e.g. waiting on external DNS of a new member).
	scalingDown := c.isScalingDown()
	if !scalingDown {
		c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionScalingDown)
	}

	// The umbrella Scaling condition stays while either direction is still in progress.
	if len(pendingInitPods) == 0 && !scalingDown {
		c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionScaling)
	}
	c.cluster.Status.ClearCondition(couchbasev2.ClusterConditionRebalancing)

	// Only mark as balanced when no pods are still pending async CBS initialization.
	if len(pendingInitPods) > 0 {
		c.cluster.Status.SetUnbalancedCondition()
	} else {
		c.cluster.Status.SetBalancedCondition()
	}
	c.cluster.Status.SetReadyCondition()
}

func (c *Cluster) reconcilePeerServices() error {
	return k8sutil.ReconcilePeerServices(c.k8s, c.cluster)
}

func (c *Cluster) reconcilePeerServicesFinalize() error {
	return k8sutil.ReconcilePeerServicesFinalize(c.k8s, c.cluster)
}

// reconcileMembers reconciles
// - running pods on k8s and cluster membership
// - cluster membership and expected size of couchbase cluster
// Steps:
// 1. Remove running pods that we didn't create explicitly (unknown members)
// 2. If we are currently in a rebalance then we should finish it.
// 3. If any nodes are down then wait for them to be failed over.
// 4. Decide which nodes should be removed and whether we need to add nodes.
//   - Nodes added to the cluster that are failed, but not rebalanced should
//     be removed.
//   - Nodes that have been failed over should be removed from the cluster
//     and rebalanced out.
//   - Nodes that are pending addition, healthy, but not yet rebalanced in
//     should be fully added in.
//   - Healthy active nodes should remain in the cluster.
//     5. We will now know what the current cluster would look like if we handled
//     any issues with the current nodes in the cluster. We now need to either
//     remove healthy nodes if we're scaling down, or add noew nodes if we need
//     to scale up.
//     6. Run a rebalance if necessary.
//     7. Remove any nodes from the cached member set that are not part actually
//     part of the cluster.
//
// Returns true if reconciliation completed properly.
func (c *Cluster) reconcileMembers(rm *ReconcileMachine) (bool, error) {
	return rm.exec(c)
}

// reconcileAdminService changes to selected pod labels for
// the nodePort service exposing admin console.
func (c *Cluster) reconcileAdminService() error {
	return c.reconcileAdminServiceWithFinalize(false)
}

// reconcileAdminServiceFinalize prunes outdated address families after network migration.
func (c *Cluster) reconcileAdminServiceFinalize() error {
	return c.reconcileAdminServiceWithFinalize(true)
}

func (c *Cluster) reconcileAdminServiceWithFinalize(finalize bool) error {
	serviceName := k8sutil.ConsoleServiceName(c.cluster.Name)

	_, ok := c.k8s.Services.Get(serviceName)

	// If the service exists, and it shouldn't delete it.
	if ok && !c.cluster.Spec.Networking.ExposeAdminConsole {
		if err := c.k8s.KubeClient.CoreV1().Services(c.cluster.Namespace).Delete(context.Background(), serviceName, *metav1.NewDeleteOptions(0)); err != nil {
			return err
		}

		c.log.Info("UI service deleted", "cluster", c.namespacedName(), "name", serviceName)
		c.raiseEvent(k8sutil.AdminConsoleSvcDeleteEvent(serviceName, c.cluster))
		return nil
	}

	if c.cluster.Spec.Networking.ExposeAdminConsole {
		if err := k8sutil.ReconcileAdminConsole(c.k8s, c.cluster, finalize); err != nil {
			return err
		}

		// Service didn't exist, notify that it now does!
		if !ok {
			c.log.Info("UI service created", "cluster", c.namespacedName(), "name", serviceName)
			c.raiseEvent(k8sutil.AdminConsoleSvcCreateEvent(serviceName, c.cluster))
			return nil
		}
	}

	return nil
}

// reconcilePodServices looks at the requested exported feature set in the
// specification and add/removes services as requested, raising events as
// appropriate.
func (c *Cluster) reconcilePodServices() error {
	// When exposed features exist, then ensure every member has the correct
	// service associated with it.
	if c.cluster.Spec.HasExposedFeatures() {
		for _, member := range c.members {
			_, ok := c.k8s.Services.Get(member.Name())

			if err := k8sutil.ReconcilePodService(c.k8s, c.cluster, member, true); err != nil {
				if goerrors.Is(err, errors.ErrResourceAttributeRequired) {
					c.log.Info("Unable to generate service for pod", "cluster", c.namespacedName(), "error", err)
					continue
				}

				return err
			}

			if !ok {
				c.log.Info("Created pod service", "cluster", c.namespacedName(), "name", member.Name())
			}
		}
	}

	// For every pod service ensure it has an associated member and that exposed
	// services are enabled, otherwise delete it.
	for _, service := range c.k8s.Services.List() {
		if _, ok := service.Labels[constants.LabelNode]; !ok {
			continue
		}

		if _, ok := c.members[service.Name]; ok && c.cluster.Spec.HasExposedFeatures() {
			continue
		}

		if err := c.k8s.KubeClient.CoreV1().Services(service.Namespace).Delete(context.Background(), service.Name, *metav1.NewDeleteOptions(0)); err != nil {
			return err
		}

		c.log.Info("Deleted pod service", "cluster", c.namespacedName(), "name", service.Name)
	}

	return nil
}

// reconcileCloudNativeGatewayService looks for changes in Cloud Native Gateway feature enablement
// and it's subfeatures.
func (c *Cluster) reconcileCloudNativeGatewayService() error {
	if c.cluster.Spec.Networking.CloudNativeGateway == nil {
		return nil
	}

	return k8sutil.ReconcileCloudNativeGatewayService(c.k8s, c.cluster, true)
}

func (c *Cluster) reconcileClusterSettings() error {
	if err := c.reconcileAutoFailoverSettings(); err != nil {
		return err
	}

	if err := c.reconcileMemoryQuotaSettings(); err != nil {
		return err
	}

	if err := c.reconcileSoftwareUpdateNotificationSettings(); err != nil {
		return err
	}

	if err := c.reconcileDataSettings(); err != nil {
		return err
	}

	if err := c.reconcileAnalyticSettings(); err != nil {
		return err
	}

	if err := c.reconcileIndexSettings(); err != nil {
		return err
	}

	if err := c.reconcileQuerySettings(); err != nil {
		return err
	}

	if err := c.reconcileAuditSettings(); err != nil {
		return err
	}

	if err := c.reconcileAutoCompactionSettings(); err != nil {
		return err
	}

	if err := c.reconcileAppTelemetrySettings(); err != nil {
		return err
	}

	if err := c.reconcileFileBasedRebalanceEnabled(); err != nil {
		return err
	}

	if err := c.reconcileRebalanceSettings(); err != nil {
		return err
	}

	if err := c.reconcileInternalIdentityPasswordCheck(); err != nil {
		return err
	}

	return nil
}

// reconcileInternalIdentityPasswordCheck reconciles the cluster wide internal identity password
// check, which users set with the
// cao.couchbase.com/networking.tls.internalIdentityPasswordCheckUnderMtls annotation. When enabled,
// a connection presenting the internal client certificate must also carry valid credentials, so the
// certificate alone no longer authenticates as a cluster administrator. Only has an effect under
// mandatory client certificate authentication. Available in Couchbase Server 8.0.4+.
//
// An absent annotation leaves the server alone. The server default follows the cluster version
// (off in 8.0.4, on once every node is on 8.5.0), and an explicitly written value is kept across
// upgrades, so the operator must not write one the user did not ask for.
func (c *Cluster) reconcileInternalIdentityPasswordCheck() error {
	tls := c.cluster.Spec.Networking.TLS
	if tls == nil || tls.InternalIdentityPasswordCheckUnderMtls == nil {
		return nil
	}

	// Every node must be on 8.0.4+, as older nodes do not send the internal password and would be
	// locked out when the check is on.
	if !c.SupportsMaintenanceVersionFeatures("8.0.4") {
		c.log.V(1).Info("Internal identity password check not supported on this version", "cluster", c.namespacedName())
		return nil
	}

	current := couchbaseutil.InternalSettings{}
	if err := couchbaseutil.GetInternalSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := current

	requested.InternalIdentityPasswordCheckUnderMtls = tls.InternalIdentityPasswordCheckUnderMtls
	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetInternalSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("Internal identity password check updated", "cluster", c.namespacedName(), "enabled", *tls.InternalIdentityPasswordCheckUnderMtls)
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("internal identity password check", c.cluster))

	return nil
}

// reconcileFileBasedRebalanceEnabled reconciles the cluster wide Data Service file based rebalance
// switch, which users set with the cao.couchbase.com/dataServiceFileBasedRebalanceEnabled
// annotation. Available in Couchbase Server 8.5.0+.
//
// The setting lives on /internalSettings, and InternalSettings models only the keys the operator manages, so the other
// internal settings are dropped on read and never sent on write. POST to /internalSettings is a
// partial update, so this cannot clobber values the operator does not manage.
func (c *Cluster) reconcileFileBasedRebalanceEnabled() error {
	if !c.SupportsVersionFeatures("8.5.0") {
		c.log.V(1).Info("File based rebalance setting not supported on this version", "cluster", c.namespacedName())
		return nil
	}

	current := couchbaseutil.InternalSettings{}
	if err := couchbaseutil.GetInternalSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := current

	// An absent annotation means "leave the server alone". The server default is enabled, so absent
	// and true are equivalent, and there is no default to synthesize to keep DeepEqual stable.
	// This also has a second order effect where if the annotation was set to false
	// and then removed, the operator will not revert the setting to true, which is what we want.
	if enabled := c.cluster.Spec.ClusterSettings.FileBasedRebalanceEnabled; enabled != nil {
		requested.DataServiceFileBasedRebalanceEnabled = enabled
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetInternalSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("File based rebalance setting updated", "cluster", c.namespacedName(), "enabled", requested.DataServiceFileBasedRebalanceEnabled)
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("file based rebalance", c.cluster))

	return nil
}

// reconcileRebalanceSettings reconciles vBucket move concurrency against /settings/rebalance.
func (c *Cluster) reconcileRebalanceSettings() error {
	current := couchbaseutil.RebalanceSettings{}
	if err := couchbaseutil.GetRebalanceSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := current

	// A present block makes the CR authoritative: an unset field reverts to the server's default
	// rather than keeping whatever happened to be configured before. An absent block leaves the
	// cluster alone entirely, so the operator does not take ownership of settings the user has not
	// asked it to manage.
	if rebalance := c.cluster.Spec.ClusterSettings.Rebalance; rebalance != nil {
		requested.RebalanceMovesPerNode = ptr.To(ptr.Deref(rebalance.MovesPerNode, constants.RebalanceMovesPerNodeDefault))

		if c.SupportsVersionFeatures("8.5.0") {
			requested.DataServiceFileBasedRebalanceMovesPerNode = ptr.To(ptr.Deref(rebalance.FileBasedMovesPerNode, constants.RebalanceMovesPerNodeDefault))
		}
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetRebalanceSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("Rebalance settings updated", "cluster", c.namespacedName(), "requested", requested)
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("rebalance settings", c.cluster))

	return nil
}

// ensure autofailover timeout matches spec setting.
func (c *Cluster) reconcileAutoFailoverSettings() error {
	// Get the existing settings
	failoverSettings := &couchbaseutil.AutoFailoverSettings{}
	if err := couchbaseutil.GetAutoFailoverSettings(failoverSettings).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Auto-failover settings collection failed", "cluster", c.namespacedName())
		return err
	}

	// Marshal the CR spec into the same type as the existing failover settings
	clusterSettings := c.cluster.Spec.ClusterSettings

	failoverServerGroup := clusterSettings.AutoFailoverServerGroup

	dataDiskFailoverTimePeriod := k8sutil.Seconds(clusterSettings.AutoFailoverOnDataDiskIssuesTimePeriod)

	specFailoverSettings := &couchbaseutil.AutoFailoverSettings{
		Enabled:  true,
		Timeout:  k8sutil.Seconds(clusterSettings.AutoFailoverTimeout),
		MaxCount: clusterSettings.AutoFailoverMaxCount,
		FailoverOnDataDiskIssues: couchbaseutil.FailoverOnDiskFailureSettings{
			Enabled:    clusterSettings.AutoFailoverOnDataDiskIssues,
			TimePeriod: &dataDiskFailoverTimePeriod,
		},
		FailoverServerGroup: &failoverServerGroup,
	}

	if over71, err := c.IsAtLeastVersion("7.1.0"); over71 && err == nil {
		specFailoverSettings.FailoverServerGroup = nil
	}

	if c.SupportsVersionFeatures("8.0.0") {
		// Initialize FailoverOnDataDiskNonResponsiveness of spec to avoid nil pointer dereference
		specFailoverSettings.FailoverOnDataDiskNonResponsiveness = &couchbaseutil.FailoverOnDiskNonResponsivenessSettings{}

		// Disk non-responsiveness settings
		specFailoverSettings.FailoverOnDataDiskNonResponsiveness.Enabled = clusterSettings.AutoFailoverOnDataDiskNonResponsiveness

		if clusterSettings.AutoFailoverOnDataDiskNonResponsiveness && clusterSettings.AutoFailoverOnDataDiskNonResponsivenessTimePeriod != nil {
			dataDiskNonResponsivenessFailoverTimePeriod := k8sutil.Seconds(clusterSettings.AutoFailoverOnDataDiskNonResponsivenessTimePeriod)
			specFailoverSettings.FailoverOnDataDiskNonResponsiveness.TimePeriod = &dataDiskNonResponsivenessFailoverTimePeriod
		}

		if clusterSettings.AutoFailoverOnDataDiskNonResponsiveness && clusterSettings.AutoFailoverOnDataDiskNonResponsivenessTimePeriod == nil {
			// set to 120 using metav1 duration
			defaultDataDiskNonResponsivenessTimePeriod := k8sutil.Seconds(&metav1.Duration{Duration: time.Duration(constants.AutoFailoverOnDataDiskNonResponsivenessTimePeriodDefault) * time.Second})
			specFailoverSettings.FailoverOnDataDiskNonResponsiveness.TimePeriod = &defaultDataDiskNonResponsivenessTimePeriod
		}

		if !failoverSettings.FailoverOnDataDiskNonResponsiveness.Enabled {
			failoverSettings.FailoverOnDataDiskNonResponsiveness.TimePeriod = nil
		}

		// Allow failover of ephemeral nodes with no replicas settings
		if clusterSettings.AllowFailoverEphemeralNoReplicas != nil {
			specFailoverSettings.AllowFailoverEphemeralNoReplicas = clusterSettings.AllowFailoverEphemeralNoReplicas
		} else {
			defaultAllowFailoverEphemeralNoReplicas := constants.DefaultAllowFailoverEphemeralNoReplicas
			specFailoverSettings.AllowFailoverEphemeralNoReplicas = &defaultAllowFailoverEphemeralNoReplicas
		}
	} else {
		// GET from an 8.0.0 node returns these 8.0.0 fields
		// while the spec (lowest version still < 8.0.0) leaves them nil.  Mask the fetched
		// values so that DeepEqual does not trigger spurious ClusterSettingsEdited events
		// every reconcile cycle until all nodes are on 8.0.0.
		failoverSettings.FailoverOnDataDiskNonResponsiveness = nil
		failoverSettings.AllowFailoverEphemeralNoReplicas = nil
	}

	// Mask out any existing read only values, e.g. set it to the default value
	failoverSettings.Count = 0

	// Normalize TimePeriod to avoid continuous reconcile loops.
	if !specFailoverSettings.FailoverOnDataDiskIssues.Enabled {
		specFailoverSettings.FailoverOnDataDiskIssues.TimePeriod = nil
	}

	if !failoverSettings.FailoverOnDataDiskIssues.Enabled {
		failoverSettings.FailoverOnDataDiskIssues.TimePeriod = nil
	}

	// Check to see if we need to reconcile
	if !reflect.DeepEqual(failoverSettings, specFailoverSettings) {
		if err := couchbaseutil.SetAutoFailoverSettings(specFailoverSettings).On(c.api, c.readyMembers()); err != nil {
			c.log.Error(err, "Auto-failover settings update failed", "cluster", c.namespacedName())

			return err
		}

		c.log.Info("Auto-failover settings updated", "cluster", c.namespacedName())
		c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("autofailover", c.cluster))
	}

	return nil
}

// reconcileMemoryQuotaSettings sets the service memory quotas. Server rejects a data quota
// below the buckets' current total, so when a cut needs buckets to shrink first, all quotas are
// left to reconcileDeferredDataQuota, which runs after reconcileBuckets.
func (c *Cluster) reconcileMemoryQuotaSettings() error {
	c.dataQuotaDeferred = false

	return c.applyMemoryQuotas(true)
}

// reconcileDeferredDataQuota applies the quotas held back by reconcileMemoryQuotaSettings.
func (c *Cluster) reconcileDeferredDataQuota() error {
	if !c.dataQuotaDeferred {
		return nil
	}

	return c.applyMemoryQuotas(false)
}

// dataQuotaCutNeedsBucketShrink reports whether lowering the data quota from current to requested
// must wait for buckets, which together use bucketQuotaMB on each node, to shrink first.
func dataQuotaCutNeedsBucketShrink(current, requested, bucketQuotaMB int64) bool {
	return requested < current && requested < bucketQuotaMB
}

func (c *Cluster) applyMemoryQuotas(deferDataQuotaCut bool) error {
	info := &couchbaseutil.ClusterInfo{}
	if err := couchbaseutil.GetPoolsDefault(info).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	current := info.PoolsDefaults()
	name := c.cluster.Name

	if c.cluster.Spec.ClusterSettings.ClusterName != "" {
		name = c.cluster.Spec.ClusterSettings.ClusterName
	}

	config := c.cluster.Spec.ClusterSettings
	requested := &couchbaseutil.PoolsDefaults{
		ClusterName:          name,
		DataMemoryQuota:      k8sutil.Megabytes(config.DataServiceMemQuota),
		IndexMemoryQuota:     k8sutil.Megabytes(config.IndexServiceMemQuota),
		SearchMemoryQuota:    k8sutil.Megabytes(config.SearchServiceMemQuota),
		EventingMemoryQuota:  k8sutil.Megabytes(config.EventingServiceMemQuota),
		AnalyticsMemoryQuota: k8sutil.Megabytes(config.AnalyticsServiceMemQuota),
	}

	bucketQuotaMB := info.StorageTotals.RAM.QuotaUsedPerNode >> 20
	if deferDataQuotaCut && dataQuotaCutNeedsBucketShrink(current.DataMemoryQuota, requested.DataMemoryQuota, bucketQuotaMB) {
		c.log.Info("Data service memory quota cut waits for buckets to shrink", "cluster", c.namespacedName(), "requested", requested.DataMemoryQuota, "buckets", bucketQuotaMB)

		// Hold every quota: a raise elsewhere may only fit once the data quota is lower.
		c.dataQuotaDeferred = true

		return nil
	}

	if !reflect.DeepEqual(current, requested) {
		if err := couchbaseutil.SetPoolsDefault(requested).On(c.api, c.readyMembers()); err != nil {
			c.log.Error(err, "Cluster settings update failed", "cluster", c.namespacedName())

			return err
		}

		c.log.Info("Cluster settings updated", "cluster", c.namespacedName())
		c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("memory quota", c.cluster))
	}

	return nil
}

// reconcileSoftwareUpdateNotificationSettings looks to see if the UI displays software
// update notifications, and updates if different from the cluster specification.
func (c *Cluster) reconcileSoftwareUpdateNotificationSettings() error {
	// Read
	actual := &couchbaseutil.SettingsStats{}
	if err := couchbaseutil.GetSettingsStats(actual).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Software notification settings collection failed", "cluster", c.namespacedName())
		return err
	}

	// Modify
	requested := *actual
	requested.SendStats = c.cluster.Spec.SoftwareUpdateNotifications

	// Write
	if reflect.DeepEqual(actual, &requested) {
		return nil
	}

	if err := couchbaseutil.SetSettingsStats(&requested).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Software notification settings update failed", "cluster", c.namespacedName())

		return err
	}

	c.log.Info("Software notification settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("update notifications", c.cluster))

	return nil
}

// reconcileDataSettings updates stuff to do with the data service.
func (c *Cluster) reconcileDataSettings() error {
	if err := c.reconcileMemcachedDataSettings(); err != nil {
		return err
	}

	if err := c.reconcileResourceManagementSettings(); err != nil {
		return err
	}

	return c.reconcileDataServiceSettings()
}

func (c *Cluster) reconcileAnalyticSettings() error {
	if above72, err := c.IsAtLeastVersion("7.2.0"); err != nil || !above72 {
		return err
	}

	current := couchbaseutil.AnalyticsSettings{}
	if err := couchbaseutil.GetAnalyticsSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := current

	if c.cluster.Spec.ClusterSettings.Analytics != nil {
		requested.NumReplicas = c.cluster.Spec.ClusterSettings.Analytics.NumReplicas
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetAnalyticsSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("Analytics settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("analytics settings", c.cluster))

	return nil
}

func (c *Cluster) reconcileMemcachedDataSettings() error {
	// This is yet another quality API.  The values don't exist until you set them,
	// then remain for the rest of existence.  So if nothing is set, then leave it
	// alone.
	current := couchbaseutil.MemcachedGlobals{}
	if err := couchbaseutil.GetMemcachedGlobalSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	after80 := c.SupportsVersionFeatures("8.0.0")
	defaultThreadSetting := "default"
	if after80 {
		defaultThreadSetting = "balanced"
	}

	readWriteDefault := couchbaseutil.DataThreadSetting{
		Setting: &defaultThreadSetting,
	}

	defaultIOSetting := "default"
	ioDefault := couchbaseutil.DataThreadSetting{
		Setting: &defaultIOSetting,
	}

	requested := current

	if c.cluster.Spec.ClusterSettings.Data == nil {
		// If any values exist in the current state, we will override them to the default values.
		defaultIfExists := func(current *couchbaseutil.DataThreadSetting, defaultSetting *couchbaseutil.DataThreadSetting) *couchbaseutil.DataThreadSetting {
			if current != nil {
				return defaultSetting
			}

			return nil
		}

		requested.ReaderThreads = defaultIfExists(current.ReaderThreads, &readWriteDefault)
		requested.WriterThreads = defaultIfExists(current.WriterThreads, &readWriteDefault)
		requested.NumNonIOThreads = defaultIfExists(current.NumNonIOThreads, &ioDefault)
		requested.NumAuxIOThreads = defaultIfExists(current.NumAuxIOThreads, &ioDefault)
	} else {
		// If anything is not set in the spec, we will set it to the default value.
		if setting := couchbaseutil.ToDataThreadSetting(c.cluster.Spec.ClusterSettings.Data.ReaderThreads, after80); setting != nil {
			requested.ReaderThreads = setting
		} else {
			requested.ReaderThreads = &readWriteDefault
		}

		if setting := couchbaseutil.ToDataThreadSetting(c.cluster.Spec.ClusterSettings.Data.WriterThreads, after80); setting != nil {
			requested.WriterThreads = setting
		} else {
			requested.WriterThreads = &readWriteDefault
		}

		if ok, err := c.IsAtLeastVersion("7.1.0"); ok && err == nil {
			// If the NonIOThreads or AuxIOThreads are not set, we will set them to the default value on valid server versions.
			requested.NumNonIOThreads = &ioDefault
			requested.NumAuxIOThreads = &ioDefault

			if c.cluster.Spec.ClusterSettings.Data.NonIOThreads != nil {
				requested.NumNonIOThreads = &couchbaseutil.DataThreadSetting{
					FixedVal: c.cluster.Spec.ClusterSettings.Data.NonIOThreads,
				}
			}

			if c.cluster.Spec.ClusterSettings.Data.AuxIOThreads != nil {
				requested.NumAuxIOThreads = &couchbaseutil.DataThreadSetting{
					FixedVal: c.cluster.Spec.ClusterSettings.Data.AuxIOThreads,
				}
			}
		}

		if after80 {
			requested.TCPKeepAliveInterval = c.cluster.Spec.ClusterSettings.Data.TCPKeepAliveInterval
			requested.TCPKeepAliveIdle = c.cluster.Spec.ClusterSettings.Data.TCPKeepAliveIdle
			requested.TCPKeepAliveProbes = c.cluster.Spec.ClusterSettings.Data.TCPKeepAliveProbes
			requested.TCPUserTimeout = c.cluster.Spec.ClusterSettings.Data.TCPUserTimeout
		}

		// magmaFlusherThreadPercentage is available in 7.6.10+ and 8.0.1+, but not 8.0.0.
		// SupportsVersionFeatures cannot be used here as it only checks major.minor via compat version.
		if lowestVersion := c.GetLowestKnownMemberVersion(); lowestVersion != "" {
			after7610, _ := couchbaseutil.VersionAfter(lowestVersion, "7.6.10")
			before800, _ := couchbaseutil.VersionBefore(lowestVersion, "8.0.0")
			after801, _ := couchbaseutil.VersionAfter(lowestVersion, "8.0.1")

			if after7610 && before800 || after801 {
				requested.MagmaFlusherThreadPercentage = c.cluster.Spec.ClusterSettings.Data.MagmaFlusherThreadPercentage
			}
		}
	}

	if err := c.applyKVThrottleSettings(&requested); err != nil {
		return err
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetMemcachedGlobalSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("Memcached settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("memcached settings", c.cluster))

	return nil
}

// applyKVThrottleSettings works out the cluster level KV rate limiting settings
// we want on the server. These are supported by Couchbase Server from 8.5.0.
func (c *Cluster) applyKVThrottleSettings(requested *couchbaseutil.MemcachedGlobals) error {
	if !c.SupportsVersionFeatures("8.5.0") {
		return nil
	}

	var kvThrottle *couchbasev2.KVThrottleSettings
	if data := c.cluster.Spec.ClusterSettings.Data; data != nil {
		kvThrottle = data.KVThrottle
	}

	// requested still holds what the server has now, so save it before it changes.
	currentCapacity := requested.NodeCapacity

	setKVThrottleSettings(requested, kvThrottle)

	// The server always accepts a raise, so only a lower value needs checking.
	if !lowersNodeCapacity(currentCapacity, requested.NodeCapacity) {
		return nil
	}

	reserved, err := c.reservedTotalOnServer()
	if err != nil {
		return err
	}

	// The server rejects a nodeCapacity below what the buckets reserve now. Keep the
	// current value, so the other settings and the buckets still get updated. Once
	// the buckets have lowered their reservation, a later loop sends the new value.
	if *requested.NodeCapacity < reserved {
		c.log.Info("Holding back KV node capacity", "cluster", c.namespacedName(),
			"nodeCapacity", *requested.NodeCapacity, "reserved", reserved)
		c.raiseEventCached(k8sutil.KVNodeCapacityHeldEvent(c.cluster, *requested.NodeCapacity, reserved))

		requested.NodeCapacity = currentCapacity
	}

	return nil
}

// lowersNodeCapacity is true when wanted is lower than current. A server that never
// had nodeCapacity set treats it as unlimited.
func lowersNodeCapacity(current, wanted *uint64) bool {
	if wanted == nil {
		return false
	}

	if current == nil {
		return *wanted < math.MaxUint64
	}

	return *wanted < *current
}

// reservedTotalOnServer adds up throttleReserved across every bucket on the server.
// The server counts all of them, including buckets the Operator does not manage.
func (c *Cluster) reservedTotalOnServer() (uint64, error) {
	buckets := couchbaseutil.BucketList{}
	if err := couchbaseutil.ListBuckets(&buckets).On(c.api, c.readyMembers()); err != nil {
		return 0, err
	}

	var total uint64

	for _, bucket := range buckets {
		if bucket.ThrottleReserved != nil {
			total += *bucket.ThrottleReserved
		}
	}

	return total, nil
}

// setKVThrottleSettings copies the user's KV rate limiting values onto the settings
// we send to the server. Anything the user left out or removed goes back to the server
// default, which is throttling off, unlimited node capacity, and unit sizes of 4096 bytes
// for reads and 1024 bytes for writes. We have to send the defaults, because the server
// keeps the old value of any setting we leave out.
func setKVThrottleSettings(requested *couchbaseutil.MemcachedGlobals, kvThrottle *couchbasev2.KVThrottleSettings) {
	// Nothing was ever set on the server and the user does not want anything,
	// so there is nothing to reset.
	if kvThrottle == nil && requested.ThrottleEnabled == nil && requested.NodeCapacity == nil &&
		requested.ReadUnitSize == nil && requested.WriteUnitSize == nil {
		return
	}

	enabled := false
	nodeCapacity := uint64(math.MaxUint64)
	readUnitSize := int64(4096)
	writeUnitSize := int64(1024)

	if kvThrottle != nil {
		if kvThrottle.Enabled != nil {
			enabled = *kvThrottle.Enabled
		}

		if kvThrottle.NodeCapacity != nil {
			nodeCapacity = uint64(*kvThrottle.NodeCapacity)
		}

		if kvThrottle.ReadUnitSize != nil {
			readUnitSize = *kvThrottle.ReadUnitSize
		}

		if kvThrottle.WriteUnitSize != nil {
			writeUnitSize = *kvThrottle.WriteUnitSize
		}
	}

	requested.ThrottleEnabled = &enabled
	requested.NodeCapacity = &nodeCapacity
	requested.ReadUnitSize = &readUnitSize
	requested.WriteUnitSize = &writeUnitSize
}

func (c *Cluster) reconcileResourceManagementSettings() error {
	if !c.SupportsVersionFeatures("8.0.0") {
		return nil
	}

	actual := couchbaseutil.ResourceManagementSettings{}
	if err := couchbaseutil.GetResourceManagementSettings(&actual).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := actual
	if c.cluster.Spec.ClusterSettings.Data != nil && c.cluster.Spec.ClusterSettings.Data.DiskUsageLimit != nil {
		requested.DiskUsage = &couchbaseutil.DiskUsage{
			Enabled: *c.cluster.Spec.ClusterSettings.Data.DiskUsageLimit.Enabled,
			Maximum: c.cluster.Spec.ClusterSettings.Data.DiskUsageLimit.Percent,
		}
	} else {
		defaultMaximum := 85
		requested.DiskUsage = &couchbaseutil.DiskUsage{
			Enabled: false,
			Maximum: &defaultMaximum,
		}
	}

	if reflect.DeepEqual(actual, requested) {
		return nil
	}

	if err := couchbaseutil.SetResourceManagementSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.Info("Disk usage limits updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("disk usage limits", c.cluster))

	return nil
}

func (c *Cluster) reconcileDataServiceSettings() error {
	if atleast76, err := c.cluster.IsAtLeastVersion("7.6.0"); err != nil || !atleast76 {
		return err
	}

	current := couchbaseutil.DataServiceSettings{}
	if err := couchbaseutil.GetDataServiceSettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := current

	if c.cluster.Spec.ClusterSettings.Data != nil {
		requested.MinReplicasCount = c.cluster.Spec.ClusterSettings.Data.MinReplicasCount
	} else {
		requested.MinReplicasCount = 0
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetDataServiceSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.V(2).Info("Data Service settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("data service settings", c.cluster))

	return nil
}

// Compare cluster index settings with spec, reconcile if necessary.
func (c *Cluster) reconcileIndexSettings() error {
	current := couchbaseutil.IndexSettings{}
	if err := couchbaseutil.GetIndexSettings(&current).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Index storage settings collection failed", "cluster", c.namespacedName())
		return err
	}

	// By default (the old way), just patch the storage mode on top of the
	// current configuration.
	requested := current

	indexStorageSetting := c.cluster.Spec.ClusterSettings.IndexStorageSetting
	requested.StorageMode = couchbaseutil.IndexStorageMOI

	if indexStorageSetting != "" {
		requested.StorageMode = couchbaseutil.IndexStorageMode(c.cluster.Spec.ClusterSettings.IndexStorageSetting)
	}

	// However, if specified, give the user full control.
	apiSettings := c.cluster.Spec.ClusterSettings.Indexer
	if apiSettings != nil {
		requested = couchbaseutil.IndexSettings{
			Threads:            apiSettings.Threads,
			LogLevel:           couchbaseutil.IndexLogLevel(apiSettings.LogLevel),
			MaxRollbackPoints:  apiSettings.MaxRollbackPoints,
			MemSnapInterval:    int(apiSettings.MemorySnapshotInterval.Milliseconds()),
			StableSnapInterval: int(apiSettings.StableSnapshotInterval.Milliseconds()),
			StorageMode:        couchbaseutil.IndexStorageMode(apiSettings.StorageMode),
		}
		// check for 7.0+ to add replicas
		if ok, err := c.IsAtLeastVersion("7.0.0"); ok && err == nil {
			requested.NumberOfReplica = apiSettings.NumberOfReplica
			requested.RedistributeIndexes = apiSettings.RedistributeIndexes
		}

		if ok, err := c.IsAtLeastVersion("7.1.0"); ok && err == nil {
			requested.EnablePageBloomFilter = &apiSettings.EnablePageBloomFilter
		}

		if c.SupportsVersionFeatures("7.6.0") {
			requested.EnableShardAffinity = &apiSettings.EnableShardAffinity
		}

		if c.SupportsVersionFeatures("8.0.0") {
			requested.DeferBuild = &apiSettings.DeferBuild
		}
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetIndexSettings(&requested).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Index storage settings update failed", "cluster", c.namespacedName())

		return err
	}

	c.log.Info("Index storage settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("index service", c.cluster))

	return nil
}

// configureBackfillSettings sets backfill and temporary space settings.
func (c *Cluster) configureBackfillSettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) {
	if apiSettings.BackfillEnabled == nil || !*apiSettings.BackfillEnabled {
		requested.TemporarySpaceSize = couchbaseutil.QueryTemporarySpaceSizBackfillDisabled
		return
	}

	if apiSettings.TemporarySpaceUnlimited {
		requested.TemporarySpaceSize = couchbaseutil.QueryTemporarySpaceSizeUnlimited
		return
	}

	if apiSettings.TemporarySpace != nil {
		requested.TemporarySpaceSize = k8sutil.Megabytes(apiSettings.TemporarySpace)
	}
}

// configureBasicQuerySettings sets basic non-versioned query settings.
func (c *Cluster) configureBasicQuerySettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) {
	requested.PipelineBatch = apiSettings.PipelineBatch
	requested.PipelineCap = apiSettings.PipelineCap
	requested.ScanCap = apiSettings.ScanCap
	requested.PreparedLimit = apiSettings.PreparedLimit
	requested.CompletedLimit = apiSettings.CompletedLimit
	requested.LogLevel = couchbaseutil.QueryLogLevel(apiSettings.LogLevel)
	requested.MaxParallelism = apiSettings.MaxParallelism

	if apiSettings.TxTimeout != nil {
		requested.TxTimeout = couchbaseutil.CouchbaseQueryDurationString(apiSettings.TxTimeout.Duration)
	}

	if apiSettings.MemoryQuota != nil {
		requested.MemoryQuota = int32(k8sutil.Megabytes(apiSettings.MemoryQuota))
	}

	requested.CBOEnabled = apiSettings.CBOEnabled
	requested.CleanupClientAttemptsEnabled = apiSettings.CleanupClientAttemptsEnabled
	requested.CleanupLostAttemptsEnabled = apiSettings.CleanupLostAttemptsEnabled
	requested.NumActiveTransactionRecords = apiSettings.NumActiveTransactionRecords

	if apiSettings.Timeout == nil {
		requested.Timeout = 0
	} else {
		requested.Timeout = apiSettings.Timeout.Nanoseconds()
	}

	if apiSettings.CleanupWindow != nil {
		requested.CleanupWindow = couchbaseutil.CouchbaseQueryDurationString(apiSettings.CleanupWindow.Duration)
	}
}

// configureCompletedTrackingSettings handles legacy completed tracking fields.
func (c *Cluster) configureCompletedTrackingSettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) {
	// Legacy fields take precedence over new CompletedThreshold field
	if apiSettings.CompletedTrackingEnabled == nil {
		if apiSettings.CompletedThreshold != nil {
			requested.CompletedThreshold = int32(apiSettings.CompletedThreshold.Milliseconds())
		}

		return
	}

	if !*apiSettings.CompletedTrackingEnabled {
		requested.CompletedThreshold = -1 // Disable tracking
		return
	}

	// Tracking enabled - check sub-options
	if apiSettings.CompletedTrackingAllRequests != nil && *apiSettings.CompletedTrackingAllRequests {
		requested.CompletedThreshold = 0 // Track all requests
		return
	}

	if apiSettings.CompletedTrackingThreshold != nil {
		requested.CompletedThreshold = int32(apiSettings.CompletedTrackingThreshold.Milliseconds())
	}
}

// configureVersionSpecificSettings applies version gated query settings only when all nodes
// support them. SupportsVersionFeatures checks the cluster compat version, which remains at
// the lowest common version during mixed-mode upgrades, preventing 400 errors on older nodes.
func (c *Cluster) configureVersionSpecificSettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) error {
	if c.SupportsVersionFeatures("8.0.0") {
		// CB 8.0.0+ - configure both 7.6.0+ and 8.0.0+ settings
		c.configure76PlusSettings(apiSettings, requested)
		c.configure80PlusSettings(apiSettings, requested)
	} else if c.SupportsVersionFeatures("7.6.0") {
		// CB 7.6.0+ but < 8.0.0 - configure only 7.6.0+ settings
		c.configure76PlusSettings(apiSettings, requested)
	}
	// CB < 7.6.0 - no version-specific settings to configure

	return nil
}

// configure76PlusSettings configures settings available in CB 7.6.0+.
func (c *Cluster) configure76PlusSettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) {
	// Configure node quota
	nodeQuota := int32(0)
	if c.cluster.Spec.ClusterSettings.QueryServiceMemQuota != nil {
		nodeQuota = int32(k8sutil.Megabytes(c.cluster.Spec.ClusterSettings.QueryServiceMemQuota))
	}

	requested.NodeQuota = &nodeQuota

	// Configure replica usage
	var useReplica couchbaseutil.QueryUseReplica

	switch {
	case apiSettings.UseReplica == nil:
		useReplica = couchbaseutil.QueryUseReplicaUnset
	case *apiSettings.UseReplica:
		useReplica = couchbaseutil.QueryUseReplicaOn
	default:
		useReplica = couchbaseutil.QueryUseReplicaOff
	}

	requested.UseReplica = &useReplica

	requested.NodeQuotaValPercent = &apiSettings.NodeQuotaValPercent
	requested.NumCpus = &apiSettings.NumCpus

	if apiSettings.CompletedMaxPlanSize != nil {
		maxPlanSize := int32(k8sutil.Bytes(apiSettings.CompletedMaxPlanSize))
		requested.CompletedMaxPlanSize = &maxPlanSize
	}
}

// configure80PlusSettings configures settings available in CB 8.0.0+.
func (c *Cluster) configure80PlusSettings(apiSettings *couchbasev2.CouchbaseClusterQuerySettings, requested *couchbaseutil.QuerySettings) {
	if apiSettings.CompletedStreamSize != nil {
		requested.CompletedStreamSize = apiSettings.CompletedStreamSize
	}
}

// reconcileQuerySettings updates anything query related.
func (c *Cluster) reconcileQuerySettings() error {
	apiSettings := c.cluster.Spec.ClusterSettings.Query
	if apiSettings == nil {
		return nil
	}

	current := &couchbaseutil.QuerySettings{}
	if err := couchbaseutil.GetQuerySettings(current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := *current

	c.configureBackfillSettings(apiSettings, &requested)
	c.configureBasicQuerySettings(apiSettings, &requested)
	c.configureCompletedTrackingSettings(apiSettings, &requested)

	if err := c.configureVersionSpecificSettings(apiSettings, &requested); err != nil {
		return err
	}

	if reflect.DeepEqual(current, &requested) {
		return nil
	}

	if err := couchbaseutil.SetQuerySettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.log.Info("Query settings updated", "cluster", c.namespacedName())
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("query service", c.cluster))

	return nil
}

// Compare cluster audit settings with spec, reconcile if necessary.
func (c *Cluster) reconcileAuditSettings() error {
	// If auditing is not controlled by CRD then ignore
	auditSettings := c.cluster.Spec.Logging.Audit
	if auditSettings == nil {
		return nil
	}

	// Retrieve the current values to reconcile against (and pick up defaults)
	current := couchbaseutil.AuditSettings{}
	if err := couchbaseutil.GetAuditSettings(&current).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Audit settings collection failed", "cluster", c.namespacedName())
		return err
	}

	// Copy over the current settings to maintain any defaults set by CB server.
	// No need for a deep copy as the arrays are explicitly always set again later.
	requested := current
	// Log path should never be set, we do not support relocation
	requested.LogPath = k8sutil.CouchbaseVolumeMountLogsDir

	// If auditing is explicitly configured then it can be set to disabled
	requested.Enabled = auditSettings.Enabled

	// For DeepEquals to work, we need to make sure the array is not nil but empty
	if auditSettings.DisabledEvents != nil {
		requested.DisabledEvents = auditSettings.DisabledEvents
	} else {
		requested.DisabledEvents = []int{}
	}

	if pruningSupported, err := c.IsAtLeastVersion("7.2.4"); err != nil {
		return err
	} else if pruningSupported && c.cluster.IsNativeAuditCleanupEnabled() {
		pruneAge := uint32(auditSettings.Rotation.PruneAge.Duration.Seconds())
		requested.PruneAge = &pruneAge
	}

	sort.Ints(requested.DisabledEvents)
	sort.Ints(current.DisabledEvents)

	// disabledUsers is sent to the REST API as a CSV string but returned as a JSON
	// array of structs. Each entry is a compound "name/domain" string. The name may
	// be a glob pattern (e.g. fwws-*/local), which the operator expands against the
	// cluster's users, so we only fetch that list when an entry needs it.
	var users couchbaseutil.UserList
	if disabledUsersNeedExpansion(auditSettings.DisabledUsers) {
		if err := couchbaseutil.ListUsers(&users).On(c.api, c.readyMembers()); err != nil {
			log.Error(err, "Audit user list collection failed", "cluster", c.namespacedName())
			return err
		}

		// Internal service users are not returned by the RBAC API, so add them
		// explicitly to let glob patterns (e.g. @*/local) match them.
		for _, name := range constants.InternalAuditUsers {
			users = append(users, couchbaseutil.User{ID: name, Domain: couchbaseutil.InternalAuthDomain})
		}
	}

	disabledUsers, err := expandDisabledUsers(auditSettings.DisabledUsers, users)
	if err != nil {
		return err
	}

	requested.DisabledUsers = disabledUsers

	// Sort the current users too so the DeepEqual below is order insensitive.
	sortAuditUsers(current.DisabledUsers)

	if auditSettings.Rotation != nil {
		if auditSettings.Rotation.Interval != nil {
			requested.RotateInterval = int(auditSettings.Rotation.Interval.Seconds())
		}

		if auditSettings.Rotation.Size != nil {
			requested.RotateSize = int(auditSettings.Rotation.Size.Value())
		}
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetAuditSettings(requested).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Audit settings update failed", "cluster", c.namespacedName(), "old", current, "new", requested)

		return err
	}

	c.log.Info("Audit settings updated", "cluster", c.namespacedName(), "old", current, "new", requested)
	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("audit", c.cluster))

	return nil
}

// reconcileAutoCompactionSettings sets up the global auto-compaction settings for a cluster.
func (c *Cluster) reconcileAutoCompactionSettings() error {
	// Read
	current := &couchbaseutil.AutoCompactionSettings{}
	if err := couchbaseutil.GetAutoCompactionSettings(current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	// Modify
	databaseFragmentationThresholdPercentage := 0
	databaseFragmentationThresholdSize := int64(0)
	viewFragmentationThresholdPercentage := 0
	viewFragmentationThresholdSize := int64(0)
	magmaFragmentationThresholdPercentage := 0

	if c.cluster.Spec.ClusterSettings.AutoCompaction.DatabaseFragmentationThreshold.Percent != nil {
		databaseFragmentationThresholdPercentage = *c.cluster.Spec.ClusterSettings.AutoCompaction.DatabaseFragmentationThreshold.Percent
	}

	if c.cluster.Spec.ClusterSettings.AutoCompaction.DatabaseFragmentationThreshold.Size != nil {
		databaseFragmentationThresholdSize = c.cluster.Spec.ClusterSettings.AutoCompaction.DatabaseFragmentationThreshold.Size.Value()
	}

	if c.cluster.Spec.ClusterSettings.AutoCompaction.ViewFragmentationThreshold.Percent != nil {
		viewFragmentationThresholdPercentage = *c.cluster.Spec.ClusterSettings.AutoCompaction.ViewFragmentationThreshold.Percent
	}

	if c.cluster.Spec.ClusterSettings.AutoCompaction.ViewFragmentationThreshold.Size != nil {
		viewFragmentationThresholdSize = c.cluster.Spec.ClusterSettings.AutoCompaction.ViewFragmentationThreshold.Size.Value()
	}

	if c.cluster.Spec.ClusterSettings.AutoCompaction.MagmaFragmentationThresholdPercentage != nil {
		magmaFragmentationThresholdPercentage = *c.cluster.Spec.ClusterSettings.AutoCompaction.MagmaFragmentationThresholdPercentage
	} else if current.AutoCompactionSettings.MagmaFragmentationThresholdPercentage > 0 {
		// If the magmaFragmentationThreshold is not specified in the CRD, but does exist as a value on server (i.e. above 0), use 50% as default
		magmaFragmentationThresholdPercentage = 50
	}

	requested := &couchbaseutil.AutoCompactionSettings{
		AutoCompactionSettings: couchbaseutil.AutoCompactionAutoCompactionSettings{
			DatabaseFragmentationThreshold: couchbaseutil.AutoCompactionDatabaseFragmentationThreshold{
				Percentage: databaseFragmentationThresholdPercentage,
				Size:       databaseFragmentationThresholdSize,
			},
			ViewFragmentationThreshold: couchbaseutil.AutoCompactionViewFragmentationThreshold{
				Percentage: viewFragmentationThresholdPercentage,
				Size:       viewFragmentationThresholdSize,
			},
			ParallelDBAndViewCompaction:           c.cluster.Spec.ClusterSettings.AutoCompaction.ParallelCompaction,
			IndexCompactionMode:                   "circular",
			MagmaFragmentationThresholdPercentage: magmaFragmentationThresholdPercentage,
		},
		PurgeInterval: c.cluster.Spec.ClusterSettings.AutoCompaction.TombstonePurgeInterval.Hours() / 24.0,
	}

	// Time window should only be provided if explicitly specified by user
	if c.cluster.Spec.ClusterSettings.AutoCompaction.TimeWindow.Start != nil {
		// Even though the DAC has validated the time window to ensure appropriate end time,
		// some people don't care about the DAC so some checks are still needed.
		if c.cluster.Spec.ClusterSettings.AutoCompaction.TimeWindow.End != nil {
			autoCompactionTimePeriod := couchbaseutil.AutoCompactionAllowedTimePeriod{
				AbortOutside: c.cluster.Spec.ClusterSettings.AutoCompaction.TimeWindow.AbortCompactionOutsideWindow,
			}
			parts := strings.Split(*c.cluster.Spec.ClusterSettings.AutoCompaction.TimeWindow.Start, ":")
			autoCompactionTimePeriod.FromHour, _ = strconv.Atoi(parts[0])
			autoCompactionTimePeriod.FromMinute, _ = strconv.Atoi(parts[1])
			parts = strings.Split(*c.cluster.Spec.ClusterSettings.AutoCompaction.TimeWindow.End, ":")
			autoCompactionTimePeriod.ToHour, _ = strconv.Atoi(parts[0])
			autoCompactionTimePeriod.ToMinute, _ = strconv.Atoi(parts[1])
			requested.AutoCompactionSettings.AllowedTimePeriod = &autoCompactionTimePeriod
		}
	}

	// Write
	if reflect.DeepEqual(current, requested) {
		return nil
	}

	over71, err := c.IsAtLeastVersion("7.1.0")
	if err != nil {
		return err
	}

	requested.AutoCompactionSettings.SetAutoCompactionUndefinedFieldsForEncoding(over71)

	c.log.Info("Updating auto compaction settings", "cluster", c.namespacedName())

	if err := couchbaseutil.SetAutoCompactionSettings(requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("auto compaction", c.cluster))

	return nil
}

func (c *Cluster) reconcileAppTelemetrySettings() error {
	// Only supported on version 8.0 and above
	if !c.SupportsVersionFeatures("8.0.0") {
		return nil
	}

	appTelemetrySettings := c.cluster.Spec.ClusterSettings.AppTelemetry
	if appTelemetrySettings == nil {
		return nil
	}

	current := &couchbaseutil.AppTelemetrySettings{}
	if err := couchbaseutil.GetAppTelemetrySettings(current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := &couchbaseutil.AppTelemetrySettings{
		Enabled:                 current.Enabled,
		MaxScrapeClientsPerNode: appTelemetrySettings.MaxScrapeClientsPerNode,
		ScrapeIntervalSeconds:   appTelemetrySettings.ScrapeIntervalSeconds,
	}

	// Leave the server default in place unless explicitly configured.
	if appTelemetrySettings.Enabled != nil {
		requested.Enabled = *appTelemetrySettings.Enabled
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	c.log.Info("Updating app telemetry settings", "cluster", c.namespacedName())

	if err := couchbaseutil.SetAppTelemetrySettings(requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("app telemetry", c.cluster))

	return nil
}

// Gets paths to use when initializing data, index, and analytics service.
// Default paths are used unless a claim is specified for the service in which
// case a custom mount path is used.
func getServiceDataPaths(mounts *couchbasev2.VolumeMounts) (string, string, []string) {
	dataPath := constants.DefaultDataPath
	indexPath := constants.DefaultDataPath
	analyticsPaths := []string{}

	if mounts != nil && !mounts.LogsOnly() {
		if mounts.DataClaim != "" {
			dataPath = k8sutil.CouchbaseVolumeMountDataDir
		}

		if mounts.IndexClaim != "" {
			indexPath = k8sutil.CouchbaseVolumeMountIndexDir
		}

		if len(mounts.AnalyticsClaims) > 0 {
			analyticsPaths = k8sutil.GetAnalyticsVolumePaths(mounts)
		}
	}

	return dataPath, indexPath, analyticsPaths
}

// resourcesEqual compares any-old object and returns true if they are the same.
func (c *Cluster) resourcesEqual(current, requested interface{}) (bool, string) {
	// Using diff here does a number of things to be aware of.  First it marshals
	// the resources to JSON so that "omitempty" removes nil/empty iterables that
	// reflect.DeepEqual would say aren't the same.  Secondly it also sorts maps
	// so the output is deterministic.
	d, err := diff.Diff(current, requested)
	if err != nil {
		c.log.Error(err, "failed to diff cluster", "cluster", c.namespacedName())
		return true, ""
	}

	if d == "" {
		return true, ""
	}

	return false, d
}

// reconcileReadiness marks the pods as "ready" once everything is repaired, scaled and
// balanced.
func (c *Cluster) reconcileReadiness() error {
	for name := range c.callableMembers {
		pod, ok := c.k8s.Pods.Get(name)
		if !ok {
			continue
		}

		// If the pod is pending external DNS, we should not mark it as ready unless allowExternallyUnreachablePods is true and the delay has elapsed.
		if condition := k8sutil.GetPodCondition(pod, k8sutil.PodPendingExternalDNSCondition); condition != nil && condition.Status == v1.ConditionTrue {
			// If allowExternallyUnreachablePods is not set, or is false, or the delay has not elapsed, we should not mark the pod as ready.
			if c.cluster.Spec.Networking.AllowExternallyUnreachablePods == nil || !*c.cluster.Spec.Networking.AllowExternallyUnreachablePods || !c.hasDNSCheckDelayElapsed(pod) {
				continue
			}
		}

		var waitForCNGContainer bool
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == k8sutil.CloudNativeGatewayContainerName && !status.Ready {
				waitForCNGContainer = true
				break
			}
		}

		// If the pod is waiting for the CNG container to be ready, we should not mark it as ready to avoid it being in a svc Endpoint Slice.
		if waitForCNGContainer {
			if condition := k8sutil.GetPodCondition(pod, k8sutil.PodReadinessCondition); condition != nil && condition.Status == v1.ConditionTrue {
				if err := k8sutil.FlagPodUnready(c.k8s, name, "cng container not ready"); err != nil {
					return err
				}
			}

			continue
		}

		if err := k8sutil.FlagPodReady(c.k8s, name); err != nil {
			return err
		}
	}

	return nil
}

// Reconciles a pod disruption budget so we only tolerate a certain
// number of evictions during a drain i.e. k8s upgrade.
func (c *Cluster) reconcilePDB() error {
	return k8sutil.ReconcilePDB(c.k8s, c.cluster)
}

// reconcilePersistentStatus examines persistent state and synchronizes and
// dependant cluster status, in case someone or something thought it wise to
// delete it!
func (c *Cluster) reconcilePersistentStatus() error {
	// After a snapshot restore into a cluster with a new name, the node remap tool gave the cluster
	// a new UUID that the restore couldn't know, so we read it from the cluster once it's up.
	refresh, err := c.state.Exists(persistence.RefreshUUID)
	if err != nil {
		return err
	}

	if refresh {
		if _, err := c.fetchAndPersistClusterUUID(c.readyMembers()); err != nil {
			return err
		}

		if err := c.state.Delete(persistence.RefreshUUID); err != nil {
			return err
		}
	}

	uuid, err := c.state.Get(persistence.UUID)
	if err != nil {
		return err
	}

	c.cluster.Status.ClusterID = uuid

	if err := c.updateCRStatus(); err != nil {
		c.log.Info("failed to update cluster status", "cluster", c.namespacedName())
	}

	return nil
}

// reconcileRBAC reconciles users, groups, along with ldap settings.
func (c *Cluster) reconcileRBAC() error {
	// When RBAC management is enabled, then all related resources
	// such as users, groups, collections, and scopes, are fully managed.
	if c.cluster.Spec.Security.RBAC.Managed {
		if err := c.reconcileRBACResources(); err != nil {
			c.log.Error(err, "RBAC reconciliation failed", "cluster", c.namespacedName())
		}
	} else if c.cluster.Spec.Networking.CloudNativeGateway != nil {
		// need to create the admin user
		if err := c.createCloudNativeGatewayAdminUser(); err != nil {
			return err
		}
	}

	// When LDAP settings are provided to Couchbase Cluster then
	// LDAP is also managed.
	// When empty, then LDAP can be manually managed.
	if c.cluster.Spec.Security.LDAP != nil {
		if err := c.reconcileLDAPSettings(); err != nil {
			return err
		}
	}

	return nil
}

// reconcileCompletedPods looks for pods in the completed state.  This occurs after kubelet
// comes backup after a lights-out and the pod restart policy denies reuse of the pod from
// disk.  Which does beg the question, should we allow this?
func (c *Cluster) reconcileCompletedPods() error {
	for _, pod := range c.getClusterPods() {
		// Succeeded and failed means the pod has terminated, kill it!
		// Things to note: members are only considered so if they are Running or
		// Pending, so we need to do no book keeping.  Also persistent recovery
		// will fail unless we delete the pods.
		if pod.Status.Phase != v1.PodSucceeded && pod.Status.Phase != v1.PodFailed {
			continue
		}

		if err := c.k8s.KubeClient.CoreV1().Pods(c.cluster.Namespace).Delete(context.Background(), pod.Name, *metav1.NewDeleteOptions(0)); err != nil {
			return err
		}

		c.log.Info("Deleted terminated pod", "cluster", c.namespacedName(), "name", pod.Name)
	}

	return nil
}

// reconcileStatus generates any status attributes that can be statically derrived.
func (c *Cluster) reconcileStatus() error {
	statuses := []couchbasev2.ServerClassStatus{}

	for _, class := range c.cluster.Spec.Servers {
		status := couchbasev2.ServerClassStatus{
			Name:            class.Name,
			AllocatedMemory: &resource.Quantity{},
		}

		if value, ok := class.Resources.Requests["memory"]; ok {
			status.RequestedMemory = &value
		}

		for _, service := range class.Services {
			switch service {
			case couchbasev2.DataService:
				status.AllocatedMemory.Add(*c.cluster.Spec.ClusterSettings.DataServiceMemQuota)
				status.DataServiceAllocation = c.cluster.Spec.ClusterSettings.DataServiceMemQuota
			case couchbasev2.IndexService:
				status.AllocatedMemory.Add(*c.cluster.Spec.ClusterSettings.IndexServiceMemQuota)
				status.IndexServiceAllocation = c.cluster.Spec.ClusterSettings.IndexServiceMemQuota
			case couchbasev2.SearchService:
				status.AllocatedMemory.Add(*c.cluster.Spec.ClusterSettings.SearchServiceMemQuota)
				status.SearchServiceAllocation = c.cluster.Spec.ClusterSettings.SearchServiceMemQuota
			case couchbasev2.EventingService:
				status.AllocatedMemory.Add(*c.cluster.Spec.ClusterSettings.EventingServiceMemQuota)
				status.EventingServiceAllocation = c.cluster.Spec.ClusterSettings.EventingServiceMemQuota
			case couchbasev2.AnalyticsService:
				status.AllocatedMemory.Add(*c.cluster.Spec.ClusterSettings.AnalyticsServiceMemQuota)
				status.AnalyticsServiceAllocation = c.cluster.Spec.ClusterSettings.AnalyticsServiceMemQuota
			}
		}

		if status.RequestedMemory != nil {
			unused := status.RequestedMemory.DeepCopy()
			unused.Sub(*status.AllocatedMemory)
			status.UnusedMemory = &unused

			status.AllocatedMemoryPercent = int((status.AllocatedMemory.Value() * 100) / status.RequestedMemory.Value())
			status.UnusedMemoryPercent = int((status.UnusedMemory.Value() * 100) / status.RequestedMemory.Value())
		}

		statuses = append(statuses, status)
	}

	c.cluster.Status.Allocations = statuses

	return nil
}

func (c *Cluster) reconcilePasswordPolicy() error {
	current := couchbaseutil.PasswordPolicySettings{}
	if err := couchbaseutil.GetPasswordPolicySettings(&current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	requested := defaultPasswordPolicySettings()

	// If password policy is set in the spec, override defaults with spec values
	if policy := c.cluster.Spec.Security.PasswordPolicy; policy != nil {
		if policy.MinLength != nil {
			requested.MinLength = policy.MinLength
		}

		if policy.EnforceUppercase != nil {
			requested.EnforceUppercase = policy.EnforceUppercase
		}

		if policy.EnforceLowercase != nil {
			requested.EnforceLowercase = policy.EnforceLowercase
		}

		if policy.EnforceDigits != nil {
			requested.EnforceDigits = policy.EnforceDigits
		}

		if policy.EnforceSpecialChars != nil {
			requested.EnforceSpecialChars = policy.EnforceSpecialChars
		}
	}

	if reflect.DeepEqual(current, requested) {
		return nil
	}

	if err := couchbaseutil.SetPasswordPolicySettings(&requested).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	c.raiseEvent(k8sutil.ClusterSettingsEditedEvent("password policy", c.cluster))

	// Only reconcile temporary passwords if a policy was explicitly set, the function handles the nil case.
	return c.reconcileTemporaryPasswords(true)
}

// defaultPasswordPolicySettings returns the Couchbase Server default password policy settings.
func defaultPasswordPolicySettings() couchbaseutil.PasswordPolicySettings {
	defaultMinLength := 6
	defaultFalse := false

	return couchbaseutil.PasswordPolicySettings{
		MinLength:           &defaultMinLength,
		EnforceUppercase:    &defaultFalse,
		EnforceLowercase:    &defaultFalse,
		EnforceDigits:       &defaultFalse,
		EnforceSpecialChars: &defaultFalse,
	}
}
