/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package v2

import (
	"slices"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// incomingAbstraction answers lookups of the object being validated with that object, rather
// than the stored copy, which is missing on create and stale on update.
type incomingAbstraction struct {
	types.KubeAbstraction

	collection      *couchbasev2.CouchbaseCollection
	collectionGroup *couchbasev2.CouchbaseCollectionGroup
	scope           *couchbasev2.CouchbaseScope
	scopeGroup      *couchbasev2.CouchbaseScopeGroup
}

// withIncoming returns a validator that sees the incoming object set in abs.
func withIncoming(v *types.Validator, abs *incomingAbstraction) *types.Validator {
	abs.KubeAbstraction = v.Abstraction

	return &types.Validator{Abstraction: abs, Options: v.Options}
}

// isIncoming reports whether namespace/name is the incoming object.
func isIncoming[T any, PT interface {
	*T
	metav1.Object
}](incoming PT, namespace, name string) bool {
	return incoming != nil && incoming.GetNamespace() == namespace && incoming.GetName() == name
}

// overlayIncoming replaces the stored copy of incoming in items, adding it if new, when it is
// in the namespace and matches the selector.
func overlayIncoming[T any, PT interface {
	*T
	metav1.Object
}](items []T, incoming PT, namespace string, selector *metav1.LabelSelector) ([]T, error) {
	if incoming == nil || incoming.GetNamespace() != namespace {
		return items, nil
	}

	out := slices.DeleteFunc(slices.Clone(items), func(item T) bool {
		return PT(&item).GetName() == incoming.GetName()
	})

	if selector != nil {
		s, err := metav1.LabelSelectorAsSelector(selector)
		if err != nil {
			return nil, err
		}

		if !s.Matches(labels.Set(incoming.GetLabels())) {
			return out, nil
		}
	}

	return append(out, *incoming), nil
}

func (a *incomingAbstraction) GetCouchbaseCollection(namespace, name string) (*couchbasev2.CouchbaseCollection, bool, error) {
	if isIncoming(a.collection, namespace, name) {
		return a.collection, true, nil
	}

	return a.KubeAbstraction.GetCouchbaseCollection(namespace, name)
}

func (a *incomingAbstraction) GetCouchbaseCollectionGroup(namespace, name string) (*couchbasev2.CouchbaseCollectionGroup, bool, error) {
	if isIncoming(a.collectionGroup, namespace, name) {
		return a.collectionGroup, true, nil
	}

	return a.KubeAbstraction.GetCouchbaseCollectionGroup(namespace, name)
}

func (a *incomingAbstraction) GetCouchbaseScope(namespace, name string) (*couchbasev2.CouchbaseScope, bool, error) {
	if isIncoming(a.scope, namespace, name) {
		return a.scope, true, nil
	}

	return a.KubeAbstraction.GetCouchbaseScope(namespace, name)
}

func (a *incomingAbstraction) GetCouchbaseScopeGroup(namespace, name string) (*couchbasev2.CouchbaseScopeGroup, bool, error) {
	if isIncoming(a.scopeGroup, namespace, name) {
		return a.scopeGroup, true, nil
	}

	return a.KubeAbstraction.GetCouchbaseScopeGroup(namespace, name)
}

func (a *incomingAbstraction) GetCouchbaseCollections(namespace string, selector *metav1.LabelSelector) (*couchbasev2.CouchbaseCollectionList, error) {
	list, err := a.KubeAbstraction.GetCouchbaseCollections(namespace, selector)
	if err != nil {
		return nil, err
	}

	items, err := overlayIncoming(list.Items, a.collection, namespace, selector)
	if err != nil {
		return nil, err
	}

	return &couchbasev2.CouchbaseCollectionList{Items: items}, nil
}

func (a *incomingAbstraction) GetCouchbaseCollectionGroups(namespace string, selector *metav1.LabelSelector) (*couchbasev2.CouchbaseCollectionGroupList, error) {
	list, err := a.KubeAbstraction.GetCouchbaseCollectionGroups(namespace, selector)
	if err != nil {
		return nil, err
	}

	items, err := overlayIncoming(list.Items, a.collectionGroup, namespace, selector)
	if err != nil {
		return nil, err
	}

	return &couchbasev2.CouchbaseCollectionGroupList{Items: items}, nil
}

func (a *incomingAbstraction) GetCouchbaseScopes(namespace string, selector *metav1.LabelSelector) (*couchbasev2.CouchbaseScopeList, error) {
	list, err := a.KubeAbstraction.GetCouchbaseScopes(namespace, selector)
	if err != nil {
		return nil, err
	}

	items, err := overlayIncoming(list.Items, a.scope, namespace, selector)
	if err != nil {
		return nil, err
	}

	return &couchbasev2.CouchbaseScopeList{Items: items}, nil
}

func (a *incomingAbstraction) GetCouchbaseScopeGroups(namespace string, selector *metav1.LabelSelector) (*couchbasev2.CouchbaseScopeGroupList, error) {
	list, err := a.KubeAbstraction.GetCouchbaseScopeGroups(namespace, selector)
	if err != nil {
		return nil, err
	}

	items, err := overlayIncoming(list.Items, a.scopeGroup, namespace, selector)
	if err != nil {
		return nil, err
	}

	return &couchbasev2.CouchbaseScopeGroupList{Items: items}, nil
}
