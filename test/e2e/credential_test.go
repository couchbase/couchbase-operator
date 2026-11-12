/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package e2e

import (
	"fmt"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/jsonpatch"
	"github.com/couchbase/couchbase-operator/test/e2e/e2eutil"
	"github.com/couchbase/couchbase-operator/test/e2e/framework"
	"github.com/couchbase/couchbase-operator/test/e2e/types"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const credentialTimeout = 2 * time.Minute

// requireCredentialStore skips tests on Couchbase Server versions without a credential store.
func requireCredentialStore(t *testing.T) {
	f := framework.Global

	version := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if ok, err := couchbaseutil.VersionAfter(version, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !ok {
		t.Skip("the credential store requires Couchbase Server 8.5.0 or later")
	}
}

// newCredentialCluster creates a cluster with node to node encryption, which the server needs
// before it will store credentials, and the given credentials configuration.
func newCredentialCluster(t *testing.T, kubernetes *types.Cluster, credentials *couchbasev2.CouchbaseCredentialsSpec) *couchbasev2.CouchbaseCluster {
	return newCredentialClusters(t, kubernetes, 1, credentials)[0]
}

// newCredentialClusters is newCredentialCluster for several clusters, which come up together.
func newCredentialClusters(t *testing.T, kubernetes *types.Cluster, count int, credentials *couchbasev2.CouchbaseCredentialsSpec) []*couchbasev2.CouchbaseCluster {
	encryption := couchbasev2.NodeToNodeControlPlaneOnly

	clusters := make([]*couchbasev2.CouchbaseCluster, count)
	contexts := make([]*e2eutil.TLSContext, count)

	for i := range clusters {
		contexts[i] = e2eutil.MustInitClusterTLS(t, kubernetes, &e2eutil.TLSOpts{})

		cluster := clusterOptions().WithEphemeralTopology(1).Generate(kubernetes)
		cluster.Name = contexts[i].ClusterName
		cluster.Spec.Networking.TLS = &couchbasev2.TLSPolicy{
			Static: &couchbasev2.StaticTLS{
				ServerSecret:   contexts[i].ClusterSecretName,
				OperatorSecret: contexts[i].OperatorSecretName,
			},
			NodeToNodeEncryption: &encryption,
		}
		cluster.Spec.Security.Credentials = credentials
		clusters[i] = e2eutil.MustNewClusterFromSpecAsync(t, kubernetes, cluster)
	}

	for i, cluster := range clusters {
		e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 15*time.Minute)
		e2eutil.MustCheckN2NEnabled(t, kubernetes, cluster, encryption, contexts[i], 5*time.Minute)
	}

	return clusters
}

// mustNewTestCredential creates an AWS credential with made up keys, which the server stores
// without checking.
func mustNewTestCredential(t *testing.T, kubernetes *types.Cluster, name, secretAccessKey string) {
	e2eutil.MustNewAWSCredential(t, kubernetes, name, "AKIAE2ETESTKEY", secretAccessKey, "us-east-1", "")
}

// credentialCondition is bucketCondition for CouchbaseCredential.
func credentialCondition(k8s *types.Cluster, name, clusterName string) (*metav1.Condition, error) {
	credential, err := e2eutil.GetCredential(k8s, name)
	if err != nil {
		return nil, err
	}

	condition, found := couchbasev2.GetUnreconcilable(credential, clusterName)
	if !found {
		return nil, fmt.Errorf("credential %s has no Unreconcilable condition for cluster %s", name, clusterName)
	}

	return condition, nil
}

// credentialReleased checks that a cluster no longer holds the credential.
func credentialReleased(k8s *types.Cluster, name string, cluster *couchbasev2.CouchbaseCluster) func() error {
	return func() error {
		credential, err := e2eutil.GetCredential(k8s, name)
		if err != nil {
			return err
		}

		if credential.HasClusterFinalizer(cluster) || credential.GetClusterStatus(cluster.Name) != nil {
			return fmt.Errorf("credential %s is still held by cluster %s", name, cluster.Name)
		}

		return nil
	}
}

// TestCredentialLifecycle checks a credential is stored, follows its secret, is restored after
// changes made on the server, is not rewritten when nothing changed, and is deleted once the
// cluster no longer selects it.  The secret's values must never be logged.
func TestCredentialLifecycle(t *testing.T) {
	kubernetes, cleanup := framework.Global.SetupTest(t)
	defer cleanup()

	requireCredentialStore(t)

	const (
		name          = "lifecycle"
		secretValue   = "e2e-lifecycle-secret-value"
		rotatedValue  = "e2e-lifecycle-rotated-value"
		tamperedValue = "e2e-lifecycle-tampered-value"
	)

	cluster := newCredentialCluster(t, kubernetes, &couchbasev2.CouchbaseCredentialsSpec{})

	mustNewTestCredential(t, kubernetes, name, secretValue)

	stored := e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, name, credentialTimeout)

	// A secret change cannot be seen on the server, so it has to be written again.
	secret := e2eutil.MustGetSecret(t, kubernetes, name)
	secret.Data["secretAccessKey"] = []byte(rotatedValue)
	e2eutil.MustUpdateSecret(t, kubernetes, secret)

	e2eutil.MustAssertFor(t, credentialTimeout, func() error {
		info, err := e2eutil.GetServerCredential(kubernetes, cluster, name)
		if err != nil {
			return err
		}

		if info == nil || info.Meta.PayloadVersion == stored.Meta.PayloadVersion {
			return fmt.Errorf("credential %s has not been rewritten", name)
		}

		return nil
	})

	stored = e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, name, credentialTimeout)

	// Nothing has changed, so nothing is written, even when the Operator restarts.
	e2eutil.MustKillOperatorAndWaitForRecovery(t, kubernetes)

	e2eutil.MustHoldFor(t, 3*requeueInterval, func() error {
		info, err := e2eutil.GetServerCredential(kubernetes, cluster, name)
		if err != nil {
			return err
		}

		if info == nil || info.Meta.PayloadVersion != stored.Meta.PayloadVersion {
			return fmt.Errorf("credential %s was rewritten", name)
		}

		return nil
	})

	// Changes made on the server are put back.
	e2eutil.MustUpdateServerCredential(t, kubernetes, cluster, name, &couchbaseutil.Credential{
		Type: string(couchbasev2.CouchbaseCredentialTypeAWS),
		Fields: map[string]interface{}{
			"accessKeyId":     "AKIAE2ETAMPERED",
			"secretAccessKey": tamperedValue,
			"region":          "eu-west-1",
		},
	})

	tampered, err := e2eutil.GetServerCredential(kubernetes, cluster, name)
	if err != nil {
		e2eutil.Die(t, err)
	}

	if tampered == nil {
		e2eutil.Die(t, fmt.Errorf("credential %s is missing", name))
	}

	if restored := e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, name, credentialTimeout); restored.Meta.PayloadVersion == tampered.Meta.PayloadVersion {
		e2eutil.Die(t, fmt.Errorf("credential %s was not restored", name))
	}

	e2eutil.MustDeleteServerCredential(t, kubernetes, cluster, name)
	e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, name, credentialTimeout)

	// Once unselected, the credential is deleted and released.
	cluster = e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().
		Add("/spec/security/credentials/selector", &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"e2e": "none"}}), time.Minute)

	e2eutil.MustWaitForServerCredentialDeleted(t, kubernetes, cluster, name, credentialTimeout)
	e2eutil.MustAssertFor(t, credentialTimeout, credentialReleased(kubernetes, name, cluster))

	for _, value := range []string{secretValue, rotatedValue} {
		e2eutil.MustNotFindOperatorLog(t, kubernetes, cluster, value)
	}
}

