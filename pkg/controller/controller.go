/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package controller

import (
	"context"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/cluster"
	"github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	"github.com/couchbase/couchbase-operator/pkg/validationrunner"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

// log is the logger for this module.
var log = logf.Log.WithName("controller")

// CouchbaseClusterReconciler is a reconciler object that implements to Reconciler interface
// as defined by the controller-runtime.
type CouchbaseClusterReconciler struct {
	client            client.Client
	clusters          *ManagedClusters
	clusterConfig     cluster.Config
	operatorStartTime time.Time
}

// CouchbaseEncryptionKeyReconciler reconciles CouchbaseEncryptionKey resources to remove
// per-cluster finalizers when their corresponding cluster no longer exists.
type CouchbaseEncryptionKeyReconciler struct {
	client client.Client
}

// Reconcile handles CouchbaseEncryptionKey deletion and cleans up cluster-scoped finalizers
// if the referenced CouchbaseCluster no longer exists.
//
//nolint:dupl // Kept apart from the credential reconciler for clarity.
func (r *CouchbaseEncryptionKeyReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log.V(2).Info("Received encryption key event", "key", req.NamespacedName)

	key := &couchbasev2.CouchbaseEncryptionKey{}
	if err := r.client.Get(ctx, req.NamespacedName, key); err != nil {
		if errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}

		log.Error(err, "Failed to get CouchbaseEncryptionKey", "key", req.NamespacedName)

		return reconcile.Result{}, err
	}

	// Only act on deletion
	if key.DeletionTimestamp == nil {
		return reconcile.Result{}, nil
	}

	prefix := constants.EncryptionKeyFinalizerPrefix + "."
	finalizers := key.Finalizers
	clusterFinalizersRemain := false
	kept := make([]string, 0, len(finalizers))

	for _, f := range finalizers {
		// Only consider our cluster-scoped finalizers
		if !strings.HasPrefix(f, prefix) {
			kept = append(kept, f)
			continue
		}

		clusterName := strings.TrimPrefix(f, prefix)
		// Verify if the cluster still exists
		cluster := &couchbasev2.CouchbaseCluster{}
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: key.Namespace, Name: clusterName}, cluster); err != nil {
			if errors.IsNotFound(err) {
				// Cluster is gone; drop this finalizer
				continue
			} else {
				// On transient errors, log and keep the finalizer
				log.Error(err, "Failed to get CouchbaseCluster for finalizer check", "cluster", clusterName, "key", req.NamespacedName)
			}
		}

		// Cluster exists; keep the finalizer
		clusterFinalizersRemain = true

		kept = append(kept, f)
	}

	if len(kept) != len(finalizers) {
		key.Finalizers = kept
		if err := r.client.Update(ctx, key); err != nil {
			log.Error(err, "Failed to update CouchbaseEncryptionKey finalizers", "key", req.NamespacedName)
			return reconcile.Result{RequeueAfter: 1 * time.Minute}, err
		}

		log.Info("Removed dangling encryption key finalizers for non-existent clusters", "key", req.NamespacedName)
	}

	if clusterFinalizersRemain {
		return reconcile.Result{RequeueAfter: 1 * time.Minute}, nil
	}

	return reconcile.Result{}, nil
}

// CouchbaseCredentialReconciler reconciles CouchbaseCredential resources to remove
// per-cluster finalizers when their corresponding cluster no longer exists.
type CouchbaseCredentialReconciler struct {
	client client.Client
}

