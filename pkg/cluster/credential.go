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
	"context"
	goerrors "errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	credentialStoreMinVersion = "8.5.0"

	backupCredentialService couchbasev2.CouchbaseCredentialService = "backup"
)

// gatherCredentials returns, in name order, the credentials the cluster selects and the
// credentials it has stored on the server.
func (c *Cluster) gatherCredentials() (selected, owned []*couchbasev2.CouchbaseCredential) {
	var selector *couchbasev2.ObjectSelectorAsSelector

	if config := c.cluster.Spec.Security.Credentials; config != nil {
		// An invalid selector is rejected by validation, and then selects nothing.
		selector, _ = config.Selector.AsMatcher()
	}

	credentials := c.k8s.CouchbaseCredentials.List()

	sort.Slice(credentials, func(i, j int) bool { return credentials[i].Name < credentials[j].Name })

	for _, credential := range credentials {
		if selector != nil && credential.DeletionTimestamp == nil && selector.Matches(credential.Name, credential.Labels) {
			selected = append(selected, credential)
		}

		if credential.HasClusterFinalizer(c.cluster) {
			owned = append(owned, credential)
		}
	}

	return selected, owned
}

// reconcileCredentials stores the credentials the cluster selects on the server and grants the
// configured services access to them.  The server redacts secrets, so a credential is written
// again whenever its spec, its secret or its server revision differs from what was recorded in
// its status.  Failures are logged rather than returned, so only what depends on the credential
// is held up.
func (c *Cluster) reconcileCredentials() error {
	c.readyCredentials = map[string]bool{}

	if !c.SupportsVersionFeatures(credentialStoreMinVersion) {
		return nil
	}

	selected, owned := c.gatherCredentials()
	if len(selected) == 0 && len(owned) == 0 {
		return nil
	}

	stored, err := c.listCredentials()
	if err != nil {
		c.log.Error(err, "Failed to list credentials", "cluster", c.namespacedName())
		return nil
	}

	var written []*couchbasev2.CouchbaseCredential

	secretVersions := map[string]string{}

	for i, credential := range selected {
		updated, secretVersion := c.storeCredential(credential, stored)
		if updated != nil {
			selected[i] = updated
			secretVersions[updated.Name] = secretVersion

			written = append(written, updated)
		}
	}

	if len(written) > 0 {
		c.recordStoredCredentials(written, secretVersions)
	}

	c.grantCredentialConsumers(selected)

	return nil
}

// storeCredential writes a credential to the server when the server copy may differ from it, and
// marks it ready when it is on the server.  It returns the updated resource and the resource
// version of its secret when it was written.
func (c *Cluster) storeCredential(credential *couchbasev2.CouchbaseCredential, stored map[string]couchbaseutil.CredentialInfo) (*couchbasev2.CouchbaseCredential, string) {
	id := credential.GetCouchbaseID()
	info, exists := stored[id]

	if exists && info.Type != string(credential.Spec.Type) {
		c.log.Error(fmt.Errorf("credential %s is stored with type %s", id, info.Type), "Credential not applied",
			"cluster", c.namespacedName(), "name", credential.Name)

		return nil, ""
	}

	// What is on the server stays usable while the resource cannot be applied.
	c.readyCredentials[id] = exists

	if c.unreconcilable.IsSkipped(couchbasev2.CredentialCRDResourceKind, credential.Name) {
		return nil, ""
	}

	var secret *corev1.Secret

	if credential.Spec.Secret != "" {
		secret, _ = c.k8s.Secrets.Get(credential.Spec.Secret)
	}

	body, secretVersion, err := credentialRequest(credential, secret)
	if err != nil {
		c.log.Error(err, "Credential not applied", "cluster", c.namespacedName(), "name", credential.Name)
		return nil, ""
	}

	if !credentialNeedsWrite(credential, credential.GetClusterStatus(c.cluster.Name), info, exists, secretVersion) {
		return nil, ""
	}

	// The finalizer goes on first, so a stored credential is never left untracked.
	updated, err := c.setCredentialFinalizer(credential, true)
	if err != nil {
		c.logCredentialUpdateError(err, "Failed to add credential finalizer", credential.Name)
		return nil, ""
	}

	request := couchbaseutil.UpdateCredential(id, body)
	if !exists {
		request = couchbaseutil.CreateCredential(id, body)
	}

	if err := request.On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Failed to store credential", "cluster", c.namespacedName(), "name", credential.Name, "id", id)
		return nil, ""
	}

	c.log.Info("Credential stored", "cluster", c.namespacedName(), "name", credential.Name, "id", id)

	c.readyCredentials[id] = true

	return updated, secretVersion
}

