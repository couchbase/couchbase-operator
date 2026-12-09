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
	"fmt"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"
	"github.com/go-openapi/errors"

	"k8s.io/utils/ptr"
)

const (
	// credentialIDMaxLength is the longest credential ID Couchbase Server accepts.
	credentialIDMaxLength = 128

	// credentialExpiryMinimum is how far ahead Couchbase Server requires an expiry to be.
	credentialExpiryMinimum = 5 * time.Minute

	credentialStoreMinimumServerVersion = "8.5.0"
)

// CheckConstraintsCouchbaseCredential validates a credential against every cluster that
// selects it. A missing secret is admitted with a warning, since it may be created later.
func CheckConstraintsCouchbaseCredential(v *types.Validator, credential *couchbasev2.CouchbaseCredential) ([]string, error) {
	warnings, missing, err := checkConstraintsCouchbaseCredential(v, credential, nil)
	if missing != "" {
		warnings = append(warnings, missing)
	}

	return warnings, err
}

// CheckConstraintsCouchbaseCredentialForReconcile validates a credential against one cluster.
// A missing secret is described apart from the errors, so it can be reported as such.
func CheckConstraintsCouchbaseCredentialForReconcile(v *types.Validator, credential *couchbasev2.CouchbaseCredential, cluster *couchbasev2.CouchbaseCluster) (string, error) {
	_, missing, err := checkConstraintsCouchbaseCredential(v, credential, cluster)

	return missing, err
}

// checkConstraintsCouchbaseCredential validates a credential and the secret it reads.
// When cluster is nil the credential is checked against every cluster that selects it.
func checkConstraintsCouchbaseCredential(v *types.Validator, credential *couchbasev2.CouchbaseCredential, cluster *couchbasev2.CouchbaseCluster) ([]string, string, error) {
	if credential.DeletionTimestamp != nil || checkAnnotationSkipValidation(credential.Annotations) {
		return nil, "", nil
	}

	var errs []error

	if id := credential.GetCouchbaseID(); len(id) > credentialIDMaxLength {
		errs = append(errs, fmt.Errorf("credential ID %q must not be longer than %d characters, set spec.id to a shorter ID", id, credentialIDMaxLength))
	}

	warnings, missing, err := checkCredentialSecret(v, credential)
	if err != nil {
		errs = append(errs, err)
	}

	if err := checkCredentialIDUnique(v, credential, cluster); err != nil {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		return warnings, missing, errors.CompositeValidationError(errs...)
	}

	return warnings, missing, nil
}

// CheckCredentialExpiry rejects an expiry Couchbase Server would not accept. It is not part of
// the constraints checked on every update, since an unchanged credential drifts below the minimum.
func CheckCredentialExpiry(credential *couchbasev2.CouchbaseCredential) error {
	expiresAt := credential.Spec.ExpiresAt
	if expiresAt == nil || time.Until(expiresAt.Time) >= credentialExpiryMinimum || checkAnnotationSkipValidation(credential.Annotations) {
		return nil
	}

	return fmt.Errorf("spec.expiresAt must be at least %v in the future", credentialExpiryMinimum)
}

// CheckChangeConstraintsCouchbaseCredential checks spec.expiresAt only when an update changes it.
func CheckChangeConstraintsCouchbaseCredential(prev, current *couchbasev2.CouchbaseCredential) error {
	if current.Spec.ExpiresAt.Equal(prev.Spec.ExpiresAt) {
		return nil
	}

	return CheckCredentialExpiry(current)
}

// checkCredentialSecret checks the secret holds the keys the credential's type requires,
// describing a missing secret apart from other errors. Messages name keys, never values.
func checkCredentialSecret(v *types.Validator, credential *couchbasev2.CouchbaseCredential) ([]string, string, error) {
	name := credential.Spec.Secret

	if name == "" {
		if _, err := credential.Fields(nil); err != nil {
			return nil, "", fmt.Errorf("spec.secret is required for credential type %s", credential.Spec.Type)
		}

		return nil, "", nil
	}

	secret, found, err := v.Abstraction.GetSecret(credential.Namespace, name)
	if err != nil {
		return nil, "", err
	}

	if !found {
		return nil, fmt.Sprintf("secret %s referenced by spec.secret does not exist, the Operator will not create or update this credential until it does", name), nil
	}

	if _, err := credential.Fields(secret.Data); err != nil {
		return nil, "", fmt.Errorf("secret %s referenced by spec.secret: %w", name, err)
	}

	if unused := credential.UnusedKeys(secret.Data); len(unused) > 0 {
		return []string{fmt.Sprintf("secret %s referenced by spec.secret has keys credential type %s does not use, which are ignored: %s",
			name, credential.Spec.Type, strings.Join(unused, ", "))}, "", nil
	}

	return nil, "", nil
}

