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
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	couchbasefake "github.com/couchbase/couchbase-operator/pkg/generated/clientset/versioned/fake"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

const credentialNamespace = "default"

func newCredential(name, secret string, labels map[string]string) *couchbasev2.CouchbaseCredential {
	return &couchbasev2.CouchbaseCredential{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: credentialNamespace, Labels: labels},
		Spec:       couchbasev2.CouchbaseCredentialSpec{Type: couchbasev2.CouchbaseCredentialTypeAWS, Secret: secret},
	}
}

func newCredentialSecret(name string, data map[string]string) *v1.Secret {
	secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: credentialNamespace}, Data: map[string][]byte{}}

	for key, value := range data {
		secret.Data[key] = []byte(value)
	}

	return secret
}

func newCredentialCluster(image string, credentials *couchbasev2.CouchbaseCredentialsSpec) *couchbasev2.CouchbaseCluster {
	return &couchbasev2.CouchbaseCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: credentialNamespace},
		Spec: couchbasev2.ClusterSpec{
			Image:    image,
			Security: couchbasev2.CouchbaseClusterSecuritySpec{Credentials: credentials},
		},
	}
}

var awsSecretData = map[string]string{"accessKeyId": "a", "secretAccessKey": "s", "region": "r"}

func TestCheckConstraintsCouchbaseCredential(t *testing.T) {
	selectAll := &couchbasev2.CouchbaseCredentialsSpec{}

	tests := []struct {
		name       string
		credential *couchbasev2.CouchbaseCredential
		objects    []runtime.Object
		secrets    []runtime.Object
		cluster    *couchbasev2.CouchbaseCluster
		wantErr    string
		wantWarn   string
	}{
		{
			name:       "valid",
			credential: newCredential("cred", "secret", nil),
			secrets:    []runtime.Object{newCredentialSecret("secret", awsSecretData)},
		},
		{
			name:       "missing secret",
			credential: newCredential("cred", "secret", nil),
			wantWarn:   "secret secret referenced by spec.secret does not exist",
		},
		{
			name:       "missing key",
			credential: newCredential("cred", "secret", nil),
			secrets:    []runtime.Object{newCredentialSecret("secret", map[string]string{"accessKeyId": "a", "region": "r"})},
			wantErr:    `secret key "secretAccessKey" is required`,
		},
		{
			name:       "unused key warns",
			credential: newCredential("cred", "secret", nil),
			secrets:    []runtime.Object{newCredentialSecret("secret", map[string]string{"accessKeyId": "a", "secretAccessKey": "s", "region": "r", "extra": "x"})},
			wantWarn:   "does not use, which are ignored: extra",
		},
		{
			name:       "no secret for a type with required keys",
			credential: newCredential("cred", "", nil),
			wantErr:    "spec.secret is required for credential type aws",
		},
		{
			name: "no secret for a type without fields",
			credential: &couchbasev2.CouchbaseCredential{
				ObjectMeta: metav1.ObjectMeta{Name: "cred", Namespace: credentialNamespace},
				Spec:       couchbasev2.CouchbaseCredentialSpec{Type: couchbasev2.CouchbaseCredentialTypeGCPADC},
			},
		},
		{
			name: "id too long",
			credential: func() *couchbasev2.CouchbaseCredential {
				credential := newCredential("cred", "secret", nil)
				credential.Spec.ID = strings.Repeat("a", 129)

				return credential
			}(),
			secrets: []runtime.Object{newCredentialSecret("secret", awsSecretData)},
			wantErr: "must not be longer than 128 characters",
		},
		{
			name: "expiry too soon is only checked on create and change",
			credential: func() *couchbasev2.CouchbaseCredential {
				credential := newCredential("cred", "secret", nil)
				credential.Spec.ExpiresAt = &metav1.Time{Time: time.Now().Add(time.Minute)}

				return credential
			}(),
			secrets: []runtime.Object{newCredentialSecret("secret", awsSecretData)},
		},
		{
			name: "being deleted is not validated",
			credential: func() *couchbasev2.CouchbaseCredential {
				credential := newCredential("cred", "secret", nil)
				credential.DeletionTimestamp = &metav1.Time{Time: time.Now()}

				return credential
			}(),
		},
		{
			name: "duplicate id on a selecting cluster",
			credential: func() *couchbasev2.CouchbaseCredential {
				credential := newCredential("cred", "secret", nil)
				credential.Spec.ID = "other"

				return credential
			}(),
			objects: []runtime.Object{newCredential("other", "secret", nil), newCredentialCluster("couchbase/server:8.5.0", selectAll)},
			secrets: []runtime.Object{newCredentialSecret("secret", awsSecretData)},
			wantErr: `credential ID "other" is also used by CouchbaseCredential other, and cluster cluster selects both`,
		},
		{
			name: "duplicate id checked against the given cluster only",
			credential: func() *couchbasev2.CouchbaseCredential {
				credential := newCredential("cred", "secret", nil)
				credential.Spec.ID = "other"

				return credential
			}(),
			objects: []runtime.Object{newCredential("other", "secret", map[string]string{"group": "b"})},
			secrets: []runtime.Object{newCredentialSecret("secret", awsSecretData)},
			cluster: newCredentialCluster("couchbase/server:8.5.0", &couchbasev2.CouchbaseCredentialsSpec{
				Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"cred"}},
			}),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(test.secrets...), couchbasefake.NewSimpleClientset(test.objects...), nil)

			var (
				warnings []string
				err      error
			)

			if test.cluster == nil {
				warnings, err = CheckConstraintsCouchbaseCredential(v, test.credential)
			} else {
				_, err = CheckConstraintsCouchbaseCredentialForReconcile(v, test.credential, test.cluster)
			}

			if test.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("error = %v, want one containing %q", err, test.wantErr)
			}

			if joined := strings.Join(warnings, "; "); test.wantWarn != "" && !strings.Contains(joined, test.wantWarn) {
				t.Errorf("warnings = %q, want one containing %q", joined, test.wantWarn)
			}
		})
	}
}