// recordStoredCredentials records the server revision of each written credential in its status.
func (c *Cluster) recordStoredCredentials(written []*couchbasev2.CouchbaseCredential, secretVersions map[string]string) {
	stored, err := c.listCredentials()
	if err != nil {
		c.log.Error(err, "Failed to list credentials", "cluster", c.namespacedName())
		return
	}

	for _, credential := range written {
		entry := couchbasev2.CouchbaseCredentialClusterStatus{
			Cluster:               c.cluster.Name,
			ID:                    credential.GetCouchbaseID(),
			ObservedGeneration:    credential.Generation,
			SecretResourceVersion: secretVersions[credential.Name],
			PayloadVersion:        stored[credential.GetCouchbaseID()].Meta.PayloadVersion,
		}

		if previous := credential.GetClusterStatus(c.cluster.Name); previous != nil {
			entry.Services = previous.Services
		}

		if _, err := c.setCredentialStatus(credential, &entry); err != nil {
			c.logCredentialUpdateError(err, "Failed to update credential status", credential.Name)
		}
	}
}

// removeCredentials runs once buckets have settled.  It takes back service access to
// credentials no longer wanted, then deletes from the server every credential this cluster
// stored that is no longer selected, unless a bucket still names it.
func (c *Cluster) removeCredentials() error {
	if !c.SupportsVersionFeatures(credentialStoreMinVersion) {
		return nil
	}

	selected, owned := c.gatherCredentials()
	if len(owned) == 0 {
		return nil
	}

	buckets := couchbaseutil.BucketList{}
	if err := couchbaseutil.ListBuckets(&buckets).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Failed to list buckets", "cluster", c.namespacedName())
		return nil
	}

	inUse := continuousBackupCredentialIDs(buckets)

	c.revokeCredentialGrants(selected, owned, inUse)

	keep := map[string]bool{}
	for _, credential := range selected {
		keep[credential.Name] = true
	}

	for _, credential := range owned {
		id := ownedCredentialID(c, credential)

		if keep[credential.Name] {
			continue
		}

		if inUse[id] {
			c.log.V(1).Info("Keeping credential a bucket still uses", "cluster", c.namespacedName(), "name", credential.Name, "id", id)
			continue
		}

		if err := couchbaseutil.DeleteCredential(id).On(c.api, c.readyMembers()); err != nil && !isNotFound(err) {
			c.log.Error(err, "Failed to delete credential", "cluster", c.namespacedName(), "name", credential.Name, "id", id)
			continue
		}

		c.log.Info("Credential deleted", "cluster", c.namespacedName(), "name", credential.Name, "id", id)

		c.releaseCredential(credential)
	}

	return nil
}

// releaseCredentials drops the cluster's status entry and finalizer from every credential, for
// when the cluster, and its credential store with it, is gone.
func (c *Cluster) releaseCredentials() {
	for _, credential := range c.k8s.CouchbaseCredentials.List() {
		if credential.HasClusterFinalizer(c.cluster) || credential.GetClusterStatus(c.cluster.Name) != nil {
			c.releaseCredential(credential)
		}
	}
}

func (c *Cluster) releaseCredential(credential *couchbasev2.CouchbaseCredential) {
	updated, err := c.setCredentialStatus(credential, nil)
	if err == nil {
		_, err = c.setCredentialFinalizer(updated, false)
	}

	if err != nil {
		c.logCredentialUpdateError(err, "Failed to release credential", credential.Name)
	}
}

// logCredentialUpdateError logs a failed write to a credential resource.  A conflict only means
// the cache is behind, and the write is retried next cycle.
func (c *Cluster) logCredentialUpdateError(err error, message, name string) {
	if apierrors.IsConflict(err) {
		c.log.V(1).Info(message, "cluster", c.namespacedName(), "name", name, "error", err)
		return
	}

	c.log.Error(err, message, "cluster", c.namespacedName(), "name", name)
}

