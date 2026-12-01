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
	"fmt"
	"strings"
	"sync"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/errors"
	"github.com/couchbase/couchbase-operator/pkg/metrics"
	"github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	"github.com/couchbase/couchbase-operator/pkg/util/netutil"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// updateMembers is the canonical source of truth for all membership information.
// It looks at Kubernetes for pods and pvcs (this is ostensibly free).
func (c *Cluster) updateMembers() error {
	// Get all pods these are running and ready for attempted API access.
	runningPods, _ := c.getClusterPodsByPhase()
	runningMembers := podsToMemberSet(runningPods)

	// All pods are members as are persistent volume claims.
	members := couchbaseutil.MemberSet{}
	members.Merge(runningMembers)
	members.Merge(c.pvcMembers())

	// The ready set is nodes that are in the active state.
	ready := couchbaseutil.MemberSet{}

	// The callable set is nodes that can be called with the Couchbase API.
	callable := couchbaseutil.MemberSet{}

	if !runningMembers.Empty() {
		// Try to find a Couchbase node that responds.
		status, err := c.GetStatusUnsafe(runningMembers)

		// If we are in a migration cluster, we don't want to return an error
		if err != nil && !c.cluster.IsMigrationCluster() {
			return err
		}

		if err == nil {
			// Add any nodes that Couchbase knows about that we do not.
			// Don't overwrite anything derived from PVCs as the member
			// metadata will be garbage from Couchbase.
			members.Merge(status.UnknownMembers)

			for name, member := range runningMembers {
				state, ok := status.NodeStates[name]
				if !ok {
					continue
				}

				if state == NodeStateActive {
					ready.Add(member)
				}

				if state.Callable() {
					callable.Add(member)
				}
			}
		}
	}

	// The unready set is the boolean difference of all nodes with the ready set.
	unready := members.Diff(ready)

	// Update the cluster status
	c.updateMemberStatusWithClusterInfo(ready, unready)

	// Update the main cluster configuration
	c.members = members
	c.callableMembers = callable

	return nil
}

// applyPendingHibernationUpgrade re-stamps members and their PVCs to the target
// image on wake, so they boot the new version. Idempotent.
func (c *Cluster) applyPendingHibernationUpgrade() error {
	candidates, blocked, err := c.offlineUpgradeCandidates()
	if err != nil {
		return err
	}

	if blocked {
		c.log.Info("[WARN] Skipping hibernation upgrade: would exceed two cluster versions",
			"cluster", c.namespacedName(), "target", c.cluster.Spec.CouchbaseImage())
		return nil
	}

	// A plain wake.
	if len(candidates) == 0 {
		return nil
	}

	// Wake on the old image instead; the upgrade is retried once unblocked.
	if blockers, err := c.getUpgradeBlockers(); err != nil || len(blockers) > 0 {
		c.log.Info("[WARN] Skipping hibernation upgrade", "cluster", c.namespacedName(), "blockers", blockers, "error", err)
		return nil
	}

	newImage := c.cluster.Spec.CouchbaseImage()

	newVersion, err := k8sutil.CouchbaseVersion(newImage)
	if err != nil {
		return err
	}

	// Report it like an online upgrade; reportUpgradeComplete finishes it.
	status := &couchbasev2.UpgradeStatus{
		TargetCount: len(c.members) - len(candidates),
		TotalCount:  len(c.members),
	}

	if err := c.reportUpgrade(status); err != nil {
		return err
	}

	for _, m := range candidates {
		name := m.Name()

		m.SetImage(newImage)
		m.SetVersion(newVersion)

		if err := c.restampPVCImage(name, newImage, newVersion); err != nil {
			return err
		}

		c.log.Info("Hibernation upgrade: member re-stamped to target image",
			"cluster", c.namespacedName(), "name", name, "image", newImage, "version", newVersion)
	}

	return nil
}

// offlineUpgradeCandidates returns the members to re-stamp, honouring
// previousVersionPodCount and the upgrade order. blocked means the cluster
// would span more than two versions. The trigger and the wake share it, so
// held members never re-trigger an upgrade.
func (c *Cluster) offlineUpgradeCandidates() (couchbaseutil.MemberList, bool, error) {
	newImage := c.cluster.Spec.CouchbaseImage()

	newVersion, err := k8sutil.CouchbaseVersion(newImage)
	if err != nil {
		return nil, false, err
	}

	total := len(c.members)
	if total == 0 {
		return nil, false, nil
	}

	// Key by image when the version is unresolvable so two distinct digests
	// don't collapse into one key.
	versionKey := func(version, image string) string {
		if !couchbaseutil.VersionKnown(version) {
			return image
		}

		return version
	}

	versions := map[string]struct{}{versionKey(newVersion, newImage): {}}
	for _, m := range c.members {
		versions[versionKey(m.Version(), m.GetImage())] = struct{}{}
	}

	if len(versions) > 2 {
		return nil, true, nil
	}

	// Pods to keep on the previous version (PVPC), capped at the member count.
	keepOld := 0
	if c.cluster.Spec.Upgrade != nil {
		keepOld = c.cluster.Spec.Upgrade.PreviousVersionPodCount
	}

	if keepOld > total {
		keepOld = total
	}

	numToUpgrade := total - keepOld

	// Order only members not yet on the target: ordering every member isn't
	// stable across a hibernate/wake, so a held member would re-trigger forever.
	needsUpgrade := couchbaseutil.MemberSet{}

	for _, m := range c.members {
		if m.GetImage() == newImage {
			continue
		}

		// A rollback can't boot on volumes the newer version wrote, so leave
		// it to the online swap. Unknown versions can't be compared; keep them.
		if downgrade, err := couchbaseutil.VersionBefore(newVersion, m.Version()); err == nil && downgrade {
			continue
		}

		needsUpgrade.Add(m)
	}

	// Members already on the target use up the quota.
	remaining := numToUpgrade - (total - len(needsUpgrade))
	if remaining <= 0 {
		return nil, false, nil
	}

	// Every order group, so one wake upgrades them all and PVPC holds back the last.
	ordered := c.sortCandidatesByUpgradeOrder(needsUpgrade)

	if len(ordered) > remaining {
		ordered = ordered[:remaining]
	}

	return ordered, false, nil
}

