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
	"strings"
	"testing"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	couchbasefake "github.com/couchbase/couchbase-operator/pkg/generated/clientset/versioned/fake"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func TestGroupClashChecksIncomingAndOnlyClashingGroups(t *testing.T) {
	labels := map[string]string{"cluster": "cb"}
	selector := &metav1.LabelSelector{MatchLabels: labels}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels}
	}

	collectionGroup := func(name string, names ...couchbasev2.ScopeOrCollectionName) *couchbasev2.CouchbaseCollectionGroup {
		return &couchbasev2.CouchbaseCollectionGroup{ObjectMeta: meta(name), Spec: couchbasev2.CouchbaseCollectionGroupSpec{Names: names}}
	}

	scopeGroup := func(name string, names ...couchbasev2.ScopeOrCollectionName) *couchbasev2.CouchbaseScopeGroup {
		return &couchbasev2.CouchbaseScopeGroup{ObjectMeta: meta(name), Spec: couchbasev2.CouchbaseScopeGroupSpec{Names: names}}
	}

	// The scope group selects collection groups, and the bucket selects scope groups, by label.
	selecting := scopeGroup("selecting", "scope0")
	selecting.Spec.Collections = &couchbasev2.CollectionSelector{Managed: true, Selector: selector}

	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: meta("bucket0"),
		Spec:       couchbasev2.CouchbaseBucketSpec{Scopes: &couchbasev2.ScopeSelector{Managed: true, Selector: selector}},
	}

	checkCollectionGroup := func(group *couchbasev2.CouchbaseCollectionGroup) func(v *types.Validator) error {
		return func(v *types.Validator) error {
			_, err := CheckConstraintsCollectionGroup(v, group)
			return err
		}
	}

	checkScopeGroup := func(group *couchbasev2.CouchbaseScopeGroup) func(v *types.Validator) error {
		return func(v *types.Validator) error {
			return CheckConstraintsScopeGroup(v, group)
		}
	}

	testcases := []struct {
		name        string
		stored      []runtime.Object
		check       func(v *types.Validator) error
		expectedErr string
	}{
		{
			name:        "new collection group clashing is rejected",
			stored:      []runtime.Object{selecting, collectionGroup("grp-a", "coll0")},
			check:       checkCollectionGroup(collectionGroup("grp-b", "coll0")),
			expectedErr: "couchbase collection name `coll0`",
		},
		{
			name:        "collection group updated to clash is rejected",
			stored:      []runtime.Object{selecting, collectionGroup("grp-a", "coll0"), collectionGroup("grp-b", "coll1")},
			check:       checkCollectionGroup(collectionGroup("grp-b", "coll0")),
			expectedErr: "couchbase collection name `coll0`",
		},
		{
			name:   "collection group updated away from a clash is allowed",
			stored: []runtime.Object{selecting, collectionGroup("grp-a", "coll0"), collectionGroup("grp-b", "coll0")},
			check:  checkCollectionGroup(collectionGroup("grp-b", "coll1")),
		},
		{
			name:   "collection group outside a clash is allowed",
			stored: []runtime.Object{selecting, collectionGroup("grp-a", "coll0"), collectionGroup("grp-b", "coll0"), collectionGroup("grp-c", "coll2")},
			check:  checkCollectionGroup(collectionGroup("grp-c", "coll2")),
		},
		{
			name:        "collection group in a clash is rejected",
			stored:      []runtime.Object{selecting, collectionGroup("grp-a", "coll0"), collectionGroup("grp-b", "coll0"), collectionGroup("grp-c", "coll2")},
			check:       checkCollectionGroup(collectionGroup("grp-a", "coll0")),
			expectedErr: "couchbase collection name `coll0`",
		},
		{
			name:        "new scope group clashing is rejected",
			stored:      []runtime.Object{bucket, scopeGroup("scope-a", "scope1")},
			check:       checkScopeGroup(scopeGroup("scope-b", "scope1")),
			expectedErr: "couchbase scope name `scope1`",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(testcase.stored...), nil)

			err := testcase.check(v)

			switch {
			case testcase.expectedErr == "" && err != nil:
				t.Errorf("expected no error but got: %s", err.Error())
			case testcase.expectedErr != "" && err == nil:
				t.Errorf("expected error containing %q but got none", testcase.expectedErr)
			case testcase.expectedErr != "" && !strings.Contains(err.Error(), testcase.expectedErr):
				t.Errorf("expected error containing %q but got %q", testcase.expectedErr, err.Error())
			}
		})
	}
}
