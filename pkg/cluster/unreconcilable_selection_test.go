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
	"testing"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func selectionTestCluster(name string, mutate func(*couchbasev2.ClusterSpec)) *couchbasev2.CouchbaseCluster {
	cluster := &couchbasev2.CouchbaseCluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: fakeClusterNamespace}}

	if mutate != nil {
		mutate(&cluster.Spec)
	}

	return cluster
}

func labelledMeta(name, cluster string) metav1.ObjectMeta {
	meta := metav1.ObjectMeta{Name: name, Namespace: fakeClusterNamespace}

	if cluster != "" {
		meta.Labels = map[string]string{"cluster": cluster}
	}

	return meta
}

func clusterLabelSelector(cluster string) *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{"cluster": cluster}}
}

// TestSelectDependentResourcesBuckets checks clusters sharing a namespace each
// select only their own buckets.
func TestSelectDependentResourcesBuckets(t *testing.T) {
	resources := &dependentResources{
		buckets: []*couchbasev2.CouchbaseBucket{
			{ObjectMeta: labelledMeta("clustera-bucket-1", "clustera")},
			{ObjectMeta: labelledMeta("clusterb-bucket-1", "clusterb")},
			{ObjectMeta: labelledMeta("travel-sample", "mb74342")},
		},
		ephemeralBuckets: []*couchbasev2.CouchbaseEphemeralBucket{{ObjectMeta: labelledMeta("clustera-ephemeral", "clustera")}},
		memcachedBuckets: []*couchbasev2.CouchbaseMemcachedBucket{{ObjectMeta: labelledMeta("clusterb-memcached", "clusterb")}},
	}

	bucketsFor := func(cluster string) func(*couchbasev2.ClusterSpec) {
		return func(spec *couchbasev2.ClusterSpec) {
			spec.Buckets = couchbasev2.Buckets{
				Managed:  true,
				Selector: &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"cluster": cluster}},
			}
		}
	}

	type ref struct{ kind, name string }

	allBuckets := []ref{
		{couchbasev2.BucketCRDResourceKind, "clustera-bucket-1"},
		{couchbasev2.BucketCRDResourceKind, "clusterb-bucket-1"},
		{couchbasev2.BucketCRDResourceKind, "travel-sample"},
		{couchbasev2.EphemeralBucketCRDResourceKind, "clustera-ephemeral"},
		{couchbasev2.MemcachedBucketCRDResourceKind, "clusterb-memcached"},
	}

	testcases := []struct {
		name    string
		cluster *couchbasev2.CouchbaseCluster
		want    []ref
	}{
		{
			name:    "clustera selects only its own buckets",
			cluster: selectionTestCluster("clustera", bucketsFor("clustera")),
			want: []ref{
				{couchbasev2.BucketCRDResourceKind, "clustera-bucket-1"},
				{couchbasev2.EphemeralBucketCRDResourceKind, "clustera-ephemeral"},
			},
		},
		{
			name:    "clusterb selects only its own buckets",
			cluster: selectionTestCluster("clusterb", bucketsFor("clusterb")),
			want: []ref{
				{couchbasev2.BucketCRDResourceKind, "clusterb-bucket-1"},
				{couchbasev2.MemcachedBucketCRDResourceKind, "clusterb-memcached"},
			},
		},
		{
			name:    "mb74342 selects only its own buckets",
			cluster: selectionTestCluster("mb74342", bucketsFor("mb74342")),
			want:    []ref{{couchbasev2.BucketCRDResourceKind, "travel-sample"}},
		},
		{
			name: "a cluster with no bucket selector selects every bucket",
			cluster: selectionTestCluster("all", func(spec *couchbasev2.ClusterSpec) {
				spec.Buckets.Managed = true
			}),
			want: allBuckets,
		},
		{
			name: "a cluster that does not manage buckets selects none",
			cluster: selectionTestCluster("unmanaged", func(spec *couchbasev2.ClusterSpec) {
				spec.Buckets.Managed = false
			}),
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			selected, err := selectDependentResources(testcase.cluster, resources)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			want := map[ref]bool{}

			for _, r := range testcase.want {
				want[r] = true
			}

			for _, r := range allBuckets {
				if got := selected.Has(r.kind, r.name); got != want[r] {
					t.Errorf("%s %s selected = %v, want %v", r.kind, r.name, got, want[r])
				}
			}
		})
	}
}

