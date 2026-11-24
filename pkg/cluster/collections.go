/*
Copyright 2021-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package cluster

import (
	"reflect"
	"slices"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/annotations"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// reconcileScopesAndCollections manages scopes and collections where managed
// for all buckets.  This is the entry point from the main reconcile loop.
func (c *Cluster) reconcileScopesAndCollections() error {
	// Handle legacy versions...
	available, err := c.IsAtLeastVersion("7.0.0")
	if err != nil {
		return err
	}

	if !available {
		return nil
	}

	if !c.cluster.Spec.Buckets.Managed {
		return nil
	}

	// Reconcile each bucket individually.
	buckets, err := c.listScopedBuckets()
	if err != nil {
		return err
	}

	for _, bucket := range buckets {
		if err := c.reconcileScopes(bucket); err != nil {
			return err
		}
	}

	return nil
}

// listScopedBuckets returns any buckets that are part of the cluster and are scopes
// and collections enabled.
// TODO: There is a bit of cross over between this and normal bucket handling, so
// this can be shared in future.
func (c *Cluster) listScopedBuckets() ([]couchbasev2.AbstractBucket, error) {
	// Only couchbase buckets support scopes and collections.
	// All buckets are generic from this point onward.
	// Annoyingly, golang wont let you splat and up-cast at the same
	// time, grrr.
	var buckets []couchbasev2.AbstractBucket

	for _, bucket := range c.k8s.CouchbaseBuckets.List() {
		buckets = append(buckets, bucket)
	}

	for _, bucket := range c.k8s.CouchbaseEphemeralBuckets.List() {
		buckets = append(buckets, bucket)
	}

	// Filter out any buckets that aren't selected for cluster inclusion or
	// are not scopes and collections enabled.
	selector, err := c.cluster.GetBucketObjectSelector()
	if err != nil {
		return nil, err
	}

	var filtered []couchbasev2.AbstractBucket

	for _, bucket := range buckets {
		if !selector.Matches(bucket.GetResourceName(), labels.Set(bucket.GetLabels())) {
			continue
		}

		spec := bucket.GetScopes()
		if spec == nil || !spec.Managed {
			continue
		}

		filtered = append(filtered, bucket)
	}

	return filtered, nil
}

// reconcileScopes reconciles scope and collection state for
// the provided bucket.
func (c *Cluster) reconcileScopes(bucket couchbasev2.AbstractBucket) error {
	// Get the current state of the system.
	current := &couchbaseutil.ScopeList{}

	if !c.bucketExists(bucket.GetCouchbaseName()) {
		c.log.Info("Bucket does not yet exist", "cluster", c.namespacedName(), "bucket", bucket.GetCouchbaseName())
		return nil
	}

	if err := couchbaseutil.ListScopes(bucket.GetCouchbaseName(), current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	scopes, skipped, err := c.gatherScopes(bucket)
	if err != nil {
		return err
	}
	// Transform the list into a map for no other reason than O(1) lookups.
	requestedScopes := map[string]interface{}{}

	for _, scope := range scopes {
		requestedScopes[scope.CouchbaseName()] = nil
	}

	// We only raise one event per bucket if anything happens, flooding etcd
	// will only cause production downtime...
	var raiseEvent bool

	// Delete scopes using an exhaustive search.
	for _, scope := range current.Scopes {
		if _, ok := requestedScopes[scope.Name]; ok {
			continue
		}

		if skipped[scope.Name] {
			continue
		}

		c.log.Info("Deleting scope", "cluster", c.namespacedName(), "bucket", bucket.GetCouchbaseName(), "scope", scope.Name)

		if err := couchbaseutil.DeleteScope(bucket.GetCouchbaseName(), scope.Name).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		raiseEvent = true
	}

	// Create scopes using an exhaustive search.
	for scope := range requestedScopes {
		if current.HasScope(scope) {
			continue
		}

		if c.unreconcilable.IsSkipped(couchbasev2.ScopeCRDResourceKind, scope) {
			continue
		}

		c.log.Info("Creating scope", "cluster", c.namespacedName(), "bucket", bucket.GetCouchbaseName(), "scope", scope)

		if err := couchbaseutil.CreateScope(bucket.GetCouchbaseName(), scope).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		raiseEvent = true
	}

	// Refresh the current scopes/collections to include new scopes as
	// the collections reconciliation will expect them to be populated.
	if err := couchbaseutil.ListScopes(bucket.GetCouchbaseName(), current).On(c.api, c.readyMembers()); err != nil {
		return err
	}

	// Reconcile collections.
	for _, scope := range scopes {
		// We're not allowed to touch system scope
		if scope.CouchbaseName() == couchbasev2.SystemScope {
			continue
		}

		if scope.Spec.Collections == nil || !scope.Spec.Collections.Managed {
			continue
		}

		if err := c.reconcileCollections(bucket, scope, current, &raiseEvent); err != nil {
			return err
		}
	}

	// Notify any watchers that something has happened.
	if raiseEvent {
		c.raiseEvent(k8sutil.ScopesAndCollectionsUpdated(c.cluster, bucket.GetCouchbaseName()))
	}

	return nil
}

// gatherScopes looks up all scopes that are referenced by a bucket and returns
// a list of scopes that should exist.  Only active resources that are referenced are
// considered.  This is the point where we also worry about the indestructable default
// collection, and system scope.  Scopes owned by skipped resources are returned so they aren't deleted.
func (c *Cluster) gatherScopes(bucket couchbasev2.AbstractBucket) ([]*couchbasev2.CouchbaseScope, map[string]bool, error) {
	var scopes []*couchbasev2.CouchbaseScope

	var defaultScopeDefined bool

	skipped := map[string]bool{}

	c.gatherScopesExplicit(bucket, &scopes, skipped, &defaultScopeDefined)

	if err := c.gatherScopesImplicit(bucket, &scopes, skipped, &defaultScopeDefined); err != nil {
		return nil, nil, err
	}

	// Couchbase mandates that a default scope exist, to make our life easier
	// algorithmically, we implicitly add one if not defined rather than
	// special case all over the place.
	if !defaultScopeDefined {
		scopes = append(scopes, &couchbasev2.CouchbaseScope{
			Spec: couchbasev2.CouchbaseScopeSpec{
				DefaultScope: true,
			},
		})
	}

	addSystemScope, err := c.IsAtLeastVersion("7.6.0")
	if err != nil {
		return nil, nil, err
	}

	if addSystemScope {
		scopes = append(scopes, &couchbasev2.CouchbaseScope{
			Spec: couchbasev2.CouchbaseScopeSpec{
				Name: couchbasev2.ScopeOrCollectionName(couchbasev2.SystemScope),
			},
		})
	}

	return uniqueByCouchbaseName(scopes), skipped, nil
}

// gatherScopesExplicit collects all scopes that are explicitly referenced by
// the bucket, and appends then to the list.  Scope groups are expanded into individual
// scopes for data consistency.
func (c *Cluster) gatherScopesExplicit(bucket couchbasev2.AbstractBucket, scopes *[]*couchbasev2.CouchbaseScope, skipped map[string]bool, defaultScopeDefined *bool) {
	spec := bucket.GetScopes()

	if spec == nil {
		return
	}

	for _, resource := range spec.Resources {
		// CRD validation has made sure that only the following
		// are valid, and are always populated though defaulting.
		switch resource.Kind {
		case couchbasev2.ScopeCRDResourceKind:
			scope, ok := c.k8s.CouchbaseScopes.Get(resource.StrName())
			if !ok {
				c.log.V(1).Info("Unable to find scope resource", "cluster", c.namespacedName(), "kind", couchbasev2.ScopeCRDResourceKind, "name", resource.Name)
				break
			}

			if c.unreconcilable.IsSkipped(couchbasev2.ScopeCRDResourceKind, scope.Name) {
				skipped[scope.CouchbaseName()] = true
				continue
			}

			if scope.Spec.DefaultScope {
				*defaultScopeDefined = true
			}

			*scopes = append(*scopes, scope)
		case couchbasev2.ScopeGroupCRDResourceKind:
			// Expand groups into individual scopes to make handing easier
			// e.g. you're only dealing with one type.
			scopeGroup, ok := c.k8s.CouchbaseScopeGroups.Get(resource.StrName())
			if !ok {
				c.log.V(1).Info("Unable to find scope resource", "cluster", c.namespacedName(), "kind", couchbasev2.ScopeGroupCRDResourceKind, "name", resource.Name)
				break
			}

			if c.unreconcilable.IsSkipped(couchbasev2.ScopeGroupCRDResourceKind, scopeGroup.Name) {
				for _, name := range scopeGroup.Spec.Names {
					skipped[string(name)] = true
				}

				continue
			}

			for _, name := range scopeGroup.Spec.Names {
				*scopes = append(*scopes, &couchbasev2.CouchbaseScope{
					Spec: couchbasev2.CouchbaseScopeSpec{
						Name: name,
						CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
							Collections: scopeGroup.Spec.Collections,
						},
					},
				})
			}
		}
	}
}

// gatherScopesImplicit collects all scopes that are implicitly referenced by
// the bucket, and appends them to the list.  Scope groups are expanded into individual
// scopes for data consistency.
func (c *Cluster) gatherScopesImplicit(bucket couchbasev2.AbstractBucket, scopes *[]*couchbasev2.CouchbaseScope, skipped map[string]bool, defaultScopeDefined *bool) error {
	spec := bucket.GetScopes()

	if spec.Selector == nil {
		return nil
	}

	selector, err := metav1.LabelSelectorAsSelector(spec.Selector)
	if err != nil {
		return err
	}

	for _, scope := range c.k8s.CouchbaseScopes.List() {
		if !selector.Matches(labels.Set(scope.Labels)) {
			continue
		}

		if c.unreconcilable.IsSkipped(couchbasev2.ScopeCRDResourceKind, scope.Name) {
			skipped[scope.CouchbaseName()] = true
			continue
		}

		if scope.Spec.DefaultScope {
			*defaultScopeDefined = true
		}

		*scopes = append(*scopes, scope)
	}

	for _, scopeGroup := range c.k8s.CouchbaseScopeGroups.List() {
		if !selector.Matches(labels.Set(scopeGroup.Labels)) {
			continue
		}

		if c.unreconcilable.IsSkipped(couchbasev2.ScopeGroupCRDResourceKind, scopeGroup.Name) {
			for _, name := range scopeGroup.Spec.Names {
				skipped[string(name)] = true
			}

			continue
		}

		var annotations = make(map[string]string)
		for _, name := range scopeGroup.Spec.Names {
			*scopes = append(*scopes, &couchbasev2.CouchbaseScope{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: annotations,
				},
				Spec: couchbasev2.CouchbaseScopeSpec{
					Name: name,
					CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
						Collections: scopeGroup.Spec.Collections,
					},
				},
			})
		}
	}

	return nil
}

func (c *Cluster) reconcileCollectionSettings(bucket couchbasev2.AbstractBucket, scope *couchbasev2.CouchbaseScope, current *couchbaseutil.ScopeList, collection *couchbasev2.CouchbaseCollection, raiseEvent *bool) error {
	ok, err := c.IsAtLeastVersion("7.2.0")
	if err != nil {
		return err
	}

	if !ok {
		// mutatating collections not supported.
		return nil
	}

	cbBucket, ok := bucket.(*couchbasev2.CouchbaseBucket)
	if !ok {
		return nil
	}

	existingCollection := current.GetScope(scope.CouchbaseName()).GetCollection(collection.CouchbaseName())

	requestedCollection := existingCollection

	// If backend is not magma we can't modify history.
	// Check the server-side backend from cluster status rather than the CRD spec,
	// because during a couchstore→magma migration reconcileScopesAndCollections
	// runs before reconcileBuckets — the CRD may already say magma while the
	// server is still couchstore.
	actualBackend := c.cluster.Status.GetBucketStorageBackendFromStatus(cbBucket.GetCouchbaseName())
	if actualBackend == "" {
		// Status not populated yet (first reconcile); fall back to CRD spec.
		actualBackend = cbBucket.Spec.StorageBackend
	}

	switch {
	case actualBackend != couchbasev2.CouchbaseStorageBackendMagma:
		requestedCollection.History = nil
		existingCollection.History = nil
	case collection.Spec.History != nil:
		// Explicit collection-level override — always respected.
		requestedCollection.History = collection.Spec.History
	default:
		// No explicit collection override; inherit bucket collectionHistoryDefault.
		// requestedCollection starts as existingCollection (CBS state), so without
		// setting History here, desired=actual and history is never patched for
		// nil-spec collections.  Nil/true → true (magma default), false → false.
		historyEnabled := cbBucket.Spec.HistoryRetentionSettings == nil ||
			cbBucket.Spec.HistoryRetentionSettings.CollectionDefault == nil ||
			*cbBucket.Spec.HistoryRetentionSettings.CollectionDefault
		requestedCollection.History = &historyEnabled
	}

	canEditTTL, err := c.IsAtLeastVersion("7.6.0")
	if err != nil {
		return err
	}

	if canEditTTL && collection.Spec.MaxTTL != nil {
		maxTTL := int(collection.Spec.MaxTTL.Seconds())
		requestedCollection.MaxTTL = &maxTTL
	} else if !canEditTTL {
		requestedCollection.MaxTTL = nil
		existingCollection.MaxTTL = nil
	}

	if !reflect.DeepEqual(existingCollection, requestedCollection) {
		c.log.Info("Patching collection", "bucket", bucket.GetCouchbaseName(), "scope", scope.CouchbaseName(), "collection", collection.CouchbaseName())

		if err := couchbaseutil.PatchCollection(bucket.GetCouchbaseName(), scope.CouchbaseName(), requestedCollection).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		*raiseEvent = true
	}

	return nil
}

// reconcileCollections magaes collection state for a specific scope within
// a specific bucket.
//
//nolint:gocognit
func (c *Cluster) reconcileCollections(bucket couchbasev2.AbstractBucket, scope *couchbasev2.CouchbaseScope, current *couchbaseutil.ScopeList, raiseEvent *bool) error {
	collections, skipped, err := c.gatherCollections(scope)
	if err != nil {
		return err
	}

	// Transform the list into a map for no other reason than O(1) lookups.
	requestedCollections := map[string]interface{}{}

	for _, collection := range collections {
		requestedCollections[collection.CouchbaseName()] = nil
	}

	// Delete collections using an exhaustive search.
	for _, collection := range current.GetScope(scope.CouchbaseName()).Collections {
		if skipped[collection.Name] {
			continue
		}

		if _, ok := requestedCollections[collection.Name]; ok {
			continue
		}

		c.log.Info("Deleting collection", "bucket", bucket.GetCouchbaseName(), "scope", scope.CouchbaseName(), "cluster", c.cluster.NamespacedName(), "collection", collection.Name)

		if err := couchbaseutil.DeleteCollection(bucket.GetCouchbaseName(), scope.CouchbaseName(), collection.Name).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		*raiseEvent = true
	}

	// Create collections using an exhaustive search.
	for _, collection := range collections {
		if c.unreconcilable.IsSkipped(couchbasev2.CollectionCRDResourceKind, collection.Name) {
			continue
		}

		err := annotations.Populate(&collection.Spec, collection.Annotations)
		if err != nil {
			c.log.Error(err, "failed to parse collection annotations", "cluster", c.namespacedName())
		}

		if current.GetScope(scope.CouchbaseName()).HasCollection(collection.CouchbaseName()) {
			// scope already exists, check if it's different.
			if err := c.reconcileCollectionSettings(bucket, scope, current, collection, raiseEvent); err != nil {
				return err
			}

			continue
		}

		c.log.Info("Creating collection", "bucket", bucket.GetCouchbaseName(), "scope", scope.CouchbaseName(), "cluster", c.cluster.NamespacedName(), "collection", collection.CouchbaseName())

		apiCollection := couchbaseutil.Collection{
			Name: collection.CouchbaseName(),
		}

		// Check if the collection has a maxTTL and if it does, check if the cluster version supports it.
		if collection.Spec.MaxTTL != nil {
			maxTTL := int(collection.Spec.MaxTTL.Seconds())
			if maxTTL < 0 {
				allowNegMaxTTL, err := c.IsAtLeastVersion("7.6.0")
				if err != nil {
					return err
				}

				if allowNegMaxTTL {
					apiCollection.MaxTTL = &maxTTL
				} else {
					c.log.V(2).Info("Creating collection without maxTTL as cluster does not support the requested value", "bucket", bucket.GetCouchbaseName(), "scope", scope.CouchbaseName(), "cluster", c.cluster.NamespacedName(), "collection", collection.CouchbaseName())
				}
			} else {
				apiCollection.MaxTTL = &maxTTL
			}
		}

		cdcEnabled, err := c.IsAtLeastVersion("7.2.0")
		if err != nil {
			return err
		}

		// Added a check here for bucket type because we can cast the abstract to a CouchbaseBucket even
		// if the sub-type is Ephemeral.  Memcached buckets are EOL, so we don't need to worry about those
		if bucket.GetType() == couchbasev2.BucketTypeCouchbase {
			// check if couchbase bucket
			cbBucket, ok := bucket.(*couchbasev2.CouchbaseBucket)

			bucketStorageBackend, _ := cbBucket.GetStorageBackend(c.cluster)
			if ok && cdcEnabled && bucketStorageBackend == couchbasev2.CouchbaseStorageBackendMagma {
				apiCollection.History = collection.Spec.History
			}
		}

		if err := couchbaseutil.CreateCollection(bucket.GetCouchbaseName(), scope.CouchbaseName(), apiCollection).On(c.api, c.readyMembers()); err != nil {
			return err
		}

		*raiseEvent = true
	}

	return nil
}

// gatherCollections looks up all collections that are referenced by this scope.  We need to
// be aware that the default scope may have a default collection, and we should keep it alive
// if the user has indicated it should be.  Collections owned by skipped resources are returned so
// they aren't deleted.
func (c *Cluster) gatherCollections(scope *couchbasev2.CouchbaseScope) ([]*couchbasev2.CouchbaseCollection, map[string]bool, error) {
	var collections []*couchbasev2.CouchbaseCollection

	skipped := map[string]bool{}

	c.gatherCollectionsExplicit(scope, &collections, skipped)

	if err := c.gatherCollectionsImplicit(scope, &collections, skipped); err != nil {
		return nil, nil, err
	}

	// When Couchbase creates a bucket, it will also create a default scope, and a
	// default collection.  The collection can be deleted, so we have to explicitly
	// preserve it otherwise it will be irrecovably deleted.
	if scope.Spec.DefaultScope && scope.Spec.Collections != nil && scope.Spec.Collections.Managed && scope.Spec.Collections.PreserveDefaultCollection {
		collections = append(collections, &couchbasev2.CouchbaseCollection{
			Spec: couchbasev2.CouchbaseCollectionSpec{
				Name: couchbasev2.DefaultScopeOrCollection,
			},
		})
	}

	return uniqueByCouchbaseName(collections), skipped, nil
}

// uniqueByCouchbaseName keeps the first of each name, as a resource referenced and selected is gathered twice.
func uniqueByCouchbaseName[T interface{ CouchbaseName() string }](items []T) []T {
	seen := map[string]bool{}

	return slices.DeleteFunc(items, func(item T) bool {
		name := item.CouchbaseName()
		dup := seen[name]
		seen[name] = true

		return dup
	})
}

// gatherCollectionsExplicit collects all collections that are explicitly referenced by
// the scope, and appends then to the list.  Collection groups are expanded into individual
// collections for data consistency.
func (c *Cluster) gatherCollectionsExplicit(scope *couchbasev2.CouchbaseScope, collections *[]*couchbasev2.CouchbaseCollection, skipped map[string]bool) {
	if scope.Spec.Collections == nil {
		return
	}

	for _, resource := range scope.Spec.Collections.Resources {
		// CRD validation has made sure that only the following
		// are valid, and are always populated though defaulting.
		switch resource.Kind {
		case couchbasev2.CollectionCRDResourceKind:
			collection, ok := c.k8s.CouchbaseCollections.Get(resource.StrName())
			if !ok {
				c.log.V(1).Info("Unable to find collection resource", "cluster", c.namespacedName(), "kind", couchbasev2.CollectionCRDResourceKind, "name", resource.Name)
				continue
			}

			if c.unreconcilable.IsSkipped(couchbasev2.CollectionCRDResourceKind, collection.Name) {
				skipped[collection.CouchbaseName()] = true
				continue
			}

			*collections = append(*collections, collection)
		case couchbasev2.CollectionGroupCRDResourceKind:
			// Expand groups into individual collections to make handing easier
			// e.g. you're only dealing with one type.
			collectionGroup, ok := c.k8s.CouchbaseCollectionGroups.Get(resource.StrName())
			if !ok {
				c.log.V(1).Info("Unable to find collection resource", "cluster", c.namespacedName(), "kind", couchbasev2.CollectionGroupCRDResourceKind, "name", resource.Name)
				continue
			}

			if c.unreconcilable.IsSkipped(couchbasev2.CollectionGroupCRDResourceKind, collectionGroup.Name) {
				for _, name := range collectionGroup.Spec.Names {
					skipped[string(name)] = true
				}

				continue
			}

			for _, name := range collectionGroup.Spec.Names {
				*collections = append(*collections, &couchbasev2.CouchbaseCollection{
					Spec: couchbasev2.CouchbaseCollectionSpec{
						Name: name,
						CouchbaseCollectionSpecCommon: couchbasev2.CouchbaseCollectionSpecCommon{
							MaxTTLWithNegativeOverride: couchbasev2.MaxTTLWithNegativeOverride{MaxTTL: collectionGroup.Spec.MaxTTL},
							History:                    collectionGroup.Spec.History,
						},
					},
				})
			}
		}
	}
}

// gatherCollectionsImplicit collects all collections that are implicitly referenced by
// the scope, and appends them to the list.  Collection groups are expanded into individual
// collections for data consistency.
func (c *Cluster) gatherCollectionsImplicit(scope *couchbasev2.CouchbaseScope, collections *[]*couchbasev2.CouchbaseCollection, skipped map[string]bool) error {
	if scope.Spec.Collections == nil || scope.Spec.Collections.Selector == nil {
		return nil
	}

	selector, err := metav1.LabelSelectorAsSelector(scope.Spec.Collections.Selector)
	if err != nil {
		return err
	}

	for _, collection := range c.k8s.CouchbaseCollections.List() {
		if !selector.Matches(labels.Set(collection.Labels)) {
			continue
		}

		if c.unreconcilable.IsSkipped(couchbasev2.CollectionCRDResourceKind, collection.Name) {
			skipped[collection.CouchbaseName()] = true
			continue
		}

		*collections = append(*collections, collection)
	}

	for _, collectionGroup := range c.k8s.CouchbaseCollectionGroups.List() {
		if !selector.Matches(labels.Set(collectionGroup.Labels)) {
			continue
		}

		if c.unreconcilable.IsSkipped(couchbasev2.CollectionGroupCRDResourceKind, collectionGroup.Name) {
			for _, name := range collectionGroup.Spec.Names {
				skipped[string(name)] = true
			}

			continue
		}

		for _, name := range collectionGroup.Spec.Names {
			*collections = append(*collections, &couchbasev2.CouchbaseCollection{
				Spec: couchbasev2.CouchbaseCollectionSpec{
					Name: name,
					CouchbaseCollectionSpecCommon: couchbasev2.CouchbaseCollectionSpecCommon{
						MaxTTLWithNegativeOverride: couchbasev2.MaxTTLWithNegativeOverride{MaxTTL: collectionGroup.Spec.MaxTTL},
						History:                    collectionGroup.Spec.History,
					},
				},
			})
		}
	}

	return nil
}