// restampPVCImage sets the image/version annotations on a member's PVCs so later
// reconciles reconstruct it at the new version via PVCToMemberset. Idempotent.
func (c *Cluster) restampPVCImage(memberName, image, version string) error {
	for _, pvc := range c.k8s.PersistentVolumeClaims.List() {
		if name, ok := pvc.Labels[constants.LabelNode]; !ok || name != memberName {
			continue
		}

		// An unnamed version is never persisted; drop the stale one instead.
		_, hasVersion := pvc.Annotations[constants.CouchbaseVersionAnnotationKey]
		if pvc.Annotations[constants.PVCImageAnnotation] == image &&
			(pvc.Annotations[constants.CouchbaseVersionAnnotationKey] == version || !couchbaseutil.VersionKnown(version) && !hasVersion) {
			continue
		}

		updated := pvc.DeepCopy()
		if updated.Annotations == nil {
			updated.Annotations = map[string]string{}
		}

		updated.Annotations[constants.PVCImageAnnotation] = image
		if couchbaseutil.VersionKnown(version) {
			updated.Annotations[constants.CouchbaseVersionAnnotationKey] = version
		} else {
			delete(updated.Annotations, constants.CouchbaseVersionAnnotationKey)
		}

		if _, err := c.k8s.KubeClient.CoreV1().PersistentVolumeClaims(c.cluster.Namespace).Update(c.ctx, updated, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("failed to re-stamp PVC %s for hibernation upgrade: %w", updated.Name, err)
		}
	}

	return nil
}

func (c *Cluster) newMember(id int, serverSpecName, image string) (couchbaseutil.Member, error) {
	version, err := k8sutil.CouchbaseVersion(image)
	if err != nil {
		return nil, err
	}

	name := couchbaseutil.CreateMemberName(c.cluster.Name, id)

	if c.cluster.IsExternalMigrationCluster() {
		return couchbaseutil.NewExtConnectedMember(
			c.cluster.Namespace,
			c.cluster.Name,
			name,
			version,
			serverSpecName,
			c.cluster.IsTLSEnabled(),
			k8sutil.GetDNSName(c.cluster, name),
			image), nil
	}

	return couchbaseutil.NewMember(c.cluster.Namespace, c.cluster.Name, name, version, serverSpecName, c.cluster.IsTLSEnabled(), image), nil
}

func (c *Cluster) pvcMembers() couchbaseutil.MemberSet {
	return k8sutil.PVCToMemberset(c.k8s, c.cluster.Name, c.cluster.Namespace, c.cluster.IsTLSEnabled())
}

func podsToMemberSet(pods []*v1.Pod) couchbaseutil.MemberSet {
	members := couchbaseutil.MemberSet{}

	for _, pod := range pods {
		labels := pod.GetLabels()

		cluster := ""
		if val, ok := labels[constants.LabelCluster]; ok {
			cluster = val
		}

		config := ""
		if val, ok := labels[constants.LabelNodeConf]; ok {
			config = val
		}

		version := ""
		if val, ok := pod.Annotations[constants.CouchbaseVersionAnnotationKey]; ok {
			version = val
		}

		_, secure := pod.Annotations[constants.PodTLSAnnotation]

		// Externally connected members that were created as part of migration
		// will have a  different hostname than the default. The hostname annotation
		// on the pod allows us to detect the non-default hostname.
		hostname := ""
		if val, ok := pod.Annotations[constants.CouchbaseHostnameAnnotation]; ok {
			hostname = val
		}

		// Extract the image from the running container spec.
		image := extractCouchbaseImage(pod)

		m := couchbaseutil.NewMember(pod.Namespace, cluster, pod.Name, version, config, secure, image)

		if hostname != "" && hostname != m.GetDNSName() {
			m = couchbaseutil.NewExtConnectedMember(pod.Namespace, cluster, pod.Name, version, config, secure, hostname, image)
		}

		members.Add(m)
	}

	return members
}

func addMissingNodesToSet(nodes []couchbaseutil.NodeInfo, configs []couchbasev2.ServerConfig, existingMembers couchbaseutil.MemberSet) (couchbaseutil.MemberSet, error) {
	members := existingMembers.Copy()

	configMatches := map[string]int{}

	for _, m := range members {
		configMatches[m.Config()]++
	}

	for _, node := range nodes {
		if members.Contains(node.HostName.GetMemberName()) || members.ContainsOTP(node.HostName.GetOTPNode()) {
			continue
		}

		configName := ""

		// First match and consider the size of the server classes
		for _, config := range configs {
			if config.NodeMatchesConfig(node) && configMatches[config.Name] < config.Size {
				configMatches[config.Name]++
				configName = config.Name

				break
			}
		}

		// If all server classes are full, then check if there are any server classes that match the node at all
		if configName == "" {
			for _, config := range configs {
				if config.NodeMatchesConfig(node) {
					configName = config.Name
					break
				}
			}
		}

		if configName == "" {
			return couchbaseutil.MemberSet{}, fmt.Errorf("no matching server found for node %s: %w", node.HostName, errors.NewStackTracedError(errors.ErrNoMatchingServerClass))
		}

		members.Add(couchbaseutil.NewExternalMember(strings.Split(string(node.HostName), ":")[0], configName, false))
	}

	return members, nil
}