func TestCredentialExpiryConstraints(t *testing.T) {
	soon := &metav1.Time{Time: time.Now().Add(time.Minute)}
	later := &metav1.Time{Time: time.Now().Add(time.Hour)}

	expiring := newCredential("cred", "secret", nil)
	expiring.Spec.ExpiresAt = soon

	if err := CheckCredentialExpiry(expiring); err == nil {
		t.Error("creating a credential that expires too soon accepted")
	}

	relabelled := expiring.DeepCopy()
	relabelled.Labels = map[string]string{"cluster": "a"}

	if err := CheckChangeConstraintsCouchbaseCredential(expiring, relabelled); err != nil {
		t.Errorf("update leaving spec.expiresAt alone rejected: %v", err)
	}

	extended := expiring.DeepCopy()
	extended.Spec.ExpiresAt = later

	if err := CheckChangeConstraintsCouchbaseCredential(expiring, extended); err != nil {
		t.Errorf("extending spec.expiresAt rejected: %v", err)
	}

	if err := CheckChangeConstraintsCouchbaseCredential(extended, expiring); err == nil {
		t.Error("changing spec.expiresAt to too soon accepted")
	}
}

func TestCheckImmutableFieldsCredential(t *testing.T) {
	prev := newCredential("cred", "secret", nil)

	changedType := prev.DeepCopy()
	changedType.Spec.Type = couchbasev2.CouchbaseCredentialTypeGCP

	if err := CheckImmutableFieldsCredential(prev, changedType); err == nil {
		t.Error("type change accepted")
	}

	changedID := prev.DeepCopy()
	changedID.Spec.ID = "backup/aws/prod"

	if err := CheckImmutableFieldsCredential(prev, changedID); err == nil {
		t.Error("id change accepted")
	}

	sameID := prev.DeepCopy()
	sameID.Spec.ID = "cred"

	if err := CheckImmutableFieldsCredential(prev, sameID); err != nil {
		t.Errorf("setting spec.id to the resource name rejected: %v", err)
	}
}

