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
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/cluster/persistence"
	"github.com/couchbase/couchbase-operator/pkg/metrics"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

var replicationSpec = couchbasev2.CouchbaseReplicationSpec{
	Bucket:       "bucket",
	RemoteBucket: "remoteBucket",
	CompressionType: func() *string {
		s := "Auto"
		return &s
	}(),
	FilterExpression: func() *string {
		s := ""
		return &s
	}(),
	Paused: func() *bool {
		s := false
		return &s
	}(),
}

func TestXDCRGenerateMigrationMappings(t *testing.T) {
	t.Parallel()

	// We want to ensure we create the right JSON for the API to use
	migration := couchbasev2.CouchbaseMigrationReplication{
		Spec: replicationSpec,
	}

	tests := []struct {
		rules      []couchbasev2.CouchbaseMigrationMapping
		jsonOutput string
	}{
		{
			rules: []couchbasev2.CouchbaseMigrationMapping{
				{
					Filter: "_default._default",
					TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
						Scope:      "scope",
						Collection: "collection",
					},
				},
			},
			jsonOutput: "{\"_default._default\":\"scope.collection\"}",
		},
		{
			rules: []couchbasev2.CouchbaseMigrationMapping{
				{
					Filter: "city==San Francisco",
					TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
						Scope:      "California",
						Collection: "SanFrancisco",
					},
				},
			},
			jsonOutput: "{\"city==San Francisco\":\"California.SanFrancisco\"}",
		},
		{
			rules: []couchbasev2.CouchbaseMigrationMapping{
				{
					Filter: "city==San Francisco",
					TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
						Scope:      "California",
						Collection: "SanFrancisco",
					},
				},
				{
					Filter: "type == \"airline\" && country == \"United States\"",
					TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
						Scope:      "US-Scope",
						Collection: "AirlineCollection",
					},
				},
				{
					Filter: "type == \"airport\" && country == \"United Kingdom\"",
					TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
						Scope:      "UK-Scope",
						Collection: "AirportCollection",
					},
				},
			},
			// escape me baby - can't use single quotes as we do want escaped JSON quotes!
			jsonOutput: "{\"city==San Francisco\":\"California.SanFrancisco\",\"type == \\\"airline\\\" \\u0026\\u0026 country == \\\"United States\\\"\":\"US-Scope.AirlineCollection\",\"type == \\\"airport\\\" \\u0026\\u0026 country == \\\"United Kingdom\\\"\":\"UK-Scope.AirportCollection\"}",
		},
	}

	for index, test := range tests {
		migration.MigrationMapping.Mappings = test.rules

		actual, err := generateMigrationMappingRules(&migration)
		if err != nil {
			t.Errorf("failed test case %d with error: %s", index, err.Error())
		}

		if actual != test.jsonOutput {
			t.Errorf("failed test case %d: %q != %q", index, actual, test.jsonOutput)
		}
	}
}

func TestXDCRGenerateReplicationMappings(t *testing.T) {
	t.Parallel()

	replication := couchbasev2.CouchbaseReplication{
		Spec: replicationSpec,
	}

	tests := []struct {
		rules      couchbasev2.CouchbaseExplicitMappingSpec
		jsonOutput string
	}{
		// test empty rules
		{
			rules:      couchbasev2.CouchbaseExplicitMappingSpec{},
			jsonOutput: "{}",
		},
		{
			rules: couchbasev2.CouchbaseExplicitMappingSpec{
				AllowRules: []couchbasev2.CouchbaseAllowReplicationMapping{},
				DenyRules:  []couchbasev2.CouchbaseDenyReplicationMapping{},
			},
			jsonOutput: "{}",
		},
		// now let's get some bad boys going
		{
			rules: couchbasev2.CouchbaseExplicitMappingSpec{
				AllowRules: []couchbasev2.CouchbaseAllowReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "",
						},
					},
				},
				DenyRules: []couchbasev2.CouchbaseDenyReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "deny_collection",
						},
					},
				},
			},
			jsonOutput: "{\"source_scope\":\"target_scope\",\"source_scope.deny_collection\":null}",
		},
		{
			rules: couchbasev2.CouchbaseExplicitMappingSpec{
				AllowRules: []couchbasev2.CouchbaseAllowReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "source_collection",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope: "allow_scope",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope: "allow_target_scope",
						},
					},
				},
				DenyRules: []couchbasev2.CouchbaseDenyReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "allow_scope",
							Collection: "deny_collection",
						},
					},
				},
			},
			// alphabetical ordering
			jsonOutput: "{\"allow_scope\":\"allow_target_scope\",\"allow_scope.deny_collection\":null,\"source_scope.source_collection\":\"target_scope.target_collection\"}",
		},
	}

	for index, test := range tests {
		replication.ExplicitMapping = test.rules

		actual, err := generateExplicitMappingRules(&replication)
		if err != nil {
			t.Errorf("failed test case %d with error: %s", index, err.Error())
		}

		if actual != test.jsonOutput {
			t.Errorf("failed test case %d: %q != %q", index, actual, test.jsonOutput)
		}
	}
}