// logFailedMember outputs any debug information we can about a failed member creation.
func (c *Cluster) logFailedMember(message, name string) {
	c.log.Info(message, "cluster", c.namespacedName(), "name", name)
	c.log.V(1).Info(message, "cluster", c.namespacedName(), "name", name, "resource", k8sutil.LogPod(c.k8s, c.cluster.Namespace, name))
}

// Creates new Couchbase cluster members (pods).
// returns PodCreationResult which contains a member and a potential error.
// also can return an error...
func (c *Cluster) createMembers(serverSpecs ...couchbasev2.ServerConfig) ([]*couchbaseutil.PodCreationResult, error) { //
	// The pod creation timeout is global across this operation e.g. PVCs, pods, the lot.
	ctx, cancel := context.WithTimeout(c.ctx, c.config.PodCreateTimeout)
	defer cancel()

	// Allocate an index to be used in the name.  Get the current index then increment
	// and commit back to etcd.  That way we are guaranteed to never have conflicting
	// names
	availableIndexes, err := c.getAvailableIndexes(len(serverSpecs))
	if err != nil {
		return nil, err
	}

	c.log.V(1).Info("creating pods with indexes", "cluster", c.namespacedName(), "indexes", availableIndexes)
	// Create a new member
	memberSpecs := make([]couchbaseutil.Member, len(serverSpecs))

	usedPodIndex := 0
	for index, serverSpec := range serverSpecs {
		serverImage := c.cluster.Spec.ServerClassCouchbaseImage(&serverSpec)
		newMember, err := c.newMember(availableIndexes[usedPodIndex], serverSpec.Name, serverImage)
		if err != nil {
			return nil, err // since we've not managed to create anything lets just error out
		}

		usedPodIndex++

		memberSpecs[index] = newMember
	}

	wg := sync.WaitGroup{}

	// we want to track members and if they fail
	results := make([]*couchbaseutil.PodCreationResult, len(memberSpecs))

	c.log.V(1).Info("starting pod creation", "cluster", c.namespacedName())

	for index, newMember := range memberSpecs {
		results[index] = &couchbaseutil.PodCreationResult{
			Member: newMember,
		}

		wg.Add(1)

		go func(index int, newMember couchbaseutil.Member, serverSpec couchbasev2.ServerConfig) {
			// Delete volumes on error here, they contain no data, and restarting from scratch
			// *may* lead to success.
			err = c.createPod(ctx, newMember, serverSpec, true)
			if err != nil {
				results[index].Err = err
			}

			wg.Done()
		}(index, newMember, serverSpecs[index])
	}

	wg.Wait()
	c.log.V(1).Info("finished pod creation", "cluster", c.namespacedName())

	var allErr = true

	for _, result := range results {
		if result.Err == nil {
			allErr = false
		}
	}

	if allErr {
		err = c.setPodIndex(availableIndexes[0])
		if err != nil {
			c.log.Error(err, "failed to rollback index", "cluster", c.namespacedName(), "index", availableIndexes[0])
		}
	}

	return results, nil
}

