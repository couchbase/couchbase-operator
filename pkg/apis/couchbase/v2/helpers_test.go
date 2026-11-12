package v2

import (
	"reflect"
	"testing"

	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// TestShouldMandatorySwapCandidate covers the index swap rule into 7.6.0/7.6.1
// (MB-62547). Candidates carry the target version, as getUpgradeCandidates
// hands them out, so reading the version off the member would never swap.
func TestShouldMandatorySwapCandidate(t *testing.T) {
	cluster := &CouchbaseCluster{
		Spec: ClusterSpec{
			Servers: []ServerConfig{
				{Name: "index", Services: []Service{IndexService, DataService}},
				{Name: "query", Services: []Service{QueryService}},
			},
		},
	}

	tests := []struct {
		name          string
		config        string
		sourceVersion string
		targetVersion string
		want          bool
		expectErr     bool
	}{
		{name: "index node into the defective window", config: "index", sourceVersion: "7.2.0", targetVersion: "7.6.1", want: true},
		{name: "index node from 7.1.x", config: "index", sourceVersion: "7.1.4", targetVersion: "7.6.0", want: true},
		{name: "index node past the fixed release", config: "index", sourceVersion: "7.2.0", targetVersion: "7.6.2", want: false},
		{name: "index node already on 7.6", config: "index", sourceVersion: "7.6.0", targetVersion: "7.6.1", want: false},
		{name: "no version change", config: "index", sourceVersion: "7.6.1", targetVersion: "7.6.1", want: false},
		{name: "class without the index service", config: "query", sourceVersion: "7.2.0", targetVersion: "7.6.1", want: false},
		{name: "unknown server class", config: "missing", sourceVersion: "7.2.0", targetVersion: "7.6.1", want: false},
		{name: "unusable source version", config: "index", sourceVersion: "unknown", targetVersion: "7.6.1", expectErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Stamped with the target, exactly as the upgrade path delivers it.
			candidate := couchbaseutil.NewMember("default", "cb", "cb-0000", test.targetVersion, test.config, false, "couchbase/server:"+test.targetVersion)

			got, err := cluster.ShouldMandatorySwapCandidate(candidate, test.sourceVersion, test.targetVersion)
			if test.expectErr {
				if err == nil {
					t.Errorf("expected an error, got nil")
				}

				return
			}

			if err != nil {
				t.Errorf("did not expect an error, got: %v", err)
				return
			}

			if got != test.want {
				t.Errorf("expected mandatory swap=%v, got %v", test.want, got)
			}
		})
	}
}

func TestAsMatcher(t *testing.T) {
	tests := []struct {
		name          string
		selector      *ObjectSelector
		expectErr     bool
		expectHasLbl  bool
		expectHasName bool
	}{
		{
			name:          "Nil selector",
			selector:      nil,
			expectErr:     false,
			expectHasLbl:  false,
			expectHasName: false,
		},
		{
			name:          "Empty selector",
			selector:      &ObjectSelector{},
			expectErr:     false,
			expectHasLbl:  false,
			expectHasName: false,
		},
		{
			name: "Valid labels only",
			selector: &ObjectSelector{
				MatchLabels: map[string]string{"env": "prod"},
			},
			expectErr:     false,
			expectHasLbl:  true,
			expectHasName: false,
		},
		{
			name: "Valid names only",
			selector: &ObjectSelector{
				MatchNames: []string{"exact-bucket", "^regex-.*"},
			},
			expectErr:     false,
			expectHasLbl:  false,
			expectHasName: true,
		},
		{
			name: "Both labels and names valid",
			selector: &ObjectSelector{
				MatchLabels: map[string]string{"env": "prod"},
				MatchNames:  []string{"my-bucket"},
			},
			expectErr:     false,
			expectHasLbl:  true,
			expectHasName: true,
		},
		{
			name: "Invalid regex in MatchNames returns error",
			selector: &ObjectSelector{
				MatchNames: []string{"["},
			},
			expectErr: true,
		},
		{
			name: "Invalid label expression returns error",
			selector: &ObjectSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{
						Key:      "env",
						Operator: "InvalidOperator",
						Values:   []string{"prod"},
					},
				},
			},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := tt.selector.AsMatcher()

			if tt.expectErr {
				if err == nil {
					t.Errorf("expected an error, but got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("did not expect an error, but got: %v", err)
				return
			}

			if matcher.hasLabels != tt.expectHasLbl {
				t.Errorf("expected hasLabels=%v, got %v", tt.expectHasLbl, matcher.hasLabels)
			}
			if matcher.hasNames != tt.expectHasName {
				t.Errorf("expected hasNames=%v, got %v", tt.expectHasName, matcher.hasNames)
			}
		})
	}
}

