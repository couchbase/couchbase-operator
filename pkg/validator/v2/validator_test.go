/*
Copyright 2024-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package v2

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	couchbasefake "github.com/couchbase/couchbase-operator/pkg/generated/clientset/versioned/fake"
	"github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	util_x509 "github.com/couchbase/couchbase-operator/pkg/util/x509"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	discoveryfake "k8s.io/client-go/discovery/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"testing"
)

func TestCheckChangeConstraintsMigration(t *testing.T) {
	testcases := []struct {
		name                 string
		currentMigrationSpec *couchbasev2.ClusterAssimilationSpec
		updatedMigrationSpec *couchbasev2.ClusterAssimilationSpec
		migratingCondition   v1.ConditionStatus
		expectedErr          string
	}{
		{
			name:                 "reject adding migration to existing cluster",
			currentMigrationSpec: nil,
			updatedMigrationSpec: &couchbasev2.ClusterAssimilationSpec{},
			migratingCondition:   v1.ConditionFalse,
			expectedErr:          "spec.migration cannot be added to a pre-existing cluster",
		},
		{
			name:                 "reject removing migration field during migration",
			currentMigrationSpec: &couchbasev2.ClusterAssimilationSpec{},
			updatedMigrationSpec: nil,
			migratingCondition:   v1.ConditionTrue,
			expectedErr:          "spec.migration cannot be removed during migration",
		},
		{
			name: "reject changing host name during migration",
			currentMigrationSpec: &couchbasev2.ClusterAssimilationSpec{
				UnmanagedClusterHost: "some.host.name",
			},
			updatedMigrationSpec: &couchbasev2.ClusterAssimilationSpec{
				UnmanagedClusterHost: "different.host.name",
			},
			migratingCondition: v1.ConditionTrue,
			expectedErr:        "spec.migration.unmanagedClusterHost cannot be changed during migration",
		},
		{
			name: "allow increasing numUnmanagedNodes during migration",
			currentMigrationSpec: &couchbasev2.ClusterAssimilationSpec{
				UnmanagedClusterHost: "some.host.name",
				NumUnmanagedNodes:    2,
			},
			updatedMigrationSpec: &couchbasev2.ClusterAssimilationSpec{
				UnmanagedClusterHost: "some.host.name",
				NumUnmanagedNodes:    4,
			},
			migratingCondition: v1.ConditionTrue,
			expectedErr:        "",
		},
	}

	for _, testcase := range testcases {
		status := couchbasev2.ClusterStatus{Conditions: []couchbasev2.ClusterCondition{{Status: testcase.migratingCondition, Type: couchbasev2.ClusterConditionMigrating}}}

		currentCluster := &couchbasev2.CouchbaseCluster{
			Spec: couchbasev2.ClusterSpec{Migration: testcase.currentMigrationSpec,
				Image: "couchbase/server:7.6.2"},
			Status: status,
		}

		updatedCluster := &couchbasev2.CouchbaseCluster{
			Spec: couchbasev2.ClusterSpec{Migration: testcase.updatedMigrationSpec,
				Image: "couchbase/server:7.6.2"},
		}

		err := checkChangeConstraintsMigration(nil, currentCluster, updatedCluster)

		if (err == nil && testcase.expectedErr != "") || (err != nil && (testcase.expectedErr == "" || err.Error() != testcase.expectedErr)) {
			t.Errorf("test %s failed, expected error %s, got %s", testcase.name, testcase.expectedErr, err)
		}
	}
}

func TestCheckForVersionChange(t *testing.T) {
	testcases := []struct {
		name           string
		currentVersion string
		updatedVersion string
		expectedChange bool
		expectedError  string
	}{
		{
			name:           "has version downgrade",
			currentVersion: "couchbase/server:7.6.2",
			updatedVersion: "couchbase/server:7.6.1",
			expectedChange: true,
			expectedError:  "",
		},
		{
			name:           "has version upgrade",
			currentVersion: "couchbase/server:7.6.0",
			updatedVersion: "couchbase/server:7.6.2",
			expectedChange: true,
			expectedError:  "",
		},
		{
			name:           "no version change",
			currentVersion: "couchbase/server:7.6.2",
			updatedVersion: "couchbase/server:7.6.2",
			expectedChange: false,
			expectedError:  "",
		},
		{
			name:           "invalid version string",
			currentVersion: "couchbase/server:7.6.2",
			updatedVersion: "couchbase/server",
			expectedChange: false,
			expectedError:  "version error: invalid image string couchbase/server",
		},
	}

	for _, testcase := range testcases {
		res, err := checkForVersionChange(
			&couchbasev2.CouchbaseCluster{Spec: couchbasev2.ClusterSpec{Image: testcase.currentVersion}},
			&couchbasev2.CouchbaseCluster{Spec: couchbasev2.ClusterSpec{Image: testcase.updatedVersion}})
		if res != testcase.expectedChange || (err == nil && testcase.expectedError != "") || (err != nil && (testcase.expectedError == "" || err.Error() != testcase.expectedError)) {
			t.Errorf("%s failed, expected check to return %t with error %s, got %t with error %s", testcase.name, testcase.expectedChange, testcase.expectedError, res, err)
		}
	}
}

func TestValidateEncryptionKeyCircularDependencies(t *testing.T) {
	testcases := []struct {
		name          string
		keyMap        map[string]*couchbasev2.CouchbaseEncryptionKey
		expectedError string
		shouldFail    bool
	}{
		{
			name: "no dependencies - should pass",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated},
			}),
			shouldFail: false,
		},
		{
			name: "linear chain - should pass",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-b"},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-c"},
				{name: "key-c", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated},
			}),
			shouldFail: false,
		},
		{
			name: "simple cycle A->B->A - should fail",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-b"},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-a"},
			}),
			expectedError: "circular dependency detected in encryption keys",
			shouldFail:    true,
		},
		{
			name: "self-reference - should fail",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-a"},
			}),
			expectedError: "circular dependency detected in encryption keys",
			shouldFail:    true,
		},
		{
			name: "complex cycle A->B->C->A - should fail",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-b"},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-c"},
				{name: "key-c", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-a"},
			}),
			expectedError: "circular dependency detected in encryption keys:",
			shouldFail:    true,
		},
		{
			name: "multiple separate cycles - should fail",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-b"},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-a"},
				{name: "key-c", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-d"},
				{name: "key-d", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-c"},
			}),
			expectedError: "circular dependency detected in encryption keys:",
			shouldFail:    true,
		},
		{
			name: "mixed auto-generated and AWS keys - should pass",
			keyMap: createKeyMap([]keySpec{
				{name: "key-a", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated, encryptWith: "key-b"},
				{name: "key-b", keyType: couchbasev2.CouchbaseEncryptionKeyTypeAWS}, // Non-auto-generated keys don't participate in dependency checks
			}),
			shouldFail: false,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			err := validateEncryptionKeyCircularDependencies(testcase.keyMap)

			if testcase.shouldFail {
				if err == nil {
					t.Errorf("expected validation to fail but it passed")
					return
				}
				if testcase.expectedError != "" && !strings.Contains(err.Error(), testcase.expectedError) {
					t.Errorf("expected error to contain '%s', got '%s'", testcase.expectedError, err.Error())
				}
			} else if err != nil {
				t.Errorf("expected validation to pass but got error: %s", err.Error())
			}
		})
	}
}

func TestCheckConstraintLoggingSidecarTLS(t *testing.T) {
	testcases := []struct {
		name        string
		clusterSpec *couchbasev2.CouchbaseCluster
		expectedErr string
	}{
		{
			name: "should allow valid TLS configuration with secrets",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{
						Server: &couchbasev2.CouchbaseClusterLoggingConfigurationSpec{
							Enabled: true,
							Sidecar: &couchbasev2.LogShipperSidecarSpec{
								TLS: &couchbasev2.LogShipperSidecarTLSSpec{
									MountPath:   "/fluent-bit/certs/",
									SecretNames: []string{"fluent-bit-ca", "fluent-bit-client-cert"},
								},
							},
						},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "should reject TLS configuration without secret names",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{
						Server: &couchbasev2.CouchbaseClusterLoggingConfigurationSpec{
							Enabled: true,
							Sidecar: &couchbasev2.LogShipperSidecarSpec{
								TLS: &couchbasev2.LogShipperSidecarTLSSpec{
									MountPath:   "/fluent-bit/certs/",
									SecretNames: []string{},
								},
							},
						},
					},
				},
			},
			expectedErr: "spec.logging.server.sidecar.tls.secretNames must contain at least one secret when TLS is configured",
		},
		{
			name: "should reject TLS configuration with empty mount path",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{
						Server: &couchbasev2.CouchbaseClusterLoggingConfigurationSpec{
							Enabled: true,
							Sidecar: &couchbasev2.LogShipperSidecarSpec{
								TLS: &couchbasev2.LogShipperSidecarTLSSpec{
									MountPath:   "",
									SecretNames: []string{"fluent-bit-ca"},
								},
							},
						},
					},
				},
			},
			expectedErr: "spec.logging.server.sidecar.tls.mountPath cannot be empty when TLS is configured",
		},
		{
			name: "should allow if server logging is disabled even if TLS is configured incorrrectly",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{
						Server: &couchbasev2.CouchbaseClusterLoggingConfigurationSpec{
							Enabled: false,
							Sidecar: &couchbasev2.LogShipperSidecarSpec{
								TLS: &couchbasev2.LogShipperSidecarTLSSpec{
									MountPath:   "",
									SecretNames: []string{"fluent-bit-ca"},
								},
							},
						},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "should allow if logging sidecar TLS is nil",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{
						Server: &couchbasev2.CouchbaseClusterLoggingConfigurationSpec{
							Sidecar: &couchbasev2.LogShipperSidecarSpec{},
						},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "should allow if logging server is nil",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Logging: couchbasev2.CouchbaseClusterLoggingSpec{},
				},
			},
			expectedErr: "",
		},
		{
			name: "should allow if logging is nil",
			clusterSpec: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{},
			},
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			err := checkConstraintLoggingSidecarTLS(nil, testcase.clusterSpec)

			if (err == nil && testcase.expectedErr != "") || (err != nil && err.Error() != testcase.expectedErr) {
				t.Errorf("test %s failed, expected error %s, got %s", testcase.name, testcase.expectedErr, err)
			}
		})
	}
}

// keySpec is a helper struct for creating test encryption keys.
type keySpec struct {
	name        string
	keyType     couchbasev2.CouchbaseEncryptionKeyType
	encryptWith string
}

// createKeyMap creates a map of encryption keys for testing.
func createKeyMap(specs []keySpec) map[string]*couchbasev2.CouchbaseEncryptionKey {
	keyMap := make(map[string]*couchbasev2.CouchbaseEncryptionKey)

	for _, spec := range specs {
		key := &couchbasev2.CouchbaseEncryptionKey{
			ObjectMeta: metav1.ObjectMeta{
				Name: spec.name,
			},
			Spec: couchbasev2.CouchbaseEncryptionKeySpec{
				KeyType: spec.keyType,
			},
		}

		if spec.keyType == couchbasev2.CouchbaseEncryptionKeyTypeAutoGenerated {
			key.Spec.AutoGenerated = &couchbasev2.CouchbaseEncryptionKeyAutoGenerated{}
			if spec.encryptWith != "" {
				key.Spec.AutoGenerated.EncryptWithKey = spec.encryptWith
			}
		}

		keyMap[spec.name] = key
	}

	return keyMap
}

func TestValidateAWSKeyARN(t *testing.T) {
	testcases := []struct {
		keyARN string
		valid  bool
	}{
		{
			keyARN: "arn:aws:kms:us-west-2:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab",
			valid:  true,
		},
		{
			keyARN: "arn:aws:kms:eu-west-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
			valid:  true,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:111122223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  true,
		},
		{
			keyARN: "arnald:aws:kms:us-west-2:111122223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aWS:kms:us-west-2:111122223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:iam:us-west-2:111122223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:11112 2223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:1112223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:11112223333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:1111222233333:key/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:111122223333:app/mrk-1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:111122223333:key/mrk-1234abcd12ab34cd 56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:111122223333:key/mrk/1234abcd12ab34cd56ef1234567890ab",
			valid:  false,
		},
		{
			keyARN: "arn:aws:kms:us-west-2:111122223333:key/mrk-1234abcd12ab34cd56ef1234567890ab!",
			valid:  false,
		},
		{
			keyARN: "",
			valid:  false,
		},
	}

	for _, testcase := range testcases {
		err := validateAWSKeyARN(testcase.keyARN)
		if testcase.valid && err != nil {
			t.Errorf("expected validation to pass but got error: %s", err)
		}

		if !testcase.valid && err == nil {
			t.Errorf("expected validation to fail but it passed")
		}
	}
}

func TestIsFullyUpgraded(t *testing.T) {
	testcases := []struct {
		name           string
		specImage      string
		statusVersion  string
		mixedMode      v1.ConditionStatus
		expectedResult bool
	}{
		{
			name:           "fully upgraded - spec matches status, no mixed mode",
			specImage:      "couchbase/server:7.6.7",
			statusVersion:  "7.6.7",
			mixedMode:      v1.ConditionFalse,
			expectedResult: true,
		},
		{
			name:           "not fully upgraded - spec doesn't match status",
			specImage:      "couchbase/server:8.0.0",
			statusVersion:  "7.6.7",
			mixedMode:      v1.ConditionFalse,
			expectedResult: false,
		},
		{
			name:           "not fully upgraded - in mixed mode",
			specImage:      "couchbase/server:7.6.7",
			statusVersion:  "7.6.7",
			mixedMode:      v1.ConditionTrue,
			expectedResult: false,
		},
		{
			name:           "not fully upgraded - spec matches status but in mixed mode",
			specImage:      "couchbase/server:8.0.0",
			statusVersion:  "8.0.0",
			mixedMode:      v1.ConditionTrue,
			expectedResult: false,
		},
		{
			name:           "unknown cluster version - trust the user",
			specImage:      "couchbase/server@sha256:8485d9a4f6a9f288e0b1bac2c89383387f1091cf3b53c22f667748e2b4c5dd33",
			statusVersion:  "8.0.0",
			mixedMode:      v1.ConditionFalse,
			expectedResult: true,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Image: tc.specImage,
				},
				Status: couchbasev2.ClusterStatus{
					CurrentVersion: tc.statusVersion,
				},
			}

			// Set mixed mode condition if needed
			if tc.mixedMode != "" {
				cluster.Status.Conditions = []couchbasev2.ClusterCondition{
					{
						Type:   couchbasev2.ClusterConditionMixedMode,
						Status: tc.mixedMode,
					},
				}
			}

			result, err := isFullyUpgraded(cluster)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if result != tc.expectedResult {
				t.Errorf("expected %v, got %v", tc.expectedResult, result)
			}
		})
	}
}

func TestCheckConstraintAutoFailoverOnDataDiskNonResponsiveness(t *testing.T) {
	testcases := []struct {
		name        string
		image       string
		enabled     bool
		expectedErr string
	}{
		{
			name:        "should allow disk non-responsiveness on 8.0.0+",
			image:       "couchbase/server:8.0.0",
			enabled:     true,
			expectedErr: "",
		},
		{
			name:        "should allow disk non-responsiveness disabled on any version",
			image:       "couchbase/server:7.6.0",
			enabled:     false,
			expectedErr: "",
		},
		{
			name:        "should reject disk non-responsiveness on 7.6.0",
			image:       "couchbase/server:7.6.0",
			enabled:     true,
			expectedErr: "annotation cao.couchbase.com/autoFailoverOnDataDiskNonResponsiveness is not supported in Couchbase Server versions lower than 8.0.0",
		},
		{
			name:        "should reject disk non-responsiveness on 7.2.0",
			image:       "couchbase/server:7.2.0",
			enabled:     true,
			expectedErr: "annotation cao.couchbase.com/autoFailoverOnDataDiskNonResponsiveness is not supported in Couchbase Server versions lower than 8.0.0",
		},
		{
			name:        "should allow on 8.0.1+",
			image:       "couchbase/server:8.0.1",
			enabled:     true,
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Image: testcase.image,
					ClusterSettings: couchbasev2.ClusterConfig{
						AutoFailoverOnDataDiskNonResponsiveness: testcase.enabled,
					},
				},
			}

			err := checkConstraintAutoFailoverOnDataDiskNonResponsiveness(nil, cluster)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error but got: %s", err.Error())
				}
			} else {
				if err == nil {
					t.Errorf("expected error containing '%s' but got none", testcase.expectedErr)
				} else if !strings.Contains(err.Error(), testcase.expectedErr) {
					t.Errorf("expected error containing '%s' but got '%s'", testcase.expectedErr, err.Error())
				}
			}
		})
	}
}

func TestCheckConstraintAutoFailoverOnDataDiskNonResponsivenessTimePeriod(t *testing.T) {
	testcases := []struct {
		name        string
		enabled     bool
		timePeriod  *metav1.Duration
		expectedErr string
	}{
		{
			name:        "should allow 5 seconds (minimum)",
			enabled:     true,
			timePeriod:  &metav1.Duration{Duration: 5 * 1e9},
			expectedErr: "",
		},
		{
			name:        "should allow 120 seconds",
			enabled:     true,
			timePeriod:  &metav1.Duration{Duration: 120 * 1e9},
			expectedErr: "",
		},
		{
			name:        "should allow 3600 seconds (maximum)",
			enabled:     true,
			timePeriod:  &metav1.Duration{Duration: 3600 * 1e9},
			expectedErr: "",
		},
		{
			name:        "should reject 4 seconds (below minimum)",
			enabled:     true,
			timePeriod:  &metav1.Duration{Duration: 4 * 1e9},
			expectedErr: "annotation cao.couchbase.com/autoFailoverOnDataDiskNonResponsivenessTimePeriod in body should be greater than or equal to 5s",
		},
		{
			name:        "should reject 3601 seconds (above maximum)",
			enabled:     true,
			timePeriod:  &metav1.Duration{Duration: 3601 * 1e9},
			expectedErr: "annotation cao.couchbase.com/autoFailoverOnDataDiskNonResponsivenessTimePeriod in body should be less than or equal to 3600s",
		},
		{
			name:        "should reject nil when enabled",
			enabled:     true,
			timePeriod:  nil,
			expectedErr: "annotation cao.couchbase.com/autoFailoverOnDataDiskNonResponsivenessTimePeriod in body is required",
		},
		{
			name:        "should skip validation when feature is disabled",
			enabled:     false,
			timePeriod:  nil,
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					ClusterSettings: couchbasev2.ClusterConfig{
						AutoFailoverOnDataDiskNonResponsiveness:           testcase.enabled,
						AutoFailoverOnDataDiskNonResponsivenessTimePeriod: testcase.timePeriod,
					},
				},
			}

			err := checkConstraintAutoFailoverOnDataDiskNonResponsivenessTimePeriod(nil, cluster)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error but got: %s", err.Error())
				}
			} else {
				if err == nil {
					t.Errorf("expected error containing '%s' but got none", testcase.expectedErr)
				} else if !strings.Contains(err.Error(), testcase.expectedErr) {
					t.Errorf("expected error containing '%s' but got '%s'", testcase.expectedErr, err.Error())
				}
			}
		})
	}
}

func TestCheckConstraintBackupNameLength(t *testing.T) {
	testcases := []struct {
		name        string
		backupName  string
		strategy    couchbasev2.Strategy
		expectedErr string
	}{
		{
			name:       "short name with full_incremental is valid",
			backupName: "my-backup",
			strategy:   couchbasev2.FullIncremental,
		},
		{
			name:       "name at max 44 chars for logs collector is valid with immediate strategy",
			backupName: strings.Repeat("a", 44),
			strategy:   couchbasev2.ImmediateFull,
		},
		{
			name:        "name exceeding 44 chars fails logs collector limit",
			backupName:  strings.Repeat("a", 45),
			strategy:    couchbasev2.FullIncremental,
			expectedErr: "collect-logs job name would exceed 63 characters",
		},
		{
			name:       "name at max 40 chars with full_incremental is valid",
			backupName: strings.Repeat("b", 40),
			strategy:   couchbasev2.FullIncremental,
		},
		{
			name:        "name exceeding cronjob limit with full_incremental",
			backupName:  strings.Repeat("b", 41),
			strategy:    couchbasev2.FullIncremental,
			expectedErr: "CronJob suffix '-incremental' would exceed limit",
		},
		{
			name:       "name at max 40 chars with periodic_merge is valid",
			backupName: strings.Repeat("c", 40),
			strategy:   couchbasev2.PeriodicMerge,
		},
		{
			name:        "name exceeding cronjob limit with periodic_merge",
			backupName:  strings.Repeat("c", 41),
			strategy:    couchbasev2.PeriodicMerge,
			expectedErr: "CronJob suffix '-incremental' would exceed limit",
		},
		{
			name:       "name at max 47 chars with full_only is valid",
			backupName: strings.Repeat("d", 44),
			strategy:   couchbasev2.FullOnly,
		},
		{
			name:        "name exceeding logs collector limit with full_only",
			backupName:  strings.Repeat("d", 45),
			strategy:    couchbasev2.FullOnly,
			expectedErr: "collect-logs job name would exceed 63 characters",
		},
		{
			name:       "long name with immediate_full strategy only checks logs limit",
			backupName: strings.Repeat("e", 44),
			strategy:   couchbasev2.ImmediateFull,
		},
		{
			name:        "name exceeding logs limit with immediate_full strategy",
			backupName:  strings.Repeat("e", 45),
			strategy:    couchbasev2.ImmediateFull,
			expectedErr: "collect-logs job name would exceed 63 characters",
		},
		{
			name:       "immediate_incremental at logs limit is valid",
			backupName: strings.Repeat("f", 44),
			strategy:   couchbasev2.ImmediateIncremental,
		},
		{
			name:        "immediate_incremental over logs limit",
			backupName:  strings.Repeat("f", 45),
			strategy:    couchbasev2.ImmediateIncremental,
			expectedErr: "collect-logs job name would exceed 63 characters",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			backup := &couchbasev2.CouchbaseBackup{
				ObjectMeta: metav1.ObjectMeta{Name: testcase.backupName},
				Spec: couchbasev2.CouchbaseBackupSpec{
					Strategy: testcase.strategy,
				},
			}

			err := checkConstraintBackupNameLength(backup)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error but got: %s", err.Error())
				}
			} else {
				if err == nil {
					t.Errorf("expected error containing %q but got none", testcase.expectedErr)
				} else if !strings.Contains(err.Error(), testcase.expectedErr) {
					t.Errorf("expected error containing %q but got %q", testcase.expectedErr, err.Error())
				}
			}
		})
	}
}

func TestCheckConstraintRestoreNameLength(t *testing.T) {
	testcases := []struct {
		name        string
		restoreName string
		expectedErr string
	}{
		{
			name:        "short restore name is valid",
			restoreName: "my-restore",
		},
		{
			name:        "restore name at 63 chars is valid",
			restoreName: strings.Repeat("a", 63),
		},
		{
			name:        "restore name at 64 chars exceeds label limit",
			restoreName: strings.Repeat("a", 64),
			expectedErr: "cannot be longer than 63 characters",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			restore := &couchbasev2.CouchbaseBackupRestore{
				ObjectMeta: metav1.ObjectMeta{Name: testcase.restoreName},
			}

			err := checkConstraintRestoreNameLength(nil, restore)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error but got: %s", err.Error())
				}
			} else {
				if err == nil {
					t.Errorf("expected error containing %q but got none", testcase.expectedErr)
				} else if !strings.Contains(err.Error(), testcase.expectedErr) {
					t.Errorf("expected error containing %q but got %q", testcase.expectedErr, err.Error())
				}
			}
		})
	}
}

func TestCheckConstraintServerGroupsLabelOverride(t *testing.T) {
	testcases := []struct {
		name        string
		annotation  string
		expectedErr string
	}{
		{
			name:        "no annotation is valid",
			annotation:  "",
			expectedErr: "",
		},
		{
			name:        "standard zone label is valid",
			annotation:  "topology.kubernetes.io/zone",
			expectedErr: "",
		},
		{
			name:        "EKS nodegroup label is valid",
			annotation:  "eks.amazonaws.com/nodegroup",
			expectedErr: "",
		},
		{
			name:        "simple label key is valid",
			annotation:  "rack",
			expectedErr: "",
		},
		{
			name:        "label key with space is invalid",
			annotation:  "eks.amazonaws.com/node group",
			expectedErr: "not a valid Kubernetes label key",
		},
		{
			name:        "empty annotation value is treated as absent",
			annotation:  "",
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			// The check reads the populated spec field (annotations.Populate runs before it in the
			// real path); set it directly here.
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{ServerGroupsLabelOverride: testcase.annotation},
			}

			err := checkConstraintServerGroupsLabelOverride(nil, cluster)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error but got: %s", err.Error())
				}
			} else {
				if err == nil {
					t.Errorf("expected error containing %q but got none", testcase.expectedErr)
				} else if !strings.Contains(err.Error(), testcase.expectedErr) {
					t.Errorf("expected error containing %q but got %q", testcase.expectedErr, err.Error())
				}
			}
		})
	}
}

func TestCheckConstraintServerGroupsLabelOverrideTopologies(t *testing.T) {
	zone := func(az string) *couchbasev2.PodTemplate {
		return &couchbasev2.PodTemplate{Spec: v1.PodSpec{NodeSelector: map[string]string{"topology.kubernetes.io/zone": az}}}
	}

	testcases := []struct {
		name        string
		cluster     *couchbasev2.CouchbaseCluster
		expectedErr string
	}{
		{
			name: "override but a class declares no zone → rejected",
			cluster: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					ServerGroups: []string{"pg1", "pg2", "pg3"},
					Servers:      []couchbasev2.ServerConfig{{Name: "data"}},
				},
			},
			expectedErr: "must set the",
		},
		{
			name: "single AZ: every class declares the same zone + global serverGroups",
			cluster: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					ServerGroups: []string{"pg1", "pg2", "pg3"},
					Servers: []couchbasev2.ServerConfig{
						{Name: "data", Pod: zone("us-east-1a")},
						{Name: "query", Pod: zone("us-east-1a")},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "multi-AZ: per-class zone + per-class serverGroups",
			cluster: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Servers: []couchbasev2.ServerConfig{
						{Name: "data-a", ServerGroups: []string{"a1", "a2"}, Pod: zone("az-a")},
						{Name: "data-b", ServerGroups: []string{"b1", "b2"}, Pod: zone("az-b")},
					},
				},
			},
			expectedErr: "",
		},
		{
			name: "multi-AZ: a class missing its zone → rejected",
			cluster: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Servers: []couchbasev2.ServerConfig{
						{Name: "data-a", ServerGroups: []string{"a1"}, Pod: zone("az-a")},
						{Name: "data-b", ServerGroups: []string{"b1"}},
					},
				},
			},
			expectedErr: "must set the",
		},
		{
			name: "global serverGroups with a per-class zone is allowed",
			cluster: &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					ServerGroups: []string{"pg1", "pg2"},
					Servers:      []couchbasev2.ServerConfig{{Name: "data", Pod: zone("az-a")}},
				},
			},
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			// The check reads the populated spec field (annotations.Populate maps the
			// serverGroupsLabelOverride annotation here in the real path); set it directly.
			testcase.cluster.Spec.ServerGroupsLabelOverride = "eks.amazonaws.com/nodegroup"

			err := checkConstraintServerGroupsLabelOverride(nil, testcase.cluster)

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

// TestCheckBucketThrottleSettings checks the per bucket KV rate limiting validation, a bucket's
// reserved throughput must never be greater than its hard limit, otherwise the bucket would be
// guaranteed more than it is ever allowed to use. This validation runs on the raw CR values
// before any defaulting (the 0 / max-uint64 defaults are applied later, during reconcile, not
// here), so an omitted field is nil at this point and there is nothing to compare, so no error
// is expected.
func TestCheckBucketThrottleSettings(t *testing.T) {
	// The throttle fields are pointers so that nil can mean "the user did not set this". int64Ptr
	// is a small helper to build those pointers inline in the test cases below.
	int64Ptr := func(v int64) *int64 { return &v }

	testcases := []struct {
		name        string
		reserved    *int64
		hardLimit   *int64
		expectedErr string
	}{
		{
			name:        "reserved below hard limit is allowed",
			reserved:    int64Ptr(3000),
			hardLimit:   int64Ptr(6000),
			expectedErr: "",
		},
		{
			name:        "reserved equal to hard limit is allowed",
			reserved:    int64Ptr(6000),
			hardLimit:   int64Ptr(6000),
			expectedErr: "",
		},
		{
			name:        "reserved above hard limit is rejected",
			reserved:    int64Ptr(7000),
			hardLimit:   int64Ptr(6000),
			expectedErr: "spec.throttleReserved (7000) must be less than or equal to spec.throttleHardLimit (6000)",
		},
		{
			name:        "only reserved set is allowed",
			reserved:    int64Ptr(3000),
			hardLimit:   nil,
			expectedErr: "",
		},
		{
			name:        "only hard limit set is allowed",
			reserved:    nil,
			hardLimit:   int64Ptr(6000),
			expectedErr: "",
		},
		{
			name:        "neither set is allowed",
			reserved:    nil,
			hardLimit:   nil,
			expectedErr: "",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			err := checkBucketThrottleSettings(testcase.reserved, testcase.hardLimit)

			// An empty expectedErr means we expect success, otherwise the returned error must
			// contain the expected message.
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

// TestCheckConstraintsReplicationMissingBucket covers the admission behaviour of a
// CouchbaseReplication whose source bucket resource does not exist yet. Such a
// replication must be admitted with a warning so that it can be applied before, or
// alongside, the bucket it references, a bucket that does exist but cannot be
// replicated remains a hard failure.
func TestCheckConstraintsReplicationMissingBucket(t *testing.T) {
	const (
		namespace  = "default"
		bucketName = "source"
	)

	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster",
			Namespace: namespace,
		},
		Spec: couchbasev2.ClusterSpec{
			Buckets: couchbasev2.Buckets{
				Managed: true,
			},
			XDCR: couchbasev2.XDCR{
				Managed: true,
				RemoteClusters: []couchbasev2.RemoteCluster{
					{
						Name:     "remote",
						Hostname: "remote.example.com",
					},
				},
			},
		},
	}

	replication := &couchbasev2.CouchbaseReplication{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "replication",
			Namespace: namespace,
		},
		Spec: couchbasev2.CouchbaseReplicationSpec{
			Bucket:       bucketName,
			RemoteBucket: bucketName,
		},
	}

	couchbaseBucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bucketName,
			Namespace: namespace,
		},
	}

	memcachedBucket := &couchbasev2.CouchbaseMemcachedBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:      bucketName,
			Namespace: namespace,
		},
	}

	testcases := []struct {
		name            string
		bucket          runtime.Object
		expectedErr     string
		expectedWarning string
	}{
		{
			name:            "missing bucket resource is admitted with a warning",
			bucket:          nil,
			expectedWarning: "bucket source referenced by spec.bucket does not exist",
		},
		{
			name:   "existing bucket resource is admitted without a warning",
			bucket: couchbaseBucket,
		},
		{
			name:        "memcached bucket remains a hard failure",
			bucket:      memcachedBucket,
			expectedErr: "memcached bucket source cannot be replicated",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			objects := []runtime.Object{cluster, replication}
			if testcase.bucket != nil {
				objects = append(objects, testcase.bucket)
			}

			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(objects...), nil)

			warnings, err := CheckConstraintsReplication(v, replication.DeepCopy())

			switch {
			case testcase.expectedErr == "" && err != nil:
				t.Errorf("expected no error but got: %s", err.Error())
			case testcase.expectedErr != "" && err == nil:
				t.Errorf("expected error containing %q but got none", testcase.expectedErr)
			case testcase.expectedErr != "" && !strings.Contains(err.Error(), testcase.expectedErr):
				t.Errorf("expected error containing %q but got %q", testcase.expectedErr, err.Error())
			}

			joinedWarnings := strings.Join(warnings, "; ")

			switch {
			case testcase.expectedWarning == "" && len(warnings) != 0:
				t.Errorf("expected no warnings but got: %s", joinedWarnings)
			case testcase.expectedWarning != "" && !strings.Contains(joinedWarnings, testcase.expectedWarning):
				t.Errorf("expected warning containing %q but got %q", testcase.expectedWarning, joinedWarnings)
			}
		})
	}
}

// TestCheckConstraintsBucketMemoryQuotaWarning covers the three bucket kinds that
// share the data service memory quota. Over-subscribing it used to be a rejection;
// it is now a warning, because the Operator holds the offending buckets instead.
func TestCheckConstraintsBucketMemoryQuotaWarning(t *testing.T) {
	const namespace = "default"

	newCluster := func() *couchbasev2.CouchbaseCluster {
		return &couchbasev2.CouchbaseCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace},
			Spec: couchbasev2.ClusterSpec{
				Image:   "couchbase/server:7.6.2",
				Buckets: couchbasev2.Buckets{Managed: true},
				ClusterSettings: couchbasev2.ClusterConfig{
					DataServiceMemQuota: k8sutil.NewResourceQuantityMi(1024),
				},
			},
		}
	}

	// A bucket asking for more than the whole quota on its own, so the verdict
	// does not depend on what else happens to be in the namespace.
	couchbaseBucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "big", Namespace: namespace},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota: k8sutil.NewResourceQuantityMi(2048),
		},
	}

	ephemeralBucket := &couchbasev2.CouchbaseEphemeralBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "big-ephemeral", Namespace: namespace},
		Spec: couchbasev2.CouchbaseEphemeralBucketSpec{
			MemoryQuota: k8sutil.NewResourceQuantityMi(2048),
		},
	}

	memcachedBucket := &couchbasev2.CouchbaseMemcachedBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "big-memcached", Namespace: namespace},
		Spec: couchbasev2.CouchbaseMemcachedBucketSpec{
			MemoryQuota: k8sutil.NewResourceQuantityMi(2048),
		},
	}

	const expectedWarning = "exceeds data service quota"

	testcases := []struct {
		name  string
		check func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) ([]string, error)
	}{
		{
			name: "CouchbaseBucket",
			check: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) ([]string, error) {
				return CheckConstraintsBucket(v, couchbaseBucket.DeepCopy(), cluster)
			},
		},
		{
			name: "CouchbaseEphemeralBucket",
			check: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) ([]string, error) {
				return CheckConstraintsEphemeralBucket(v, ephemeralBucket.DeepCopy(), cluster)
			},
		},
		{
			name: "CouchbaseMemcachedBucket",
			check: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) ([]string, error) {
				return CheckConstraintsMemcachedBucket(v, memcachedBucket.DeepCopy(), cluster)
			},
		},
		{
			name:  "CouchbaseCluster",
			check: checkConstraintMemoryAllocations,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			cluster := newCluster()

			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(
				cluster, couchbaseBucket, ephemeralBucket, memcachedBucket), nil)

			warnings, err := testcase.check(v, cluster)

			// Unrelated complaints are none of this test's business; the quota
			// complaint specifically must no longer come back as an error.
			if err != nil && strings.Contains(err.Error(), expectedWarning) {
				t.Errorf("over-allocation should no longer be an error, got: %s", err.Error())
			}

			if joined := strings.Join(warnings, "; "); !strings.Contains(joined, expectedWarning) {
				t.Errorf("expected a warning containing %q but got %q", expectedWarning, joined)
			}
		})
	}
}

// TestCheckBucketReplicasCountWarning checks that a bucket below the cluster
// minimum is admitted with a warning, since raising the cluster minimum and
// raising the bucket's replicas are two edits applied one after the other.
func TestCheckBucketReplicasCountWarning(t *testing.T) {
	const namespace = "default"

	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace},
		Spec: couchbasev2.ClusterSpec{
			Image:   "couchbase/server:7.6.2",
			Buckets: couchbasev2.Buckets{Managed: true},
			ClusterSettings: couchbasev2.ClusterConfig{
				Data: &couchbasev2.CouchbaseClusterDataSettings{MinReplicasCount: 2},
			},
		},
	}

	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "bucket", Namespace: namespace},
		Spec:       couchbasev2.CouchbaseBucketSpec{Replicas: 1},
	}

	ephemeral := &couchbasev2.CouchbaseEphemeralBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "ephemeral", Namespace: namespace},
		Spec:       couchbasev2.CouchbaseEphemeralBucketSpec{Replicas: 1},
	}

	const expectedWarning = "should be atleast 2"

	v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(cluster, bucket, ephemeral), nil)

	warnings, err := checkBucketReplicasCount(v, bucket.DeepCopy(), cluster)
	if err != nil {
		t.Fatalf("a replica shortfall should no longer be an error, got: %s", err.Error())
	}

	if joined := strings.Join(warnings, "; "); !strings.Contains(joined, expectedWarning) {
		t.Errorf("expected a warning containing %q but got %q", expectedWarning, joined)
	}

	warnings, err = checkEphemeralBucketReplicasCount(v, ephemeral.DeepCopy(), cluster)
	if err != nil {
		t.Fatalf("a replica shortfall should no longer be an error, got: %s", err.Error())
	}

	if joined := strings.Join(warnings, "; "); !strings.Contains(joined, expectedWarning) {
		t.Errorf("expected a warning containing %q but got %q", expectedWarning, joined)
	}

	// A bucket that meets the minimum has nothing to say.
	meets := bucket.DeepCopy()
	meets.Spec.Replicas = 2

	if warnings, err := checkBucketReplicasCount(v, meets, cluster); err != nil || len(warnings) != 0 {
		t.Errorf("a bucket meeting the minimum should be silent, got warnings %v and error %v", warnings, err)
	}
}

// TestCheckConstraintBucketReplicaCountsForReconcile checks the reconcile-side
// half: the buckets the Operator has to hold are named, and a bucket that has
// caught up with the cluster minimum is released.
func TestCheckConstraintBucketReplicaCountsForReconcile(t *testing.T) {
	const namespace = "default"

	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace},
		Spec: couchbasev2.ClusterSpec{
			Image:   "couchbase/server:7.6.2",
			Buckets: couchbasev2.Buckets{Managed: true},
			ClusterSettings: couchbasev2.ClusterConfig{
				Data: &couchbasev2.CouchbaseClusterDataSettings{MinReplicasCount: 2},
			},
		},
	}

	short := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "short", Namespace: namespace},
		Spec:       couchbasev2.CouchbaseBucketSpec{Replicas: 1},
	}

	ok := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "ok", Namespace: namespace},
		Spec:       couchbasev2.CouchbaseBucketSpec{Replicas: 2},
	}

	v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(cluster, short, ok), nil)

	held, err := CheckConstraintBucketReplicaCountsForReconcile(v, cluster)
	if err != nil {
		t.Fatalf("unexpected error: %s", err.Error())
	}

	if len(held) != 1 {
		t.Fatalf("expected exactly the one short bucket to be held, got %d: %v", len(held), held)
	}

	if held[0].BucketName != "short" {
		t.Errorf("held bucket = %q, want \"short\"", held[0].BucketName)
	}
}

// TestCheckConstraintXDCRRemoteAuthenticationMissingSecret checks that a cluster
// referencing an XDCR authentication secret that doesn't exist yet is admitted with
// a warning, so it can be applied before or along with the secret.
// Note spec.xdcr.managed is false here. The check returns early when XDCR is
// managed, so that's the only case where it actually runs.
func TestCheckConstraintXDCRRemoteAuthenticationMissingSecret(t *testing.T) {
	const (
		namespace  = "default"
		secretName = "remote-credentials"
	)

	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster",
			Namespace: namespace,
		},
		Spec: couchbasev2.ClusterSpec{
			XDCR: couchbasev2.XDCR{
				Managed: false,
				RemoteClusters: []couchbasev2.RemoteCluster{
					{
						Name:                 "remote",
						Hostname:             "remote.example.com",
						AuthenticationSecret: func() *string { s := secretName; return &s }(),
					},
				},
			},
		},
	}

	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: namespace,
		},
		Data: map[string][]byte{
			"username": []byte("Administrator"),
			"password": []byte("password"),
		},
	}

	testcases := []struct {
		name            string
		secret          runtime.Object
		validateSecrets bool
		expectedWarning string
	}{
		{
			name:            "missing secret is admitted with a warning",
			secret:          nil,
			validateSecrets: true,
			expectedWarning: "secret remote-credentials referenced by spec.xdcr.remoteClusters[0].authenticationSecret does not exist",
		},
		{
			name:            "existing secret is admitted without a warning",
			secret:          secret,
			validateSecrets: true,
		},
		{
			name:            "secret validation disabled skips the check entirely",
			secret:          nil,
			validateSecrets: false,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			var objects []runtime.Object
			if testcase.secret != nil {
				objects = append(objects, testcase.secret)
			}

			v := types.New(k8sfake.NewSimpleClientset(objects...), couchbasefake.NewSimpleClientset(),
				&types.ValidatorOptions{ValidateSecrets: testcase.validateSecrets})

			warnings, err := checkConstraintXDCRRemoteAuthentication(v, cluster.DeepCopy())
			if err != nil {
				t.Errorf("expected no error but got: %s", err.Error())
			}

			joinedWarnings := strings.Join(warnings, "; ")

			switch {
			case testcase.expectedWarning == "" && len(warnings) != 0:
				t.Errorf("expected no warnings but got: %s", joinedWarnings)
			case testcase.expectedWarning != "" && !strings.Contains(joinedWarnings, testcase.expectedWarning):
				t.Errorf("expected warning containing %q but got %q", testcase.expectedWarning, joinedWarnings)
			}
		})
	}
}

// TestCheckConstraintMasterPasswordSecret checks the master password secret is only
// accepted when encryption at rest is managed and the secret holds a password.
func TestCheckConstraintMasterPasswordSecret(t *testing.T) {
	const (
		namespace  = "default"
		secretName = "cb-master-password"
	)

	secretWith := func(data map[string][]byte) runtime.Object {
		return &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
			Data:       data,
		}
	}

	testcases := []struct {
		name            string
		encryption      *couchbasev2.EncryptionAtRestSpec
		secret          runtime.Object
		validateSecrets bool
		expectedErr     string
	}{
		{
			name:            "no encryption at rest",
			validateSecrets: true,
		},
		{
			name:            "no master password secret",
			encryption:      &couchbasev2.EncryptionAtRestSpec{Managed: true},
			validateSecrets: true,
		},
		{
			name:            "secret with a password",
			encryption:      &couchbasev2.EncryptionAtRestSpec{Managed: true, MasterPasswordSecret: secretName},
			secret:          secretWith(map[string][]byte{"password": []byte("password")}),
			validateSecrets: true,
		},
		{
			name:            "encryption at rest not managed",
			encryption:      &couchbasev2.EncryptionAtRestSpec{MasterPasswordSecret: secretName},
			secret:          secretWith(map[string][]byte{"password": []byte("password")}),
			validateSecrets: true,
			expectedErr:     "needs spec.security.encryptionAtRest.managed to be true",
		},
		{
			name:            "secret does not exist",
			encryption:      &couchbasev2.EncryptionAtRestSpec{Managed: true, MasterPasswordSecret: secretName},
			validateSecrets: true,
			expectedErr:     "secret cb-master-password referenced by spec.security.encryptionAtRest.masterPasswordSecret must exist",
		},
		{
			name:            "secret without a password key",
			encryption:      &couchbasev2.EncryptionAtRestSpec{Managed: true, MasterPasswordSecret: secretName},
			secret:          secretWith(map[string][]byte{"username": []byte("Administrator")}),
			validateSecrets: true,
			expectedErr:     "must contain \"password\" key",
		},
		{
			name:            "empty password",
			encryption:      &couchbasev2.EncryptionAtRestSpec{Managed: true, MasterPasswordSecret: secretName},
			secret:          secretWith(map[string][]byte{"password": {}}),
			validateSecrets: true,
			expectedErr:     "must not be empty",
		},
		{
			name:       "secret not checked when secret validation is off",
			encryption: &couchbasev2.EncryptionAtRestSpec{Managed: true, MasterPasswordSecret: secretName},
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			var objects []runtime.Object
			if testcase.secret != nil {
				objects = append(objects, testcase.secret)
			}

			cluster := &couchbasev2.CouchbaseCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cb-example", Namespace: namespace},
				Spec: couchbasev2.ClusterSpec{
					Security: couchbasev2.CouchbaseClusterSecuritySpec{EncryptionAtRest: testcase.encryption},
				},
			}

			v := types.New(k8sfake.NewSimpleClientset(objects...), couchbasefake.NewSimpleClientset(),
				&types.ValidatorOptions{ValidateSecrets: testcase.validateSecrets})

			err := checkConstraintMasterPasswordSecret(v, cluster)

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

func TestCheckConstraintXDCRRemoteClusterAuthMethod(t *testing.T) {
	authSecret := "xdcr-auth"
	mutualTLS := "xdcr-tls"
	serverTLS := "xdcr-tls-ca-only"
	halfTLS := "xdcr-tls-no-key"

	// One TLS secret carries a client certificate, the other only a CA, so a case picks its
	// authentication method by which one it references.
	client := k8sfake.NewSimpleClientset(
		&v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: mutualTLS},
			Data: map[string][]byte{
				couchbasev2.RemoteClusterTLSCA:          []byte("ca"),
				couchbasev2.RemoteClusterTLSCertificate: []byte("cert"),
				couchbasev2.RemoteClusterTLSKey:         []byte("key"),
			},
		},
		&v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: serverTLS},
			Data:       map[string][]byte{couchbasev2.RemoteClusterTLSCA: []byte("ca")},
		},
		&v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: halfTLS},
			Data: map[string][]byte{
				couchbasev2.RemoteClusterTLSCA:          []byte("ca"),
				couchbasev2.RemoteClusterTLSCertificate: []byte("cert"),
			},
		},
	)

	validator := types.New(client, couchbasefake.NewSimpleClientset(), &types.ValidatorOptions{ValidateSecrets: true})

	testcases := []struct {
		name        string
		remote      couchbasev2.RemoteCluster
		expectedErr string
	}{
		{
			name:   "password auth over TLS",
			remote: couchbasev2.RemoteCluster{AuthenticationSecret: &authSecret, TLS: &couchbasev2.RemoteClusterTLS{Secret: &serverTLS}},
		},
		{
			name:   "password auth without TLS",
			remote: couchbasev2.RemoteCluster{AuthenticationSecret: &authSecret},
		},
		{
			name:   "client certificate auth",
			remote: couchbasev2.RemoteCluster{TLS: &couchbasev2.RemoteClusterTLS{Secret: &mutualTLS}},
		},
		{
			name:        "both, which the server rejects on every reconcile",
			remote:      couchbasev2.RemoteCluster{AuthenticationSecret: &authSecret, TLS: &couchbasev2.RemoteClusterTLS{Secret: &mutualTLS}},
			expectedErr: "must not set authenticationSecret and a \"certificate\" key in tls.secret together",
		},
		{
			name:        "client certificate without its key",
			remote:      couchbasev2.RemoteCluster{TLS: &couchbasev2.RemoteClusterTLS{Secret: &halfTLS}},
			expectedErr: "must contain \"certificate\" and \"key\" together",
		},
		{
			name:        "neither, so the reference cannot authenticate at all",
			remote:      couchbasev2.RemoteCluster{TLS: &couchbasev2.RemoteClusterTLS{Secret: &serverTLS}},
			expectedErr: "must set either authenticationSecret or a \"certificate\" key in tls.secret",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default"},
				Spec: couchbasev2.ClusterSpec{
					XDCR: couchbasev2.XDCR{
						Managed:        true,
						RemoteClusters: []couchbasev2.RemoteCluster{testcase.remote},
					},
				},
			}

			err := checkConstraintXDCRRemoteClusterAuthMethod(validator, cluster)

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

func TestCheckConstraintsBackupWorm(t *testing.T) {
	days := func(count int) *couchbasev2.CouchbaseBackupWorm {
		return &couchbasev2.CouchbaseBackupWorm{
			CompliancePeriod: metav1.Duration{Duration: time.Duration(count) * 24 * time.Hour},
		}
	}

	hours := func(count int) *metav1.Duration {
		return &metav1.Duration{Duration: time.Duration(count) * time.Hour}
	}

	testcases := []struct {
		name            string
		cloudStore      bool
		strategy        couchbasev2.Strategy
		worm            *couchbasev2.CouchbaseBackupWorm
		backupRetention *metav1.Duration
		additionalArgs  string
		expectedErr     string
	}{
		{
			name:            "no worm is not checked at all",
			strategy:        couchbasev2.FullIncremental,
			backupRetention: hours(24),
		},
		{
			name:            "worm on a cloud store with longer retention is valid",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(30),
			backupRetention: hours(24 * 60),
		},
		{
			name:            "retention equal to the compliance period is valid",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(30),
			backupRetention: hours(24 * 30),
		},
		{
			name:            "worm without a cloud store",
			strategy:        couchbasev2.FullIncremental,
			worm:            days(30),
			backupRetention: hours(24 * 60),
			expectedErr:     "WORM is only available on cloud object storage",
		},
		{
			name:            "compliance period below the minimum",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(2),
			backupRetention: hours(24 * 60),
			expectedErr:     "must be a whole number of days",
		},
		{
			name:            "compliance period above the maximum",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(36526),
			backupRetention: hours(24 * 40000),
			expectedErr:     "must be a whole number of days",
		},
		{
			name:       "compliance period that is not a whole number of days",
			cloudStore: true,
			strategy:   couchbasev2.FullIncremental,
			worm: &couchbasev2.CouchbaseBackupWorm{
				CompliancePeriod: metav1.Duration{Duration: 100 * time.Hour},
			},
			backupRetention: hours(24 * 60),
			expectedErr:     "must be a whole number of days",
		},
		{
			name:            "retention shorter than the compliance period",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(30),
			backupRetention: hours(24 * 10),
			expectedErr:     "must be at least spec.worm.compliancePeriod",
		},
		{
			name:            "periodic merge cannot be used with worm",
			cloudStore:      true,
			strategy:        couchbasev2.PeriodicMerge,
			worm:            days(30),
			backupRetention: hours(24 * 60),
			expectedErr:     "merging rewrites backup files",
		},
		{
			name:            "worm cannot be smuggled in through additional arguments",
			cloudStore:      true,
			strategy:        couchbasev2.FullIncremental,
			worm:            days(30),
			backupRetention: hours(24 * 60),
			additionalArgs:  "--worm 1",
			expectedErr:     "cannot contain --worm",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			backup := &couchbasev2.CouchbaseBackup{
				Spec: couchbasev2.CouchbaseBackupSpec{
					Strategy:                     testcase.strategy,
					Worm:                         testcase.worm,
					BackupRetention:              testcase.backupRetention,
					AdditionalOperatorBackupArgs: testcase.additionalArgs,
				},
			}

			if testcase.cloudStore {
				backup.Spec.ObjectStore = &couchbasev2.ObjectStoreSpec{URI: "s3://bucket"}
			}

			errs := checkConstraintsBackupWorm(backup)

			var joined string
			for _, err := range errs {
				joined += err.Error() + "\n"
			}

			if testcase.expectedErr == "" {
				if len(errs) != 0 {
					t.Errorf("expected no error but got: %s", joined)
				}
			} else if !strings.Contains(joined, testcase.expectedErr) {
				t.Errorf("expected error containing %q but got %q", testcase.expectedErr, joined)
			}
		})
	}
}

// TestCheckConstraintsSnapshotBackupRejectsWorm checks spec.worm is refused on a snapshot
// backup, which never writes a cbbackupmgr repository WORM could protect.
func TestCheckConstraintsSnapshotBackupRejectsWorm(t *testing.T) {
	client := k8sfake.NewSimpleClientset()

	discovery := client.Discovery().(*discoveryfake.FakeDiscovery)
	for _, groupVersion := range []string{"snapshot.storage.k8s.io/v1", "groupsnapshot.storage.k8s.io/v1beta1"} {
		discovery.Resources = append(discovery.Resources, &metav1.APIResourceList{GroupVersion: groupVersion})
	}

	v := types.New(client, couchbasefake.NewSimpleClientset(), &types.ValidatorOptions{})

	backup := &couchbasev2.CouchbaseBackup{
		ObjectMeta: metav1.ObjectMeta{Name: "snap-backup"},
		Spec: couchbasev2.CouchbaseBackupSpec{
			Strategy: couchbasev2.FullIncremental,
			SnapshotBackup: &couchbasev2.CouchbaseSnapshotBackupSpec{
				Schedule:                "0 2 * * *",
				VolumeSnapshotClassName: "csi-snapclass",
				MaxSkew:                 metav1.Duration{Duration: 10 * time.Second},
				ReadyTimeout:            metav1.Duration{Duration: 2 * time.Hour},
			},
			Worm: &couchbasev2.CouchbaseBackupWorm{
				CompliancePeriod: metav1.Duration{Duration: 30 * 24 * time.Hour},
			},
		},
	}

	err := CheckConstraintsBackup(v, backup)
	if err == nil || !strings.Contains(err.Error(), "spec.worm cannot be used with spec.snapshotBackup") {
		t.Errorf("expected spec.worm to be rejected with spec.snapshotBackup, got %v", err)
	}

	backup.Spec.Worm = nil

	if err := CheckConstraintsBackup(v, backup); err != nil {
		t.Errorf("expected the same snapshot backup without spec.worm to be valid, got %v", err)
	}
}

// TestCheckConstraintsSnapshotBackup checks the admission rules for a backup that uses
// spec.snapshotBackup. None of these backups set archive settings like the full and
// incremental schedules or size, so they also show those archive checks are skipped.
func TestCheckConstraintsSnapshotBackup(t *testing.T) {
	emptyClass := ""
	groupClass := "csi-groupclass"

	// A validator whose fake Kubernetes cluster serves only the given APIs.
	newValidator := func(groupVersions []string) *types.Validator {
		client := k8sfake.NewSimpleClientset()

		discovery := client.Discovery().(*discoveryfake.FakeDiscovery)
		for _, groupVersion := range groupVersions {
			discovery.Resources = append(discovery.Resources, &metav1.APIResourceList{GroupVersion: groupVersion})
		}

		return types.New(client, couchbasefake.NewSimpleClientset(), &types.ValidatorOptions{})
	}

	bothSnapshotAPIs := []string{"snapshot.storage.k8s.io/v1", "groupsnapshot.storage.k8s.io/v1beta1"}

	valid := func() couchbasev2.CouchbaseSnapshotBackupSpec {
		return couchbasev2.CouchbaseSnapshotBackupSpec{
			Schedule:                "0 2 * * *",
			VolumeSnapshotClassName: "csi-snapclass",
			MaxSkew:                 metav1.Duration{Duration: 10 * time.Second},
			ReadyTimeout:            metav1.Duration{Duration: 2 * time.Hour},
		}
	}

	testcases := []struct {
		name       string
		backupName string
		change     func(*couchbasev2.CouchbaseSnapshotBackupSpec)
		// served lists the snapshot APIs the cluster has. Left out means both are served.
		served      []string
		expectedErr string
	}{
		{
			name:       "snapshot backup without any archive settings is valid",
			backupName: "snap-backup",
		},
		{
			name:       "no schedule is valid, one backup is taken straight away",
			backupName: "snap-backup",
			change:     func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.Schedule = "" },
		},
		{
			name:        "invalid schedule",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.Schedule = "not a schedule" },
			expectedErr: "spec.snapshotBackup.schedule",
		},
		{
			name:        "empty class name",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.VolumeSnapshotClassName = "" },
			expectedErr: "volumeSnapshotClassName cannot be empty",
		},
		{
			name:        "empty group class name",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.VolumeGroupSnapshotClassName = &emptyClass },
			expectedErr: "volumeGroupSnapshotClassName cannot be empty",
		},
		{
			name:        "negative max skew",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.MaxSkew = metav1.Duration{Duration: -time.Second} },
			expectedErr: "maxSkew",
		},
		{
			name:        "max skew over 10 seconds",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.MaxSkew = metav1.Duration{Duration: 11 * time.Second} },
			expectedErr: "cannot be more than 10s",
		},
		{
			name:        "zero ready timeout",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.ReadyTimeout = metav1.Duration{} },
			expectedErr: "readyTimeout",
		},
		{
			name:       "negative retry interval",
			backupName: "snap-backup",
			change: func(s *couchbasev2.CouchbaseSnapshotBackupSpec) {
				s.RetryInterval = metav1.Duration{Duration: -time.Minute}
			},
			expectedErr: "retryInterval",
		},
		{
			name:       "snapshot add on not installed",
			backupName: "snap-backup",
			// Empty, not left out, so neither snapshot API is served.
			served:      []string{},
			expectedErr: "snapshot.storage.k8s.io/v1",
		},
		{
			name:        "group snapshot add on not installed but a group class is set",
			backupName:  "snap-backup",
			change:      func(s *couchbasev2.CouchbaseSnapshotBackupSpec) { s.VolumeGroupSnapshotClassName = &groupClass },
			served:      []string{"snapshot.storage.k8s.io/v1"},
			expectedErr: "groupsnapshot.storage.k8s.io/v1beta1",
		},
		{
			name:       "group snapshot add on not needed without a group class",
			backupName: "snap-backup",
			served:     []string{"snapshot.storage.k8s.io/v1"},
		},
		{
			name:       "name at the 57 character limit is valid",
			backupName: strings.Repeat("a", 57),
		},
		{
			name:        "name over the 57 character limit",
			backupName:  strings.Repeat("a", 58),
			expectedErr: "cannot be longer than 57 characters",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			snapshotBackup := valid()
			if testcase.change != nil {
				testcase.change(&snapshotBackup)
			}

			backup := &couchbasev2.CouchbaseBackup{
				ObjectMeta: metav1.ObjectMeta{Name: testcase.backupName},
				Spec: couchbasev2.CouchbaseBackupSpec{
					Strategy:       couchbasev2.FullIncremental,
					SnapshotBackup: &snapshotBackup,
				},
			}

			served := testcase.served
			if served == nil {
				served = bothSnapshotAPIs
			}

			err := CheckConstraintsBackup(newValidator(served), backup)

			if testcase.expectedErr == "" {
				if err != nil {
					t.Errorf("expected no error, got %v", err)
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), testcase.expectedErr) {
				t.Errorf("expected an error containing %q, got %v", testcase.expectedErr, err)
			}
		})
	}
}

// TestCheckConstraintsSnapshotBackupRestore checks a restore is only accepted when the snapshot
// add on is installed, the run is a Complete run of the named backup, the target cluster exists,
// with acknowledgeDataLoss set if it already has data, and the target can run the backed up data.
// It also checks backed up buckets, scopes and collections need CRs, and the warnings for a target
// with a different number of nodes. A target whose admin secret has a different username from the
// backup is rejected, since the operator can only change the password.
func TestCheckConstraintsSnapshotBackupRestore(t *testing.T) {
	const namespace = "default"

	yes := true
	snapshotAPI := []string{"snapshot.storage.k8s.io/v1"}
	bothSnapshotAPIs := []string{"snapshot.storage.k8s.io/v1", "groupsnapshot.storage.k8s.io/v1beta1"}

	const (
		defaultPath = "/opt/couchbase/var/lib/couchbase"
		dataPath    = "/mnt/data"
		indexPath   = "/mnt/index"
	)

	// run makes a run of 3 nodes on 7.6.8, each backed up with default, data and index volumes.
	run := func(sourceBackup string, phase couchbasev2.CouchbaseSnapshotBackupRunPhase, group bool) *couchbasev2.CouchbaseSnapshotBackupRun {
		var snapshots []couchbasev2.CouchbaseSnapshotBackupRunSnapshot

		for _, member := range []string{"cb-0000", "cb-0001", "cb-0002"} {
			for _, path := range []string{defaultPath, dataPath, indexPath} {
				snapshots = append(snapshots, couchbasev2.CouchbaseSnapshotBackupRunSnapshot{Member: member, MountPath: path})
			}
		}

		return &couchbasev2.CouchbaseSnapshotBackupRun{
			ObjectMeta: metav1.ObjectMeta{Name: "my-backup-run", Namespace: namespace},
			Spec:       couchbasev2.CouchbaseSnapshotBackupRunSpec{SourceBackup: sourceBackup, ServerVersion: "7.6.8", NodeCount: 3},
			Status:     couchbasev2.CouchbaseSnapshotBackupRunStatus{Phase: phase, GroupSnapshot: group, Snapshots: snapshots},
		}
	}

	// cluster makes a 3 node target on 7.6.8 with default, data and index volumes.
	cluster := func(clusterID string) *couchbasev2.CouchbaseCluster {
		return &couchbasev2.CouchbaseCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "target", Namespace: namespace},
			Spec: couchbasev2.ClusterSpec{
				Image: "couchbase/server:7.6.8",
				Servers: []couchbasev2.ServerConfig{{
					Name: "data-index",
					Size: 3,
					VolumeMounts: &couchbasev2.VolumeMounts{
						DefaultClaim: "couchbase",
						DataClaim:    "couchbase",
						IndexClaim:   "couchbase",
					},
				}},
			},
			Status: couchbasev2.ClusterStatus{ClusterID: clusterID},
		}
	}

	completeRun := run("my-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseComplete, false)
	newCluster := cluster("")
	usedCluster := cluster("f50608c895e226375ef4a3a6fb76229f")

	// changedCluster makes a new target with one change.
	changedCluster := func(change func(*couchbasev2.CouchbaseCluster)) *couchbasev2.CouchbaseCluster {
		target := cluster("")
		change(target)

		return target
	}

	withImage := func(image string) *couchbasev2.CouchbaseCluster {
		return changedCluster(func(c *couchbasev2.CouchbaseCluster) { c.Spec.Image = image })
	}

	withSize := func(size int) *couchbasev2.CouchbaseCluster {
		return changedCluster(func(c *couchbasev2.CouchbaseCluster) { c.Spec.Servers[0].Size = size })
	}

	// adminSecret makes a Secret holding an admin login.
	adminSecret := func(name, username, password string) *v1.Secret {
		return &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Data:       map[string][]byte{"username": []byte(username), "password": []byte(password)},
		}
	}

	withAdminSecret := changedCluster(func(c *couchbasev2.CouchbaseCluster) { c.Spec.Security.AdminSecret = "auth" })

	withTLS := changedCluster(func(c *couchbasev2.CouchbaseCluster) {
		c.Spec.Networking.TLS = &couchbasev2.TLSPolicy{SecretSource: &couchbasev2.TLSSecretSource{ServerSecretName: "target-tls"}}
	})

	// changedRun makes a Complete run with one change.
	changedRun := func(change func(*couchbasev2.CouchbaseSnapshotBackupRun)) *couchbasev2.CouchbaseSnapshotBackupRun {
		r := run("my-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseComplete, false)
		change(r)

		return r
	}

	// runWithSpec makes a Complete run of a cluster with the given spec.
	runWithSpec := func(spec string) *couchbasev2.CouchbaseSnapshotBackupRun {
		return changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) { r.Spec.ClusterSpec.Raw = []byte(spec) })
	}

	tlsSpec := `{"networking":{"tls":{"secretSource":{"serverSecretName":"source-tls"}}}}`

	// otherRestore makes a second restore into the same target, in the given phase.
	otherRestore := func(phase couchbasev2.CouchbaseSnapshotBackupRestorePhase) *couchbasev2.CouchbaseSnapshotBackupRestore {
		return &couchbasev2.CouchbaseSnapshotBackupRestore{
			ObjectMeta: metav1.ObjectMeta{Name: "other-restore", Namespace: namespace},
			Spec: couchbasev2.CouchbaseSnapshotBackupRestoreSpec{
				BackupName: "my-backup",
				RunName:    "my-backup-run",
				Target:     couchbasev2.CouchbaseSnapshotBackupRestoreTarget{Name: "target"},
			},
			Status: couchbasev2.CouchbaseSnapshotBackupRestoreStatus{Phase: phase},
		}
	}

	indexSpec := `{"cluster":{"indexer":{"storageMode":"plasma"}},"servers":[{"name":"all","size":3,"services":["index"]}]}`

	withPlasma := changedCluster(func(c *couchbasev2.CouchbaseCluster) {
		c.Spec.ClusterSettings.Indexer = &couchbasev2.CouchbaseClusterIndexerSettings{StorageMode: "plasma"}
	})

	withNodeHostnames := changedCluster(func(c *couchbasev2.CouchbaseCluster) {
		c.Spec.Networking.InitPodsWithNodeHostname = true
		c.Spec.Networking.ImprovedHostNetwork = true
	})

	withHostnames := changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
		r.Spec.Hostnames = map[string]string{"cb-0000": "node-1.example.com", "cb-0001": "node-2.example.com", "cb-0002": "node-3.example.com"}
	})

	// Two CAs, and a server certificate signed by each, for the CA warning.
	caA, _ := util_x509.NewCertificateAuthority(util_x509.KeyTypeRSA, "ca-a", time.Now(), time.Now().Add(time.Hour), util_x509.CertTypeCA)
	caB, _ := util_x509.NewCertificateAuthority(util_x509.KeyTypeRSA, "ca-b", time.Now(), time.Now().Add(time.Hour), util_x509.CertTypeCA)

	runTrustingCA := func(ca *util_x509.CertificateAuthority) *couchbasev2.CouchbaseSnapshotBackupRun {
		return changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) { r.Spec.TrustedCAs = []string{string(ca.Certificate)} })
	}

	tlsSecret := func(ca *util_x509.CertificateAuthority) *v1.Secret {
		req := util_x509.KeyPairRequest{
			KeyType:   util_x509.KeyTypeRSA,
			CertType:  util_x509.CertTypeServer,
			ValidFrom: time.Now(),
			ValidTo:   time.Now().Add(time.Hour),
			Req:       &x509.CertificateRequest{Subject: pkix.Name{CommonName: "target"}},
		}
		key, cert, _ := req.Generate(ca)

		return &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "target-tls", Namespace: namespace},
			Data:       map[string][]byte{"tls.crt": cert, "tls.key": key, "ca.crt": ca.Certificate},
		}
	}

	tlsTarget := func(nodeToNode bool) *couchbasev2.CouchbaseCluster {
		return changedCluster(func(c *couchbasev2.CouchbaseCluster) {
			c.Spec.Networking.TLS = &couchbasev2.TLSPolicy{SecretSource: &couchbasev2.TLSSecretSource{ServerSecretName: "target-tls"}}
			if nodeToNode {
				all := couchbasev2.NodeToNodeAll
				c.Spec.Networking.TLS.NodeToNodeEncryption = &all
			}
		})
	}

	// placedRun makes a Complete run whose members were in server class data-index, in the given
	// server groups and zones, one member each.
	placedRun := func(groups, zones []string) *couchbasev2.CouchbaseSnapshotBackupRun {
		return changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
			for i := range r.Status.Snapshots {
				member := i / 3
				r.Status.Snapshots[i].ServerClass = "data-index"
				r.Status.Snapshots[i].ServerGroup = groups[member]
				r.Status.Snapshots[i].AvailabilityZone = zones[member]
			}
		})
	}

	threeZones := []string{"zone-a", "zone-b", "zone-c"}
	noZones := []string{"", "", ""}

	withServerGroups := func(global, class []string) *couchbasev2.CouchbaseCluster {
		return changedCluster(func(c *couchbasev2.CouchbaseCluster) {
			c.Spec.ServerGroups = global
			c.Spec.Servers[0].ServerGroups = class
		})
	}

	// withOverride makes a target using serverGroupsLabelOverride, whose class runs in one zone.
	withOverride := func(zone string) *couchbasev2.CouchbaseCluster {
		return changedCluster(func(c *couchbasev2.CouchbaseCluster) {
			c.Spec.ServerGroupsLabelOverride = "eks.amazonaws.com/nodegroup"
			c.Spec.Servers[0].Pod = &couchbasev2.PodTemplate{Spec: v1.PodSpec{NodeSelector: map[string]string{constants.ServerGroupLabel: zone}}}
		})
	}

	// A run that backed up bucket travel, its scope inventory and that scope's collection hotels,
	// plus the scopes and collections Couchbase always has.
	runWithData := changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
		r.Spec.Buckets = []string{"travel"}
		r.Spec.Scopes = []string{"travel._default", "travel._system", "travel.inventory"}
		r.Spec.Collections = []string{"travel._default._default", "travel.inventory.hotels"}
	})

	managedBuckets := changedCluster(func(c *couchbasev2.CouchbaseCluster) { c.Spec.Buckets.Managed = true })

	// bucket makes the travel bucket CR, which picks up the inventory scope if it manages scopes.
	bucket := func(manageScopes bool) *couchbasev2.CouchbaseBucket {
		return &couchbasev2.CouchbaseBucket{
			ObjectMeta: metav1.ObjectMeta{Name: "travel", Namespace: namespace},
			Spec: couchbasev2.CouchbaseBucketSpec{
				Scopes: &couchbasev2.ScopeSelector{
					Managed:   manageScopes,
					Resources: []couchbasev2.ScopeLocalObjectReference{{Kind: couchbasev2.CouchbaseScopeKindScope, Name: "inventory"}},
				},
			},
		}
	}

	scope := &couchbasev2.CouchbaseScope{
		ObjectMeta: metav1.ObjectMeta{Name: "inventory", Namespace: namespace},
		Spec: couchbasev2.CouchbaseScopeSpec{
			CouchbaseScopeSpecCommon: couchbasev2.CouchbaseScopeSpecCommon{
				Collections: &couchbasev2.CollectionSelector{
					Managed:   true,
					Resources: []couchbasev2.CollectionLocalObjectReference{{Kind: couchbasev2.CouchbaseCollectionKindCollection, Name: "hotels"}},
				},
			},
		},
	}

	collection := &couchbasev2.CouchbaseCollection{
		ObjectMeta: metav1.ObjectMeta{Name: "hotels", Namespace: namespace},
	}

	// continuousBackupBucket makes the travel bucket CR with continuous backup on or off.
	continuousBackupBucket := func(enabled bool) *couchbasev2.CouchbaseBucket {
		b := bucket(true)
		b.Spec.ContinuousBackup = &couchbasev2.ContinuousBackupSettings{Enabled: &enabled}

		return b
	}

	testcases := []struct {
		name           string
		runName        string
		acknowledge    *bool
		acknowledgeGap *bool
		objects        []runtime.Object
		// secrets are the Secrets in the cluster, like the admin login saved with the run.
		secrets []runtime.Object
		// served lists the snapshot APIs the cluster has. Left out means only the snapshot API.
		served          []string
		expectedErr     string
		expectedWarning string
	}{
		{
			name:    "restore into a new cluster needs no acknowledgement",
			objects: []runtime.Object{completeRun, newCluster},
		},
		{
			name:        "restore into a cluster with data and the acknowledgement is valid",
			acknowledge: &yes,
			objects:     []runtime.Object{completeRun, usedCluster},
		},
		{
			name:        "restore into a cluster with data needs the acknowledgement",
			objects:     []runtime.Object{completeRun, usedCluster},
			expectedErr: "acknowledgeDataLoss must be true",
		},
		{
			name:        "snapshot API not installed",
			objects:     []runtime.Object{completeRun, newCluster},
			served:      []string{},
			expectedErr: "isn't installed",
		},
		{
			name:        "run name not set",
			runName:     "-",
			objects:     []runtime.Object{completeRun, newCluster},
			expectedErr: "must all be set",
		},
		{
			name:        "run doesn't exist",
			objects:     []runtime.Object{newCluster},
			expectedErr: "doesn't exist in namespace",
		},
		{
			name:        "run from a different backup",
			objects:     []runtime.Object{run("other-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseComplete, false), newCluster},
			expectedErr: "was taken by backup other-backup",
		},
		{
			name:        "run that isn't Complete",
			objects:     []runtime.Object{run("my-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseInvalid, false), newCluster},
			expectedErr: "only a Complete run can be restored",
		},
		{
			name:        "group snapshot run without the group snapshot API",
			objects:     []runtime.Object{run("my-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseComplete, true), newCluster},
			expectedErr: "groupsnapshot.storage.k8s.io/v1beta1",
		},
		{
			name:    "group snapshot run with the group snapshot API is valid",
			objects: []runtime.Object{run("my-backup", couchbasev2.CouchbaseSnapshotBackupRunPhaseComplete, true), newCluster},
			served:  bothSnapshotAPIs,
		},
		{
			name:        "target cluster doesn't exist",
			objects:     []runtime.Object{completeRun},
			expectedErr: "create the cluster first",
		},
		{
			name:    "target and backed up cluster both with TLS is valid",
			objects: []runtime.Object{runWithSpec(tlsSpec), withTLS},
		},
		{
			name:        "target with TLS when the backed up cluster had none",
			objects:     []runtime.Object{runWithSpec(`{}`), withTLS},
			expectedErr: "uses TLS but the backed up cluster didn't",
		},
		{
			name:        "target without TLS when the backed up cluster had it",
			objects:     []runtime.Object{runWithSpec(tlsSpec), newCluster},
			expectedErr: "doesn't use TLS but the backed up cluster did",
		},
		{
			name:        "another restore still running into the same target",
			objects:     []runtime.Object{completeRun, newCluster, otherRestore(couchbasev2.CouchbaseSnapshotBackupRestorePhaseProvisioning)},
			expectedErr: "restore other-restore is still restoring into cluster target",
		},
		{
			name:    "another restore that finished into the same target is valid",
			objects: []runtime.Object{completeRun, newCluster, otherRestore(couchbasev2.CouchbaseSnapshotBackupRestorePhaseComplete)},
		},
		{
			name:    "target with the backed up index storage mode is valid",
			objects: []runtime.Object{runWithSpec(indexSpec), withPlasma},
		},
		{
			name:        "target with a different index storage mode",
			objects:     []runtime.Object{runWithSpec(indexSpec), newCluster},
			expectedErr: "the target must use the same one",
		},
		{
			name:    "target on a newer version on the upgrade path is valid",
			objects: []runtime.Object{completeRun, withImage("couchbase/server:8.0.1")},
		},
		{
			name:        "target on an older version can't read the data",
			objects:     []runtime.Object{completeRun, withImage("couchbase/server:7.6.4")},
			expectedErr: "Downgrades are not supported",
		},
		{
			name:        "data from before 7.2.0 can't go onto 7.2.0 or later",
			objects:     []runtime.Object{changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) { r.Spec.ServerVersion = "7.1.1" }), withImage("couchbase/server:7.6.4")},
			expectedErr: "before 7.2.0 can't be restored onto 7.2.0 or later",
		},
		{
			name:        "target missing the index volume",
			objects:     []runtime.Object{completeRun, changedCluster(func(c *couchbasev2.CouchbaseCluster) { c.Spec.Servers[0].VolumeMounts.IndexClaim = "" })},
			expectedErr: "no server class in cluster target has the same volumes",
		},
		{
			name: "run without mount paths can't be restored",
			objects: []runtime.Object{
				changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
					for i := range r.Status.Snapshots {
						r.Status.Snapshots[i].MountPath = ""
					}
				}),
				newCluster,
			},
			expectedErr: "doesn't record where member cb-0000's volumes were mounted",
		},
		{
			name: "member's server class isn't in the target",
			objects: []runtime.Object{
				changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
					for i := range r.Status.Snapshots {
						r.Status.Snapshots[i].ServerClass = "query"
					}
				}),
				newCluster,
			},
			expectedErr: "server class query, which cluster target doesn't have",
		},
		{
			name: "member's server class has different volumes, even if another class matches",
			objects: []runtime.Object{
				changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) {
					for i := range r.Status.Snapshots {
						r.Status.Snapshots[i].ServerClass = "data-index"
					}
				}),
				changedCluster(func(c *couchbasev2.CouchbaseCluster) {
					other := *c.Spec.Servers[0].DeepCopy()
					other.Name = "other"
					c.Spec.Servers[0].VolumeMounts.IndexClaim = ""
					c.Spec.Servers = append(c.Spec.Servers, other)
				}),
			},
			expectedErr: "but server class data-index in cluster target has",
		},
		{
			name: "target still migrating",
			objects: []runtime.Object{completeRun, changedCluster(func(c *couchbasev2.CouchbaseCluster) {
				c.Spec.Migration = &couchbasev2.ClusterAssimilationSpec{UnmanagedClusterHost: "other-cluster.example.com"}
			})},
			expectedErr: "is still migrating",
		},
		{
			name:    "target naming nodes after k8s nodes is valid",
			objects: []runtime.Object{withHostnames, withNodeHostnames},
		},
		{
			name:            "a different CA with node to node encryption warns",
			objects:         []runtime.Object{runTrustingCA(caA), tlsTarget(true)},
			secrets:         []runtime.Object{tlsSecret(caB)},
			expectedWarning: "uses a different CA from the backed up cluster",
		},
		{
			name:    "the same CA with node to node encryption doesn't warn",
			objects: []runtime.Object{runTrustingCA(caA), tlsTarget(true)},
			secrets: []runtime.Object{tlsSecret(caA)},
		},
		{
			name:    "a different CA without node to node encryption doesn't warn",
			objects: []runtime.Object{runTrustingCA(caA), tlsTarget(false)},
			secrets: []runtime.Object{tlsSecret(caB)},
		},
		{
			name:            "target with more nodes than the run warns",
			objects:         []runtime.Object{completeRun, withSize(5)},
			expectedWarning: "the other 2 start empty and join with a rebalance",
		},
		{
			name:            "target with fewer nodes than the run warns",
			objects:         []runtime.Object{completeRun, withSize(2)},
			expectedWarning: "all 3 are restored and then scaled down to 2",
		},
		{
			name:    "every bucket, scope and collection has a CR, built in ones need none",
			objects: []runtime.Object{runWithData, managedBuckets, bucket(true), scope, collection},
		},
		{
			name:        "bucket with no CR",
			objects:     []runtime.Object{runWithData, managedBuckets},
			expectedErr: "acknowledgeBucketGap: travel",
		},
		{
			name:           "bucket with no CR is allowed with acknowledgeBucketGap",
			acknowledgeGap: &yes,
			objects:        []runtime.Object{runWithData, managedBuckets},
		},
		{
			name:        "scope with no CR in a bucket that manages scopes",
			objects:     []runtime.Object{runWithData, managedBuckets, bucket(true), collection},
			expectedErr: "acknowledgeBucketGap: travel.inventory",
		},
		{
			name:        "collection with no CR in a scope that manages collections",
			objects:     []runtime.Object{runWithData, managedBuckets, bucket(true), scope},
			expectedErr: "acknowledgeBucketGap: travel.inventory.hotels",
		},
		{
			name:    "scope with no CR in a bucket that doesn't manage scopes",
			objects: []runtime.Object{runWithData, managedBuckets, bucket(false)},
		},
		{
			name:    "buckets aren't checked when the cluster doesn't manage them",
			objects: []runtime.Object{runWithData, newCluster},
		},
		{
			name: "target older than the minimum version for a snapshot restore",
			objects: []runtime.Object{
				changedRun(func(r *couchbasev2.CouchbaseSnapshotBackupRun) { r.Spec.ServerVersion = "7.6.2" }),
				withImage("couchbase/server:7.6.2"),
			},
			expectedErr: "a snapshot restore needs 7.6.4 or later",
		},
		{
			name:        "restored bucket with continuous backup on",
			objects:     []runtime.Object{runWithData, managedBuckets, continuousBackupBucket(true), scope, collection},
			expectedErr: "bucket travel has spec.continuousBackup turned on",
		},
		{
			name:    "restored bucket with continuous backup off",
			objects: []runtime.Object{runWithData, managedBuckets, continuousBackupBucket(false), scope, collection},
		},
		{
			name:    "members go back to the same server groups",
			objects: []runtime.Object{placedRun(threeZones, threeZones), withServerGroups(threeZones, nil)},
		},
		{
			name:        "a server group the target doesn't use is rejected",
			objects:     []runtime.Object{placedRun(threeZones, threeZones), withServerGroups([]string{"zone-a", "zone-b"}, nil)},
			expectedErr: "member cb-0002 was backed up in server group zone-c but server class data-index in cluster target uses zone-a, zone-b",
		},
		{
			name:        "the server class's own server groups are used over the cluster's",
			objects:     []runtime.Object{placedRun(threeZones, threeZones), withServerGroups(threeZones, []string{"zone-x"})},
			expectedErr: "member cb-0000 was backed up in server group zone-a but server class data-index in cluster target uses zone-x",
		},
		{
			name:    "a target without server groups takes any member, like the operator does",
			objects: []runtime.Object{placedRun(threeZones, threeZones), newCluster},
		},
		{
			name:    "with the label override, members in the class's zone are valid",
			objects: []runtime.Object{placedRun([]string{"pg-1", "pg-2", "pg-3"}, []string{"zone-a", "zone-a", "zone-a"}), withOverride("zone-a")},
		},
		{
			name:        "with the label override, a member in another zone is rejected",
			objects:     []runtime.Object{placedRun([]string{"pg-1", "pg-2", "pg-3"}, []string{"zone-a", "zone-b", "zone-a"}), withOverride("zone-a")},
			expectedErr: "member cb-0001 was backed up in zone zone-b but server class data-index in cluster target runs in zone zone-a",
		},
		{
			name:            "an older run into a target with server groups warns",
			objects:         []runtime.Object{completeRun, withServerGroups(threeZones, nil)},
			expectedWarning: "the run doesn't record which server group each member was in, so cluster target's members may not go back to the same server groups",
		},
		{
			name:    "an older run into a target without server groups doesn't warn",
			objects: []runtime.Object{completeRun, newCluster},
		},
		{
			name:        "with the label override, a run that didn't record zones is rejected",
			objects:     []runtime.Object{placedRun(noZones, noZones), withOverride("zone-a")},
			expectedErr: "member cb-0000's backup doesn't record its zone, which cluster target needs because serverGroupsLabelOverride is set",
		},
		{
			name:        "different admin user is rejected",
			objects:     []runtime.Object{completeRun, withAdminSecret},
			secrets:     []runtime.Object{adminSecret("my-backup-run-admin", "Administrator", "old"), adminSecret("auth", "admin2", "new")},
			expectedErr: "the backup was taken with admin user Administrator but cluster target's admin secret auth has user admin2",
		},
		{
			name:    "same admin user with a different password is valid",
			objects: []runtime.Object{completeRun, withAdminSecret},
			secrets: []runtime.Object{adminSecret("my-backup-run-admin", "Administrator", "old"), adminSecret("auth", "Administrator", "new")},
		},
		{
			name:    "run taken before the admin login was saved is valid",
			objects: []runtime.Object{completeRun, withAdminSecret},
			secrets: []runtime.Object{adminSecret("auth", "admin2", "new")},
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			client := k8sfake.NewSimpleClientset(testcase.secrets...)

			served := testcase.served
			if served == nil {
				served = snapshotAPI
			}

			discovery := client.Discovery().(*discoveryfake.FakeDiscovery)
			for _, groupVersion := range served {
				discovery.Resources = append(discovery.Resources, &metav1.APIResourceList{GroupVersion: groupVersion})
			}

			v := types.New(client, couchbasefake.NewSimpleClientset(testcase.objects...), &types.ValidatorOptions{ValidateSecrets: true})

			runName := "my-backup-run"
			if testcase.runName == "-" {
				runName = ""
			}

			restore := &couchbasev2.CouchbaseSnapshotBackupRestore{
				ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: namespace},
				Spec: couchbasev2.CouchbaseSnapshotBackupRestoreSpec{
					BackupName: "my-backup",
					RunName:    runName,
					Target: couchbasev2.CouchbaseSnapshotBackupRestoreTarget{
						Name:                 "target",
						AcknowledgeDataLoss:  testcase.acknowledge,
						AcknowledgeBucketGap: testcase.acknowledgeGap,
					},
				},
			}

			warnings, err := CheckConstraintsSnapshotBackupRestore(v, restore)

			checkSnapshotBackupRestoreResult(t, warnings, err, testcase.expectedErr, testcase.expectedWarning)
		})
	}
}

// checkSnapshotBackupRestoreResult checks a restore validation gave the error, or the warning,
// that the test case expected.
func checkSnapshotBackupRestoreResult(t *testing.T, warnings []string, err error, expectedErr, expectedWarning string) {
	t.Helper()

	if expectedErr != "" {
		if err == nil || !strings.Contains(err.Error(), expectedErr) {
			t.Errorf("expected an error containing %q, got %v", expectedErr, err)
		}

		return
	}

	if err != nil {
		t.Errorf("expected no error, got %v", err)
	}

	switch {
	case expectedWarning == "" && len(warnings) != 0:
		t.Errorf("expected no warnings, got %v", warnings)
	case expectedWarning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], expectedWarning)):
		t.Errorf("expected a warning containing %q, got %v", expectedWarning, warnings)
	}
}

// TestCheckImmutableFieldsSnapshotBackupRestore checks a restore's spec can't be changed once
// it's created.
func TestCheckImmutableFieldsSnapshotBackupRestore(t *testing.T) {
	yes := true

	restore := func(change func(*couchbasev2.CouchbaseSnapshotBackupRestoreSpec)) *couchbasev2.CouchbaseSnapshotBackupRestore {
		r := &couchbasev2.CouchbaseSnapshotBackupRestore{
			ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "default"},
			Spec: couchbasev2.CouchbaseSnapshotBackupRestoreSpec{
				BackupName: "my-backup",
				RunName:    "my-backup-run",
				Target:     couchbasev2.CouchbaseSnapshotBackupRestoreTarget{Name: "target"},
			},
		}

		if change != nil {
			change(&r.Spec)
		}

		return r
	}

	testcases := []struct {
		name      string
		change    func(*couchbasev2.CouchbaseSnapshotBackupRestoreSpec)
		expectErr bool
	}{
		{
			name: "unchanged spec",
		},
		{
			name:      "different run",
			change:    func(s *couchbasev2.CouchbaseSnapshotBackupRestoreSpec) { s.RunName = "other-run" },
			expectErr: true,
		},
		{
			name:      "different target",
			change:    func(s *couchbasev2.CouchbaseSnapshotBackupRestoreSpec) { s.Target.Name = "other" },
			expectErr: true,
		},
		{
			name:      "acknowledgeDataLoss added",
			change:    func(s *couchbasev2.CouchbaseSnapshotBackupRestoreSpec) { s.Target.AcknowledgeDataLoss = &yes },
			expectErr: true,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			err := CheckImmutableFieldsSnapshotBackupRestore(restore(nil), restore(testcase.change))

			if testcase.expectErr && err == nil {
				t.Errorf("expected an error, got none")
			}

			if !testcase.expectErr && err != nil {
				t.Errorf("expected no error, got %v", err)
			}
		})
	}
}

func TestCheckConstraintAutoFailoverMaxCountDeprecated(t *testing.T) {
	testcases := []struct {
		name        string
		image       string
		maxCount    uint64
		expectsWarn bool
	}{
		{name: "changed on 8.5 warns", image: "couchbase/server:8.5.0", maxCount: 3, expectsWarn: true},
		{name: "default on 8.5 is silent", image: "couchbase/server:8.5.0", maxCount: 1},
		{name: "changed before 8.5 is silent", image: "couchbase/server:8.0.0", maxCount: 3},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Image: tc.image,
					ClusterSettings: couchbasev2.ClusterConfig{
						AutoFailoverMaxCount: tc.maxCount,
					},
				},
			}

			warnings, err := checkConstraintAutoFailoverMaxCountDeprecated(nil, cluster)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := len(warnings) > 0; got != tc.expectsWarn {
				t.Errorf("expected warning %v, got %v", tc.expectsWarn, warnings)
			}
		})
	}
}

func TestCheckConstraintServerVersionDeprecated(t *testing.T) {
	testcases := []struct {
		name        string
		image       string
		expectsWarn bool
		expectsErr  bool
	}{
		{name: "7.0 warns", image: "couchbase/server:7.0.4", expectsWarn: true},
		{name: "7.1 warns", image: "couchbase/server:7.1.6", expectsWarn: true},
		{name: "7.2 warns", image: "couchbase/server:7.2.4", expectsWarn: true},
		{name: "7.2 with edition warns", image: "couchbase/server:enterprise-7.2.4", expectsWarn: true},
		{name: "7.6 is silent", image: "couchbase/server:7.6.0"},
		{name: "8.0 is silent", image: "couchbase/server:8.0.0"},
		{name: "unknown digest is silent", image: "couchbase/server@sha256:0000000000000000000000000000000000000000000000000000000000000000"},
		{name: "no tag errors", image: "couchbase/server", expectsErr: true},
		{name: "latest tag errors", image: "couchbase/server:latest", expectsErr: true},
		{name: "short version errors", image: "couchbase/server:7.2", expectsErr: true},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				Spec: couchbasev2.ClusterSpec{
					Image: tc.image,
				},
			}

			warnings, err := checkConstraintServerVersionDeprecated(nil, cluster)
			if tc.expectsErr {
				if err == nil {
					t.Fatalf("expected error, got none")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := len(warnings) > 0; got != tc.expectsWarn {
				t.Errorf("expected warning %v, got %v", tc.expectsWarn, warnings)
			}
		})
	}
}

func TestNamesUniqueSameResourceReachedTwice(t *testing.T) {
	labels := map[string]string{"cluster": "cb"}
	selector := &metav1.LabelSelector{MatchLabels: labels}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels}
	}

	collectionGroup := func(name string, names ...couchbasev2.ScopeOrCollectionName) runtime.Object {
		return &couchbasev2.CouchbaseCollectionGroup{ObjectMeta: meta(name), Spec: couchbasev2.CouchbaseCollectionGroupSpec{Names: names}}
	}

	scopeGroup := func(name string, names ...couchbasev2.ScopeOrCollectionName) runtime.Object {
		return &couchbasev2.CouchbaseScopeGroup{ObjectMeta: meta(name), Spec: couchbasev2.CouchbaseScopeGroupSpec{Names: names}}
	}

	// Each case references grp-a / scope-a by name and also selects everything labelled.
	collections := &couchbasev2.CollectionSelector{
		Resources: []couchbasev2.CollectionLocalObjectReference{{Kind: couchbasev2.CollectionGroupCRDResourceKind, Name: "grp-a"}},
		Selector:  selector,
	}

	scopes := &couchbasev2.ScopeSelector{
		Resources: []couchbasev2.ScopeLocalObjectReference{{Kind: couchbasev2.ScopeGroupCRDResourceKind, Name: "scope-a"}},
		Selector:  selector,
	}

	checkCollections := func(v *types.Validator) error {
		return checkScopeCollectionsUnique(v, "default", couchbasev2.ScopeGroupCRDResourceKind, "scope-grp", collections, nameFirstDefinition{})
	}

	checkScopes := func(v *types.Validator) error {
		return checkBucketScopesUnique(v, "default", couchbasev2.BucketCRDResourceKind, "bucket0", scopes, nameFirstDefinition{})
	}

	testcases := []struct {
		name        string
		objects     []runtime.Object
		check       func(v *types.Validator) error
		expectedErr string
	}{
		{
			name:    "collection group referenced and selected",
			objects: []runtime.Object{collectionGroup("grp-a", "coll0", "coll1")},
			check:   checkCollections,
		},
		{
			name:        "collection name in two collection groups",
			objects:     []runtime.Object{collectionGroup("grp-a", "coll0"), collectionGroup("grp-b", "coll0")},
			check:       checkCollections,
			expectedErr: "redefined by CouchbaseCollectionGroup/grp-b, first seen in CouchbaseCollectionGroup/grp-a",
		},
		{
			name:    "scope group referenced and selected",
			objects: []runtime.Object{scopeGroup("scope-a", "scope0")},
			check:   checkScopes,
		},
		{
			name:        "scope name in two scope groups",
			objects:     []runtime.Object{scopeGroup("scope-a", "scope0"), scopeGroup("scope-b", "scope0")},
			check:       checkScopes,
			expectedErr: "redefined by CouchbaseScopeGroup/scope-b, first seen in CouchbaseScopeGroup/scope-a",
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(testcase.objects...), nil)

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

func TestCheckClusterVersionUpgradePathOffline(t *testing.T) {
	offline := couchbasev2.OfflineUpgrade

	cluster := func(image string, indexNodes bool, process *couchbasev2.UpgradeProcess) *couchbasev2.CouchbaseCluster {
		services := []couchbasev2.Service{couchbasev2.DataService}
		if indexNodes {
			services = append(services, couchbasev2.IndexService)
		}
		c := &couchbasev2.CouchbaseCluster{
			Spec: couchbasev2.ClusterSpec{
				Image:          image,
				Servers:        []couchbasev2.ServerConfig{{Name: "data", Size: 3, Services: services}},
				UpgradeProcess: process,
			},
		}
		return c
	}

	t.Run("Offline process applies offline rules on a running cluster", func(t *testing.T) {
		// 7.1 -> 7.6.0 with index nodes: online allows it (via swap), but the
		// offline path must reject (a wake cannot swap; plasma migration).
		prev := cluster("couchbase/server:7.1.0", true, &offline)
		curr := cluster("couchbase/server:7.6.0", true, &offline)
		err := checkClusterVersionUpgradePath(prev, curr)
		if err == nil || !strings.Contains(err.Error(), "7.6.2 or later") {
			t.Errorf("expected Offline 7.1->7.6.0 with index nodes to be rejected, got: %v", err)
		}
	})

	t.Run("same jump without Offline process uses online rules (allowed)", func(t *testing.T) {
		prev := cluster("couchbase/server:7.1.0", true, nil)
		curr := cluster("couchbase/server:7.6.0", true, nil)
		if err := checkClusterVersionUpgradePath(prev, curr); err != nil {
			t.Errorf("expected online 7.1->7.6.0 to be allowed, got: %v", err)
		}
	})

	t.Run("Offline process allows a valid offline jump", func(t *testing.T) {
		prev := cluster("couchbase/server:7.1.0", false, &offline)
		curr := cluster("couchbase/server:7.6.2", false, &offline)
		if err := checkClusterVersionUpgradePath(prev, curr); err != nil {
			t.Errorf("expected Offline 7.1->7.6.2 to be allowed, got: %v", err)
		}
	})

	t.Run("hibernate and image in one edit applies offline rules", func(t *testing.T) {
		prev := cluster("couchbase/server:7.1.0", true, nil)
		curr := cluster("couchbase/server:7.6.0", true, nil)
		curr.Spec.Hibernate = true
		err := checkClusterVersionUpgradePath(prev, curr)
		if err == nil || !strings.Contains(err.Error(), "7.6.2 or later") {
			t.Errorf("expected hibernate + 7.1->7.6.0 with index nodes to be rejected, got: %v", err)
		}
	})
}

// TestCheckConstraintExternalMigrationTLS checks a migration from an external cluster with
// spec.networking.dns needs TLS, and other clusters don't.
func TestCheckConstraintExternalMigrationTLS(t *testing.T) {
	c := &couchbasev2.CouchbaseCluster{}
	c.Spec.Migration = &couchbasev2.ClusterAssimilationSpec{UnmanagedClusterHost: "other-cluster.example.com"}
	c.Spec.Networking.DNS = &couchbasev2.DNS{Domain: "example.com"}

	if err := checkConstraintExternalMigrationTLS(nil, c); err == nil {
		t.Errorf("expected an external migration without TLS to be refused")
	}

	c.Spec.Networking.TLS = &couchbasev2.TLSPolicy{SecretSource: &couchbasev2.TLSSecretSource{ServerSecretName: "staging-tls"}}
	if err := checkConstraintExternalMigrationTLS(nil, c); err != nil {
		t.Errorf("expected an external migration with TLS to be allowed, got %v", err)
	}

	c.Spec.Networking.DNS = nil
	c.Spec.Networking.TLS = nil
	if err := checkConstraintExternalMigrationTLS(nil, c); err != nil {
		t.Errorf("expected a migration without external dns to be allowed, got %v", err)
	}
}

func TestCheckConstraintOfflineUpgradeHasVolumes(t *testing.T) {
	offline := couchbasev2.OfflineUpgrade

	c := &couchbasev2.CouchbaseCluster{
		Spec: couchbasev2.ClusterSpec{
			Servers:        []couchbasev2.ServerConfig{{Name: "data", Size: 3, Services: []couchbasev2.Service{couchbasev2.DataService}}},
			UpgradeProcess: &offline,
		},
	}

	if err := checkConstraintOfflineUpgradeHasVolumes(nil, c); err == nil {
		t.Errorf("expected Offline without volumes to be rejected")
	}

	c.Spec.Servers[0].VolumeMounts = &couchbasev2.VolumeMounts{DefaultClaim: "default"}
	if err := checkConstraintOfflineUpgradeHasVolumes(nil, c); err != nil {
		t.Errorf("expected Offline with volumes to be allowed, got: %v", err)
	}
}

func TestCheckClusterUpgradePrerequisitesHibernatedMemcached(t *testing.T) {
	cluster := func(image string) *couchbasev2.CouchbaseCluster {
		hasMemcached := true
		c := &couchbasev2.CouchbaseCluster{Spec: couchbasev2.ClusterSpec{Hibernate: true, Image: image}}
		c.Status.SetHibernatingCondition("test")
		c.Status.HibernatedWithMemcachedBuckets = &hasMemcached
		return c
	}

	// Unmanaged buckets, so only the recorded condition knows about them.
	if err := checkClusterUpgradePrerequisites(nil, cluster("couchbase/server:7.6.4"), cluster("couchbase/server:8.0.0")); err == nil {
		t.Errorf("expected 7.6.4->8.0.0 to be rejected while hibernated with memcached buckets")
	}

	if err := checkClusterUpgradePrerequisites(nil, cluster("couchbase/server:7.6.4"), cluster("couchbase/server:7.6.5")); err != nil {
		t.Errorf("expected 7.6.4->7.6.5 to be allowed, got: %v", err)
	}

	clean, none := cluster("couchbase/server:7.6.4"), false
	clean.Status.HibernatedWithMemcachedBuckets = &none
	if err := checkClusterUpgradePrerequisites(nil, clean, cluster("couchbase/server:8.0.0")); err != nil {
		t.Errorf("expected 7.6.4->8.0.0 to be allowed when hibernated without memcached buckets, got: %v", err)
	}

	// Hibernated before buckets were recorded: unknown, so assume some.
	legacy := cluster("couchbase/server:7.6.4")
	legacy.Status.HibernatedWithMemcachedBuckets = nil
	if err := checkClusterUpgradePrerequisites(nil, legacy, cluster("couchbase/server:8.0.0")); err == nil {
		t.Errorf("expected 7.6.4->8.0.0 to be rejected for a cluster hibernated before buckets were recorded")
	}
}

func TestCheckChangeConstraintsHibernate(t *testing.T) {
	hibernating := func() *couchbasev2.CouchbaseCluster {
		c := &couchbasev2.CouchbaseCluster{
			Spec: couchbasev2.ClusterSpec{
				Hibernate: true,
				Image:     "couchbase/server:7.6.0",
				Servers:   []couchbasev2.ServerConfig{{Name: "data", Size: 3}},
				Upgrade:   &couchbasev2.UpgradeSpec{PreviousVersionPodCount: 2},
			},
		}
		c.Status.ClusterID = "f50608c895e226375ef4a3a6fb76229f"
		c.Status.SetHibernatingCondition("test")
		return c
	}

	t.Run("never set up cluster accepts any change", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		cur.Status.ClusterID = ""
		upd.Spec.Servers[0].Size = 5
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected a never set up hibernated cluster to be changeable, got: %v", err)
		}
	})

	t.Run("top-level image change is allowed", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Image = "couchbase/server:8.0.0"
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected image change during hibernation to be allowed, got: %v", err)
		}
	})

	t.Run("per-server-class image change is rejected", func(t *testing.T) {
		// spec.servers[].image is deprecated and the offline wake only honours
		// the top-level spec.image, so a per-class change must be rejected.
		cur, upd := hibernating(), hibernating()
		upd.Spec.Servers[0].Image = "couchbase/server:8.0.0"
		err := checkChangeConstraintsHibernate(cur, upd)
		if err == nil || !strings.Contains(err.Error(), "only spec.image") {
			t.Errorf("expected per-class image change during hibernation to be rejected, got: %v", err)
		}
	})

	t.Run("non-image change is rejected", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Servers[0].Size = 5
		err := checkChangeConstraintsHibernate(cur, upd)
		if err == nil || !strings.Contains(err.Error(), "only spec.image") {
			t.Errorf("expected size change during hibernation to be rejected, got: %v", err)
		}
	})

	t.Run("previousVersionPodCount decrease is allowed", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Upgrade.PreviousVersionPodCount = 0
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected previousVersionPodCount decrease during hibernation to be allowed, got: %v", err)
		}
	})

	t.Run("image change plus previousVersionPodCount decrease is allowed", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Image = "couchbase/server:8.0.0"
		upd.Spec.Upgrade.PreviousVersionPodCount = 1
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected image change + PVPC decrease during hibernation to be allowed, got: %v", err)
		}
	})

	t.Run("previousVersionPodCount increase is rejected", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Upgrade.PreviousVersionPodCount = 3
		err := checkChangeConstraintsHibernate(cur, upd)
		if err == nil || !strings.Contains(err.Error(), "only spec.image") {
			t.Errorf("expected previousVersionPodCount increase during hibernation to be rejected, got: %v", err)
		}
	})

	t.Run("operator-driven Offline hibernation is protected too", func(t *testing.T) {
		// spec.hibernate is never set for an Offline upgrade: the operator
		// hibernates the cluster itself and only sets the condition.
		cur, upd := hibernating(), hibernating()
		cur.Spec.Hibernate, upd.Spec.Hibernate = false, false
		upd.Spec.Servers[0].Size = 5

		err := checkChangeConstraintsHibernate(cur, upd)
		if err == nil || !strings.Contains(err.Error(), "only spec.image") {
			t.Errorf("expected size change during an Offline hibernation to be rejected, got: %v", err)
		}
	})

	t.Run("upgradeProcess change is rejected while hibernating", func(t *testing.T) {
		// Not needed: an Offline hibernation wakes on the next reconcile.
		cur, upd := hibernating(), hibernating()
		cur.Spec.Hibernate, upd.Spec.Hibernate = false, false
		cur.Spec.Upgrade.UpgradeProcess = couchbasev2.OfflineUpgrade
		upd.Spec.Upgrade.UpgradeProcess = couchbasev2.InPlaceUpgrade

		err := checkChangeConstraintsHibernate(cur, upd)
		if err == nil || !strings.Contains(err.Error(), "only spec.image") {
			t.Errorf("expected upgradeProcess change during hibernation to be rejected, got: %v", err)
		}
	})

	t.Run("no constraint applies when not hibernating", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		cur.Status = couchbasev2.ClusterStatus{}
		upd.Status = couchbasev2.ClusterStatus{}
		upd.Spec.Servers[0].Size = 5
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected no constraint when not hibernating, got: %v", err)
		}
	})

	t.Run("changes allowed when disabling hibernation", func(t *testing.T) {
		cur, upd := hibernating(), hibernating()
		upd.Spec.Hibernate = false
		upd.Spec.Servers[0].Size = 5
		if err := checkChangeConstraintsHibernate(cur, upd); err != nil {
			t.Errorf("expected changes allowed when leaving hibernation, got: %v", err)
		}
	})
}

// TestCheckConstraintsCouchbaseUserUnusableAuthSecret checks that a local user
// whose password secret does not exist yet, or has no password in it, is
// admitted with a warning. Resources applied together have no ordering, and the
// Operator holds such a user back by itself without blocking any other user.
// The user is selected by an RBAC-managed cluster with no password policy,
// which is exactly the setup where this used to be admitted in silence.
func TestCheckConstraintsCouchbaseUserUnusableAuthSecret(t *testing.T) {
	const (
		namespace  = "default"
		secretName = "user-password"
	)

	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cluster",
			Namespace: namespace,
		},
		Spec: couchbasev2.ClusterSpec{
			Image: "couchbase/server:8.0.4",
			Security: couchbasev2.CouchbaseClusterSecuritySpec{
				RBAC: couchbasev2.RBAC{
					Managed: true,
				},
			},
		},
	}

	user := &couchbasev2.CouchbaseUser{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "user",
			Namespace: namespace,
		},
		Spec: couchbasev2.CouchbaseUserSpec{
			AuthDomain: couchbasev2.InternalAuthDomain,
			AuthSecret: secretName,
		},
	}

	newSecret := func(data map[string][]byte) *v1.Secret {
		return &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: namespace,
			},
			Data: data,
		}
	}

	testcases := []struct {
		name            string
		secret          runtime.Object
		validateSecrets bool
		expectedWarning string
	}{
		{
			name:            "missing secret is admitted with a warning",
			secret:          nil,
			validateSecrets: true,
			expectedWarning: "secret user-password referenced by spec.authSecret for user `user` does not exist",
		},
		{
			name:            "secret without a password is admitted with a warning",
			secret:          newSecret(map[string][]byte{"username": []byte("user")}),
			validateSecrets: true,
			expectedWarning: "secret user-password referenced by spec.authSecret for user `user` has no password key",
		},
		{
			name:            "existing secret is admitted without a warning",
			secret:          newSecret(map[string][]byte{constants.AuthSecretPasswordKey: []byte("password")}),
			validateSecrets: true,
		},
		{
			name:            "secret validation disabled skips the check entirely",
			secret:          nil,
			validateSecrets: false,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			var objects []runtime.Object
			if testcase.secret != nil {
				objects = append(objects, testcase.secret)
			}

			v := types.New(k8sfake.NewSimpleClientset(objects...), couchbasefake.NewSimpleClientset(cluster.DeepCopy()),
				&types.ValidatorOptions{ValidateSecrets: testcase.validateSecrets})

			warnings, err := CheckConstraintsCouchbaseUser(v, user.DeepCopy())
			if err != nil {
				t.Fatalf("expected the user to be admitted but got: %s", err.Error())
			}

			joinedWarnings := strings.Join(warnings, "; ")

			switch {
			case testcase.expectedWarning == "" && len(warnings) != 0:
				t.Errorf("expected no warnings but got: %s", joinedWarnings)
			case testcase.expectedWarning != "" && !strings.Contains(joinedWarnings, testcase.expectedWarning):
				t.Errorf("expected warning containing %q but got %q", testcase.expectedWarning, joinedWarnings)
			}
		})
	}
}

// TestCheckConstraintEncryptionKeysOtherVersion checks other encryption is rejected before 8.5.
func TestCheckConstraintEncryptionKeysOtherVersion(t *testing.T) {
	testcases := []struct {
		name        string
		image       string
		expectedErr string
	}{
		{
			name:        "rejected on 8.0",
			image:       "couchbase/server:8.0.0",
			expectedErr: "spec.security.encryptionAtRest.other requires Couchbase Server " + constants.MinimumVersionForOtherEncryptionAtRest,
		},
		{
			name:  "allowed on 8.5",
			image: "couchbase/server:" + constants.MinimumVersionForOtherEncryptionAtRest,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			cluster := &couchbasev2.CouchbaseCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
				Spec: couchbasev2.ClusterSpec{
					Image: testcase.image,
				},
			}

			cluster.Spec.Security.EncryptionAtRest = &couchbasev2.EncryptionAtRestSpec{
				Managed:       true,
				Configuration: &couchbasev2.EncryptionAtRestUsageConfiguration{Enabled: true},
				Other:         &couchbasev2.EncryptionAtRestUsageConfiguration{Enabled: true},
			}

			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(cluster), nil)

			_, err := checkConstraintEncryptionKeys(v, cluster)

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

// TestBucketsThrottleReservedWarning checks that going over the cluster's nodeCapacity gives a
// warning whether the cluster or a bucket is applied, and that the new value of a bucket is
// counted instead of the saved one.
func TestBucketsThrottleReservedWarning(t *testing.T) {
	const namespace = "default"

	int64Ptr := func(v int64) *int64 { return &v }

	newCluster := func(managed bool) *couchbasev2.CouchbaseCluster {
		return &couchbasev2.CouchbaseCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace},
			Spec: couchbasev2.ClusterSpec{
				Image:   "couchbase/server:8.5.0",
				Buckets: couchbasev2.Buckets{Managed: managed},
				ClusterSettings: couchbasev2.ClusterConfig{
					Data: &couchbasev2.CouchbaseClusterDataSettings{
						KVThrottle: &couchbasev2.KVThrottleSettings{NodeCapacity: int64Ptr(10000)},
					},
				},
			},
		}
	}

	newBucket := func(name string, reserved int64) *couchbasev2.CouchbaseBucket {
		return &couchbasev2.CouchbaseBucket{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       couchbasev2.CouchbaseBucketSpec{ThrottleReserved: int64Ptr(reserved)},
		}
	}

	newEphemeral := func(name string, reserved int64) *couchbasev2.CouchbaseEphemeralBucket {
		return &couchbasev2.CouchbaseEphemeralBucket{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
			Spec:       couchbasev2.CouchbaseEphemeralBucketSpec{ThrottleReserved: int64Ptr(reserved)},
		}
	}

	testcases := []struct {
		name          string
		managed       bool
		savedLogs     int64
		applied       couchbasev2.AbstractBucket // nil means the cluster is applied
		expectWarning bool
	}{
		{name: "cluster applied, total fits", managed: true, savedLogs: 1000},
		{name: "cluster applied, total too high", managed: true, savedLogs: 5000, expectWarning: true},
		{name: "cluster applied, buckets not managed", managed: false, savedLogs: 5000},
		{name: "bucket raised, total too high", managed: true, savedLogs: 1000, applied: newBucket("logs", 5000), expectWarning: true},
		{name: "bucket lowered, total fits again", managed: true, savedLogs: 5000, applied: newBucket("logs", 1000)},
		{name: "ephemeral bucket added, total too high", managed: true, savedLogs: 1000, applied: newEphemeral("cache", 5000), expectWarning: true},
		{name: "bucket applied, buckets not managed", managed: false, savedLogs: 1000, applied: newBucket("logs", 5000)},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newCluster(tc.managed)
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(
				cluster, newBucket("orders", 6000), newBucket("logs", tc.savedLogs)), nil)

			var warnings []string

			var err error

			if tc.applied == nil {
				warnings, err = checkConstraintBucketsThrottleReservedWithinNodeCapacity(v, cluster)
			} else {
				warnings, err = checkBucketThrottleReserved(v, tc.applied, nil)
			}

			if err != nil {
				t.Fatalf("expected no error, got: %v", err)
			}

			if got := len(warnings) > 0; got != tc.expectWarning {
				t.Errorf("expected a warning: %t, got: %v", tc.expectWarning, warnings)
			}
		})
	}
}

// TestThrottleVersionCheck checks that the KV rate limiting fields are rejected on the cluster and
// on both bucket types below Couchbase Server 8.5.0, and allowed from 8.5.0.
func TestThrottleVersionCheck(t *testing.T) {
	const namespace = "default"

	value := int64(1000)

	newCluster := func(image string) *couchbasev2.CouchbaseCluster {
		return &couchbasev2.CouchbaseCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: namespace},
			Spec: couchbasev2.ClusterSpec{
				Image:   image,
				Buckets: couchbasev2.Buckets{Managed: true},
			},
		}
	}

	checks := []struct {
		name string
		run  func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error
	}{
		{
			name: "cluster kvThrottle",
			run: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error {
				cluster.Spec.ClusterSettings.Data = &couchbasev2.CouchbaseClusterDataSettings{KVThrottle: &couchbasev2.KVThrottleSettings{}}
				return checkConstraintKVThrottleVersion(v, cluster)
			},
		},
		{
			name: "couchbase bucket throttleReserved",
			run: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error {
				return checkBucketUnsupportedFields(v, &couchbasev2.CouchbaseBucket{Spec: couchbasev2.CouchbaseBucketSpec{ThrottleReserved: &value}}, cluster)
			},
		},
		{
			name: "couchbase bucket throttleHardLimit",
			run: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error {
				return checkBucketUnsupportedFields(v, &couchbasev2.CouchbaseBucket{Spec: couchbasev2.CouchbaseBucketSpec{ThrottleHardLimit: &value}}, cluster)
			},
		},
		{
			name: "ephemeral bucket throttleReserved",
			run: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error {
				return checkEphemeralBucketUnsupportedFields(v, &couchbasev2.CouchbaseEphemeralBucket{Spec: couchbasev2.CouchbaseEphemeralBucketSpec{ThrottleReserved: &value}}, cluster)
			},
		},
		{
			name: "ephemeral bucket throttleHardLimit",
			run: func(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) error {
				return checkEphemeralBucketUnsupportedFields(v, &couchbasev2.CouchbaseEphemeralBucket{Spec: couchbasev2.CouchbaseEphemeralBucketSpec{ThrottleHardLimit: &value}}, cluster)
			},
		},
	}

	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(), nil)

			if err := check.run(v, newCluster("couchbase/server:8.0.2")); err == nil || !strings.Contains(err.Error(), "8.5.0+") {
				t.Errorf("expected 8.0.2 to be rejected, got: %v", err)
			}

			if err := check.run(v, newCluster("couchbase/server:8.5.0")); err != nil {
				t.Errorf("expected 8.5.0 to be allowed, got: %v", err)
			}
		})
	}
}

// TestCheckImmutableFieldsVaultKey checks that a Vault key's address, key name and
// mount path can't change, but its timeout and client secret can, and that the
// same URL or mount path written differently is not a change.
func TestCheckImmutableFieldsVaultKey(t *testing.T) {
	vaultKey := func(change func(*couchbasev2.CouchbaseEncryptionKeyVault)) *couchbasev2.CouchbaseEncryptionKey {
		vault := &couchbasev2.CouchbaseEncryptionKeyVault{
			URL:          "https://vault:8200",
			KeyName:      "mykey",
			MountPath:    "/transit",
			TimeoutInMs:  30000,
			ClientSecret: "vaultlogin",
		}
		change(vault)

		return &couchbasev2.CouchbaseEncryptionKey{
			Spec: couchbasev2.CouchbaseEncryptionKeySpec{
				KeyType:  couchbasev2.CouchbaseEncryptionKeyTypeVault,
				VaultKey: vault,
			},
		}
	}

	prev := vaultKey(func(*couchbasev2.CouchbaseEncryptionKeyVault) {})

	cases := []struct {
		name    string
		change  func(*couchbasev2.CouchbaseEncryptionKeyVault)
		wantErr bool
	}{
		{name: "new url", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.URL = "https://other:8200" }, wantErr: true},
		{name: "new key name", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.KeyName = "otherkey" }, wantErr: true},
		{name: "new mount path", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.MountPath = "/other" }, wantErr: true},
		{name: "same mount path written differently", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.MountPath = "transit/" }, wantErr: false},
		{name: "same url with trailing slash", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.URL = "https://vault:8200/" }, wantErr: false},
		{name: "new timeout", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.TimeoutInMs = 5000 }, wantErr: false},
		{name: "new client secret", change: func(v *couchbasev2.CouchbaseEncryptionKeyVault) { v.ClientSecret = "newlogin" }, wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckImmutableFieldsEncryptionKey(prev, vaultKey(tc.change))
			if tc.wantErr != (err != nil) {
				t.Errorf("expected error %t, got %v", tc.wantErr, err)
			}
		})
	}
}

// TestCheckImmutableFieldsGCPKey checks a Google Cloud key's address can't
// change, but its timeout and secret can.
func TestCheckImmutableFieldsGCPKey(t *testing.T) {
	gcpKey := func(change func(*couchbasev2.CouchbaseEncryptionKeyGCP)) *couchbasev2.CouchbaseEncryptionKey {
		gcp := &couchbasev2.CouchbaseEncryptionKeyGCP{
			KeyResourceID: "projects/test/locations/global/keyRings/ring/cryptoKeys/key",
			TimeoutInMs:   30000,
		}
		change(gcp)

		return &couchbasev2.CouchbaseEncryptionKey{
			Spec: couchbasev2.CouchbaseEncryptionKeySpec{
				KeyType: couchbasev2.CouchbaseEncryptionKeyTypeGCP,
				GCPKey:  gcp,
			},
		}
	}

	prev := gcpKey(func(*couchbasev2.CouchbaseEncryptionKeyGCP) {})
	other := "projects/test/locations/global/keyRings/ring/cryptoKeys/other"

	cases := []struct {
		name    string
		change  func(*couchbasev2.CouchbaseEncryptionKeyGCP)
		wantErr bool
	}{
		{name: "new address", change: func(g *couchbasev2.CouchbaseEncryptionKeyGCP) { g.KeyResourceID = other }, wantErr: true},
		{name: "new timeout", change: func(g *couchbasev2.CouchbaseEncryptionKeyGCP) { g.TimeoutInMs = 5000 }, wantErr: false},
		{name: "new secret", change: func(g *couchbasev2.CouchbaseEncryptionKeyGCP) { g.CredentialsSecret = "gcp" }, wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckImmutableFieldsEncryptionKey(prev, gcpKey(tc.change))
			if tc.wantErr != (err != nil) {
				t.Errorf("expected error %t, got %v", tc.wantErr, err)
			}
		})
	}
}

// TestCheckImmutableFieldsAzureKey checks an Azure key's address and lock type
// can't change, but its logins and timeout can.
func TestCheckImmutableFieldsAzureKey(t *testing.T) {
	azureKey := func(change func(*couchbasev2.CouchbaseEncryptionKeyAzure)) *couchbasev2.CouchbaseEncryptionKey {
		azure := &couchbasev2.CouchbaseEncryptionKeyAzure{
			KeyURL:              "https://test.vault.azure.net/keys/key",
			EncryptionAlgorithm: "RSAOAEP256",
			TimeoutInMs:         30000,
		}
		change(azure)

		return &couchbasev2.CouchbaseEncryptionKey{
			Spec: couchbasev2.CouchbaseEncryptionKeySpec{
				KeyType:  couchbasev2.CouchbaseEncryptionKeyTypeAzure,
				AzureKey: azure,
			},
		}
	}

	prev := azureKey(func(*couchbasev2.CouchbaseEncryptionKeyAzure) {})
	other := "https://test.vault.azure.net/keys/other"
	logins := []couchbasev2.CouchbaseEncryptionKeyAzureLogin{couchbasev2.AzureLoginManagedIdentity}

	cases := []struct {
		name    string
		change  func(*couchbasev2.CouchbaseEncryptionKeyAzure)
		wantErr bool
	}{
		{name: "new address", change: func(a *couchbasev2.CouchbaseEncryptionKeyAzure) { a.KeyURL = other }, wantErr: true},
		{name: "new lock type", change: func(a *couchbasev2.CouchbaseEncryptionKeyAzure) { a.EncryptionAlgorithm = "A256GCM" }, wantErr: true},
		{name: "new logins", change: func(a *couchbasev2.CouchbaseEncryptionKeyAzure) { a.CredentialsChain = logins }, wantErr: false},
		{name: "new timeout", change: func(a *couchbasev2.CouchbaseEncryptionKeyAzure) { a.TimeoutInMs = 5000 }, wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckImmutableFieldsEncryptionKey(prev, azureKey(tc.change))
			if tc.wantErr != (err != nil) {
				t.Errorf("expected error %t, got %v", tc.wantErr, err)
			}
		})
	}
}

const relatedClustersNamespace = "default"

type clusterMutation func(*couchbasev2.CouchbaseCluster)

func relatedClustersTestCluster(name, version string, mutations ...clusterMutation) *couchbasev2.CouchbaseCluster {
	cluster := &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: relatedClustersNamespace},
		Spec:       couchbasev2.ClusterSpec{Image: "couchbase/server:" + version},
	}

	for _, mutate := range mutations {
		mutate(cluster)
	}

	return cluster
}

func withManagedBackup(image string, selector map[string]string) clusterMutation {
	return func(cluster *couchbasev2.CouchbaseCluster) {
		cluster.Spec.Backup = couchbasev2.Backup{Managed: true, Image: image}

		if selector != nil {
			cluster.Spec.Backup.Selector = &metav1.LabelSelector{MatchLabels: selector}
		}
	}
}

func withManagedRBAC(selector map[string]string) clusterMutation {
	return func(cluster *couchbasev2.CouchbaseCluster) {
		cluster.Spec.Security.RBAC = couchbasev2.RBAC{Managed: true}

		if selector != nil {
			cluster.Spec.Security.RBAC.Selector = &metav1.LabelSelector{MatchLabels: selector}
		}
	}
}

func withManagedBuckets(cluster *couchbasev2.CouchbaseCluster) {
	cluster.Spec.Buckets.Managed = true
}

func relatedClustersValidator(clusters ...*couchbasev2.CouchbaseCluster) *types.Validator {
	objects := make([]runtime.Object, 0, len(clusters))

	for _, cluster := range clusters {
		objects = append(objects, cluster)
	}

	return types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(objects...), &types.ValidatorOptions{})
}

func expectVerdict(t *testing.T, err error, expectedErr string) {
	t.Helper()

	switch {
	case expectedErr == "" && err != nil:
		t.Errorf("expected no error, got: %v", err)
	case expectedErr != "" && err == nil:
		t.Errorf("expected an error containing %q, got none", expectedErr)
	case expectedErr != "" && !strings.Contains(err.Error(), expectedErr):
		t.Errorf("expected an error containing %q, got: %v", expectedErr, err)
	}
}

func TestCheckConstraintRestoreContinuousBackupSupportedClusterSelection(t *testing.T) {
	const (
		goodImage   = "couchbase/operator-backup:1.7.0"
		oldImage    = "couchbase/operator-backup:1.6.0"
		versionErr  = "spec.continuousBackup can only be used with Couchbase Server 8.5.0+, cluster default/cb-bkrs-func is older"
		targetErr   = "spec.continuousBackup can only be used with Couchbase Server 8.5.0+, cluster default/cb-85 is older"
		imageErr    = "spec.continuousBackup requires a backup image of 1.7.0 or later"
		targetLabel = "cb-85"
	)

	target := func(version string) *couchbasev2.CouchbaseCluster {
		return relatedClustersTestCluster("cb-85", version, withManagedBackup(goodImage, map[string]string{"cluster": targetLabel}))
	}

	testcases := []struct {
		name        string
		clusters    []*couchbasev2.CouchbaseCluster
		expectedErr string
	}{
		{
			name: "an older cluster whose selector does not pick the restore is ignored",
			clusters: []*couchbasev2.CouchbaseCluster{
				target("8.5.0"),
				relatedClustersTestCluster("cb-bkrs-func", "8.0.2", withManagedBackup(goodImage, map[string]string{"cluster": "cb-bkrs-func"})),
			},
		},
		{
			name: "an older cluster that does not manage backups is ignored",
			clusters: []*couchbasev2.CouchbaseCluster{
				target("8.5.0"),
				relatedClustersTestCluster("cb-bkrs-func", "8.0.2"),
			},
		},
		{
			name: "an older cluster with no backup selector picks every restore, so it still rejects",
			clusters: []*couchbasev2.CouchbaseCluster{
				target("8.5.0"),
				relatedClustersTestCluster("cb-bkrs-func", "8.0.2", withManagedBackup(goodImage, nil)),
			},
			expectedErr: versionErr,
		},
		{
			name: "an older cluster whose selector picks the restore still rejects",
			clusters: []*couchbasev2.CouchbaseCluster{
				target("8.5.0"),
				relatedClustersTestCluster("cb-bkrs-func", "8.0.2", withManagedBackup(goodImage, map[string]string{"cluster": targetLabel})),
			},
			expectedErr: versionErr,
		},
		{
			name:        "the cluster that runs the restore is still checked",
			clusters:    []*couchbasev2.CouchbaseCluster{target("8.0.2")},
			expectedErr: targetErr,
		},
		{
			name: "an old backup image on a cluster that does not run the restore is ignored",
			clusters: []*couchbasev2.CouchbaseCluster{
				target("8.5.0"),
				relatedClustersTestCluster("other", "8.5.0", withManagedBackup(oldImage, map[string]string{"cluster": "other"})),
			},
		},
		{
			name: "an old backup image on the cluster that runs the restore is rejected",
			clusters: []*couchbasev2.CouchbaseCluster{
				relatedClustersTestCluster("cb-85", "8.5.0", withManagedBackup(oldImage, map[string]string{"cluster": targetLabel})),
			},
			expectedErr: imageErr,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			restore := &couchbasev2.CouchbaseBackupRestore{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "contbk-pitr",
					Namespace: relatedClustersNamespace,
					Labels:    map[string]string{"cluster": targetLabel},
				},
				Spec: couchbasev2.CouchbaseBackupRestoreSpec{
					ContinuousBackup: &couchbasev2.CouchbaseBackupRestoreContinuousBackup{
						Location:   "s3://cao-contbk/continuous",
						RestoreAll: true,
					},
				},
			}

			err := checkConstraintRestoreContinuousBackupSupported(relatedClustersValidator(testcase.clusters...), restore)
			expectVerdict(t, err, testcase.expectedErr)
		})
	}
}

func TestCheckCouchbaseGroupRBACConstraintsClusterSelection(t *testing.T) {
	const roleErr = "role user_admin_local in group admins requires Couchbase Server 8.0+"

	// The older cluster sorts first, so a check that only looks at the first cluster in the
	// namespace would get these wrong.
	older := func(selector map[string]string) *couchbasev2.CouchbaseCluster {
		return relatedClustersTestCluster("a-older", "7.6.0", withManagedRBAC(selector))
	}

	newer := relatedClustersTestCluster("b-newer", "8.0.0", withManagedRBAC(map[string]string{"cluster": "b-newer"}))

	testcases := []struct {
		name        string
		groupLabels map[string]string
		clusters    []*couchbasev2.CouchbaseCluster
		expectedErr string
	}{
		{
			name:        "a group for the newer cluster is not checked against the older one",
			groupLabels: map[string]string{"cluster": "b-newer"},
			clusters:    []*couchbasev2.CouchbaseCluster{older(map[string]string{"cluster": "a-older"}), newer},
		},
		{
			name:        "a group for the older cluster is checked against it",
			groupLabels: map[string]string{"cluster": "a-older"},
			clusters:    []*couchbasev2.CouchbaseCluster{older(map[string]string{"cluster": "a-older"}), newer},
			expectedErr: roleErr,
		},
		{
			name:        "an older cluster that does not manage RBAC is ignored",
			groupLabels: map[string]string{"cluster": "b-newer"},
			clusters:    []*couchbasev2.CouchbaseCluster{relatedClustersTestCluster("a-older", "7.6.0"), newer},
		},
		{
			name:        "an older cluster with no RBAC selector picks every group, so it still rejects",
			groupLabels: map[string]string{"cluster": "b-newer"},
			clusters:    []*couchbasev2.CouchbaseCluster{older(nil), newer},
			expectedErr: roleErr,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			group := &couchbasev2.CouchbaseGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "admins", Namespace: relatedClustersNamespace, Labels: testcase.groupLabels},
				Spec: couchbasev2.CouchbaseGroupSpec{
					Roles: []couchbasev2.Role{{Name: couchbasev2.RoleUserAdminLocal}},
				},
			}

			err := checkCouchbaseGroupRBACConstraints(relatedClustersValidator(testcase.clusters...), group)
			expectVerdict(t, err, testcase.expectedErr)
		})
	}
}

func TestCheckCrossClusterVersioningClusterSelection(t *testing.T) {
	const versionErr = "enableCrossClusterVersioning requires Couchbase Server version 7.6.0 or later"

	enabled := true

	testcases := []struct {
		name        string
		clusters    []*couchbasev2.CouchbaseCluster
		expectedErr string
	}{
		{
			name: "an older cluster that does not manage buckets is ignored",
			clusters: []*couchbasev2.CouchbaseCluster{
				relatedClustersTestCluster("older", "7.2.0"),
				relatedClustersTestCluster("newer", "7.6.0", withManagedBuckets),
			},
		},
		{
			name: "an older cluster that manages buckets still rejects",
			clusters: []*couchbasev2.CouchbaseCluster{
				relatedClustersTestCluster("older", "7.2.0", withManagedBuckets),
				relatedClustersTestCluster("newer", "7.6.0", withManagedBuckets),
			},
			expectedErr: versionErr,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			err := checkCrossClusterVersioning(relatedClustersValidator(testcase.clusters...), "bucket", relatedClustersNamespace, nil, &enabled)
			expectVerdict(t, err, testcase.expectedErr)
		})
	}
}

func TestCheckConstraintTemplateExistsForMount(t *testing.T) {
	c := &couchbasev2.CouchbaseCluster{
		Spec: couchbasev2.ClusterSpec{
			Servers: []couchbasev2.ServerConfig{
				{Name: "data-only", Size: 1, VolumeMounts: &couchbasev2.VolumeMounts{DefaultClaim: "couchbase-cluster-a"}},
				{Name: "idx-query", Size: 1, VolumeMounts: &couchbasev2.VolumeMounts{DefaultClaim: "good"}},
			},
			VolumeClaimTemplates: []couchbasev2.PersistentVolumeClaimTemplate{
				{ObjectMeta: couchbasev2.NamedObjectMeta{Name: "good"}},
			},
		},
	}

	err := checkConstraintTemplateExistsForMount(nil, c)
	if err == nil {
		t.Fatalf("expected an unknown claim template to be rejected")
	}

	want := `spec.servers[0].volumeMounts.default: "couchbase-cluster-a" should be one of [good]`
	if !strings.Contains(err.Error(), want) {
		t.Errorf("expected error to contain %q, got: %v", want, err)
	}

	c.Spec.Servers[0].VolumeMounts.DefaultClaim = "good"
	if err := checkConstraintTemplateExistsForMount(nil, c); err != nil {
		t.Errorf("expected a known claim template to be allowed, got: %v", err)
	}
}