// checkCredentialIDUnique rejects a credential whose ID another credential selected by the
// same cluster also resolves to.
func checkCredentialIDUnique(v *types.Validator, credential *couchbasev2.CouchbaseCredential, cluster *couchbasev2.CouchbaseCluster) error {
	clusters := []couchbasev2.CouchbaseCluster{}

	if cluster != nil {
		clusters = append(clusters, *cluster)
	} else {
		list, err := v.Abstraction.GetCouchbaseClusters(credential.Namespace)
		if err != nil {
			return err
		}

		clusters = list.Items
	}

	var credentials *couchbasev2.CouchbaseCredentialList

	id := credential.GetCouchbaseID()

	for i := range clusters {
		config := clusters[i].Spec.Security.Credentials
		if config == nil {
			continue
		}

		// An invalid selector is reported against the cluster.
		selector, err := config.Selector.AsMatcher()
		if err != nil || !selector.Matches(credential.Name, credential.Labels) {
			continue
		}

		if credentials == nil {
			if credentials, err = v.Abstraction.GetCouchbaseCredentials(credential.Namespace, nil); err != nil {
				return err
			}
		}

		for j := range credentials.Items {
			other := &credentials.Items[j]

			if other.Name == credential.Name || other.DeletionTimestamp != nil || other.GetCouchbaseID() != id {
				continue
			}

			if selector.Matches(other.Name, other.Labels) {
				return fmt.Errorf("credential ID %q is also used by CouchbaseCredential %s, and cluster %s selects both", id, other.Name, clusters[i].Name)
			}
		}
	}

	return nil
}

// CheckImmutableFieldsCredential rejects changes to the credential's type and ID.
func CheckImmutableFieldsCredential(prev, current *couchbasev2.CouchbaseCredential) error {
	if prev.Spec.Type != current.Spec.Type {
		return fmt.Errorf("spec.type cannot be changed")
	}

	if prev.GetCouchbaseID() != current.GetCouchbaseID() {
		return fmt.Errorf("spec.id cannot be changed")
	}

	return nil
}

// checkConstraintCredentials validates spec.security.credentials, and warns when a consumer
// selector matches a credential the cluster selector does not, since that is never granted.
func checkConstraintCredentials(v *types.Validator, cluster *couchbasev2.CouchbaseCluster) ([]string, error) {
	config := cluster.Spec.Security.Credentials
	if config == nil {
		return nil, nil
	}

	atLeast85, err := cluster.IsAtLeastVersion(credentialStoreMinimumServerVersion)
	if err != nil {
		return nil, err
	}

	if !atLeast85 {
		return nil, fmt.Errorf("spec.security.credentials can only be set for Couchbase Server %s+", credentialStoreMinimumServerVersion)
	}

	selector, err := config.Selector.AsMatcher()
	if err != nil {
		return nil, fmt.Errorf("spec.security.credentials.selector: %w", err)
	}

	var errs []error

	consumers := map[couchbasev2.CouchbaseCredentialService]*couchbasev2.ObjectSelectorAsSelector{}

	for _, consumer := range config.Consumers {
		matcher, err := consumer.Selector.AsMatcher()
		if err != nil {
			errs = append(errs, fmt.Errorf("spec.security.credentials.consumers[%s].selector: %w", consumer.Service, err))
			continue
		}

		if !config.Selector.IsNil() && !consumer.Selector.IsNil() {
			consumers[consumer.Service] = matcher
		}
	}

	if len(errs) > 0 {
		return nil, errors.CompositeValidationError(errs...)
	}

	if len(consumers) == 0 {
		return nil, nil
	}

	credentials, err := v.Abstraction.GetCouchbaseCredentials(cluster.Namespace, nil)
	if err != nil {
		return nil, err
	}

	var warnings []string

	for _, consumer := range config.Consumers {
		matcher, ok := consumers[consumer.Service]
		if !ok {
			continue
		}

		for i := range credentials.Items {
			credential := &credentials.Items[i]

			if matcher.Matches(credential.Name, credential.Labels) && !selector.Matches(credential.Name, credential.Labels) {
				warnings = append(warnings, fmt.Sprintf("spec.security.credentials.consumers[%s].selector matches CouchbaseCredential %s, which spec.security.credentials.selector does not select, so %s is not granted access to it",
					consumer.Service, credential.Name, consumer.Service))
			}
		}
	}

	return warnings, nil
}