// TestMatches verifies the Union (OR) logic for evaluating buckets.
func TestMatches(t *testing.T) {
	selector := &ObjectSelector{
		MatchLabels: map[string]string{"env": "prod"},
		MatchNames:  []string{"exact-bucket", "^regex-[0-9]+$"},
	}

	matcher, err := selector.AsMatcher()
	if err != nil {
		t.Fatalf("failed to compile valid selector for testing: %v", err)
	}

	emptyMatcher, _ := (*ObjectSelector)(nil).AsMatcher()

	tests := []struct {
		name          string
		matcher       *ObjectSelectorAsSelector
		bucketName    string
		bucketLabels  map[string]string
		expectMatches bool
	}{
		{
			name:          "Empty selector matches everything",
			matcher:       emptyMatcher,
			bucketName:    "random-bucket",
			bucketLabels:  map[string]string{"foo": "bar"},
			expectMatches: true,
		},
		{
			name:          "Matches exact name, labels don't match (OR logic)",
			matcher:       matcher,
			bucketName:    "exact-bucket",
			bucketLabels:  map[string]string{"env": "dev"},
			expectMatches: true,
		},
		{
			name:          "Matches regex name, labels don't match (OR logic)",
			matcher:       matcher,
			bucketName:    "regex-123",
			bucketLabels:  map[string]string{"env": "dev"},
			expectMatches: true,
		},
		{
			name:          "Name doesn't match, but labels match (OR logic)",
			matcher:       matcher,
			bucketName:    "unrelated-bucket-name",
			bucketLabels:  map[string]string{"env": "prod", "region": "east"},
			expectMatches: true,
		},
		{
			name:          "Both name and labels match",
			matcher:       matcher,
			bucketName:    "exact-bucket",
			bucketLabels:  map[string]string{"env": "prod"},
			expectMatches: true,
		},
		{
			name:          "Neither name nor labels match",
			matcher:       matcher,
			bucketName:    "wrong-bucket",
			bucketLabels:  map[string]string{"env": "dev"},
			expectMatches: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.matcher.Matches(tt.bucketName, tt.bucketLabels)
			if got != tt.expectMatches {
				t.Errorf("Matches() = %v, expected %v", got, tt.expectMatches)
			}
		})
	}
}

func TestToLabelSelector(t *testing.T) {
	tests := []struct {
		name     string
		selector *ObjectSelector
		expected *metav1.LabelSelector
	}{
		{
			name:     "Nil receiver returns nil",
			selector: nil,
			expected: nil,
		},
		{
			name:     "Empty struct returns nil",
			selector: &ObjectSelector{},
			expected: nil,
		},
		{
			name: "Only MatchNames returns nil (ignores names)",
			selector: &ObjectSelector{
				MatchNames: []string{"my-bucket"},
			},
			expected: nil,
		},
		{
			name: "MatchLabels populates correctly",
			selector: &ObjectSelector{
				MatchLabels: map[string]string{"env": "prod"},
			},
			expected: &metav1.LabelSelector{
				MatchLabels: map[string]string{"env": "prod"},
			},
		},
		{
			name: "MatchExpressions populates correctly",
			selector: &ObjectSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{Key: "env", Operator: metav1.LabelSelectorOpIn, Values: []string{"prod", "dev"}},
				},
			},
			expected: &metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{
					{Key: "env", Operator: metav1.LabelSelectorOpIn, Values: []string{"prod", "dev"}},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.selector.ToLabelSelector()
			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("ToLabelSelector() = %v, expected %v", got, tt.expected)
			}
		})
	}
}