func TestXDCRNegGenerateReplicationMappings(t *testing.T) {
	t.Parallel()

	replication := couchbasev2.CouchbaseReplication{
		Spec: replicationSpec,
	}

	tests := []struct {
		rules         couchbasev2.CouchbaseExplicitMappingSpec
		errorExpected error
	}{
		// test failing rules
		{
			rules: couchbasev2.CouchbaseExplicitMappingSpec{
				AllowRules: []couchbasev2.CouchbaseAllowReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "source_collection",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "source_collection",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
				},
				DenyRules: []couchbasev2.CouchbaseDenyReplicationMapping{},
			},
			errorExpected: ErrXDCRReplicationInvalidMappingRule,
		},
		{
			rules: couchbasev2.CouchbaseExplicitMappingSpec{
				AllowRules: []couchbasev2.CouchbaseAllowReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "source_collection",
						},
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
				},
				DenyRules: []couchbasev2.CouchbaseDenyReplicationMapping{
					{
						SourceKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "source_scope",
							Collection: "source_collection",
						},
					},
				},
			},
			errorExpected: ErrXDCRReplicationInvalidMappingRule,
		},
	}

	for index, test := range tests {
		replication.ExplicitMapping = test.rules

		_, err := generateExplicitMappingRules(&replication)
		if err == nil {
			t.Errorf("unexpectedly passed test case %d with no errors", index)
		} else if !strings.Contains(err.Error(), test.errorExpected.Error()) {
			t.Errorf("failed test case %d with unexpected error (%q): %q", index, test.errorExpected, err.Error())
		}
	}
}