// Reconcile handles CouchbaseCredential deletion and cleans up cluster-scoped finalizers
// if the referenced CouchbaseCluster no longer exists.
//
//nolint:dupl // Kept apart from the encryption key reconciler for clarity.
func (r *CouchbaseCredentialReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log.V(2).Info("Received credential event", "credential", req.NamespacedName)

	credential := &couchbasev2.CouchbaseCredential{}
	if err := r.client.Get(ctx, req.NamespacedName, credential); err != nil {
		if errors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}

		log.Error(err, "Failed to get CouchbaseCredential", "credential", req.NamespacedName)

		return reconcile.Result{}, err
	}

	// Only act on deletion
	if credential.DeletionTimestamp == nil {
		return reconcile.Result{}, nil
	}

	prefix := constants.CredentialFinalizerPrefix + "."
	finalizers := credential.Finalizers
	clusterFinalizersRemain := false
	kept := make([]string, 0, len(finalizers))

	for _, f := range finalizers {
		// Only consider our cluster-scoped finalizers
		if !strings.HasPrefix(f, prefix) {
			kept = append(kept, f)
			continue
		}

		clusterName := strings.TrimPrefix(f, prefix)
		// Verify if the cluster still exists
		cluster := &couchbasev2.CouchbaseCluster{}
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: credential.Namespace, Name: clusterName}, cluster); err != nil {
			if errors.IsNotFound(err) {
				// Cluster is gone; drop this finalizer
				continue
			} else {
				// On transient errors, log and keep the finalizer
				log.Error(err, "Failed to get CouchbaseCluster for finalizer check", "cluster", clusterName, "credential", req.NamespacedName)
			}
		}

		// Cluster exists; keep the finalizer
		clusterFinalizersRemain = true

		kept = append(kept, f)
	}

	if len(kept) != len(finalizers) {
		credential.Finalizers = kept
		if err := r.client.Update(ctx, credential); err != nil {
			log.Error(err, "Failed to update CouchbaseCredential finalizers", "credential", req.NamespacedName)
			return reconcile.Result{RequeueAfter: 1 * time.Minute}, err
		}

		log.Info("Removed dangling credential finalizers for non-existent clusters", "credential", req.NamespacedName)
	}

	if clusterFinalizersRemain {
		return reconcile.Result{RequeueAfter: 1 * time.Minute}, nil
	}

	return reconcile.Result{}, nil
}

// Reconcile is triggered when an event occurs on a watched resource.
// TODO: The reconcile.Result allows events to be requeued which *may*
// allow us to do away with the separate go routine sitting in a loop,
// or it may just fill up with events due to status updates...
//
//nolint:gocognit
func (r *CouchbaseClusterReconciler) Reconcile(_ context.Context, request reconcile.Request) (reconcile.Result, error) {
	log.V(2).Info("Received couchbase cluster event", "cluster", request.NamespacedName)

	validationFailed := false

	var validationErrors []string

	// By using the requeue mechanism we can get a periodic and synchronous reconcile.
	requeueResult := reconcile.Result{
		RequeueAfter: 10 * time.Second,
	}

	// Check the status of the cluster object.
	couchbase := &couchbasev2.CouchbaseCluster{}
	if err := r.client.Get(context.Background(), request.NamespacedName, couchbase); err != nil {
		if errors.IsNotFound(err) {
			// Cluster deleted
			cluster, ok := r.clusters.Load(request.NamespacedName.String())
			if !ok {
				log.V(2).Info("Cluster deleted but unknown", "cluster", request.NamespacedName)
				return reconcile.Result{}, nil
			}

			log.V(2).Info("Deleting cluster", "cluster", request.NamespacedName)

			cluster.Delete()
			r.clusters.Delete(request.NamespacedName.String())

			return reconcile.Result{}, nil
		}

		log.Error(err, "Failed to get CouchbaseCluster", "cluster", request.NamespacedName)

		return reconcile.Result{}, err
	}

	// See if we know about the cluster already.
	c, existingCluster := r.clusters.Load(request.NamespacedName.String())

	// Check if this is actually the same cluster or if was delete and recreated
	if c != nil && c.GetCouchbaseCluster().UID != couchbase.UID {
		log.V(2).Info("Deleting recreated cluster", "cluster", request.NamespacedName)
		c.Delete()
		r.clusters.Delete(request.NamespacedName.String())

		existingCluster = false
	}

	if !existingCluster {
		// Cluster created or detected during a restart, start a new management routine.
		log.V(2).Info("Creating cluster", "cluster", request.NamespacedName)

		c, err := cluster.New(r.clusterConfig, couchbase)
		if err != nil {
			log.Error(err, "Failed to create Couchbase cluster", "cluster", request.NamespacedName)
			return reconcile.Result{}, err
		}

		warnings, err := validationrunner.CheckCouchbaseClusterResource(c.GetValidator(), c.GetK8sClient(), couchbase)
		if err != nil {
			r.clusters.Store(request.NamespacedName.String(), c)
			return r.reconcileFailedValidationCluster(c, err)
		}

		if warnings != nil {
			log.V(1).Info("Validation warnings.", "cluster", request.NamespacedName, "warnings", warnings)
		}

		// Cluster-level errors are dropped on this path, since it returns below
		// without ever reaching the code that projects them onto the condition.
		validateManagedResources(c, request.NamespacedName.String())

		// We should check change constraints if this is an existing cluster but the operator has restarted and therefore doesn't have an in-memory
		// representation of the last state of the cluster. We will only validate the spec here.
		if existingSpec := c.GetCouchbaseCluster().GetSpecFromAnnotation(); existingSpec != nil {
			existingCluster := c.GetCouchbaseCluster().DeepCopy()

			existingCluster.Spec = *existingSpec
			if err := validationrunner.CheckClusterChangeConstraints(c.GetValidator(), c.GetK8sClient(), existingCluster, c.GetCouchbaseCluster()); err != nil {
				log.Error(err, "Validation failed", "cluster", request.NamespacedName)
				c.UpdateOnFailedValidationOperatorRestart(err, existingCluster)
			}
		}

		c.RunReconcile(r.operatorStartTime)

		r.clusters.Store(request.NamespacedName.String(), c)

		return requeueResult, nil
	} else {
		warnings, err := validationrunner.CheckCouchbaseClusterResource(c.GetValidator(), c.GetK8sClient(), couchbase)
		if err != nil {
			return r.reconcileFailedValidationCluster(c, err)
		}

		if warnings != nil {
			log.V(1).Info("Validation warnings.", "cluster", request.NamespacedName, "warnings", warnings)
		}
	}

	c.ReconcileMirWatchdogContext()

	if err := validationrunner.CheckClusterChangeConstraints(c.GetValidator(), c.GetK8sClient(), c.GetCouchbaseCluster(), couchbase); err != nil {
		log.Error(err, "Validation failed.", "cluster", c.GetCouchbaseCluster().NamespacedName())

		validationErrors = append(validationErrors, err.Error())
		validationFailed = true
	}

	validationErrors = append(validationErrors, validateManagedResources(c, c.GetCouchbaseCluster().NamespacedName())...)

	// Existing cluster updated
	// TODO: We should just reload the cluster and aggregate other resources in
	// the cluster controller and check for updates there.
	log.V(2).Info("Updating cluster", "cluster", request.NamespacedName)

	// Set or clear the validation error condition on BOTH the in-memory
	// c.cluster (used by the validationFailed path below) and the fresh
	// couchbase CRD from etcd (used by the c.Update path).  RunReconcile's
	// success path no longer clears ClusterConditionError — only the
	// controller manages it.  RunReconcile still sets it on failure to
	// surface reconcile-time errors.
	if len(validationErrors) != 0 {
		msg := strings.Join(validationErrors, "; ")
		c.GetCouchbaseCluster().Status.SetErrorCondition(msg)
		couchbase.Status.SetErrorCondition(msg)
	} else {
		c.GetCouchbaseCluster().Status.ClearCondition(couchbasev2.ClusterConditionError)
		c.GetCouchbaseCluster().Status.ClearCondition(couchbasev2.ClusterUnreconcilable)
		couchbase.Status.ClearCondition(couchbasev2.ClusterConditionError)
		couchbase.Status.ClearCondition(couchbasev2.ClusterUnreconcilable)
	}

	if validationFailed {
		c.RunReconcile(r.operatorStartTime)
	} else {
		// If validation hasn't failed, we'll update the CR spec, regardless of whether reconciliation succeeds.
		if err := retryutil.RetryFor(4*time.Second, c.UpdateCRSpecAnnotation); err != nil {
			log.Error(err, "Unable to update lastReconciledSpec annotation", "cluster", c.GetCouchbaseCluster().NamespacedName())
		}
		c.Update(couchbase, r.operatorStartTime)
	}

	return requeueResult, nil
}