// TestSelectDependentResourcesScopesAndCollections checks scopes and collections
// are selected through the cluster's buckets, by reference and by label.
func TestSelectDependentResourcesScopesAndCollections(t *testing.T) {
	managedCollections := func(selector *metav1.LabelSelector, resources ...couchbasev2.CollectionLocalObjectReference) *couchbasev2.CollectionSelector {
		return &couchbasev2.CollectionSelector{Managed: true, Selector: selector, Resources: resources}
	}

	resources := &dependentResources{
		buckets: []*couchbasev2.CouchbaseBucket{
			{
				ObjectMeta: labelledMeta("mine", "mine"),
				Spec: couchbasev2.CouchbaseBucketSpec{
					Scopes: &couchbasev2.ScopeSelector{
						Managed:   true,
						Selector:  clusterLabelSelector("mine"),
						Resources: []couchbasev2.ScopeLocalObjectReference{{Kind: couchbasev2.ScopeCRDResourceKind, Name: "explicit-scope"}},
					},
				},
			},
			{
				ObjectMeta: labelledMeta("theirs", "theirs"),
				Spec: couchbasev2.CouchbaseBucketSpec{
					Scopes: &couchbasev2.ScopeSelector{Managed: true, Selector: clusterLabelSelector("theirs")},
				},
			},
			{
				// Selected, but its scopes are not managed.
				ObjectMeta: labelledMeta("unmanaged-scopes", "mine"),
				Spec: couchbasev2.CouchbaseBucketSpec{
					Scopes: &couchbasev2.ScopeSelector{Selector: clusterLabelSelector("unmanaged")},
				},
			},
		},
		scopes: []*couchbasev2.CouchbaseScope{
			{
				ObjectMeta: labelledMeta("explicit-scope", ""),
				Spec: couchbasev2.CouchbaseScopeSpec{CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
					Collections: managedCollections(nil, couchbasev2.CollectionLocalObjectReference{
						Kind: couchbasev2.CollectionGroupCRDResourceKind, Name: "explicit-collection-group",
					}),
				}},
			},
			{
				ObjectMeta: labelledMeta("selected-scope", "mine"),
				Spec: couchbasev2.CouchbaseScopeSpec{CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
					Collections: managedCollections(clusterLabelSelector("mine")),
				}},
			},
			{
				// Selected, but its collections are not managed.
				ObjectMeta: labelledMeta("unmanaged-collections", "mine"),
				Spec: couchbasev2.CouchbaseScopeSpec{CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
					Collections: &couchbasev2.CollectionSelector{Selector: clusterLabelSelector("unmanaged")},
				}},
			},
			{ObjectMeta: labelledMeta("their-scope", "theirs")},
			{ObjectMeta: labelledMeta("unmanaged-scope", "unmanaged")},
		},
		scopeGroups: []*couchbasev2.CouchbaseScopeGroup{
			{
				ObjectMeta: labelledMeta("selected-scope-group", "mine"),
				Spec: couchbasev2.CouchbaseScopeGroupSpec{CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
					Collections: managedCollections(nil, couchbasev2.CollectionLocalObjectReference{
						Kind: couchbasev2.CollectionCRDResourceKind, Name: "group-collection",
					}),
				}},
			},
		},
		collections: []*couchbasev2.CouchbaseCollection{
			{ObjectMeta: labelledMeta("selected-collection", "mine")},
			{ObjectMeta: labelledMeta("group-collection", "")},
			{ObjectMeta: labelledMeta("their-collection", "theirs")},
			{ObjectMeta: labelledMeta("unmanaged-collection", "unmanaged")},
		},
		collectionGroups: []*couchbasev2.CouchbaseCollectionGroup{
			{ObjectMeta: labelledMeta("explicit-collection-group", "")},
		},
	}

	cluster := selectionTestCluster("mine", func(spec *couchbasev2.ClusterSpec) {
		spec.Buckets = couchbasev2.Buckets{
			Managed:  true,
			Selector: &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"cluster": "mine"}},
		}
	})

	selected, err := selectDependentResources(cluster, resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	testcases := []struct {
		kind, name string
		want       bool
	}{
		{couchbasev2.BucketCRDResourceKind, "mine", true},
		{couchbasev2.BucketCRDResourceKind, "unmanaged-scopes", true},
		{couchbasev2.BucketCRDResourceKind, "theirs", false},
		{couchbasev2.ScopeCRDResourceKind, "explicit-scope", true},
		{couchbasev2.ScopeCRDResourceKind, "selected-scope", true},
		{couchbasev2.ScopeCRDResourceKind, "unmanaged-collections", true},
		{couchbasev2.ScopeCRDResourceKind, "their-scope", false},
		{couchbasev2.ScopeCRDResourceKind, "unmanaged-scope", false},
		{couchbasev2.ScopeGroupCRDResourceKind, "selected-scope-group", true},
		{couchbasev2.CollectionCRDResourceKind, "selected-collection", true},
		{couchbasev2.CollectionCRDResourceKind, "group-collection", true},
		{couchbasev2.CollectionCRDResourceKind, "their-collection", false},
		{couchbasev2.CollectionCRDResourceKind, "unmanaged-collection", false},
		{couchbasev2.CollectionGroupCRDResourceKind, "explicit-collection-group", true},
	}

	for _, testcase := range testcases {
		if got := selected.Has(testcase.kind, testcase.name); got != testcase.want {
			t.Errorf("%s %s selected = %v, want %v", testcase.kind, testcase.name, got, testcase.want)
		}
	}
}