// checkBucketContinuousBackupCredentials warns about each credential the bucket's continuous
// backup names that a cluster selecting the bucket does not select, since the bucket waits until
// it does.  Without a cluster, every cluster selecting the bucket is checked.
func checkBucketContinuousBackupCredentials(v *types.Validator, bucket *couchbasev2.CouchbaseBucket, cluster *couchbasev2.CouchbaseCluster) ([]string, error) {
	if len(bucketCredentialNames(bucket)) == 0 {
		return nil, nil
	}

	clusters := []*couchbasev2.CouchbaseCluster{cluster}

	if cluster == nil {
		var err error

		if clusters, err = getBucketsRelatedClusters(v, bucket); err != nil {
			return nil, err
		}
	}

	var warnings []string

	for _, related := range clusters {
		messages, err := checkBucketCredentials(v, bucket, related, nil)
		if err != nil {
			return nil, err
		}

		warnings = append(warnings, messages...)
	}

	return warnings, nil
}

// CheckConstraintBucketCredentialsForReconcile returns every bucket the cluster selects whose
// continuous backup names a credential the cluster does not select, or one unusable reports it
// cannot store, so that reconciliation holds those buckets.
func CheckConstraintBucketCredentialsForReconcile(v *types.Validator, cluster *couchbasev2.CouchbaseCluster,
	unusable func(*couchbasev2.CouchbaseCredential) bool,
) ([]UnreconcilableBucket, error) {
	if !cluster.Spec.Buckets.Managed {
		return nil, nil
	}

	buckets, err := v.Abstraction.GetCouchbaseBuckets(cluster.Namespace, cluster.Spec.Buckets.Selector)
	if err != nil {
		return nil, err
	}

	var held []UnreconcilableBucket

	for i := range buckets.Items {
		bucket := &buckets.Items[i]

		messages, err := checkBucketCredentials(v, bucket, cluster, unusable)
		if err != nil {
			return nil, err
		}

		if len(messages) > 0 {
			held = append(held, UnreconcilableBucket{BucketName: bucket.GetCouchbaseName(), Message: strings.Join(messages, "; ")})
		}
	}

	return held, nil
}

// bucketCredentialNames returns the CouchbaseCredential each continuous backup field names, by
// field, when continuous backup is enabled.
func bucketCredentialNames(bucket *couchbasev2.CouchbaseBucket) map[string]string {
	config := bucket.Spec.ContinuousBackup
	if config == nil || !ptr.Deref(config.Enabled, false) {
		return nil
	}

	names := map[string]string{}

	for field, name := range map[string]*string{"cloudCredential": config.CloudCredential, "kmsCredential": config.KmsCredential} {
		if ptr.Deref(name, "") != "" {
			names[field] = *name
		}
	}

	return names
}

// checkBucketCredentials explains why each credential the bucket's continuous backup names cannot
// be used by the cluster: the cluster does not select it, or unusable, when set, reports it.
func checkBucketCredentials(v *types.Validator, bucket *couchbasev2.CouchbaseBucket, cluster *couchbasev2.CouchbaseCluster,
	unusable func(*couchbasev2.CouchbaseCredential) bool,
) ([]string, error) {
	names := bucketCredentialNames(bucket)
	if len(names) == 0 {
		return nil, nil
	}

	selected := map[string]*couchbasev2.CouchbaseCredential{}

	if config := cluster.Spec.Security.Credentials; config != nil {
		credentials, err := v.Abstraction.GetCouchbaseCredentials(cluster.Namespace, config.Selector)
		if err != nil {
			return nil, err
		}

		for i := range credentials.Items {
			selected[credentials.Items[i].Name] = &credentials.Items[i]
		}
	}

	var messages []string

	for _, field := range []string{"cloudCredential", "kmsCredential"} {
		name, ok := names[field]
		if !ok {
			continue
		}

		credential, found := selected[name]

		switch {
		case !found:
			messages = append(messages, fmt.Sprintf("spec.continuousBackup.%s names CouchbaseCredential %s, which cluster %s does not select, the Operator will not create or update this bucket until it does",
				field, name, cluster.Name))
		case unusable != nil && unusable(credential):
			messages = append(messages, fmt.Sprintf("spec.continuousBackup.%s names CouchbaseCredential %s, which cluster %s cannot store yet, the Operator will not create or update this bucket until it can",
				field, name, cluster.Name))
		}
	}

	return messages, nil
}