func TestCheckConstraintCredentials(t *testing.T) {
	inProd := &couchbasev2.CouchbaseCredential{ObjectMeta: metav1.ObjectMeta{Name: "prod", Namespace: credentialNamespace, Labels: map[string]string{"env": "prod"}}}
	inDev := &couchbasev2.CouchbaseCredential{ObjectMeta: metav1.ObjectMeta{Name: "dev", Namespace: credentialNamespace, Labels: map[string]string{"env": "dev"}}}
	prodOnly := &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"env": "prod"}}

	tests := []struct {
		name     string
		image    string
		spec     *couchbasev2.CouchbaseCredentialsSpec
		wantErr  string
		wantWarn string
		noWarn   bool
	}{
		{name: "unset", image: "couchbase/server:8.0.0"},
		{name: "before 8.5.0", image: "couchbase/server:8.0.0", spec: &couchbasev2.CouchbaseCredentialsSpec{}, wantErr: "can only be set for Couchbase Server 8.5.0+"},
		{
			name:    "invalid consumer selector",
			image:   "couchbase/server:8.5.0",
			spec:    &couchbasev2.CouchbaseCredentialsSpec{Consumers: []couchbasev2.CouchbaseCredentialConsumer{{Service: "n1ql", Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"("}}}}},
			wantErr: "spec.security.credentials.consumers[n1ql].selector",
		},
		{
			name:  "consumer within the cluster selection",
			image: "couchbase/server:8.5.0",
			spec: &couchbasev2.CouchbaseCredentialsSpec{
				Selector:  prodOnly,
				Consumers: []couchbasev2.CouchbaseCredentialConsumer{{Service: "n1ql", Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"prod"}}}},
			},
			noWarn: true,
		},
		{
			name:  "consumer outside the cluster selection",
			image: "couchbase/server:8.5.0",
			spec: &couchbasev2.CouchbaseCredentialsSpec{
				Selector:  prodOnly,
				Consumers: []couchbasev2.CouchbaseCredentialConsumer{{Service: "n1ql", Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"dev"}}}},
			},
			wantWarn: "consumers[n1ql].selector matches CouchbaseCredential dev",
		},
		{
			name:  "consumer without a selector",
			image: "couchbase/server:8.5.0",
			spec: &couchbasev2.CouchbaseCredentialsSpec{
				Selector:  prodOnly,
				Consumers: []couchbasev2.CouchbaseCredentialConsumer{{Service: "n1ql"}},
			},
			noWarn: true,
		},
		{
			name:  "cluster without a selector",
			image: "couchbase/server:8.5.0",
			spec: &couchbasev2.CouchbaseCredentialsSpec{
				Consumers: []couchbasev2.CouchbaseCredentialConsumer{{Service: "n1ql", Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"dev"}}}},
			},
			noWarn: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(inProd, inDev), nil)

			warnings, err := checkConstraintCredentials(v, newCredentialCluster(test.image, test.spec))

			if test.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("error = %v, want one containing %q", err, test.wantErr)
			}

			joined := strings.Join(warnings, "; ")

			if test.wantWarn != "" && !strings.Contains(joined, test.wantWarn) {
				t.Errorf("warnings = %q, want one containing %q", joined, test.wantWarn)
			}

			if test.noWarn && joined != "" {
				t.Errorf("unexpected warnings: %q", joined)
			}
		})
	}
}