func TestGetBucketLabelSelector(t *testing.T) {
	tests := []struct {
		name          string
		cluster       *CouchbaseCluster
		expectErr     bool
		testLabels    labels.Set
		expectMatches bool
	}{
		{
			name: "Nil selector defaults to Everything",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{},
			},
			testLabels:    labels.Set{"any-random-label": "true"},
			expectMatches: true,
		},
		{
			name: "Empty selector block defaults to Everything",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{},
					},
				},
			},
			testLabels:    labels.Set{"any-random-label": "true"},
			expectMatches: true,
		},
		{
			name: "Only MatchNames provided defaults to Nothing",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchNames: []string{"my-bucket"},
						},
					},
				},
			},
			testLabels:    labels.Set{"env": "prod"},
			expectMatches: false,
		},
		{
			name: "MatchLabels correctly filters",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchLabels: map[string]string{"env": "prod"},
						},
					},
				},
			},
			testLabels:    labels.Set{"env": "prod", "region": "east"},
			expectMatches: true,
		},
		{
			name: "MatchLabels correctly rejects mismatches",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchLabels: map[string]string{"env": "prod"},
						},
					},
				},
			},
			testLabels:    labels.Set{"env": "dev"},
			expectMatches: false,
		},
		{
			name: "Invalid Label Expression throws error",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchExpressions: []metav1.LabelSelectorRequirement{
								{Key: "env", Operator: "InvalidOp", Values: []string{"prod"}},
							},
						},
					},
				},
			},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sel, err := tt.cluster.GetBucketLabelSelector()

			if tt.expectErr {
				if err == nil {
					t.Errorf("expected an error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("did not expect an error, got: %v", err)
				return
			}

			// Validate the behavior of the returned selector
			matched := sel.Matches(tt.testLabels)
			if matched != tt.expectMatches {
				t.Errorf("Selector matched=%v, expected=%v for labels %v", matched, tt.expectMatches, tt.testLabels)
			}
		})
	}
}

// TestGetBucketObjectSelector verifies the cluster method successfully delegates
// to the AsMatcher compilation function.
func TestGetBucketObjectSelector(t *testing.T) {
	tests := []struct {
		name          string
		cluster       *CouchbaseCluster
		expectErr     bool
		expectHasLbl  bool
		expectHasName bool
	}{
		{
			name: "Nil selector delegates cleanly",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{},
			},
			expectErr:     false,
			expectHasLbl:  false,
			expectHasName: false,
		},
		{
			name: "Valid selector compiles",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchLabels: map[string]string{"env": "prod"},
							MatchNames:  []string{"^bucket-.*"},
						},
					},
				},
			},
			expectErr:     false,
			expectHasLbl:  true,
			expectHasName: true,
		},
		{
			name: "Invalid regex surfaces error",
			cluster: &CouchbaseCluster{
				Spec: ClusterSpec{
					Buckets: Buckets{
						Selector: &ObjectSelector{
							MatchNames: []string{"["},
						},
					},
				},
			},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matcher, err := tt.cluster.GetBucketObjectSelector()

			if tt.expectErr {
				if err == nil {
					t.Errorf("expected an error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("did not expect an error, got: %v", err)
				return
			}

			if matcher.hasLabels != tt.expectHasLbl {
				t.Errorf("expected hasLabels=%v, got %v", tt.expectHasLbl, matcher.hasLabels)
			}
			if matcher.hasNames != tt.expectHasName {
				t.Errorf("expected hasNames=%v, got %v", tt.expectHasName, matcher.hasNames)
			}
		})
	}
}

