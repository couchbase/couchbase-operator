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
	"reflect"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCredentialRequest(t *testing.T) {
	expiresAt := metav1.NewTime(time.UnixMilli(1924963200000))

	credential := &couchbasev2.CouchbaseCredential{
		Spec: couchbasev2.CouchbaseCredentialSpec{
			Type:        couchbasev2.CouchbaseCredentialTypeAWS,
			Secret:      "secret",
			Description: "backups",
			ExpiresAt:   &expiresAt,
			Guardrails: &couchbasev2.CouchbaseCredentialGuardrails{
				AllowedServices: []couchbasev2.CouchbaseCredentialService{"backup"},
				URLWhitelist:    &couchbasev2.CouchbaseCredentialURLWhitelist{},
			},
		},
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{ResourceVersion: "7"},
		Data:       map[string][]byte{"accessKeyId": []byte("a"), "secretAccessKey": []byte("s"), "region": []byte("r")},
	}

	body, version, err := credentialRequest(credential, secret)
	if err != nil {
		t.Fatal(err)
	}

	want := &couchbaseutil.Credential{
		Type:        "aws",
		Fields:      map[string]interface{}{"accessKeyId": "a", "secretAccessKey": "s", "region": "r"},
		Description: "backups",
		ExpiresAt:   1924963200000,
		Guardrails:  &couchbaseutil.CredentialGuardrails{AllowedServices: []string{"backup"}},
	}

	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %+v, want %+v", body, want)
	}

	if version != "7" {
		t.Errorf("secret version = %q, want 7", version)
	}

	credential.Spec.Guardrails = &couchbasev2.CouchbaseCredentialGuardrails{}

	if body, _, _ := credentialRequest(credential, secret); body.Guardrails != nil {
		t.Errorf("empty guardrails sent: %+v", body.Guardrails)
	}

	if _, _, err := credentialRequest(credential, nil); err == nil {
		t.Error("a missing secret was accepted")
	}

	managed := &couchbasev2.CouchbaseCredential{Spec: couchbasev2.CouchbaseCredentialSpec{Type: couchbasev2.CouchbaseCredentialTypeAzureManaged}}

	if _, _, err := credentialRequest(managed, nil); err != nil {
		t.Errorf("a type without fields needs no secret: %v", err)
	}
}

func TestCredentialNeedsWrite(t *testing.T) {
	credential := &couchbasev2.CouchbaseCredential{ObjectMeta: metav1.ObjectMeta{Name: "cred", Generation: 2}}

	info := couchbaseutil.CredentialInfo{ID: "cred"}
	info.Meta.PayloadVersion = "v1"

	applied := &couchbasev2.CouchbaseCredentialClusterStatus{ID: "cred", ObservedGeneration: 2, SecretResourceVersion: "7", PayloadVersion: "v1"}

	tests := []struct {
		name    string
		status  *couchbasev2.CouchbaseCredentialClusterStatus
		info    couchbaseutil.CredentialInfo
		exists  bool
		version string
		want    bool
	}{
		{name: "unchanged", status: applied, info: info, exists: true, version: "7"},
		{name: "not on the server", status: applied, info: info, version: "7", want: true},
		{name: "never applied", info: info, exists: true, version: "7", want: true},
		{name: "secret changed", status: applied, info: info, exists: true, version: "8", want: true},
		{name: "changed on the server", status: applied, info: couchbaseutil.CredentialInfo{ID: "cred"}, exists: true, version: "7", want: true},
		{name: "secret lost on the server", status: applied, info: couchbaseutil.CredentialInfo{ID: "cred", Meta: info.Meta, MissingSensitiveFields: []string{"secretAccessKey"}}, exists: true, version: "7", want: true},
		{
			name:    "spec changed",
			status:  &couchbasev2.CouchbaseCredentialClusterStatus{ID: "cred", ObservedGeneration: 1, SecretResourceVersion: "7", PayloadVersion: "v1"},
			info:    info,
			exists:  true,
			version: "7",
			want:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := credentialNeedsWrite(credential, test.status, test.info, test.exists, test.version); got != test.want {
				t.Errorf("needs write = %v, want %v", got, test.want)
			}
		})
	}
}

func TestServiceCredentialRoles(t *testing.T) {
	actual := &couchbaseutil.ServiceRoles{Roles: []couchbaseutil.ServiceRole{
		couchbaseutil.NewCredentialConsumerRole("owned-unwanted"),
		couchbaseutil.NewCredentialConsumerRole("*"),
		couchbaseutil.NewCredentialConsumerRole("hand-made"),
		couchbaseutil.NewCredentialConsumerRole("owned-wanted"),
	}}

	roles, held, changed := serviceCredentialRoles(actual,
		map[string]bool{"owned-wanted": true, "new": true},
		map[string]bool{"owned-unwanted": true, "owned-wanted": true})

	wantRoles := []string{"credential_consumer[*]", "credential_consumer[hand-made]", "credential_consumer[new]", "credential_consumer[owned-wanted]"}
	if !reflect.DeepEqual(roles, wantRoles) {
		t.Errorf("roles = %v, want %v", roles, wantRoles)
	}

	wantHeld := map[string]bool{"*": true, "hand-made": true, "new": true, "owned-wanted": true}
	if !reflect.DeepEqual(held, wantHeld) {
		t.Errorf("held = %v, want %v", held, wantHeld)
	}

	if !changed {
		t.Error("change not reported")
	}

	if _, _, changed := serviceCredentialRoles(actual, map[string]bool{"hand-made": true}, nil); changed {
		t.Error("an unchanged role list was reported as changed")
	}
}

func TestSetClusterStatus(t *testing.T) {
	a := couchbasev2.CouchbaseCredentialClusterStatus{Cluster: "a", PayloadVersion: "1"}
	b := couchbasev2.CouchbaseCredentialClusterStatus{Cluster: "b", PayloadVersion: "1"}
	newA := couchbasev2.CouchbaseCredentialClusterStatus{Cluster: "a", PayloadVersion: "2"}
	c := couchbasev2.CouchbaseCredentialClusterStatus{Cluster: "c"}

	if got := setClusterStatus([]couchbasev2.CouchbaseCredentialClusterStatus{a, b}, "a", &newA); !reflect.DeepEqual(got, []couchbasev2.CouchbaseCredentialClusterStatus{newA, b}) {
		t.Errorf("replace = %v", got)
	}

	if got := setClusterStatus([]couchbasev2.CouchbaseCredentialClusterStatus{a, b}, "c", &c); !reflect.DeepEqual(got, []couchbasev2.CouchbaseCredentialClusterStatus{a, b, c}) {
		t.Errorf("append = %v", got)
	}

	if got := setClusterStatus([]couchbasev2.CouchbaseCredentialClusterStatus{a, b}, "a", nil); !reflect.DeepEqual(got, []couchbasev2.CouchbaseCredentialClusterStatus{b}) {
		t.Errorf("remove = %v", got)
	}

	if got := setClusterStatus([]couchbasev2.CouchbaseCredentialClusterStatus{a}, "a", nil); got != nil {
		t.Errorf("remove last = %v, want nil", got)
	}
}