// TestCredentialSecretMissing checks a credential whose secret is missing is not created, and
// once created is left alone rather than deleted when the secret goes.
func TestCredentialSecretMissing(t *testing.T) {
	kubernetes, cleanup := framework.Global.SetupTest(t)
	defer cleanup()

	requireCredentialStore(t)

	const name = "missing-secret"

	cluster := newCredentialCluster(t, kubernetes, &couchbasev2.CouchbaseCredentialsSpec{})

	// The admission controller only warns about the missing secret.
	e2eutil.MustNewCredential(t, kubernetes, e2eutil.NewAWSCredential(name, name))

	missing := conditionIs(func() (*metav1.Condition, error) {
		return credentialCondition(kubernetes, name, cluster.Name)
	}, metav1.ConditionTrue, "DependencyMissing")

	e2eutil.MustAssertFor(t, credentialTimeout, missing)

	e2eutil.MustHoldFor(t, 3*requeueInterval, func() error {
		if info, err := e2eutil.GetServerCredential(kubernetes, cluster, name); err != nil || info != nil {
			return fmt.Errorf("credential %s must not be stored: %w", name, err)
		}

		return nil
	})

	e2eutil.MustCreateSecret(t, kubernetes, e2eutil.NewAWSCredentialSecret(name, "AKIAE2ETESTKEY", "e2e-missing-secret-value", "us-east-1", ""))
	e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, name, credentialTimeout)

	e2eutil.MustAssertFor(t, credentialTimeout, conditionIs(func() (*metav1.Condition, error) {
		return credentialCondition(kubernetes, name, cluster.Name)
	}, metav1.ConditionFalse, ""))

	e2eutil.MustDeleteSecret(t, kubernetes, name)
	e2eutil.MustAssertFor(t, credentialTimeout, missing)

	e2eutil.MustHoldFor(t, 3*requeueInterval, func() error {
		if info, err := e2eutil.GetServerCredential(kubernetes, cluster, name); err != nil || info == nil {
			return fmt.Errorf("credential %s must still be stored: %w", name, err)
		}

		return nil
	})
}