func (c *Cluster) initMember(ctx context.Context, newMember couchbaseutil.Member, serverSpec couchbasev2.ServerConfig, cleanupOnFailure bool) error {
	c.log.V(1).Info("initialising pod", "pod", newMember.Name(), "cluster", c.namespacedName())
	// From this point on, if something goes wrong, we blow the pod (and any volumes)
	// away, as they are uninitialized and not clustered, hoping it will fix itself
	// next time around.
	var err error
	defer func() {
		if err == nil || !cleanupOnFailure {
			return
		}

		c.log.V(1).Info("failed to initialise pod", "pod", newMember.Name(), "cluster", c.namespacedName(), "error", err)
		c.raiseEventCached(k8sutil.MemberCreationFailedEvent(newMember.Name(), c.cluster))

		if rerr := c.removePod(newMember.Name(), true); rerr != nil {
			c.log.Info("Unable to remove failed member", "cluster", c.namespacedName(), "error", rerr)
		}
	}()

	pod, ok := c.k8s.Pods.Get(newMember.Name())
	if ok {
		if c.cluster.Spec.Networking.InitPodsWithNodeHostname && c.cluster.Spec.Networking.ImprovedHostNetwork {
			newMember.SetDNSName(pod.Spec.NodeName)
			pod.Annotations[constants.CouchbaseHostnameAnnotation] = pod.Spec.NodeName

			if err := c.k8s.Pods.Update(pod); err != nil {
				return err
			}

			if _, err := c.k8s.KubeClient.CoreV1().Pods(c.cluster.Namespace).Update(c.ctx, pod, metav1.UpdateOptions{}); err != nil {
				return err
			}
		}
	}

	// Setup networking.
	if err = c.initMemberNetworking(newMember); err != nil {
		return err
	}

	// Check the pod is EE.  DNS should be working (as checked by the wait above), but
	// it has been observed that this may still need a retry.
	info := &couchbaseutil.PoolsInfo{}
	if err = couchbaseutil.GetPools(info).InPlaintext().RetryFor(time.Minute).On(c.api, newMember); err != nil {
		return err
	}

	if !info.Enterprise {
		err = fmt.Errorf("%w: couchbase server reports community edition", errors.NewStackTracedError(errors.ErrConfigurationInvalid))
		return err
	}

	// Name a digest image from the version the server reports, caching it if new.
	serverImage := c.cluster.Spec.ServerClassCouchbaseImage(&serverSpec)
	newVersion, updated := couchbaseutil.UpdateImageDigestMap(serverImage, info.Version, c.log)
	// "" for a tag image; updateMemberVersion skips a version it cannot name.
	if err := c.updateMemberVersion(newMember, newVersion); err != nil {
		c.log.V(2).Info("failed to update member version label", "name", newMember.Name(), "version", info.Version, "cluster", c.namespacedName())
		return err
	}

	// The baseline only uses this before there are members.
	if updated {
		c.log.V(2).Info("discovered new SHA256 ", "image", serverImage, "version", info.Version, "cluster", c.namespacedName())

		if err := c.updateVersionBaseline(newVersion); err != nil {
			c.log.V(2).Info("failed to update version in state", "version", info.Version, "cluster", c.namespacedName())

			return err
		}
	}

	// Enable TLS if requested.
	if err = c.initMemberTLS(ctx, newMember); err != nil {
		return err
	}

	// Set the master password before the node joins, so it never runs without one.
	if err = c.initMemberMasterPassword(newMember); err != nil {
		return err
	}

	// Set the hostname.  Sometimes this returns a 500 so needs a retry, I'm guessing
	// although the server is running and returns cluster information it's not configured
	// enough to allow host name changes.
	if err = couchbaseutil.SetHostname(newMember.GetDNSName()).RetryFor(time.Minute).On(c.api, newMember); err != nil {
		return err
	}

	// Initialize storage paths.
	dataPath, indexPath, analyticsPaths := getServiceDataPaths(serverSpec.GetVolumeMounts())
	if err = couchbaseutil.SetStoragePaths(dataPath, indexPath, analyticsPaths).RetryFor(time.Minute).On(c.api, newMember); err != nil {
		return err
	}

	// Notify that we have created a new member
	if err = c.clusterCreateMember(newMember); err != nil {
		return err
	}

	return c.updateCRStatus()
}

func (c *Cluster) addMembers(serverSpecs ...couchbasev2.ServerConfig) ([]*couchbaseutil.PodCreationResult, error) {
	return c.addMembersToTarget(c.getMigratingReadyTarget(), serverSpecs...)
}

// Creates and adds a new Couchbase cluster member.
func (c *Cluster) addMembersToTarget(target interface{}, serverSpecs ...couchbasev2.ServerConfig) ([]*couchbaseutil.PodCreationResult, error) {
	// Create the new member
	memberResults, err := c.createMembers(serverSpecs...)
	if err != nil {
		return nil, err
	}

	if !c.cluster.IsMigrationCluster() {
		return memberResults, nil
	}

	// Migration cluster path: synchronous init + AddNode.
	// Migration requires special DNS/service ordering that async doesn't support.
	for index, memberResult := range memberResults {
		if memberResult.Err != nil {
			c.log.V(1).Info("skipping clustering pod due to error", "cluster", c.namespacedName(), "pod", memberResult.Member.Name(), "error", memberResult.Err)
			continue
		}
		if err := c.addMigrationMember(memberResult, serverSpecs[index], target); err != nil {
			return nil, err
		}
	}

	return memberResults, nil
}

