/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package e2eutil

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	"github.com/couchbase/couchbase-operator/test/e2e/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// NewAWSCredentialSecret returns a secret holding AWS keys for a CouchbaseCredential.  Pass an
// empty session token for long lived access keys.
func NewAWSCredentialSecret(name, accessKeyID, secretAccessKey, region, sessionToken string) *corev1.Secret {
	data := map[string][]byte{
		"accessKeyId":     []byte(accessKeyID),
		"secretAccessKey": []byte(secretAccessKey),
		"region":          []byte(region),
	}

	if sessionToken != "" {
		data["sessionToken"] = []byte(sessionToken)
	}

	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Data: data}
}

// NewAWSCredential returns an AWS CouchbaseCredential reading the named secret, usable against
// any URL.
func NewAWSCredential(name, secret string) *couchbasev2.CouchbaseCredential {
	return &couchbasev2.CouchbaseCredential{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: couchbasev2.CouchbaseCredentialSpec{
			Type:   couchbasev2.CouchbaseCredentialTypeAWS,
			Secret: secret,
			Guardrails: &couchbasev2.CouchbaseCredentialGuardrails{
				URLWhitelist: &couchbasev2.CouchbaseCredentialURLWhitelist{AllAccess: true},
			},
		},
	}
}

// MustNewAWSCredential creates an AWS CouchbaseCredential and the secret it reads, both with
// the given name.
func MustNewAWSCredential(t *testing.T, k8s *types.Cluster, name, accessKeyID, secretAccessKey, region, sessionToken string) *couchbasev2.CouchbaseCredential {
	MustCreateSecret(t, k8s, NewAWSCredentialSecret(name, accessKeyID, secretAccessKey, region, sessionToken))

	return MustNewCredential(t, k8s, NewAWSCredential(name, name))
}

func MustNewCredential(t *testing.T, k8s *types.Cluster, credential *couchbasev2.CouchbaseCredential) *couchbasev2.CouchbaseCredential {
	created, err := k8s.CRClient.CouchbaseV2().CouchbaseCredentials(k8s.Namespace).Create(context.Background(), credential, metav1.CreateOptions{})
	if err != nil {
		Die(t, err)
	}

	return created
}

func GetCredential(k8s *types.Cluster, name string) (*couchbasev2.CouchbaseCredential, error) {
	return k8s.CRClient.CouchbaseV2().CouchbaseCredentials(k8s.Namespace).Get(context.Background(), name, metav1.GetOptions{})
}

func MustDeleteCredential(t *testing.T, k8s *types.Cluster, name string) {
	if err := k8s.CRClient.CouchbaseV2().CouchbaseCredentials(k8s.Namespace).Delete(context.Background(), name, metav1.DeleteOptions{}); err != nil {
		Die(t, err)
	}
}

// GetServerCredential returns the credential the cluster stores under the ID, or nil if there is none.
func GetServerCredential(k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, id string) (*couchbaseutil.CredentialInfo, error) {
	client, err := CreateAdminConsoleClient(k8s, cluster)
	if err != nil {
		return nil, err
	}

	list := couchbaseutil.CredentialList{}
	if err := couchbaseutil.ListCredentials(&list).On(client.client, client.host); err != nil {
		return nil, err
	}

	for i := range list.Credentials {
		if list.Credentials[i].ID == id {
			return &list.Credentials[i], nil
		}
	}

	return nil, nil
}

// MustWaitForCredentialStored waits until the cluster has stored the current generation of the
// credential and its status matches what the server holds, and returns the stored credential.
func MustWaitForCredentialStored(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, name string, timeout time.Duration) *couchbaseutil.CredentialInfo {
	var info *couchbaseutil.CredentialInfo

	err := retryutil.RetryFor(timeout, func() error {
		credential, err := GetCredential(k8s, name)
		if err != nil {
			return err
		}

		status := credential.GetClusterStatus(cluster.Name)
		if status == nil || status.ObservedGeneration != credential.Generation {
			return fmt.Errorf("credential %s is not stored by cluster %s", name, cluster.Name)
		}

		if info, err = GetServerCredential(k8s, cluster, status.ID); err != nil {
			return err
		}

		if info == nil || info.Meta.PayloadVersion != status.PayloadVersion {
			return fmt.Errorf("credential %s is not in sync on cluster %s", status.ID, cluster.Name)
		}

		return nil
	})
	if err != nil {
		Die(t, err)
	}

	return info
}

// MustWaitForServerCredentialDeleted waits until the cluster holds no credential under the ID.
func MustWaitForServerCredentialDeleted(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, id string, timeout time.Duration) {
	err := retryutil.RetryFor(timeout, func() error {
		info, err := GetServerCredential(k8s, cluster, id)
		if err != nil {
			return err
		}

		if info != nil {
			return fmt.Errorf("credential %s is still stored", id)
		}

		return nil
	})
	if err != nil {
		Die(t, err)
	}
}

// MustDeleteServerCredential deletes a credential directly on the server.
func MustDeleteServerCredential(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, id string) {
	client := MustCreateAdminConsoleClient(t, k8s, cluster)

	if err := couchbaseutil.DeleteCredential(id).On(client.client, client.host); err != nil {
		Die(t, err)
	}
}

// MustUpdateServerCredential replaces a credential directly on the server.
func MustUpdateServerCredential(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, id string, credential *couchbaseutil.Credential) {
	client := MustCreateAdminConsoleClient(t, k8s, cluster)

	if err := couchbaseutil.UpdateCredential(id, credential).On(client.client, client.host); err != nil {
		Die(t, err)
	}
}

// ServiceCredentialIDs returns the credentials a service has been granted credential_consumer for.
func ServiceCredentialIDs(k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, service string) ([]string, error) {
	client, err := CreateAdminConsoleClient(k8s, cluster)
	if err != nil {
		return nil, err
	}

	roles := couchbaseutil.ServiceRoles{}
	if err := couchbaseutil.GetServiceRoles(service, &roles).On(client.client, client.host); err != nil {
		return nil, err
	}

	return slices.Sorted(maps.Keys(roles.CredentialIDs())), nil
}

// MustWaitForServiceCredentials waits until a service has been granted exactly the credentials given.
func MustWaitForServiceCredentials(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, service string, ids []string, timeout time.Duration) {
	want := slices.Sorted(slices.Values(ids))

	err := retryutil.RetryFor(timeout, func() error {
		got, err := ServiceCredentialIDs(k8s, cluster, service)
		if err != nil {
			return err
		}

		if !slices.Equal(got, want) {
			return fmt.Errorf("service %s has credentials %v, want %v", service, got, want)
		}

		return nil
	})
	if err != nil {
		Die(t, err)
	}
}

// MustNotFindOperatorLog fails if any Operator log line contains the text.
func MustNotFindOperatorLog(t *testing.T, k8s *types.Cluster, cluster *couchbasev2.CouchbaseCluster, text string) {
	pods, err := k8s.KubeClient.CoreV1().Pods(k8s.Namespace).List(context.Background(), metav1.ListOptions{LabelSelector: "app=couchbase-operator"})
	if err != nil {
		Die(t, err)
	}

	for _, pod := range pods.Items {
		logs, err := getLogsOfContainerInPod(k8s, cluster, pod.Name, "couchbase-operator")
		if err != nil {
			Die(t, err)
		}

		if strings.Contains(logs, text) {
			Die(t, fmt.Errorf("operator pod %s logged text it must not", pod.Name))
		}
	}
}