// validateManagedResources runs every dependent-resource validator, records the
// failures against the cluster's unreconcilable tracker, and returns the subset
// of errors that belong on the CouchbaseCluster's own error condition.
//
// Constraint-validation and XDCR errors are deliberately left out of that
// subset. Their proper home is the per-resource condition, and aggregating them
// would let a single invalid dependent resource drag down an otherwise
// perfectly healthy cluster.
func validateManagedResources(c *cluster.Cluster, clusterName string) []string {
	tracker := c.Unreconcilable()

	tracker.BeginCycle()

	var clusterErrors []string

	for _, err := range validationrunner.CheckManagedResourceConstraints(c) {
		log.Error(err, "Resource validation failed; skipping affected resource, cluster reconciliation continues.", "cluster", clusterName)
	}

	for _, err := range validationrunner.CheckManagedResourceChangeConstraints(c) {
		log.Error(err, "Validation failed.", "cluster", clusterName)

		clusterErrors = append(clusterErrors, err.Error())
	}

	for _, err := range validationrunner.CheckManagedResourceImmutableConstraints(c) {
		log.Error(err, "Validation failed.", "cluster", clusterName)

		clusterErrors = append(clusterErrors, err.Error())
	}

	for _, err := range validationrunner.ValidateXDCRReplicationBuckets(c) {
		log.Error(err, "XDCR validation failed; skipping affected replication, cluster reconciliation continues.", "cluster", clusterName)
	}

	for _, err := range validationrunner.ValidateBucketsInAbeyance(c) {
		log.Info("Bucket cannot be applied yet; holding affected bucket, cluster reconciliation continues.",
			"cluster", clusterName, "reason", err.Error())
	}

	for _, err := range validationrunner.ValidateUsersInAbeyance(c) {
		log.Info("User cannot be applied yet; holding affected user, cluster reconciliation continues.",
			"cluster", clusterName, "reason", err.Error())
	}

	// This runs before RunReconcile, so a resource marked during this cycle is
	// also skipped during this cycle.
	c.FlushUnreconcilable(context.Background())

	return clusterErrors
}