// TestSelectDependentResourcesOtherKinds checks RBAC, backup and XDCR resources
// are selected by their selectors, and only when the feature is managed.
func TestSelectDependentResourcesOtherKinds(t *testing.T) {
	resources := &dependentResources{
		users:                 []*couchbasev2.CouchbaseUser{{ObjectMeta: labelledMeta("my-user", "mine")}, {ObjectMeta: labelledMeta("their-user", "theirs")}},
		groups:                []*couchbasev2.CouchbaseGroup{{ObjectMeta: labelledMeta("my-group", "mine")}, {ObjectMeta: labelledMeta("their-group", "theirs")}},
		backups:               []*couchbasev2.CouchbaseBackup{{ObjectMeta: labelledMeta("my-backup", "mine")}, {ObjectMeta: labelledMeta("their-backup", "theirs")}},
		backupRestores:        []*couchbasev2.CouchbaseBackupRestore{{ObjectMeta: labelledMeta("my-restore", "mine")}, {ObjectMeta: labelledMeta("their-restore", "theirs")}},
		replications:          []*couchbasev2.CouchbaseReplication{{ObjectMeta: labelledMeta("my-replication", "mine")}, {ObjectMeta: labelledMeta("their-replication", "theirs")}},
		migrationReplications: []*couchbasev2.CouchbaseMigrationReplication{{ObjectMeta: labelledMeta("my-migration", "mine")}, {ObjectMeta: labelledMeta("their-migration", "theirs")}},
		autoscalers:           []*couchbasev2.CouchbaseAutoscaler{{ObjectMeta: labelledMeta("data.mine", "")}},
	}

	managed := selectionTestCluster("mine", func(spec *couchbasev2.ClusterSpec) {
		spec.Security.RBAC = couchbasev2.RBAC{Managed: true, Selector: clusterLabelSelector("mine")}
		spec.Backup = couchbasev2.Backup{Managed: true, Selector: clusterLabelSelector("mine")}
		spec.XDCR.Managed = true
		spec.XDCR.RemoteClusters = []couchbasev2.RemoteCluster{{Replications: couchbasev2.Replications{Selector: clusterLabelSelector("mine")}}}
	})

	unmanaged := selectionTestCluster("mine", nil)

	testcases := []struct {
		kind, mine, theirs string
	}{
		{couchbasev2.UserCRDResourceKind, "my-user", "their-user"},
		{couchbasev2.GroupCRDResourceKind, "my-group", "their-group"},
		{couchbasev2.BackupCRDResourceKind, "my-backup", "their-backup"},
		{couchbasev2.BackupRestoreCRDResourceKind, "my-restore", "their-restore"},
		{couchbasev2.ReplicationCRDResourceKind, "my-replication", "their-replication"},
		{couchbasev2.MigrationReplicationCRDResourceKind, "my-migration", "their-migration"},
	}

	selected, err := selectDependentResources(managed, resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	notManaged, err := selectDependentResources(unmanaged, resources)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, testcase := range testcases {
		if !selected.Has(testcase.kind, testcase.mine) {
			t.Errorf("%s %s is not selected by the cluster whose selector matches it", testcase.kind, testcase.mine)
		}

		if selected.Has(testcase.kind, testcase.theirs) {
			t.Errorf("%s %s is selected by a cluster whose selector does not match it", testcase.kind, testcase.theirs)
		}

		if notManaged.Has(testcase.kind, testcase.mine) {
			t.Errorf("%s %s is selected by a cluster that does not manage it", testcase.kind, testcase.mine)
		}
	}

	// The autoscaler cache only ever holds this cluster's autoscalers.
	if !selected.Has(couchbasev2.AutoscalerCRDResourceKind, "data.mine") || !notManaged.Has(couchbasev2.AutoscalerCRDResourceKind, "data.mine") {
		t.Error("the cluster's own autoscaler is not selected")
	}
}

// TestSelectDependentResourcesCredentials checks credentials are selected by
// spec.security.credentials.
func TestSelectDependentResourcesCredentials(t *testing.T) {
	resources := &dependentResources{
		credentials: []*couchbasev2.CouchbaseCredential{
			{ObjectMeta: labelledMeta("my-credential", "mine")},
			{ObjectMeta: labelledMeta("their-credential", "theirs")},
			{ObjectMeta: labelledMeta("named-credential", "")},
		},
	}

	credentialsFor := func(selector *couchbasev2.ObjectSelector) *couchbasev2.CouchbaseCluster {
		return selectionTestCluster("mine", func(spec *couchbasev2.ClusterSpec) {
			spec.Security.Credentials = &couchbasev2.CouchbaseCredentialsSpec{Selector: selector}
		})
	}

	testcases := []struct {
		name    string
		cluster *couchbasev2.CouchbaseCluster
		want    []string
	}{
		{
			name:    "a label selector picks only the matching credentials",
			cluster: credentialsFor(&couchbasev2.ObjectSelector{MatchLabels: map[string]string{"cluster": "mine"}}),
			want:    []string{"my-credential"},
		},
		{
			name: "labels and names are a union",
			cluster: credentialsFor(&couchbasev2.ObjectSelector{
				MatchLabels: map[string]string{"cluster": "mine"},
				MatchNames:  []string{"named-credential"},
			}),
			want: []string{"my-credential", "named-credential"},
		},
		{
			name:    "no selector picks every credential",
			cluster: credentialsFor(nil),
			want:    []string{"my-credential", "their-credential", "named-credential"},
		},
		{
			name:    "a cluster with no credentials configured selects none",
			cluster: selectionTestCluster("mine", nil),
		},
		{
			name:    "an invalid selector selects none",
			cluster: credentialsFor(&couchbasev2.ObjectSelector{MatchNames: []string{"["}}),
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			selected, err := selectDependentResources(testcase.cluster, resources)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			want := map[string]bool{}

			for _, name := range testcase.want {
				want[name] = true
			}

			for _, credential := range resources.credentials {
				if got := selected.Has(couchbasev2.CredentialCRDResourceKind, credential.Name); got != want[credential.Name] {
					t.Errorf("credential %s selected = %v, want %v", credential.Name, got, want[credential.Name])
				}
			}
		})
	}
}