// TestCredentialConsumers checks services are granted exactly the credentials their consumer
// selectors choose, by the server ID, and lose them when no longer chosen.
func TestCredentialConsumers(t *testing.T) {
	kubernetes, cleanup := framework.Global.SetupTest(t)
	defer cleanup()

	requireCredentialStore(t)

	const (
		plain = "consumer-plain"
		path  = "consumer-path"
		id    = "e2e/consumer/path"
	)

	cluster := newCredentialCluster(t, kubernetes, &couchbasev2.CouchbaseCredentialsSpec{
		Consumers: []couchbasev2.CouchbaseCredentialConsumer{
			{Service: "n1ql"},
			{Service: "index", Selector: &couchbasev2.ObjectSelector{MatchNames: []string{path}}},
		},
	})

	mustNewTestCredential(t, kubernetes, plain, "e2e-consumer-plain-value")

	e2eutil.MustCreateSecret(t, kubernetes, e2eutil.NewAWSCredentialSecret(path, "AKIAE2ETESTKEY", "e2e-consumer-path-value", "us-east-1", ""))

	credential := e2eutil.NewAWSCredential(path, path)
	credential.Spec.ID = id
	e2eutil.MustNewCredential(t, kubernetes, credential)

	e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, plain, credentialTimeout)
	e2eutil.MustWaitForCredentialStored(t, kubernetes, cluster, path, credentialTimeout)

	e2eutil.MustWaitForServiceCredentials(t, kubernetes, cluster, "n1ql", []string{plain, id}, credentialTimeout)
	e2eutil.MustWaitForServiceCredentials(t, kubernetes, cluster, "index", []string{id}, credentialTimeout)

	cluster = e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().
		Replace("/spec/security/credentials/consumers", []couchbasev2.CouchbaseCredentialConsumer{{Service: "index"}}), time.Minute)

	e2eutil.MustWaitForServiceCredentials(t, kubernetes, cluster, "n1ql", nil, credentialTimeout)
	e2eutil.MustWaitForServiceCredentials(t, kubernetes, cluster, "index", []string{plain, id}, credentialTimeout)
}

// TestCredentialSharedClusters checks one credential is stored by every cluster selecting it,
// and that a cluster no longer selecting it deletes only its own copy.
func TestCredentialSharedClusters(t *testing.T) {
	kubernetes, cleanup := framework.Global.SetupTest(t)
	defer cleanup()

	requireCredentialStore(t)

	const name = "shared"

	clusters := newCredentialClusters(t, kubernetes, 2, &couchbasev2.CouchbaseCredentialsSpec{})
	first, second := clusters[0], clusters[1]

	mustNewTestCredential(t, kubernetes, name, "e2e-shared-value")

	e2eutil.MustWaitForCredentialStored(t, kubernetes, first, name, credentialTimeout)
	e2eutil.MustWaitForCredentialStored(t, kubernetes, second, name, credentialTimeout)

	first = e2eutil.MustPatchCluster(t, kubernetes, first, jsonpatch.NewPatchSet().
		Add("/spec/security/credentials/selector", &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"e2e": "none"}}), time.Minute)

	e2eutil.MustWaitForServerCredentialDeleted(t, kubernetes, first, name, credentialTimeout)
	e2eutil.MustAssertFor(t, credentialTimeout, credentialReleased(kubernetes, name, first))

	e2eutil.MustWaitForCredentialStored(t, kubernetes, second, name, credentialTimeout)

	credential, err := e2eutil.GetCredential(kubernetes, name)
	if err != nil {
		e2eutil.Die(t, err)
	}

	if !credential.HasClusterFinalizer(second) {
		e2eutil.Die(t, fmt.Errorf("credential %s lost the finalizer of cluster %s", name, second.Name))
	}
}