func (r *CouchbaseClusterReconciler) reconcileFailedValidationCluster(c *cluster.Cluster, validationErr error) (reconcile.Result, error) {
	log.Error(validationErr, "Validation failed.", "cluster", c.GetCouchbaseCluster().NamespacedName())

	if err := c.UpdateFailedValidation(validationErr); err != nil {
		log.Error(err, "Failed to update cluster status", "cluster", c.GetCouchbaseCluster().NamespacedName())
	}

	// Do not return an error here. Controller runtime will ignore RequeueAfter and apply an exponential backoff.
	return reconcile.Result{RequeueAfter: 10 * time.Second}, nil
}

// AddToManager registers a controller reconciler with the manager and triggers updates
// when CouchbaseCluster objects are modified.
func AddToManager(mgr manager.Manager, concurrency, restoreConcurrency int, clusterConfig cluster.Config) error {
	r := &CouchbaseClusterReconciler{
		client:            mgr.GetClient(),
		clusters:          CreateManagedClusters(),
		clusterConfig:     clusterConfig,
		operatorStartTime: time.Now(),
	}

	options := controller.Options{
		Reconciler:              r,
		MaxConcurrentReconciles: concurrency,
	}

	c, err := controller.New("couchbase-controller", mgr, options)
	if err != nil {
		return err
	}

	// Register Cluster controller to handle cluster reconciliation
	src := source.Kind(
		mgr.GetCache(),
		&couchbasev2.CouchbaseCluster{},
		&handler.TypedEnqueueRequestForObject[*couchbasev2.CouchbaseCluster]{},
	)
	if err := c.Watch(src); err != nil {
		return err
	}

	// Register Encryption Key controller to handle finalizer cleanup
	ekReconciler := &CouchbaseEncryptionKeyReconciler{client: mgr.GetClient()}
	ekOptions := controller.Options{
		Reconciler:              ekReconciler,
		MaxConcurrentReconciles: concurrency,
	}

	ekController, err := controller.New("couchbase-encryption-key-controller", mgr, ekOptions)
	if err != nil {
		return err
	}

	ekSrc := source.Kind(
		mgr.GetCache(),
		&couchbasev2.CouchbaseEncryptionKey{},
		&handler.TypedEnqueueRequestForObject[*couchbasev2.CouchbaseEncryptionKey]{},
	)

	if err := ekController.Watch(ekSrc); err != nil {
		return err
	}

	// Register Credential controller to handle finalizer cleanup
	credentialReconciler := &CouchbaseCredentialReconciler{client: mgr.GetClient()}
	credentialOptions := controller.Options{
		Reconciler:              credentialReconciler,
		MaxConcurrentReconciles: concurrency,
	}

	credentialController, err := controller.New("couchbase-credential-controller", mgr, credentialOptions)
	if err != nil {
		return err
	}

	credentialSrc := source.Kind(
		mgr.GetCache(),
		&couchbasev2.CouchbaseCredential{},
		&handler.TypedEnqueueRequestForObject[*couchbasev2.CouchbaseCredential]{},
	)

	if err := credentialController.Watch(credentialSrc); err != nil {
		return err
	}

	// Register the snapshot restore controller, which carries out snapshot backup restores
	restoreReconciler, err := newSnapshotBackupRestoreReconciler(mgr)
	if err != nil {
		return err
	}

	// Restores are rare, so one at a time is enough unless more are asked for.
	if restoreConcurrency < 1 {
		restoreConcurrency = 1
	}

	restoreOptions := controller.Options{
		Reconciler:              restoreReconciler,
		MaxConcurrentReconciles: restoreConcurrency,
	}

	restoreController, err := controller.New("couchbase-snapshot-restore-controller", mgr, restoreOptions)
	if err != nil {
		return err
	}

	restoreSrc := source.Kind(
		mgr.GetCache(),
		&couchbasev2.CouchbaseSnapshotBackupRestore{},
		&handler.TypedEnqueueRequestForObject[*couchbasev2.CouchbaseSnapshotBackupRestore]{},
	)

	return restoreController.Watch(restoreSrc)
}