func TestXDCRNegGenerateMigrationMappings(t *testing.T) {
	t.Parallel()

	migration := couchbasev2.CouchbaseMigrationReplication{
		Spec: replicationSpec,
	}

	tests := []struct {
		rules         couchbasev2.CouchbaseMigrationMappingSpec
		errorExpected error
	}{
		// test failing rules
		{
			rules: couchbasev2.CouchbaseMigrationMappingSpec{
				Mappings: []couchbasev2.CouchbaseMigrationMapping{},
			},
			errorExpected: ErrXDCRMigrationNoRules,
		},
		{
			rules: couchbasev2.CouchbaseMigrationMappingSpec{
				Mappings: []couchbasev2.CouchbaseMigrationMapping{
					{
						Filter: "_default._default",
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
					{
						Filter: "doesnot=matterasonlyonethingcanmigratedefault",
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
				},
			},
			errorExpected: ErrXDCRMigrationDefaultFilterInUse,
		},
		{
			rules: couchbasev2.CouchbaseMigrationMappingSpec{
				Mappings: []couchbasev2.CouchbaseMigrationMapping{
					{
						Filter: "abc",
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "target_collection",
						},
					},
					{
						Filter: "def",
						TargetKeyspace: couchbasev2.CouchbaseReplicationKeyspace{
							Scope:      "target_scope",
							Collection: "",
						},
					},
				},
			},
			errorExpected: ErrXDCRMigrationNoTargetCollection,
		},
	}

	for index, test := range tests {
		migration.MigrationMapping = test.rules

		_, err := generateMigrationMappingRules(&migration)
		if err == nil {
			t.Errorf("unexpectedly passed test case %d with no errors", index)
		} else if !strings.Contains(err.Error(), test.errorExpected.Error()) {
			t.Errorf("failed test case %d with unexpected error (%q): %q", index, test.errorExpected, err.Error())
		}
	}
}

// TestXDCRComputeSettingsPatchExplicitMappingRemoval checks that removing
// the mapping from the CR actually clears it on the server. When the CR has no
// mapping the desired state is"off" (false + empty rules). The patch should differ
// from a server that still has old rules (so we send an update), but match a server
// that already has no mapping (so we don't keep sending the same update every loop).
func TestXDCRComputeSettingsPatchExplicitMappingRemoval(t *testing.T) {
	t.Parallel()

	boolPtr := func(b bool) *bool { return &b }
	rules := func(m couchbaseutil.ColMappingRules) *couchbaseutil.ColMappingRules { return &m }
	strPtr := func(s string) *string { return &s }

	// Server >= 7.0.0 so scopes/collections (and therefore mapping) are supported.
	c := Cluster{
		cluster: &couchbasev2.CouchbaseCluster{
			Spec: couchbasev2.ClusterSpec{
				Image: "couchbase:7.6.0",
			},
		},
	}

	// Desired state for a replication whose CR has no explicit mapping, asserts "off".
	desiredOff := DesiredReplicationState{
		Spec:                       &couchbasev2.CouchbaseReplicationSpec{},
		CollectionsExplicitMapping: boolPtr(false),
		ColMappingRules:            rules(couchbaseutil.ColMappingRules{}),
	}

	tests := []struct {
		name         string
		current      couchbaseutil.ReplicationSettings
		desired      DesiredReplicationState
		expectUpdate bool
	}{
		{
			// mapping was configured, then removed from the CR.
			name: "mapping removed, server still has stale rules",
			current: couchbaseutil.ReplicationSettings{
				CollectionsExplicitMapping: boolPtr(true),
				ColMappingRules:            rules(couchbaseutil.ColMappingRules{"source-scope-1": strPtr("source-scope-2")}),
			},
			desired:      desiredOff,
			expectUpdate: true,
		},
		{
			// Replication that never had a mapping, server omits the fields.
			// Must be a no-op.
			name:         "never set, server omits mapping fields",
			current:      couchbaseutil.ReplicationSettings{},
			desired:      desiredOff,
			expectUpdate: false,
		},
		{
			// Steady state after a previous clear, server reports off + empty.
			// Must be a no-op.
			name: "steady off, server reports false and empty rules",
			current: couchbaseutil.ReplicationSettings{
				CollectionsExplicitMapping: boolPtr(false),
				ColMappingRules:            rules(couchbaseutil.ColMappingRules{}),
			},
			desired:      desiredOff,
			expectUpdate: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			current := test.current
			patch := c.computeSettingsPatch(&test.desired, &current)

			// This mirrors the decision made in diffReplicationStates, an update
			// is issued only when the patch differs from the (normalized) current
			// server state.
			gotUpdate := !reflect.DeepEqual(patch, &current)
			if gotUpdate != test.expectUpdate {
				t.Fatalf("expectUpdate=%v, got=%v\npatch.CollectionsExplicitMapping=%v patch.ColMappingRules=%v",
					test.expectUpdate, gotUpdate, patch.CollectionsExplicitMapping, patch.ColMappingRules)
			}

			// When an update is issued to clear mapping, the payload must actually
			// carry the "off" assertion (non-nil) or omitempty would drop it and the
			// server would never clear.
			if test.expectUpdate {
				if patch.CollectionsExplicitMapping == nil || *patch.CollectionsExplicitMapping {
					t.Errorf("expected patch to assert collectionsExplicitMapping=false, got %v", patch.CollectionsExplicitMapping)
				}
				if patch.ColMappingRules == nil || len(*patch.ColMappingRules) != 0 {
					t.Errorf("expected patch to assert an empty colMappingRules, got %v", patch.ColMappingRules)
				}
			}
		})
	}
}