// grantBackupServiceCredentialRoles gives the backup service access to every stored credential
// the buckets' continuous backup names.  It has to run before buckets are written, since a bucket
// naming a credential the backup service cannot read is rejected.
func (c *Cluster) grantBackupServiceCredentialRoles(buckets []couchbaseutil.Bucket) error {
	if c.cluster.Spec.Security.Credentials == nil || !c.SupportsVersionFeatures(credentialStoreMinVersion) {
		return nil
	}

	ids := map[string]bool{}

	for id := range continuousBackupCredentialIDs(buckets) {
		if c.readyCredentials[id] {
			ids[id] = true
		}
	}

	if len(ids) == 0 {
		return nil
	}

	_, err := c.syncServiceCredentialRoles(backupCredentialService, ids, nil)

	return err
}

// consumerCredentialIDs returns, for each service in spec.security.credentials.consumers, the
// IDs of the ready credentials its selector matches among those selected.
func (c *Cluster) consumerCredentialIDs(selected []*couchbasev2.CouchbaseCredential) map[couchbasev2.CouchbaseCredentialService]map[string]bool {
	wanted := map[couchbasev2.CouchbaseCredentialService]map[string]bool{}

	config := c.cluster.Spec.Security.Credentials
	if config == nil {
		return wanted
	}

	for _, consumer := range config.Consumers {
		// An invalid selector is rejected by validation, and then grants nothing.
		matcher, _ := consumer.Selector.AsMatcher()

		wanted[consumer.Service] = map[string]bool{}

		for _, credential := range selected {
			if id := credential.GetCouchbaseID(); matcher != nil && c.readyCredentials[id] && matcher.Matches(credential.Name, credential.Labels) {
				wanted[consumer.Service][id] = true
			}
		}
	}

	return wanted
}

// grantCredentialConsumers grants each consumer service access to the ready credentials it
// selects.  Taking access away is left until buckets have settled.
func (c *Cluster) grantCredentialConsumers(selected []*couchbasev2.CouchbaseCredential) {
	wanted := c.consumerCredentialIDs(selected)

	for _, service := range sortedServices(wanted) {
		if len(wanted[service]) == 0 {
			continue
		}

		if _, err := c.syncServiceCredentialRoles(service, wanted[service], nil); err != nil {
			c.log.Error(err, "Failed to grant credential access", "cluster", c.namespacedName(), "service", service)
		}
	}
}

// revokeCredentialGrants takes access to the credentials this cluster stored away from every
// service that no longer wants it, keeping the backup service's for IDs in inUse, and records in
// each credential's status the services it is granted to.  Services are only contacted when
// something is wanted from them or a status records a grant on them.
func (c *Cluster) revokeCredentialGrants(selected, owned []*couchbasev2.CouchbaseCredential, inUse map[string]bool) {
	wanted := c.consumerCredentialIDs(selected)
	ownedIDs := map[string]bool{}

	for _, credential := range owned {
		ownedIDs[ownedCredentialID(c, credential)] = true

		if status := credential.GetClusterStatus(c.cluster.Name); status != nil {
			for _, service := range status.Services {
				if wanted[service] == nil {
					wanted[service] = map[string]bool{}
				}
			}
		}
	}

	if len(inUse) > 0 && wanted[backupCredentialService] == nil {
		wanted[backupCredentialService] = map[string]bool{}
	}

	for id := range inUse {
		if wanted[backupCredentialService] != nil {
			wanted[backupCredentialService][id] = true
		}
	}

	held := map[couchbasev2.CouchbaseCredentialService]map[string]bool{}

	for _, service := range sortedServices(wanted) {
		ids, err := c.syncServiceCredentialRoles(service, wanted[service], ownedIDs)
		if err != nil {
			c.log.Error(err, "Failed to update credential access", "cluster", c.namespacedName(), "service", service)
			continue
		}

		held[service] = ids
	}

	for i, credential := range owned {
		if updated := c.recordCredentialServices(credential, sortedServices(wanted), held); updated != nil {
			owned[i] = updated
		}
	}
}