// TestIndexStorageMode checks the index storage mode a cluster resolves to.
// The deprecated spec.cluster.indexStorageSetting is not defaulted by the CRD,
// so an unset mode has to fall back to memory optimized here instead.
func TestIndexStorageMode(t *testing.T) {
	tests := []struct {
		name     string
		settings ClusterConfig
		expected CouchbaseClusterIndexStorageSetting
	}{
		{
			name:     "Nothing set falls back to memory optimized",
			settings: ClusterConfig{},
			expected: CouchbaseClusterIndexStorageSettingMemoryOptimized,
		},
		{
			name: "Deprecated field is used when set",
			settings: ClusterConfig{
				IndexStorageSetting: CouchbaseClusterIndexStorageSettingStandard,
			},
			expected: CouchbaseClusterIndexStorageSettingStandard,
		},
		{
			name: "Indexer takes precedence over the deprecated field",
			settings: ClusterConfig{
				IndexStorageSetting: CouchbaseClusterIndexStorageSettingMemoryOptimized,
				Indexer: &CouchbaseClusterIndexerSettings{
					StorageMode: CouchbaseClusterIndexStorageSettingStandard,
				},
			},
			expected: CouchbaseClusterIndexStorageSettingStandard,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := &CouchbaseCluster{
				Spec: ClusterSpec{
					ClusterSettings: tt.settings,
				},
			}

			if mode := cluster.IndexStorageMode(); mode != tt.expected {
				t.Errorf("expected storage mode %v, got %v", tt.expected, mode)
			}
		})
	}
}

func TestCouchbaseEncryptionKeyCanEncryptBucket(t *testing.T) {
	tests := []struct {
		name     string
		usage    *CouchbaseEncryptionKeyUsage
		bucket   string
		expected bool
	}{
		{
			name:     "nil usage defaults to all buckets",
			usage:    nil,
			bucket:   "travel",
			expected: true,
		},
		{
			name:     "allBuckets covers any bucket",
			usage:    &CouchbaseEncryptionKeyUsage{AllBuckets: true},
			bucket:   "travel",
			expected: true,
		},
		{
			name:     "named bucket is permitted",
			usage:    &CouchbaseEncryptionKeyUsage{Buckets: []string{"beer", "travel"}},
			bucket:   "travel",
			expected: true,
		},
		{
			name:     "unnamed bucket is not permitted",
			usage:    &CouchbaseEncryptionKeyUsage{Buckets: []string{"beer"}},
			bucket:   "travel",
			expected: false,
		},
		{
			name:     "no bucket usage at all",
			usage:    &CouchbaseEncryptionKeyUsage{Configuration: true},
			bucket:   "travel",
			expected: false,
		},
		{
			name:     "prefix is not a match",
			usage:    &CouchbaseEncryptionKeyUsage{Buckets: []string{"travel-sample"}},
			bucket:   "travel",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := &CouchbaseEncryptionKey{
				Spec: CouchbaseEncryptionKeySpec{Usage: tt.usage},
			}

			if got := key.CanEncryptBucket(tt.bucket); got != tt.expected {
				t.Errorf("CanEncryptBucket(%q) = %v, want %v", tt.bucket, got, tt.expected)
			}
		})
	}
}