// addMigrationMember performs the synchronous CBS-add sequence for a single pod in a
// migration cluster. Per-member failures are recorded on memberResult.Err (returns nil so
// the caller continues to the next pod). Fatal errors (e.g. waitForPodAdded) are returned
// as non-nil, causing the caller to abort the whole batch.
func (c *Cluster) addMigrationMember(memberResult *couchbaseutil.PodCreationResult, serverSpec couchbasev2.ServerConfig, target interface{}) error {
	start := time.Now()

	// Add to the cluster. Note we have to use the plain text url as
	// /controller/addNode will not work with a https reference
	services, err := couchbaseutil.ServiceListFromStringArray(couchbasev2.ServiceList(serverSpec.Services).StringSlice())
	if err != nil {
		memberResult.Err = err
	}

	// Get dns name of member being added but reduce to plain text http if insecure annotation exists.
	url := memberResult.Member.GetDNSName()

	if _, ok := c.cluster.Annotations[constants.AddNodeInsecureAnnotation]; ok {
		c.log.Info("Enforcing HTTP to add member", "cluster", c.namespacedName(), "name", memberResult.Member.Name())
		url = memberResult.Member.GetHostURLPlaintext()
	}

	retryPeriod := extendedRetryPeriod

	// For externally connected migrated clusters we need to first create a service for the pod
	// so that it can be accessed by the outside world. It also needs a longer retry period
	// to wait for DNS propagation to the source cluster.
	if c.cluster.IsExternalMigrationCluster() && c.cluster.Spec.HasExposedFeatures() {
		if err := k8sutil.ReconcilePodService(c.k8s, c.cluster, memberResult.Member, false); err != nil {
			if goerrors.Is(err, errors.ErrResourceAttributeRequired) {
				c.log.Info("Unable to generate service for pod", "cluster", c.namespacedName(), "error", err)
				return nil
			}

			return err
		}

		retryPeriod = externalConnectionRetryPeriod
	}

	// Wait until the pod's main container is ready before making any CBS API calls.
	// createPod() returns immediately after flagging PendingInitializationCondition.
	if err := c.waitForPodMainContainerReady(memberResult.Member, c.config.PodCreateTimeout); err != nil {
		c.log.Error(err, "Pod not ready for initialization", "cluster", c.namespacedName(), "pod", memberResult.Member.Name())
		memberResult.Err = err
		return nil
	}

	if err := c.initMember(c.ctx, memberResult.Member, serverSpec, true); err != nil {
		c.log.Error(err, "Failed to initialize pod before cluster add", "cluster", c.namespacedName(), "pod", memberResult.Member.Name())
		memberResult.Err = err
		return nil
	}

	c.log.V(1).Info("adding pod to cluster", "cluster", c.namespacedName(), "pod", memberResult.Member.Name())

	if err := c.AddNodeWithPodReadyCheck(memberResult.Member, url, services, target, retryPeriod); err != nil {
		c.log.V(1).Info("server api call to add pod to cluster failed", "cluster", c.namespacedName(), "pod", memberResult.Member.Name(), "error", err)
		memberResult.Err = err
		return nil
	}

	c.clusterAddMember(memberResult.Member)

	c.log.Info("Pod added to cluster", "cluster", c.namespacedName(), "name", memberResult.Member.Name())
	c.raiseEvent(k8sutil.MemberAddEvent(memberResult.Member.Name(), c.cluster))

	if err := k8sutil.SetPodInitialized(c.k8s, memberResult.Member.Name()); err != nil {
		memberResult.Err = err
	}

	if pod, found := c.k8s.Pods.Get(memberResult.Member.Name()); found {
		if err := k8sutil.ClearPodPendingInitialization(c.k8s, pod); err != nil {
			c.log.Error(err, "Failed to clear pending initialization condition", "cluster", c.namespacedName(), "pod", memberResult.Member.Name())
		}
	}

	metrics.PodReadinessDurationMetric.WithLabelValues(c.addOptionalLabelValues([]string{c.cluster.Name, serverSpec.Name})...).Observe(float64(time.Since(start)))

	ctx, cancel := context.WithTimeout(c.ctx, time.Minute)
	defer cancel()

	return c.waitForPodAdded(ctx, memberResult.Member)
}

// waitForPodMainContainerReady polls until the pod's main container is ready or PodCreateTimeout expires.
func (c *Cluster) waitForPodMainContainerReady(member couchbaseutil.Member, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(c.ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		pod, ok := c.k8s.Pods.Get(member.Name())
		if !ok || pod.DeletionTimestamp != nil {
			return fmt.Errorf("%w: member pod %s not found or terminating", errors.ErrPodNotFound, member.Name())
		}

		if c.isPodActuallyReady(pod) {
			return nil
		}

		c.log.V(1).Info("Waiting for pod main container to be ready", "cluster", c.namespacedName(), "pod", member.Name())

		select {
		case <-ticker.C:
			// continue
		case <-ctx.Done():
			return fmt.Errorf("pod %s main container not ready after %v: %w", member.Name(), timeout, errors.ErrNodeNotAdded)
		}
	}
}

// checkTargetPodAvailable checks that there is still a target pod to make the call
// against. Returns an error when nothing callable is left.
func (c *Cluster) checkTargetPodAvailable(target interface{}) error {
	switch t := target.(type) {
	case couchbaseutil.MemberSet:
		for name := range t {
			if pod, exists := c.k8s.Pods.Get(name); exists && pod.DeletionTimestamp == nil {
				return nil
			}
		}

		return fmt.Errorf("%w: no target pod out of %v still exists", errors.ErrPodNotFound, t.Names())
	case couchbaseutil.Member:
		pod, exists := c.k8s.Pods.Get(t.Name())
		if !exists || pod.DeletionTimestamp != nil {
			return fmt.Errorf("%w: target pod %s no longer exists or terminating", errors.ErrPodNotFound, t.Name())
		}
	}
	return nil
}

// attemptAddNode attempts to add a node to the cluster if the pod is ready.
// Returns true if the node was successfully added or already exists, false if we should retry.
func (c *Cluster) attemptAddNode(member couchbaseutil.Member, url string, services couchbaseutil.ServiceList, target interface{}) (bool, error) {
	pod, ok := c.k8s.Pods.Get(member.Name())
	if !ok || pod.DeletionTimestamp != nil {
		return false, fmt.Errorf("%w: member pod %s not found or terminating, exiting to allow reconciler to recreate", errors.ErrPodNotFound, member.Name())
	}

	// Check if node already exists in cluster (idempotency check)
	clusterInfo := couchbaseutil.ClusterInfo{}
	if err := couchbaseutil.GetPoolsDefault(&clusterInfo).On(c.api, target); err != nil {
		return false, nil
	}

	// Successfully got cluster info, check if node already added
	for _, node := range clusterInfo.Nodes {
		if node.HostName.WithoutPort() == url {
			c.log.V(1).Info("node already exists in cluster", "cluster", c.namespacedName(), "hostname", url)
			return true, nil
		}
	}

	// Check main container readiness (not pod initialization).
	// IsPodMainContainerReady checks if the Couchbase container is ready to accept requests.
	if !k8sutil.IsPodMainContainerReady(pod) {
		c.log.V(1).Info("Pod main container not ready, skipping AddNode attempt", "cluster", c.namespacedName(), "pod", member.Name())
		return false, nil
	}

	// Pod is ready, attempt to add node
	if err := couchbaseutil.AddNode(url, c.username, c.password, services).On(c.api, target); err != nil {
		return false, err
	}
	// If pod not ready or AddNode failed, continue to retry
	return true, nil
}