// recordCredentialServices records in the credential's status the services that hold it.  A
// service that could not be read keeps what was recorded.
func (c *Cluster) recordCredentialServices(credential *couchbasev2.CouchbaseCredential, contacted []couchbasev2.CouchbaseCredentialService,
	held map[couchbasev2.CouchbaseCredentialService]map[string]bool,
) *couchbasev2.CouchbaseCredential {
	status := credential.GetClusterStatus(c.cluster.Name)
	if status == nil {
		return nil
	}

	id := ownedCredentialID(c, credential)

	var services []couchbasev2.CouchbaseCredentialService

	for _, service := range contacted {
		ids, ok := held[service]
		if (ok && ids[id]) || (!ok && slices.Contains(status.Services, service)) {
			services = append(services, service)
		}
	}

	if slices.Equal(services, status.Services) {
		return nil
	}

	entry := *status
	entry.Services = services

	updated, err := c.setCredentialStatus(credential, &entry)
	if err != nil {
		c.logCredentialUpdateError(err, "Failed to update credential status", credential.Name)
		return nil
	}

	return updated
}

// syncServiceCredentialRoles makes the service hold credential_consumer for every wanted ID and
// for no other ID in owned, writing every other role back as it was.  It returns the credential
// IDs the service holds afterwards.
func (c *Cluster) syncServiceCredentialRoles(service couchbasev2.CouchbaseCredentialService, wanted, owned map[string]bool) (map[string]bool, error) {
	actual := &couchbaseutil.ServiceRoles{}
	if err := couchbaseutil.GetServiceRoles(string(service), actual).On(c.api, c.readyMembers()); err != nil {
		return nil, err
	}

	roles, held, changed := serviceCredentialRoles(actual, wanted, owned)
	if !changed {
		return held, nil
	}

	if err := couchbaseutil.SetServiceRoles(string(service), roles).On(c.api, c.readyMembers()); err != nil {
		return nil, err
	}

	c.log.Info("Service credential access updated", "cluster", c.namespacedName(), "service", service)

	return held, nil
}

// serviceCredentialRoles returns the sorted roles to write, the credential IDs they grant, and
// whether they differ from the actual roles.
func serviceCredentialRoles(actual *couchbaseutil.ServiceRoles, wanted, owned map[string]bool) ([]string, map[string]bool, bool) {
	held := actual.CredentialIDs()
	roles := []string{}
	changed := false

	for _, role := range actual.Roles {
		if role.Role == couchbaseutil.RoleCredentialConsumer && owned[role.CredentialID] && !wanted[role.CredentialID] {
			delete(held, role.CredentialID)

			changed = true

			continue
		}

		roles = append(roles, role.String())
	}

	for id := range wanted {
		if !held[id] {
			roles = append(roles, couchbaseutil.NewCredentialConsumerRole(id).String())
			held[id] = true
			changed = true
		}
	}

	sort.Strings(roles)

	return roles, held, changed
}

// credentialRequest builds the body that stores a credential, and returns the resource version
// of the secret it was read from.
func credentialRequest(credential *couchbasev2.CouchbaseCredential, secret *corev1.Secret) (*couchbaseutil.Credential, string, error) {
	var (
		data    map[string][]byte
		version string
	)

	if credential.Spec.Secret != "" {
		if secret == nil {
			return nil, "", fmt.Errorf("secret %s referenced by spec.secret does not exist", credential.Spec.Secret)
		}

		data, version = secret.Data, secret.ResourceVersion
	}

	fields, err := credential.Fields(data)
	if err != nil {
		return nil, "", err
	}

	body := &couchbaseutil.Credential{
		Type:        string(credential.Spec.Type),
		Fields:      fields,
		Description: credential.Spec.Description,
	}

	if credential.Spec.ExpiresAt != nil {
		body.ExpiresAt = credential.Spec.ExpiresAt.UnixMilli()
	}

	if guardrails := credential.Spec.Guardrails; guardrails != nil {
		requested := &couchbaseutil.CredentialGuardrails{}

		for _, service := range guardrails.AllowedServices {
			requested.AllowedServices = append(requested.AllowedServices, string(service))
		}

		if whitelist := guardrails.URLWhitelist; whitelist != nil && (whitelist.AllAccess || len(whitelist.AllowedURLs) > 0 || len(whitelist.DisallowedURLs) > 0) {
			requested.URLWhitelist = &couchbaseutil.CredentialURLWhitelist{
				AllAccess:      whitelist.AllAccess,
				AllowedURLs:    whitelist.AllowedURLs,
				DisallowedURLs: whitelist.DisallowedURLs,
			}
		}

		if len(requested.AllowedServices) > 0 || requested.URLWhitelist != nil {
			body.Guardrails = requested
		}
	}

	return body, version, nil
}