func TestCheckConstraintsCouchbaseCredentialForReconcileMissingSecret(t *testing.T) {
	v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(), nil)

	missing, err := CheckConstraintsCouchbaseCredentialForReconcile(v, newCredential("cred", "secret", nil), newCredentialCluster("couchbase/server:8.5.0", &couchbasev2.CouchbaseCredentialsSpec{}))
	if err != nil {
		t.Fatalf("a missing secret should not be a validation error, got: %v", err)
	}

	if !strings.Contains(missing, "secret secret referenced by spec.secret does not exist") {
		t.Errorf("missing = %v, want the missing secret", missing)
	}
}

func newBackupBucket(cloudCredential, kmsCredential string) *couchbasev2.CouchbaseBucket {
	backup := &couchbasev2.ContinuousBackupSettings{Enabled: ptr.To(true)}

	if cloudCredential != "" {
		backup.CloudCredential = ptr.To(cloudCredential)
	}

	if kmsCredential != "" {
		backup.KmsCredential = ptr.To(kmsCredential)
	}

	return &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "bucket", Namespace: credentialNamespace},
		Spec:       couchbasev2.CouchbaseBucketSpec{ContinuousBackup: backup},
	}
}

func TestCheckConstraintBucketCredentialsForReconcile(t *testing.T) {
	selectCloud := &couchbasev2.CouchbaseCredentialsSpec{Selector: &couchbasev2.ObjectSelector{MatchNames: []string{"cloud"}}}

	tests := []struct {
		name        string
		bucket      *couchbasev2.CouchbaseBucket
		credentials *couchbasev2.CouchbaseCredentialsSpec
		unusable    func(*couchbasev2.CouchbaseCredential) bool
		want        []string
	}{
		{
			name:        "selected credential",
			bucket:      newBackupBucket("cloud", ""),
			credentials: selectCloud,
		},
		{
			name:   "credentials not configured",
			bucket: newBackupBucket("cloud", ""),
			want:   []string{"spec.continuousBackup.cloudCredential names CouchbaseCredential cloud, which cluster cluster does not select"},
		},
		{
			name:        "unselected credential",
			bucket:      newBackupBucket("cloud", "kms"),
			credentials: selectCloud,
			want:        []string{"spec.continuousBackup.kmsCredential names CouchbaseCredential kms, which cluster cluster does not select"},
		},
		{
			name:        "unusable credential",
			bucket:      newBackupBucket("cloud", ""),
			credentials: selectCloud,
			unusable:    func(*couchbasev2.CouchbaseCredential) bool { return true },
			want:        []string{"spec.continuousBackup.cloudCredential names CouchbaseCredential cloud, which cluster cluster cannot store yet"},
		},
		{
			name: "continuous backup disabled",
			bucket: func() *couchbasev2.CouchbaseBucket {
				bucket := newBackupBucket("cloud", "")
				bucket.Spec.ContinuousBackup.Enabled = ptr.To(false)

				return bucket
			}(),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			v := types.New(k8sfake.NewSimpleClientset(), couchbasefake.NewSimpleClientset(
				test.bucket, newCredential("cloud", "secret", nil), newCredential("kms", "secret", nil)), nil)

			cluster := newCredentialCluster("couchbase/server:8.5.0", test.credentials)
			cluster.Spec.Buckets.Managed = true

			held, err := CheckConstraintBucketCredentialsForReconcile(v, cluster, test.unusable)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(test.want) == 0 {
				if len(held) != 0 {
					t.Fatalf("held = %v, want none", held)
				}

				return
			}

			if len(held) != 1 {
				t.Fatalf("held = %v, want the bucket", held)
			}

			for _, want := range test.want {
				if !strings.Contains(held[0].Message, want) {
					t.Errorf("message = %q, want one containing %q", held[0].Message, want)
				}
			}

			warnings, err := checkBucketContinuousBackupCredentials(v, test.bucket, cluster)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if test.unusable == nil && len(warnings) != len(test.want) {
				t.Errorf("warnings = %v, want %d", warnings, len(test.want))
			}
		})
	}
}