// AddNodeWithPodReadyCheck adds a node to the cluster but checks that the pod is ready before making the API call.
// Uses a custom retry loop that checks for fatal conditions (pod deletion) on each iteration
// instead of RetryUntilSuccess, which would retry all errors including fatal ones.
func (c *Cluster) AddNodeWithPodReadyCheck(member couchbaseutil.Member, url string, services couchbaseutil.ServiceList, target interface{}, retryPeriod time.Duration) error {
	ctx, cancel := context.WithTimeout(c.ctx, retryPeriod)
	defer cancel()

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	// Try immediately first, then on each tick
	for {
		// Targets are existing cluster nodes that won't be recreated automatically, so
		// if the user deletes all of them fail fast rather than spin.
		if err := c.checkTargetPodAvailable(target); err != nil {
			return err
		}

		// Check if member pod still exists and attempt to add node
		// Even though the reconciler will recreate it, we must exit this loop immediately.
		// The next reconcile cycle will detect the missing pod and recreate it.
		success, err := c.attemptAddNode(member, url, services, target)
		if err != nil {
			if goerrors.Is(err, errors.ErrPodNotFound) {
				return err
			}

			c.log.Error(err, "AddNode attempt failed, will retry", "cluster", c.namespacedName(), "pod", member.Name())
		}
		if success {
			return nil
		}

		// Wait for next retry or timeout
		select {
		case <-ticker.C:
			// Continue to next iteration
		case <-ctx.Done():
			return fmt.Errorf("failed to add node %s to cluster after %v: %w", member.Name(), retryPeriod, errors.ErrNodeNotAdded)
		}
	}
}

// Destroys a Couchbase cluster member.
func (c *Cluster) destroyMember(name string, removeVolumes bool) error {
	if err := c.removePod(name, removeVolumes); err != nil {
		return err
	}

	if err := c.clusterRemoveMember(name); err != nil {
		return err
	}

	return c.updateCRStatus()
}

// Cancel a node addition.
func (c *Cluster) cancelAddMember(member couchbaseutil.Member) error {
	if err := couchbaseutil.CancelAddNode(member.GetOTPNode()).RetryFor(extendedRetryPeriod).On(c.api, c.getMigratingReadyTarget()); err != nil {
		return err
	}

	c.raiseEvent(k8sutil.FailedAddNodeEvent(member.Name(), c.cluster))

	return nil
}

// createInitialMember picks a server class containing the data service and
// creates a member/pod for it. The pod is flagged with PendingInitializationCondition
// and initialization completes asynchronously via handleReadyPendingPod.
func (c *Cluster) createInitialMember() error {
	if len(c.cluster.Spec.Servers) == 0 {
		return fmt.Errorf("cluster create: no server specification defined: %w", errors.NewStackTracedError(errors.ErrResourceAttributeRequired))
	}

	index := c.indexOfServerConfigWithService(couchbasev2.DataService)
	if index == -1 {
		return fmt.Errorf("%w: cluster create: at least one server specification must contain the data service", errors.NewStackTracedError(errors.ErrConfigurationInvalid))
	}

	c.members = couchbaseutil.NewMemberSet()

	class := c.cluster.Spec.Servers[index]

	member, err := c.createMembers(class)
	if err != nil {
		return err
	}

	if len(member) == 0 {
		return errors.NewStackTracedError(errors.ErrInternalError) // this is basically impossible
	}

	if member[0].Err != nil {
		return member[0].Err
	}

	c.log.Info("Initial member pod created, pending async initialization",
		"cluster", c.namespacedName(), "pod", member[0].Member.Name())
	return nil
}

// configureInitialMember sets up passwords, defaults, that kind of stuff.  It's unlikely
// that this can go wrong, you've probably bypassed the admission controller (naughty)...
func (c *Cluster) configureInitialMember(member couchbaseutil.Member, class *couchbasev2.ServerConfig) error {
	if err := c.initInitialMember(member, class); err != nil {
		// ... if we fail to initialize the cluster, then chances are we won't be
		// able to contact it and get stuck.  Like all pod creation/recreation code
		// we should clean up and let retries potentially work, either as transient
		// errors clear up, or the user unbreaks their bad configuration.
		c.raiseEventCached(k8sutil.MemberCreationFailedEvent(member.Name(), c.cluster))

		// Remove the volumes too, we want to recreate them in case they are the
		// problem.  They contain no data at this point.
		if err := c.removePod(member.Name(), true); err != nil {
			// Unlikely, print the error in scope, propagate the outer error.
			c.log.Info("Unable to remove failed member", "cluster", c.namespacedName(), "error", err)
		}

		return err
	}

	return k8sutil.SetPodInitialized(c.k8s, member.Name())
}