// TestHasNeverRun checks a cluster only counts as never run until it has a cluster ID.
func TestHasNeverRun(t *testing.T) {
	if !(&CouchbaseCluster{}).HasNeverRun() {
		t.Errorf("expected a cluster without a cluster ID to have never run")
	}

	if (&CouchbaseCluster{Status: ClusterStatus{ClusterID: "f50608c895e226375ef4a3a6fb76229f"}}).HasNeverRun() {
		t.Errorf("expected a cluster with a cluster ID to have run")
	}

	// A cluster that has never run can always hibernate, one that has run still needs to be stable.
	if ok, reason := (&CouchbaseCluster{}).CanHibernate(); !ok {
		t.Errorf("expected a cluster that has never run to be able to hibernate, got %q", reason)
	}

	if ok, _ := (&CouchbaseCluster{Status: ClusterStatus{ClusterID: "f50608c895e226375ef4a3a6fb76229f"}}).CanHibernate(); ok {
		t.Errorf("expected a cluster that has run but isn't balanced to wait before it hibernates")
	}
}

func TestCouchbaseCredentialGetCouchbaseID(t *testing.T) {
	credential := &CouchbaseCredential{ObjectMeta: metav1.ObjectMeta{Name: "name"}}

	if got := credential.GetCouchbaseID(); got != "name" {
		t.Errorf("ID = %q, want the resource name", got)
	}

	credential.Spec.ID = "backup/aws/prod"

	if got := credential.GetCouchbaseID(); got != "backup/aws/prod" {
		t.Errorf("ID = %q, want spec.id", got)
	}
}