// TestXDCRRemoteClusterUpdates checks which path a desired-vs-actual pair takes.
func TestXDCRRemoteClusterUpdates(t *testing.T) {
	t.Parallel()

	current := couchbaseutil.RemoteCluster{
		Name:       "west-operator-managed",
		Hostname:   "couchbases://cb-west.example.com",
		UUID:       "uuid",
		SecureType: couchbaseutil.RemoteClusterSecurityTLS,
		CA:         "ca-cert",

		RemoteClusterCredentials: couchbaseutil.RemoteClusterCredentials{Username: "xdcr_user", Password: "pass1"},
	}

	// The same reference on client certificate auth.
	mutualTLS := current
	mutualTLS.RemoteClusterCredentials = couchbaseutil.RemoteClusterCredentials{Certificate: "client-cert", Key: "client-key"}

	with := func(base couchbaseutil.RemoteCluster, mutate func(*couchbaseutil.RemoteCluster)) *couchbaseutil.RemoteCluster {
		mutate(&base)

		return &base
	}

	// Server state a GET reports and the spec never does.
	staged := with(current, func(r *couchbaseutil.RemoteCluster) {
		r.Stage = &couchbaseutil.RemoteClusterCredentials{Username: "xdcr_user2"}
	})
	lockedOut := with(current, func(r *couchbaseutil.RemoteCluster) { r.ConnectivityStatus = couchbaseutil.RemoteClusterAuthError })

	newCreds := with(current, func(r *couchbaseutil.RemoteCluster) { r.Username, r.Password = "xdcr_user2", "pass2" })
	newCredsAndHost := with(*newCreds, func(r *couchbaseutil.RemoteCluster) { r.Hostname = "couchbases://cb-west-2.example.com" })

	stagedNew := with(current, func(r *couchbaseutil.RemoteCluster) { r.Stage = &newCreds.RemoteClusterCredentials })
	stagedNewLockedOut := with(*stagedNew, func(r *couchbaseutil.RemoteCluster) { r.ConnectivityStatus = couchbaseutil.RemoteClusterAuthError })

	newCert := with(mutualTLS, func(r *couchbaseutil.RemoteCluster) { r.Certificate, r.Key = "new-cert", "new-key" })
	stagedNewCert := with(mutualTLS, func(r *couchbaseutil.RemoteCluster) { r.Stage = &newCert.RemoteClusterCredentials })

	tests := []struct {
		name       string
		current    *couchbaseutil.RemoteCluster // defaults to the TLS reference above
		requested  *couchbaseutil.RemoteCluster
		below85    bool
		wantUpdate bool
		wantRotate bool
	}{
		{name: "no change", requested: &current},
		{name: "no change, stage pending", current: staged, requested: &current},
		// Retrying the credentials it rejects can't help.
		{name: "no change, locked out", current: lockedOut, requested: &current},
		{name: "credentials changed, locked out", current: lockedOut, requested: newCreds, wantRotate: true},
		{name: "credentials changed", requested: newCreds, wantRotate: true},
		{name: "credentials changed, other password staged", current: staged, requested: newCreds, wantRotate: true},
		{name: "credentials already staged", current: stagedNew, requested: newCreds},
		{name: "credentials already staged, locked out", current: stagedNewLockedOut, requested: newCreds, wantRotate: true},
		{name: "credentials already staged, hostname changed", current: stagedNew, requested: newCredsAndHost, wantRotate: true},
		{name: "password only changed", requested: with(current, func(r *couchbaseutil.RemoteCluster) { r.Password = "pass2" }), wantRotate: true},
		{name: "username only changed", requested: with(current, func(r *couchbaseutil.RemoteCluster) { r.Username = "xdcr_user2" }), wantRotate: true},
		{name: "hostname and credentials changed", requested: newCredsAndHost, wantRotate: true},
		{name: "hostname only changed", requested: with(current, func(r *couchbaseutil.RemoteCluster) { r.Hostname = "couchbases://cb-west-2.example.com" }), wantUpdate: true},
		{name: "network only changed", requested: with(current, func(r *couchbaseutil.RemoteCluster) { r.Network = "default" }), wantUpdate: true},
		{name: "CA only changed", requested: with(current, func(r *couchbaseutil.RemoteCluster) { r.CA = "new-ca" }), wantUpdate: true},
		{name: "credentials changed, below 8.5", requested: newCreds, below85: true, wantUpdate: true},
		{name: "client certificate changed", current: &mutualTLS, requested: newCert, wantRotate: true},
		{name: "client key changed", current: &mutualTLS, requested: with(mutualTLS, func(r *couchbaseutil.RemoteCluster) { r.Key = "new-key" }), wantRotate: true},
		{name: "client certificate already staged", current: stagedNewCert, requested: newCert},
		{name: "client certificate changed, below 8.5", current: &mutualTLS, requested: newCert, below85: true, wantUpdate: true},
		// Staging can't switch auth: promotion would leave a username and a certificate.
		{name: "password auth switched to client certificate", requested: &mutualTLS, wantUpdate: true},
		{name: "client certificate switched to password auth", current: &mutualTLS, requested: &current, wantUpdate: true},
		{
			// Staging this would leave a username and a client certificate on one reference.
			name:       "credentials added to a client certificate reference",
			current:    &mutualTLS,
			requested:  with(mutualTLS, func(r *couchbaseutil.RemoteCluster) { r.Username, r.Password = "xdcr_user", "pass1" }),
			wantUpdate: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			c := Cluster{cluster: &couchbasev2.CouchbaseCluster{}}

			actual := current
			if test.current != nil {
				actual = *test.current
			}

			updates, rotations := c.remoteClusterUpdates(
				couchbaseutil.RemoteClusters{actual},
				couchbaseutil.RemoteClusters{*test.requested},
				!test.below85,
			)

			if got := len(updates) == 1; got != test.wantUpdate {
				t.Errorf("update: got %v, want %v", got, test.wantUpdate)
			}

			if got := len(rotations) == 1; got != test.wantRotate {
				t.Errorf("rotate: got %v, want %v", got, test.wantRotate)
			}
		})
	}
}

