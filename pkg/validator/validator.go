/*
Copyright 2018-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package validator

import (
	"fmt"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/generated/clientset/versioned"
	"github.com/couchbase/couchbase-operator/pkg/util/annotations"
	"github.com/couchbase/couchbase-operator/pkg/validator/types"
	validationv2 "github.com/couchbase/couchbase-operator/pkg/validator/v2"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
)

func GetAnnotationPopulationWarnings(resource runtime.Object) ([]string, error) {
	switch t := resource.(type) {
	case *couchbasev2.CouchbaseCluster:
		return annotations.PopulateWithWarnings(&t.Spec, t.Annotations)
	case *couchbasev2.CouchbaseBucket:
		return annotations.PopulateWithWarnings(&t.Spec, t.Annotations)
	}

	return nil, nil
}
func New(client kubernetes.Interface, couchbaseClient versioned.Interface, options *types.ValidatorOptions) *types.Validator {
	return types.New(client, couchbaseClient, options)
}

func NewWithCache(client kubernetes.Interface, couchbaseClient versioned.Interface, options *types.ValidatorOptions, cache types.ResourceCacheProvider) *types.Validator {
	return types.NewWithCache(client, couchbaseClient, options, cache)
}

func CheckConstraints(v *types.Validator, resource runtime.Object) ([]string, error) {
	switch t := resource.(type) {
	case *couchbasev2.CouchbaseCluster:
		return validationv2.CheckConstraints(v, t)
	case *couchbasev2.CouchbaseBucket:
		return validationv2.CheckConstraintsBucket(v, t, nil)
	case *couchbasev2.CouchbaseEphemeralBucket:
		return validationv2.CheckConstraintsEphemeralBucket(v, t, nil)
	case *couchbasev2.CouchbaseMemcachedBucket:
		return validationv2.CheckConstraintsMemcachedBucket(v, t, nil)
	case *couchbasev2.CouchbaseReplication:
		return validationv2.CheckConstraintsReplication(v, t)
	case *couchbasev2.CouchbaseUser:
		return validationv2.CheckConstraintsCouchbaseUser(v, t)
	case *couchbasev2.CouchbaseGroup:
		return []string{}, validationv2.CheckConstraintsCouchbaseGroup(v, t)
	case *couchbasev2.CouchbaseBackup:
		return []string{}, validationv2.CheckConstraintsBackup(v, t)
	case *couchbasev2.CouchbaseBackupRestore:
		return []string{}, validationv2.CheckConstraintsBackupRestore(v, t)
	case *couchbasev2.CouchbaseSnapshotBackupRestore:
		return validationv2.CheckConstraintsSnapshotBackupRestore(v, t)
	case *couchbasev2.CouchbaseCollection:
		return validationv2.CheckConstraintsCollection(v, t)
	case *couchbasev2.CouchbaseCollectionGroup:
		return validationv2.CheckConstraintsCollectionGroup(v, t)
	case *couchbasev2.CouchbaseScope:
		return []string{}, validationv2.CheckConstraintsScope(v, t)
	case *couchbasev2.CouchbaseScopeGroup:
		return []string{}, validationv2.CheckConstraintsScopeGroup(v, t)
	case *couchbasev2.CouchbaseEncryptionKey:
		return validationv2.CheckConstraintsEncryptionKey(v, t)
	case *couchbasev2.CouchbaseCredential:
		return validationv2.CheckConstraintsCouchbaseCredential(v, t)
	}

	return nil, nil
}

func CheckImmutableFields(current, updated runtime.Object) error {
	switch t := current.(type) {
	case *couchbasev2.CouchbaseCluster:
		if t2, ok := updated.(*couchbasev2.CouchbaseCluster); ok {
			return validationv2.CheckImmutableFields(t, t2)
		}
	case *couchbasev2.CouchbaseBucket:
		if t2, ok := updated.(*couchbasev2.CouchbaseBucket); ok {
			return validationv2.CheckImmutableFieldsBucket(t, t2)
		}
	case *couchbasev2.CouchbaseEphemeralBucket:
		if t2, ok := updated.(*couchbasev2.CouchbaseEphemeralBucket); ok {
			return validationv2.CheckImmutableFieldsEphemeralBucket(t, t2)
		}
	case *couchbasev2.CouchbaseMemcachedBucket:
		if t2, ok := updated.(*couchbasev2.CouchbaseMemcachedBucket); ok {
			return validationv2.CheckImmutableFieldsMemcachedBucket(t, t2)
		}
	case *couchbasev2.CouchbaseReplication:
		if t2, ok := updated.(*couchbasev2.CouchbaseReplication); ok {
			return validationv2.CheckImmutableFieldsReplication(t, t2)
		}
	case *couchbasev2.CouchbaseBackup:
		if t2, ok := updated.(*couchbasev2.CouchbaseBackup); ok {
			return validationv2.CheckImmutableFieldsBackup(t, t2)
		}
	case *couchbasev2.CouchbaseSnapshotBackupRestore:
		if t2, ok := updated.(*couchbasev2.CouchbaseSnapshotBackupRestore); ok {
			return validationv2.CheckImmutableFieldsSnapshotBackupRestore(t, t2)
		}
	case *couchbasev2.CouchbaseAutoscaler:
		if t2, ok := updated.(*couchbasev2.CouchbaseAutoscaler); ok {
			return validationv2.CheckImmutableFieldsAutoscaler(t, t2)
		}
	case *couchbasev2.CouchbaseCollection:
		if _, ok := updated.(*couchbasev2.CouchbaseCollection); !ok {
			return fmt.Errorf("failed to update couchbase collection")
		}
	case *couchbasev2.CouchbaseCollectionGroup:
		if _, ok := updated.(*couchbasev2.CouchbaseCollectionGroup); !ok {
			return fmt.Errorf("failed to update couchbase collection group")
		}
	case *couchbasev2.CouchbaseEncryptionKey:
		if t2, ok := updated.(*couchbasev2.CouchbaseEncryptionKey); ok {
			return validationv2.CheckImmutableFieldsEncryptionKey(t, t2)
		}
	case *couchbasev2.CouchbaseUser:
		if t2, ok := updated.(*couchbasev2.CouchbaseUser); ok {
			return validationv2.CheckImmutableFieldsUser(t, t2)
		}
	case *couchbasev2.CouchbaseCredential:
		if t2, ok := updated.(*couchbasev2.CouchbaseCredential); ok {
			return validationv2.CheckImmutableFieldsCredential(t, t2)
		}
	}

	return nil
}

func CheckChangeConstraints(v *types.Validator, current, updated runtime.Object) (bool, []string, error) {
	switch t := current.(type) {
	case *couchbasev2.CouchbaseCluster:
		if t2, ok := updated.(*couchbasev2.CouchbaseCluster); ok {
			statusOnly, err := validationv2.CheckChangeConstraintsCluster(v, t, t2)
			return statusOnly, nil, err
		}
	case *couchbasev2.CouchbaseBucket:
		if t2, ok := updated.(*couchbasev2.CouchbaseBucket); ok {
			warnings, err := validationv2.CheckChangeConstraintsBucket(v, t, t2, nil)

			return false, warnings, err
		}
	case *couchbasev2.CouchbaseEphemeralBucket:
		if t2, ok := updated.(*couchbasev2.CouchbaseEphemeralBucket); ok {
			return false, nil, validationv2.CheckChangeConstraintsEphemeralBucket(v, t, t2, nil)
		}
	case *couchbasev2.CouchbaseCredential:
		if t2, ok := updated.(*couchbasev2.CouchbaseCredential); ok {
			return false, nil, validationv2.CheckChangeConstraintsCouchbaseCredential(t, t2)
		}
	}

	return false, nil, nil
}

// CheckCreateConstraints validates what only a new resource must meet.
func CheckCreateConstraints(resource runtime.Object) error {
	if t, ok := resource.(*couchbasev2.CouchbaseCredential); ok {
		return validationv2.CheckCredentialExpiry(t)
	}

	return nil
}

func CheckDeleteConstraints(v *types.Validator, resource runtime.Object) error {
	switch t := resource.(type) {
	case *couchbasev2.CouchbaseEncryptionKey:
		return validationv2.CheckDeleteConstraintsEncryptionKey(v, t)
	default:
		return nil
	}
}

func WarnOnFieldValues(resource runtime.Object) []string {
	switch t := resource.(type) {
	case *couchbasev2.CouchbaseCluster:
		return checkFieldsCouchbaseCluster(*t)
	case *couchbasev2.CouchbaseBucket:
		return checkFieldsCouchbaseBucket(*t)
	}

	return nil
}
