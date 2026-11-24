/*
Copyright 2025-Present Couchbase, Inc.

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
	"slices"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	"github.com/couchbase/couchbase-operator/test/e2e/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func MustAssertEncryptionKeyExists(t *testing.T, kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string) {
	client, err := CreateAdminConsoleClient(kubernetes, cluster)
	if err != nil {
		Die(t, err)
	}

	keys := couchbaseutil.EncryptionKeyList{}
	if err := couchbaseutil.ListEncryptionKeys(&keys).On(client.client, client.host); err != nil {
		Die(t, err)
	}

	if len(keys) == 0 {
		Die(t, fmt.Errorf("no encryption keys found"))
	}

	for _, key := range keys {
		if key.Name == keyName {
			return
		}
	}

	Die(t, fmt.Errorf("encryption key %s not found", keyName))
}

// MustAssertEncryptionKeyNotExists fails if the server has the named key.
func MustAssertEncryptionKeyNotExists(t *testing.T, kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string) {
	client, err := CreateAdminConsoleClient(kubernetes, cluster)
	if err != nil {
		Die(t, err)
	}

	keys := couchbaseutil.EncryptionKeyList{}
	if err := couchbaseutil.ListEncryptionKeys(&keys).On(client.client, client.host); err != nil {
		Die(t, err)
	}

	if keys.GetKeyByName(keyName) != nil {
		Die(t, fmt.Errorf("encryption key %s exists", keyName))
	}
}

// getEncryptionKey returns the named key as the server reports it, with usedBy.
func getEncryptionKey(kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string) (*couchbaseutil.EncryptionKeyInfo, error) {
	client, err := CreateAdminConsoleClient(kubernetes, cluster)
	if err != nil {
		return nil, err
	}

	keys := couchbaseutil.EncryptionKeyList{}
	if err := couchbaseutil.ListEncryptionKeys(&keys).On(client.client, client.host); err != nil {
		return nil, err
	}

	key := keys.GetKeyByName(keyName)
	if key == nil {
		return nil, fmt.Errorf("encryption key %s not found", keyName)
	}

	return key, nil
}

// MustGetEncryptionKey returns the named key as the server reports it, with usedBy.
func MustGetEncryptionKey(t *testing.T, kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string) *couchbaseutil.EncryptionKeyInfo {
	key, err := getEncryptionKey(kubernetes, cluster, keyName)
	if err != nil {
		Die(t, err)
	}

	return key
}

// MustWaitForEncryptionKeyUsage waits until the key's usage matches want, as a set.
func MustWaitForEncryptionKeyUsage(t *testing.T, kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string, want []string, timeout time.Duration) {
	expected := slices.Clone(want)
	slices.Sort(expected)

	var last []string

	err := retryutil.RetryFor(timeout, func() error {
		key, err := getEncryptionKey(kubernetes, cluster, keyName)
		if err != nil {
			return err
		}

		last = slices.Sorted(slices.Values(key.Usage))

		if !slices.Equal(last, expected) {
			return fmt.Errorf("encryption key %s usage is %v, want %v", keyName, last, expected)
		}

		return nil
	})
	if err != nil {
		Die(t, fmt.Errorf("timed out waiting for encryption key %s usage %v, last saw %v: %w", keyName, expected, last, err))
	}
}

// MustAssertEncryptionKeyFinalizerExists asserts that the encryption key has the cluster finalizer.
func MustAssertEncryptionKeyFinalizerExists(t *testing.T, kubernetes *types.Cluster, cluster *couchbasev2.CouchbaseCluster, keyName string) {
	key, err := kubernetes.CRClient.CouchbaseV2().CouchbaseEncryptionKeys(kubernetes.Namespace).Get(context.Background(), keyName, metav1.GetOptions{})
	if err != nil {
		Die(t, err)
	}

	if !key.HasClusterFinalizer(cluster) {
		Die(t, fmt.Errorf("encryption key %s does not have finalizer", keyName))
	}
}

// CheckIfEncryptionKeyIsDeleted checks if the encryption key is completely deleted.
func CheckIfEncryptionKeyIsDeleted(t *testing.T, kubernetes *types.Cluster, key *couchbasev2.CouchbaseEncryptionKey) bool {
	key, err := kubernetes.CRClient.CouchbaseV2().CouchbaseEncryptionKeys(key.Namespace).Get(context.Background(), key.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return true
		}

		Die(t, err)
	}

	return key == nil
}