// TestXDCRIsRemoteAuthError pins what counts as the target rejecting credentials; anything else is
// logged as an error.
func TestXDCRIsRemoteAuthError(t *testing.T) {
	t.Parallel()

	rejected := couchbaseutil.FailedRequestError{
		StatusCode: http.StatusBadRequest,
		Body:       `{"_":"Authentication failed. Verify username and password. Got HTTP status 401 from REST call get to west:18091/pools."}`,
	}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "target rejected the credentials", err: fmt.Errorf("wrapped: %w", rejected), want: true},
		{
			name: "target rejected the client certificate",
			err: couchbaseutil.FailedRequestError{
				StatusCode: http.StatusBadRequest,
				Body:       `{"_":"Invalid remote cluster. cannot use HostName, west:18091, as a https address or a http address. Error when using it as a http address=Received unauthorized error from target. Please double check user credentials."}`,
			},
			want: true,
		},
		{name: "other validation failure", err: couchbaseutil.FailedRequestError{StatusCode: http.StatusBadRequest, Body: `{"_":"hostname is invalid"}`}},
		{name: "server busy", err: couchbaseutil.FailedRequestError{StatusCode: http.StatusInternalServerError, Body: "A RPC request is currently underway"}},
		{name: "network error", err: errors.New("dial tcp: i/o timeout")},
		{name: "no error"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := isRemoteAuthError(test.err); got != test.want {
				t.Errorf("got %v, want %v", got, test.want)
			}
		})
	}
}

// A remote cluster the operator didn't create is never requested, so it gets deleted once its
// replications are gone.
func TestXDCRRemoteClusterDeletionsNotOperatorManaged(t *testing.T) {
	current := couchbaseutil.RemoteClusters{
		{Name: "remote"},
		{Name: "remote-operator-managed"},
	}

	requested := couchbaseutil.RemoteClusters{
		{Name: "remote-operator-managed"},
	}

	deletes := remoteClusterDeletions(current, requested)
	if len(deletes) != 1 || deletes[0].Name != "remote" {
		t.Fatalf("expected only remote to be deleted, got %v", deletes)
	}
}

// urlMember is a member reached at a fixed URL.
type urlMember struct {
	couchbaseutil.Member
	url string
}

func (m urlMember) GetHostURL() string {
	return m.url
}

// TestListRemoteClustersNetwork checks the saved network is only used while any node is too old
// to return the real one.
func TestListRemoteClustersNetwork(t *testing.T) {
	metrics.InitMetrics()

	testcases := []struct {
		name     string
		versions []string
		returned string
		expected string
	}{
		{name: "7.2.0 doesn't return it", versions: []string{"7.2.0"}, expected: "external"},
		{name: "mixed, answered by the old node", versions: []string{"7.2.0", "7.6.0"}, expected: "external"},
		{name: "7.2.1 changed on the server", versions: []string{"7.2.1"}, returned: `,"network_type":"default"`, expected: "default"},
		{name: "7.2.1 cleared on the server", versions: []string{"7.2.1"}, returned: `,"network_type":""`},
		{name: "7.2.1 unchanged", versions: []string{"7.2.1"}, returned: `,"network_type":"external"`, expected: "external"},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `[{"name":"remote","hostname":"10.0.0.1:8091"%s}]`, testcase.returned)
			}))
			defer server.Close()

			members := couchbaseutil.MemberSet{}

			for i, version := range testcase.versions {
				name := fmt.Sprintf("cb-%04d", i)
				members[name] = urlMember{Member: couchbaseutil.NewMember("default", "cb", name, version, "all", false, ""), url: server.URL}
			}

			c := &Cluster{
				cluster:         &couchbasev2.CouchbaseCluster{},
				api:             couchbaseutil.New(t.Context(), "cb", "user", "password", logf.Log),
				members:         members,
				callableMembers: members,
				state:           fakeSavedState{persistence.GetPersistentKindXDCR("remote", persistence.XDCRNetwork): "external"},
				log:             logf.Log,
			}

			clusters, err := c.listRemoteClusters()
			if err != nil {
				t.Fatal(err)
			}

			if len(clusters) != 1 || clusters[0].Network != testcase.expected {
				t.Errorf("expected network %q, got %v", testcase.expected, clusters)
			}
		})
	}
}