// credentialNeedsWrite reports whether the server copy may differ from the resource.
func credentialNeedsWrite(credential *couchbasev2.CouchbaseCredential, status *couchbasev2.CouchbaseCredentialClusterStatus,
	info couchbaseutil.CredentialInfo, exists bool, secretVersion string,
) bool {
	return !exists || status == nil || len(info.MissingSensitiveFields) > 0 ||
		status.ID != credential.GetCouchbaseID() ||
		status.ObservedGeneration != credential.Generation ||
		status.SecretResourceVersion != secretVersion ||
		status.PayloadVersion != info.Meta.PayloadVersion
}

// listCredentials returns the stored credentials by ID.
func (c *Cluster) listCredentials() (map[string]couchbaseutil.CredentialInfo, error) {
	list := &couchbaseutil.CredentialList{}
	if err := couchbaseutil.ListCredentials(list).On(c.api, c.readyMembers()); err != nil {
		return nil, err
	}

	stored := map[string]couchbaseutil.CredentialInfo{}
	for _, info := range list.Credentials {
		stored[info.ID] = info
	}

	return stored, nil
}

// ownedCredentialID returns the ID a credential this cluster stored was stored under.
func ownedCredentialID(c *Cluster, credential *couchbasev2.CouchbaseCredential) string {
	if status := credential.GetClusterStatus(c.cluster.Name); status != nil && status.ID != "" {
		return status.ID
	}

	return credential.GetCouchbaseID()
}

// setCredentialFinalizer adds or removes the cluster's finalizer.
func (c *Cluster) setCredentialFinalizer(credential *couchbasev2.CouchbaseCredential, present bool) (*couchbasev2.CouchbaseCredential, error) {
	if credential.HasClusterFinalizer(c.cluster) == present {
		return credential, nil
	}

	finalizer := c.cluster.GetCredentialFinalizer()
	updated := credential.DeepCopy()

	if present {
		updated.Finalizers = append(updated.Finalizers, finalizer)
	} else {
		updated.Finalizers = slices.DeleteFunc(updated.Finalizers, func(f string) bool { return f == finalizer })
	}

	return c.k8s.CouchbaseClient.CouchbaseV2().CouchbaseCredentials(credential.Namespace).Update(context.Background(), updated, metav1.UpdateOptions{})
}

// setCredentialStatus replaces the cluster's status entry, removing it when entry is nil.
func (c *Cluster) setCredentialStatus(credential *couchbasev2.CouchbaseCredential, entry *couchbasev2.CouchbaseCredentialClusterStatus) (*couchbasev2.CouchbaseCredential, error) {
	clusters := setClusterStatus(credential.Status.Clusters, c.cluster.Name, entry)
	if reflect.DeepEqual(clusters, credential.Status.Clusters) {
		return credential, nil
	}

	updated := credential.DeepCopy()
	updated.Status.Clusters = clusters

	return c.k8s.CouchbaseClient.CouchbaseV2().CouchbaseCredentials(credential.Namespace).UpdateStatus(context.Background(), updated, metav1.UpdateOptions{})
}

// setClusterStatus returns a copy of the entries with the named cluster's replaced, keeping its
// place, or removed when entry is nil.
func setClusterStatus(clusters []couchbasev2.CouchbaseCredentialClusterStatus, name string,
	entry *couchbasev2.CouchbaseCredentialClusterStatus,
) []couchbasev2.CouchbaseCredentialClusterStatus {
	var result []couchbasev2.CouchbaseCredentialClusterStatus

	found := false

	for _, status := range clusters {
		if status.Cluster != name {
			result = append(result, status)
			continue
		}

		found = true

		if entry != nil {
			result = append(result, *entry)
		}
	}

	if !found && entry != nil {
		result = append(result, *entry)
	}

	return result
}

func sortedServices(services map[couchbasev2.CouchbaseCredentialService]map[string]bool) []couchbasev2.CouchbaseCredentialService {
	sorted := make([]couchbasev2.CouchbaseCredentialService, 0, len(services))
	for service := range services {
		sorted = append(sorted, service)
	}

	slices.Sort(sorted)

	return sorted
}

func isNotFound(err error) bool {
	var failed couchbaseutil.FailedRequestError

	return goerrors.As(err, &failed) && failed.StatusCode == http.StatusNotFound
}