// initializes the first member in the cluster.
func (c *Cluster) initInitialMember(m couchbaseutil.Member, serverSpec *couchbasev2.ServerConfig) error {
	c.log.Info("Initialiasing first cluster member", "cluster", c.namespacedName())
	settings := c.cluster.Spec.ClusterSettings

	defaults := &couchbaseutil.PoolsDefaults{
		ClusterName:          c.cluster.Name,
		DataMemoryQuota:      k8sutil.Megabytes(settings.DataServiceMemQuota),
		IndexMemoryQuota:     k8sutil.Megabytes(settings.IndexServiceMemQuota),
		SearchMemoryQuota:    k8sutil.Megabytes(settings.SearchServiceMemQuota),
		EventingMemoryQuota:  k8sutil.Megabytes(settings.EventingServiceMemQuota),
		AnalyticsMemoryQuota: k8sutil.Megabytes(settings.AnalyticsServiceMemQuota),
	}

	// Set the cluster name and memory quotas.
	// This needs a retry, I've seen DDNS instability.
	if err := couchbaseutil.SetPoolsDefault(defaults).RetryFor(time.Minute).On(c.api, m); err != nil {
		return err
	}

	// Set index settings.
	indexSettings := &couchbaseutil.IndexSettings{}
	if err := couchbaseutil.GetIndexSettings(indexSettings).On(c.api, m); err != nil {
		return err
	}

	indexSettings.StorageMode = couchbaseutil.IndexStorageMode(c.cluster.IndexStorageMode())

	if err := couchbaseutil.SetIndexSettings(indexSettings).On(c.api, m); err != nil {
		return err
	}

	if atleast76, err := c.cluster.IsAtLeastVersion("7.6.0"); err == nil && atleast76 {
		dataSettings := couchbaseutil.DataServiceSettings{}

		if err := couchbaseutil.GetDataServiceSettings(&dataSettings).On(c.api, m); err != nil {
			return err
		}

		if settings.Data != nil {
			dataSettings.MinReplicasCount = settings.Data.MinReplicasCount
		}

		if err := couchbaseutil.SetDataServiceSettings(&dataSettings).On(c.api, m); err != nil {
			return err
		}
	}

	// Setup the services running on this node.
	services, err := couchbaseutil.ServiceListFromStringArray(couchbasev2.ServiceList(serverSpec.Services).StringSlice())
	if err != nil {
		return err
	}

	if err := couchbaseutil.SetServices(services).On(c.api, m); err != nil {
		return err
	}

	// Setup the "web UI", which really means set the username and password.
	if err := couchbaseutil.SetWebSettings(c.username, c.password, 8091).On(c.api, m); err != nil {
		return err
	}

	failoverServerGroup := settings.AutoFailoverServerGroup

	dataDiskFailoverTimePeriod := k8sutil.Seconds(settings.AutoFailoverOnDataDiskIssuesTimePeriod)
	// Enable autofailover by default.
	autoFailoverSettings := &couchbaseutil.AutoFailoverSettings{
		Enabled:  true,
		Timeout:  k8sutil.Seconds(settings.AutoFailoverTimeout),
		MaxCount: settings.AutoFailoverMaxCount,
		FailoverOnDataDiskIssues: couchbaseutil.FailoverOnDiskFailureSettings{
			Enabled:    settings.AutoFailoverOnDataDiskIssues,
			TimePeriod: &dataDiskFailoverTimePeriod,
		},
		FailoverServerGroup: &failoverServerGroup,
	}

	// we're going to ignore AutoFailoverServerGroup for server 7.1 as it is no longer part of the couchbase api.
	if over71, err := c.IsAtLeastVersion("7.1.0"); over71 && err == nil {
		autoFailoverSettings.FailoverServerGroup = nil
	}

	// This needs a retry, setting the username and password causes server to
	// do something that may reject requests for a short period.
	if err := couchbaseutil.SetAutoFailoverSettings(autoFailoverSettings).RetryFor(time.Minute).On(c.api, m); err != nil {
		return err
	}

	// For some utterly bizarre reason the default is TLS1.0, screw that!
	securitySettings := &couchbaseutil.SecuritySettings{}
	if err := couchbaseutil.GetSecuritySettings(securitySettings).On(c.api, c.getMigratingReadyTarget()); err != nil {
		return err
	}

	securitySettings.TLSMinVersion = couchbaseutil.TLS12

	// This needs a retry, server doesn't gracefully shutdown and give us a response,
	// it may just slam the door shut and give us an EOF.
	if err := couchbaseutil.SetSecuritySettings(securitySettings).RetryFor(time.Minute).On(c.api, c.getMigratingReadyTarget()); err != nil {
		return err
	}

	// We need to ping pools default to make sure we're working now.
	// Couchbase server needs some time to reset after updating the security settings.
	// If it doesn't work after a minute, something's definitely wrong.
	clusterInfo := couchbaseutil.ClusterInfo{}

	return retryutil.RetryUntilSuccess(1*time.Minute, 1*time.Second, func() error {
		if err := couchbaseutil.GetPoolsDefault(&clusterInfo).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		return nil
	})
}

// Initialize a member with TLS certificates.
func (c *Cluster) initMemberTLS(ctx context.Context, m couchbaseutil.Member) error {
	if !c.cluster.IsTLSEnabled() {
		return nil
	}

	ok, err := c.IsAtLeastVersion("7.1.0")
	if err != nil {
		return err
	}

	if ok {
		return c.initMemberTLSNew(ctx, m)
	}

	return c.initMemberTLSLegacy(ctx, m)
}

