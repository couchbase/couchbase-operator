/*
Copyright 2019-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package persistence

import (
	"context"
	goerrors "errors"
	"fmt"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/client"
	"github.com/couchbase/couchbase-operator/pkg/errors"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// persistenceCacheTimeout caters for retries in case the platform has
	// modified the underlying secret (CAS error), the initial race between
	// the secret being created and appearing in the cache to be read.  It
	// also affects start up time when a cluster exists, but the secret
	// doesn't, so don't set this too high!
	persistenceCacheTimeout = 5 * time.Second
)

// PersistentKind is the sybolic name for something kept in persistent storage.
type PersistentKind string

const (
	// PodIndex the current index to allocate pod names from.
	// In theory we can start to use generated names now...
	PodIndex PersistentKind = "podIndex"

	// UUID is the UUID of the cluster under management.
	UUID PersistentKind = "uuid"

	// Version is the lowest Couchbase version we are on or upgrading from.
	Version PersistentKind = "version"

	// RefreshUUID is set by a snapshot restore into a cluster with a new name. The node remap tool
	// gives the cluster a new UUID, so we read it from the cluster again once it's up.
	RefreshUUID PersistentKind = "refreshUUID"

	// ReloadTLS is set by a snapshot restore into a cluster with TLS. The restored volumes still
	// list the backed up certificate as loaded, so we reload it once the cluster is up.
	ReloadTLS PersistentKind = "reloadTLS"

	// Upgrading is flagged when an upgrade starts and removed on termination.
	Upgrading PersistentKind = "upgrading"

	// Password is the last known good admin password.
	Password PersistentKind = "password"

	// CACertificate is the last known good CA certificate.
	CACertificate PersistentKind = "ca"

	// ClientCertificate is the last known good client certificate.
	ClientCertificate PersistentKind = "clientCertificate"

	// ClientKey is the last known good client key.
	ClientKey PersistentKind = "clientKey"

	// VolumeExpansion is flagged when an volume expansion task starts and removed on termination.
	VolumeExpansion PersistentKind = "volumeExpansion"

	UpgradeTime PersistentKind = "upgradeTime"

	// FailedSchedulingServerGroupsTracker is a map of the number of times a server group has failed to schedule.
	// This is used to avoid scheduling to these server groups.
	FailedSchedulingServerGroupsTracker PersistentKind = "failedSchedulingServerGroupsTracker"

	HostnameAAadded = "hostnameAAadded"

	MembersWithHostnameAAadded = "membersWithHostnameAAadded"

	RebalanceEjectMembers = "rebalanceEjectMembers"

	RebalanceClusteredMembers = "rebalanceClusteredMembers"

	ChangesMadeBeforeOperatorStart = "changesMadeBeforeOperatorStart"

	RebalanceRetries = "rebalanceRetries"

	// LastRecoveryAttemptTimes stores a JSON map of pod name -> RFC3339 timestamp
	// for the last recovery attempt per pod. Persisted across operator restarts.
	LastRecoveryAttemptTimes PersistentKind = "lastRecoveryAttemptTimes"

	// LastSuccessfulRecoveryTimes stores a JSON map of pod name -> RFC3339 timestamp
	// for the last successful recovery per pod. Persisted across operator restarts.
	LastSuccessfulRecoveryTimes PersistentKind = "lastSuccessfulRecoveryTimes"
)

// PersistentUpgradeStatus tracks the status of cluster upgrade.
type PersistentUpgradeStatus string

const (
	// UpgradeActive is set when cluster is actively upgrading.
	// Historically, this value has been set to true so this provides backwards compatibility.
	UpgradeActive PersistentUpgradeStatus = "true"

	// UpgradeInactive is set when cluster is not undergoing an upgrade.
	UpgradeInactive PersistentUpgradeStatus = "false"
)

// PersistentKindXDCR is a type for XDCR persistence keys.  These are defined on
// a per-connection basis.
type PersistentKindXDCR string

const (
	// XDCRHostname records the hostname of the connection because XDCR actuall mutates
	// it and breaks the read/modify/write contract.
	XDCRHostname PersistentKindXDCR = "hostname"

	// XDCRNetwork records the requested network: a GET only returns network_type from 7.2.1.
	XDCRNetwork PersistentKindXDCR = "network"

	// XDCRPassword records the password in use, so it pairs with the username a HTTP GET
	// returns.  Written whenever a create or update applies credentials.
	XDCRPassword PersistentKindXDCR = "password"

	// XDCRStagedPassword and XDCRStagedClientKey record what we staged; a GET never returns them.
	XDCRStagedPassword  PersistentKindXDCR = "stagedPassword"
	XDCRStagedClientKey PersistentKindXDCR = "stagedClientKey"

	// XDCRClientKey records the client key so we can compare it against the secret
	// in Kubernetes.  Not returned by a HTTP GET; the client certificate is, so it needs no record.
	XDCRClientKey PersistentKindXDCR = "clientKey"
)

func getPersistentKindPrefixXDCR(connectionName string) string {
	return fmt.Sprintf("xdcr-connection-%s", connectionName)
}

// GetPersistentKindXDCR generates a unique key for XDCR connection parameters.
func GetPersistentKindXDCR(connectionName string, kind PersistentKindXDCR) PersistentKind {
	return PersistentKind(fmt.Sprintf("%s-%s", getPersistentKindPrefixXDCR(connectionName), string(kind)))
}

// PersistentStorage defines a very simple key value store for persisting data,
// all operations are atomic.
type PersistentStorage interface {
	// Insert a value only if it doesn't exist.
	Insert(PersistentKind, string) error
	// Upsert a key.
	Upsert(PersistentKind, string) error
	// Update a key, if it already exists.
	Update(PersistentKind, string) error
	// Delete a key, if it already exists.
	Delete(PersistentKind) error
	// DeleteXDCR deletes all keys associated with this connection.
	DeleteXDCR(string) error
	// Get a value.
	Get(PersistentKind) (string, error)
	// Exists reports whether a key is set, without waiting for it to appear.
	Exists(PersistentKind) (bool, error)
	// Clear clears persistent storage (e.g. ephemeral disaster recovery)
	Clear() error
}

// ErrKeyError is returned when a key does/doesn't exist when it should't/should.
var ErrKeyError = goerrors.New("key error")

// persistentStorageImpl provides state to the Operator, at present
// through ConfigMaps to keep configuration simple.
type persistentStorageImpl struct {
	client    *client.Client
	couchbase *couchbasev2.CouchbaseCluster
}

// upgrade spots old 2.0 and older config maps and makes them secrets.
func upgrade(client *client.Client, couchbase *couchbasev2.CouchbaseCluster) error {
	configmap, err := client.KubeClient.CoreV1().ConfigMaps(couchbase.Namespace).Get(context.Background(), couchbase.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}

		return errors.NewStackTracedError(err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:   couchbase.Name,
			Labels: k8sutil.LabelsForCluster(couchbase),
			OwnerReferences: []metav1.OwnerReference{
				couchbase.AsOwner(),
			},
		},
		StringData: configmap.Data,
	}

	if _, err = client.KubeClient.CoreV1().Secrets(couchbase.Namespace).Create(context.Background(), secret, metav1.CreateOptions{}); err != nil {
		if apierrors.IsConflict(err) {
			return fmt.Errorf("cluster persistent storage secret already exists: %w", err)
		}

		return errors.NewStackTracedError(err)
	}

	if err := client.KubeClient.CoreV1().ConfigMaps(couchbase.Namespace).Delete(context.Background(), couchbase.Name, *metav1.NewDeleteOptions(0)); err != nil {
		return errors.NewStackTracedError(err)
	}

	return nil
}

// New creates a new persistent storage object referencing a new or
// existing config map.
func New(client *client.Client, couchbase *couchbasev2.CouchbaseCluster) (PersistentStorage, error) {
	if err := upgrade(client, couchbase); err != nil {
		return nil, err
	}

	createSecret := func() error {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:   couchbase.Name,
				Labels: k8sutil.LabelsForCluster(couchbase),
				OwnerReferences: []metav1.OwnerReference{
					couchbase.AsOwner(),
				},
			},
		}

		if _, err := client.KubeClient.CoreV1().Secrets(couchbase.Namespace).Create(context.Background(), secret, metav1.CreateOptions{}); err != nil {
			return errors.NewStackTracedError(err)
		}

		return nil
	}

	createSecretWhenNotExist := func() error {
		if _, found := client.Secrets.Get(couchbase.Name); found {
			return fmt.Errorf("persistent secret found for cluster: %w", errors.NewStackTracedError(errors.ErrResourceExists))
		}

		// the secret doesn't exist anymore or at all, for the cluster.
		if err := createSecret(); err != nil {
			return errors.NewStackTracedError(err)
		}

		return nil
	}

	cluster, err := client.CouchbaseClient.CouchbaseV2().CouchbaseClusters(couchbase.Namespace).Get(context.Background(), couchbase.Name, metav1.GetOptions{})
	if err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	// if cluster exists, this can just be an operator upgrade/kubectl create,
	if cluster != nil {
		if _, found := client.Secrets.Get(couchbase.Name); found {
			return &persistentStorageImpl{
				client:    client,
				couchbase: couchbase,
			}, nil
		}

		// cluster will exist at this point, as kubectl create has created a resource already.
		// but, the secret doesn't exist. So, let's create it.
		if err := createSecret(); err != nil {
			return nil, errors.NewStackTracedError(err)
		}
	} else {
		// this is a new cluster creation so we must create a new secret,
		// so, we have to be sure that the old persistence secret doesn't exist at all to avoid reuse;
		// retry/wait to be sure that the persistence secret is deleted/doesn't exist anymore.
		if err := retryutil.RetryFor(persistenceCacheTimeout, createSecretWhenNotExist); err != nil {
			return nil, err
		}
	}

	return &persistentStorageImpl{
		client:    client,
		couchbase: couchbase,
	}, nil
}

func (p *persistentStorageImpl) get() (*corev1.Secret, error) {
	s, ok := p.client.Secrets.Get(p.couchbase.Name)
	if !ok {
		return nil, fmt.Errorf("%w: persistent secret does not exist", errors.NewStackTracedError(errors.ErrResourceRequired))
	}

	secret := s.DeepCopy()

	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}

	return secret, nil
}

func (p *persistentStorageImpl) Clear() error {
	f := func(secret *corev1.Secret) error {
		secret.Data = nil

		return nil
	}

	return p.apply(f)
}

// apply applies and flushes the secret to etcd to persist changes.
func (p *persistentStorageImpl) apply(f func(*corev1.Secret) error) error {
	callback := func() error {
		secret, err := p.get()
		if err != nil {
			return err
		}

		if err := f(secret); err != nil {
			return nil
		}

		if _, err := p.client.KubeClient.CoreV1().Secrets(secret.Namespace).Update(context.Background(), secret, metav1.UpdateOptions{}); err != nil {
			return errors.NewStackTracedError(err)
		}

		return nil
	}

	return retryutil.RetryFor(persistenceCacheTimeout, callback)
}

// Insert a value only if it doesn't exist.
func (p *persistentStorageImpl) Insert(kind PersistentKind, value string) error {
	f := func(secret *corev1.Secret) error {
		if _, ok := secret.Data[string(kind)]; ok {
			return fmt.Errorf("%w: key %v exists", errors.NewStackTracedError(ErrKeyError), kind)
		}

		secret.Data[string(kind)] = []byte(value)

		return nil
	}

	return p.apply(f)
}

// Upsert a key.
func (p *persistentStorageImpl) Upsert(kind PersistentKind, value string) error {
	f := func(secret *corev1.Secret) error {
		secret.Data[string(kind)] = []byte(value)

		return nil
	}

	return p.apply(f)
}

// Update a key, if it already exists.
func (p *persistentStorageImpl) Update(kind PersistentKind, value string) error {
	f := func(secret *corev1.Secret) error {
		if _, ok := secret.Data[string(kind)]; !ok {
			return fmt.Errorf("%w: key %v doesn't exist", errors.NewStackTracedError(ErrKeyError), kind)
		}

		secret.Data[string(kind)] = []byte(value)

		return nil
	}

	return p.apply(f)
}

// Delete a key if it exists.
func (p *persistentStorageImpl) Delete(kind PersistentKind) error {
	f := func(secret *corev1.Secret) error {
		if _, ok := secret.Data[string(kind)]; !ok {
			return fmt.Errorf("%w: key %v doesn't exist", errors.NewStackTracedError(ErrKeyError), kind)
		}

		delete(secret.Data, string(kind))

		return nil
	}

	return p.apply(f)
}

// DeleteXDCR deletes all keys associated with this connection.
func (p *persistentStorageImpl) DeleteXDCR(connectionName string) error {
	prefix := getPersistentKindPrefixXDCR(connectionName)

	f := func(secret *corev1.Secret) error {
		for key := range secret.Data {
			if !strings.HasPrefix(key, prefix) {
				continue
			}

			delete(secret.Data, key)
		}

		return nil
	}

	return p.apply(f)
}

// Get a value.
func (p *persistentStorageImpl) Exists(kind PersistentKind) (bool, error) {
	secret, err := p.get()
	if err != nil {
		return false, err
	}

	_, ok := secret.Data[string(kind)]

	return ok, nil
}

func (p *persistentStorageImpl) Get(kind PersistentKind) (string, error) {
	var value string

	callback := func() error {
		secret, err := p.get()
		if err != nil {
			return err
		}

		raw, ok := secret.Data[string(kind)]
		if !ok {
			return fmt.Errorf("%w: key %v doesn't exist", errors.NewStackTracedError(ErrKeyError), kind)
		}

		value = string(raw)

		return nil
	}

	if err := retryutil.RetryFor(persistenceCacheTimeout, callback); err != nil {
		return "", err
	}

	return value, nil
}