func TestCouchbaseCredentialFields(t *testing.T) {
	tests := []struct {
		name    string
		kind    CouchbaseCredentialType
		data    map[string]string
		want    map[string]interface{}
		wantErr bool
	}{
		{
			name: "aws",
			kind: CouchbaseCredentialTypeAWS,
			data: map[string]string{"accessKeyId": "a", "secretAccessKey": "s", "region": "r", "sessionToken": "t", "unused": "x", "endpoint": ""},
			want: map[string]interface{}{"accessKeyId": "a", "secretAccessKey": "s", "region": "r", "sessionToken": "t"},
		},
		{name: "aws missing required", kind: CouchbaseCredentialTypeAWS, data: map[string]string{"accessKeyId": "a", "region": "r"}, wantErr: true},
		{name: "aws empty required", kind: CouchbaseCredentialTypeAWS, data: map[string]string{"accessKeyId": "a", "secretAccessKey": "", "region": "r"}, wantErr: true},
		{name: "aws instance metadata", kind: CouchbaseCredentialTypeAWSInstanceMetadata, data: map[string]string{"region": "r"}, want: map[string]interface{}{"region": "r"}},
		{name: "aws instance metadata missing region", kind: CouchbaseCredentialTypeAWSInstanceMetadata, wantErr: true},
		{name: "azure shared", kind: CouchbaseCredentialTypeAzureShared, data: map[string]string{"accountName": "n", "accountKey": "k"}, want: map[string]interface{}{"accountName": "n", "accountKey": "k"}},
		{name: "azure shared missing key", kind: CouchbaseCredentialTypeAzureShared, data: map[string]string{"accountName": "n"}, wantErr: true},
		{name: "azure ad secret", kind: CouchbaseCredentialTypeAzureAD, data: map[string]string{"clientId": "c", "tenantId": "t", "clientSecret": "s"}, want: map[string]interface{}{"clientId": "c", "tenantId": "t", "clientSecret": "s"}},
		{name: "azure ad certificate", kind: CouchbaseCredentialTypeAzureAD, data: map[string]string{"clientId": "c", "tenantId": "t", "certificate": "p", "certPassword": "w"}, want: map[string]interface{}{"clientId": "c", "tenantId": "t", "certificate": "p", "certPassword": "w"}},
		{name: "azure ad neither", kind: CouchbaseCredentialTypeAzureAD, data: map[string]string{"clientId": "c", "tenantId": "t"}, wantErr: true},
		{name: "azure ad both", kind: CouchbaseCredentialTypeAzureAD, data: map[string]string{"clientId": "c", "tenantId": "t", "clientSecret": "s", "certificate": "p"}, wantErr: true},
		{name: "azure sas", kind: CouchbaseCredentialTypeAzureSAS, data: map[string]string{"accountName": "n", "sharedAccessSignature": "s"}, want: map[string]interface{}{"accountName": "n", "sharedAccessSignature": "s"}},
		{name: "azure sas missing signature", kind: CouchbaseCredentialTypeAzureSAS, data: map[string]string{"accountName": "n"}, wantErr: true},
		{name: "azure managed without a secret", kind: CouchbaseCredentialTypeAzureManaged, want: map[string]interface{}{}},
		{name: "azure managed", kind: CouchbaseCredentialTypeAzureManaged, data: map[string]string{"managedIdentityId": "m"}, want: map[string]interface{}{"managedIdentityId": "m"}},
		{name: "gcp service account", kind: CouchbaseCredentialTypeGCP, data: map[string]string{"jsonCredentials": "{}", "region": "r"}, want: map[string]interface{}{"jsonCredentials": "{}", "region": "r"}},
		{name: "gcp hmac", kind: CouchbaseCredentialTypeGCP, data: map[string]string{"accessKeyId": "a", "secretAccessKey": "s"}, want: map[string]interface{}{"accessKeyId": "a", "secretAccessKey": "s"}},
		{name: "gcp neither", kind: CouchbaseCredentialTypeGCP, wantErr: true},
		{name: "gcp both", kind: CouchbaseCredentialTypeGCP, data: map[string]string{"jsonCredentials": "{}", "accessKeyId": "a"}, wantErr: true},
		{name: "gcp half hmac", kind: CouchbaseCredentialTypeGCP, data: map[string]string{"accessKeyId": "a"}, wantErr: true},
		{name: "gcp adc", kind: CouchbaseCredentialTypeGCPADC, data: map[string]string{"unused": "x"}, want: map[string]interface{}{}},
		{name: "http basic", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "basic", "username": "u", "password": "p"}, want: map[string]interface{}{"authScheme": "basic", "username": "u", "password": "p"}},
		{name: "http basic missing password", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "basic", "username": "u"}, wantErr: true},
		{name: "http bearer", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "bearer", "token": "t", "skipVerify": "true"}, want: map[string]interface{}{"authScheme": "bearer", "token": "t", "skipVerify": true}},
		{name: "http bearer missing token", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "bearer"}, wantErr: true},
		{name: "http mtls", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "mtls", "certificate": "c", "privateKey": "k", "skipVerify": "false"}, want: map[string]interface{}{"authScheme": "mtls", "certificate": "c", "privateKey": "k", "skipVerify": false}},
		{name: "http mtls missing key", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "mtls", "certificate": "c"}, wantErr: true},
		{name: "http unknown scheme", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "digest"}, wantErr: true},
		{name: "http bad skipVerify", kind: CouchbaseCredentialTypeHTTP, data: map[string]string{"authScheme": "bearer", "token": "t", "skipVerify": "yes"}, wantErr: true},
		{name: "couchbase", kind: CouchbaseCredentialTypeCouchbase, data: map[string]string{"encryptionType": "full", "username": "u", "password": "p"}, want: map[string]interface{}{"encryptionType": "full", "username": "u", "password": "p"}},
		{name: "couchbase unknown encryption", kind: CouchbaseCredentialTypeCouchbase, data: map[string]string{"encryptionType": "some"}, wantErr: true},
		{name: "couchbase missing encryption", kind: CouchbaseCredentialTypeCouchbase, data: map[string]string{"username": "u"}, wantErr: true},
		{name: "unknown type", kind: "other", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := map[string][]byte{}
			for key, value := range test.data {
				data[key] = []byte(value)
			}

			credential := &CouchbaseCredential{Spec: CouchbaseCredentialSpec{Type: test.kind}}

			got, err := credential.Fields(data)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}

			if !test.wantErr && !reflect.DeepEqual(got, test.want) {
				t.Errorf("fields = %v, want %v", got, test.want)
			}
		})
	}
}