// initMemberTLSNew handles TLS initialization on CBS versions 7.1+.
func (c *Cluster) initMemberTLSNew(ctx context.Context, m couchbaseutil.Member) error {
	// tlsCache is populated by initTLSCache() inside reconcile() → preCreationReconcilers.
	// On the first reconcile cycle after operator restart, updatePendingInitializationConditions()
	// may run before reconcile(), so tlsCache can be nil. Return an error to retry next cycle.
	if c.tlsCache == nil {
		return fmt.Errorf("%w: TLS cache not yet initialized", errors.NewStackTracedError(errors.ErrInternalError))
	}

	if err := couchbaseutil.LoadCAs().InPlaintext().On(c.api, m); err != nil {
		return err
	}

	settings, err := c.passphraseSettings()
	if err != nil {
		return err
	}

	if err := couchbaseutil.ReloadNodeCert(settings).InPlaintext().On(c.api, m); err != nil {
		return err
	}

	// Wait for the port to come backup with the correct certificate chain
	return netutil.WaitForHostPortTLS(ctx, m.GetHostPort(), c.tlsCache.serverCA)
}

// initMemberTLSLegacy handles TLS initialization on CBS versions <=7.0.
func (c *Cluster) initMemberTLSLegacy(ctx context.Context, m couchbaseutil.Member) error {
	// tlsCache is populated by initTLSCache() inside reconcile() → preCreationReconcilers.
	// Guard against nil on operator restart before preCreationReconcilers have run.
	if c.tlsCache == nil {
		return fmt.Errorf("%w: TLS cache not yet initialized", errors.NewStackTracedError(errors.ErrInternalError))
	}

	// Update Couchbase's TLS configuration
	if err := couchbaseutil.SetClusterCACert(c.tlsCache.serverCA).InPlaintext().On(c.api, m); err != nil {
		return err
	}

	settings, err := c.passphraseSettings()
	if err != nil {
		return err
	}

	if err := couchbaseutil.ReloadNodeCert(settings).InPlaintext().On(c.api, m); err != nil {
		return err
	}

	// Wait for the port to come backup with the correct certificate chain
	return netutil.WaitForHostPortTLS(ctx, m.GetHostPort(), c.tlsCache.serverCA)
}

func (c *Cluster) updateMemberStatus(firstMember bool) error {
	// Hack, NS server doesn't start to work properly until the full initialization
	// sequence is performed, so a call to /pools/default will not work :sadpanda:
	// We need to avoid this code path in order to avoid this hack.
	if firstMember {
		c.updateMemberStatusWithClusterInfo(c.members, nil)
		return nil
	}

	status, err := c.GetStatus()
	if err != nil {
		return err
	}

	ready := couchbaseutil.MemberSet{}

	for name, member := range c.members {
		state, ok := status.NodeStates[name]
		if !ok {
			continue
		}

		if state == NodeStateActive {
			ready.Add(member)
		}
	}

	unready := c.members.Diff(ready)

	c.updateMemberStatusWithClusterInfo(ready, unready)

	return nil
}

// use cluster info to set ready members from active nodes
// and all remaining nodes as unready.
func (c *Cluster) updateMemberStatusWithClusterInfo(ready, unready couchbaseutil.MemberSet) {
	if c.cluster.Status.Members == nil {
		c.cluster.Status.Members = &couchbasev2.MembersStatus{}
	}

	c.cluster.Status.Members.SetReady(ready.Names())
	c.cluster.Status.Members.SetUnready(unready.Names())

	if err := c.updateCRStatus(); err != nil {
		c.log.Info("unable to update status", "cluster", c.namespacedName(), "error", err)
	}
}

// clients should use ready members that are available to service requests
// according to status readiness.  Otherwise, fallback to cluster members.
func (c *Cluster) readyMembers() couchbaseutil.MemberSet {
	// This used to cross reference with pod liveness.  Why?
	// Performance improvment?  UX?
	return c.callableMembers
}

// Check if volume only has log volumes mounted.
func (c *Cluster) memberHasLogVolumes(name string) bool {
	return k8sutil.MemberHasLogVolumes(c.k8s, name)
}

// Verify volumes of a single member.
func (c *Cluster) verifyMemberVolumes(m couchbaseutil.Member) error {
	config := c.cluster.Spec.GetServerConfigByName(m.Config())
	if config == nil {
		// Server class configuration has been deleted, and the member will too
		return nil
	}

	targetVersion, err := k8sutil.CouchbaseVersion(c.cluster.Spec.ServerClassCouchbaseImage(config))
	if err != nil {
		return err
	}

	targetSemVersion, err := couchbaseutil.NewVersion(targetVersion)
	if err != nil {
		return err
	}

	// Do not apply zone/group scheduling constraints here: the node already exists and its PVCs are
	// wherever they are. Rejecting it ejects it from the cluster, which is more disruptive than
	// recovering it and letting a subsequent reconcile handle any zone/group migration.
	err = k8sutil.CheckIfPodIsRecoverable(c.k8s, *config, m, targetSemVersion, false, nil, "")
	if err != nil {
		if goerrors.Is(err, errors.ErrNoVolumeMounts) {
			// Pod is not configured for volumes
			return nil
		}

		return err
	}

	return nil
}

func (c *Cluster) isPodTerminating(m couchbaseutil.Member) (bool, error) {
	pod, found := c.k8s.Pods.Get(m.Name())
	if !found {
		return false, errors.ErrResourceRequired
	}

	return pod.DeletionTimestamp != nil, nil
}
