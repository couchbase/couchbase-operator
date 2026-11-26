/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package cluster

import (
	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/unreconcilable"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// dependentResources holds every cached dependent resource a cluster could select.
type dependentResources struct {
	buckets               []*couchbasev2.CouchbaseBucket
	ephemeralBuckets      []*couchbasev2.CouchbaseEphemeralBucket
	memcachedBuckets      []*couchbasev2.CouchbaseMemcachedBucket
	scopes                []*couchbasev2.CouchbaseScope
	scopeGroups           []*couchbasev2.CouchbaseScopeGroup
	collections           []*couchbasev2.CouchbaseCollection
	collectionGroups      []*couchbasev2.CouchbaseCollectionGroup
	users                 []*couchbasev2.CouchbaseUser
	groups                []*couchbasev2.CouchbaseGroup
	backups               []*couchbasev2.CouchbaseBackup
	backupRestores        []*couchbasev2.CouchbaseBackupRestore
	replications          []*couchbasev2.CouchbaseReplication
	migrationReplications []*couchbasev2.CouchbaseMigrationReplication
	autoscalers           []*couchbasev2.CouchbaseAutoscaler
	credentials           []*couchbasev2.CouchbaseCredential
}

// unreconcilableSelection returns the dependent resources this cluster reconciles.
func (c *Cluster) unreconcilableSelection() (unreconcilable.Selected, error) {
	return selectDependentResources(c.cluster, &dependentResources{
		buckets:               c.k8s.CouchbaseBuckets.List(),
		ephemeralBuckets:      c.k8s.CouchbaseEphemeralBuckets.List(),
		memcachedBuckets:      c.k8s.CouchbaseMemcachedBuckets.List(),
		scopes:                c.k8s.CouchbaseScopes.List(),
		scopeGroups:           c.k8s.CouchbaseScopeGroups.List(),
		collections:           c.k8s.CouchbaseCollections.List(),
		collectionGroups:      c.k8s.CouchbaseCollectionGroups.List(),
		users:                 c.k8s.CouchbaseUsers.List(),
		groups:                c.k8s.CouchbaseGroups.List(),
		backups:               c.k8s.CouchbaseBackups.List(),
		backupRestores:        c.k8s.CouchbaseBackupRestores.List(),
		replications:          c.k8s.CouchbaseReplications.List(),
		migrationReplications: c.k8s.CouchbaseMigrationReplications.List(),
		autoscalers:           c.k8s.CouchbaseAutoscalers.List(),
		credentials:           c.k8s.CouchbaseCredentials.List(),
	})
}

// selectDependentResources returns the dependent resources a cluster reconciles,
// using the same selection rules as reconciliation. Unlike the gather functions it
// keeps skipped resources, since those are the ones that report True.
func selectDependentResources(cluster *couchbasev2.CouchbaseCluster, resources *dependentResources) (unreconcilable.Selected, error) {
	selected := unreconcilable.Selected{}

	if cluster.Spec.Buckets.Managed {
		if err := selectBuckets(selected, cluster, resources); err != nil {
			return nil, err
		}
	}

	if cluster.Spec.Security.RBAC.Managed {
		selector, err := optionalLabelSelector(cluster.Spec.Security.RBAC.Selector)
		if err != nil {
			return nil, err
		}

		selectByLabels(selected, selector, couchbasev2.UserCRDResourceKind, resources.users)
		selectByLabels(selected, selector, couchbasev2.GroupCRDResourceKind, resources.groups)
	}

	if cluster.Spec.Backup.Managed {
		selector, err := optionalLabelSelector(cluster.Spec.Backup.Selector)
		if err != nil {
			return nil, err
		}

		selectByLabels(selected, selector, couchbasev2.BackupCRDResourceKind, resources.backups)
		selectByLabels(selected, selector, couchbasev2.BackupRestoreCRDResourceKind, resources.backupRestores)
	}

	if cluster.Spec.XDCR.Managed {
		for _, remoteCluster := range cluster.Spec.XDCR.RemoteClusters {
			selector, err := optionalLabelSelector(remoteCluster.Replications.Selector)
			if err != nil {
				return nil, err
			}

			selectByLabels(selected, selector, couchbasev2.ReplicationCRDResourceKind, resources.replications)
			selectByLabels(selected, selector, couchbasev2.MigrationReplicationCRDResourceKind, resources.migrationReplications)
		}
	}

	if config := cluster.Spec.Security.Credentials; config != nil {
		// As in gatherCredentials, an invalid selector selects nothing.
		if selector, err := config.Selector.AsMatcher(); err == nil {
			for _, credential := range resources.credentials {
				if selector.Matches(credential.Name, credential.Labels) {
					selected.Add(couchbasev2.CredentialCRDResourceKind, credential.Name)
				}
			}
		}
	}

	// The autoscaler cache is filtered by the cluster's labels.
	for _, autoscaler := range resources.autoscalers {
		selected.Add(couchbasev2.AutoscalerCRDResourceKind, autoscaler.Name)
	}

	return selected, nil
}

// selectByLabels adds the objects whose labels the selector matches.
func selectByLabels[T metav1.Object](selected unreconcilable.Selected, selector labels.Selector, kind string, objects []T) {
	for _, object := range objects {
		if selector.Matches(labels.Set(object.GetLabels())) {
			selected.Add(kind, object.GetName())
		}
	}
}

// selectBuckets adds the selected buckets, and the scopes and collections they manage.
func selectBuckets(selected unreconcilable.Selected, cluster *couchbasev2.CouchbaseCluster, resources *dependentResources) error {
	selector, err := cluster.GetBucketObjectSelector()
	if err != nil {
		return err
	}

	// Only couchbase and ephemeral buckets have scopes and collections.
	var scopeSelectors []*couchbasev2.ScopeSelector

	for _, bucket := range resources.buckets {
		if selector.Matches(bucket.GetName(), bucket.GetLabels()) {
			selected.Add(couchbasev2.BucketCRDResourceKind, bucket.Name)
			scopeSelectors = append(scopeSelectors, bucket.GetScopes())
		}
	}

	for _, bucket := range resources.ephemeralBuckets {
		if selector.Matches(bucket.GetName(), bucket.GetLabels()) {
			selected.Add(couchbasev2.EphemeralBucketCRDResourceKind, bucket.Name)
			scopeSelectors = append(scopeSelectors, bucket.GetScopes())
		}
	}

	for _, bucket := range resources.memcachedBuckets {
		if selector.Matches(bucket.GetName(), bucket.GetLabels()) {
			selected.Add(couchbasev2.MemcachedBucketCRDResourceKind, bucket.Name)
		}
	}

	for _, scopeSelector := range scopeSelectors {
		if err := selectScopes(selected, scopeSelector, resources); err != nil {
			return err
		}
	}

	return nil
}

// selectScopes adds the scopes and scope groups a bucket manages, and their collections.
func selectScopes(selected unreconcilable.Selected, spec *couchbasev2.ScopeSelector, resources *dependentResources) error {
	if spec == nil || !spec.Managed {
		return nil
	}

	referenced := unreconcilable.Selected{}

	for _, resource := range spec.Resources {
		referenced.Add(string(resource.Kind), resource.StrName())
	}

	selector := labels.Nothing()

	if spec.Selector != nil {
		var err error

		if selector, err = metav1.LabelSelectorAsSelector(spec.Selector); err != nil {
			return err
		}
	}

	matches := func(kind string, object metav1.Object) bool {
		return referenced.Has(kind, object.GetName()) || selector.Matches(labels.Set(object.GetLabels()))
	}

	scopeCollections := selectScopesOfKind(selected, couchbasev2.ScopeCRDResourceKind, resources.scopes, matches,
		func(scope *couchbasev2.CouchbaseScope) *couchbasev2.CollectionSelector {
			return scope.Spec.Collections
		})

	scopeGroupCollections := selectScopesOfKind(selected, couchbasev2.ScopeGroupCRDResourceKind, resources.scopeGroups, matches,
		func(group *couchbasev2.CouchbaseScopeGroup) *couchbasev2.CollectionSelector {
			return group.Spec.Collections
		})

	for _, collectionSelector := range append(scopeCollections, scopeGroupCollections...) {
		if err := selectCollections(selected, collectionSelector, resources); err != nil {
			return err
		}
	}

	return nil
}

// selectScopesOfKind adds the matching scopes or scope groups, and returns their collection selectors.
func selectScopesOfKind[T metav1.Object](selected unreconcilable.Selected, kind string, objects []T,
	matches func(string, metav1.Object) bool, collections func(T) *couchbasev2.CollectionSelector,
) []*couchbasev2.CollectionSelector {
	var collectionSelectors []*couchbasev2.CollectionSelector

	for _, object := range objects {
		if matches(kind, object) {
			selected.Add(kind, object.GetName())
			collectionSelectors = append(collectionSelectors, collections(object))
		}
	}

	return collectionSelectors
}

// selectCollections adds the collections and collection groups a scope manages.
func selectCollections(selected unreconcilable.Selected, spec *couchbasev2.CollectionSelector, resources *dependentResources) error {
	if spec == nil || !spec.Managed {
		return nil
	}

	for _, resource := range spec.Resources {
		switch resource.Kind {
		case couchbasev2.CollectionCRDResourceKind:
			selected.Add(couchbasev2.CollectionCRDResourceKind, resource.StrName())
		case couchbasev2.CollectionGroupCRDResourceKind:
			selected.Add(couchbasev2.CollectionGroupCRDResourceKind, resource.StrName())
		}
	}

	if spec.Selector == nil {
		return nil
	}

	selector, err := metav1.LabelSelectorAsSelector(spec.Selector)
	if err != nil {
		return err
	}

	selectByLabels(selected, selector, couchbasev2.CollectionCRDResourceKind, resources.collections)
	selectByLabels(selected, selector, couchbasev2.CollectionGroupCRDResourceKind, resources.collectionGroups)

	return nil
}

// optionalLabelSelector converts a label selector, where nil selects everything.
func optionalLabelSelector(selector *metav1.LabelSelector) (labels.Selector, error) {
	if selector == nil {
		return labels.Everything(), nil
	}

	return metav1.LabelSelectorAsSelector(selector)
}
