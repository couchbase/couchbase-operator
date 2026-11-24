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
	"fmt"
	"strings"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/earutil"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// encryptionWarning is one server warning, about a key or a kind of system data.
type encryptionWarning struct {
	subject string
	message string
}

// reconcileEncryptionStatus reports what the server has encrypted on the
// cluster status and on each CouchbaseBucket, and raises server warnings as
// events. Reporting must not break reconciling, so failures are only logged.
func (c *Cluster) reconcileEncryptionStatus() error {
	if !c.IsEncryptionAtRestManaged() {
		c.cluster.Status.EncryptionAtRest = nil
		c.updateBucketEncryptionConditions(nil)

		return nil
	}

	status := &couchbasev2.EncryptionAtRestStatus{}

	var warnings []encryptionWarning

	settings := couchbaseutil.AllEncryptionAtRestStatus{}
	if err := couchbaseutil.GetEncryptionAtRestStatus(&settings).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Failed to get encryption at rest status", "cluster", c.namespacedName())
		return nil
	}

	for _, settingsType := range earutil.SettingsTypes {
		s, ok := settings[settingsType.ServerName]
		if !ok {
			continue
		}

		if s.Info != nil {
			status.SystemData = append(status.SystemData, encryptionDataStatus(settingsType.Name, s.Info))
		}

		for _, w := range s.Warnings {
			warnings = append(warnings, encryptionWarning{subject: settingsType.Name + " encryption at rest", message: w})
		}
	}

	buckets := couchbaseutil.BucketEncryptionStatusList{}
	if err := couchbaseutil.ListBucketEncryptionStatuses(&buckets).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Failed to get bucket encryption at rest status", "cluster", c.namespacedName())
		return nil
	}

	for _, bucket := range buckets {
		if bucket.EncryptionAtRestInfo != nil {
			status.Buckets = append(status.Buckets, encryptionDataStatus(bucket.Name, bucket.EncryptionAtRestInfo))
		}
	}

	keys := couchbaseutil.EncryptionKeyList{}
	if err := couchbaseutil.ListEncryptionKeys(&keys).On(c.api, c.readyMembers()); err != nil {
		c.log.Error(err, "Failed to list encryption keys", "cluster", c.namespacedName())
		return nil
	}

	warnings = append(warnings, encryptionKeyWarnings(keys)...)

	c.cluster.Status.EncryptionAtRest = status
	c.reportEncryptionWarnings(warnings)
	c.updateBucketEncryptionConditions(status.Buckets)

	return nil
}

// encryptionKeyWarnings returns each key's warnings, and the failure of any
// key the server's periodic test can no longer use.
func encryptionKeyWarnings(keys couchbaseutil.EncryptionKeyList) []encryptionWarning {
	var warnings []encryptionWarning

	for _, key := range keys {
		subject := "encryption key `" + key.Name + "`"

		for _, w := range key.Warnings {
			warnings = append(warnings, encryptionWarning{subject: subject, message: w})
		}

		if key.TestResults != nil && key.TestResults.Status == couchbaseutil.EncryptionKeyTestResultError {
			warnings = append(warnings, encryptionWarning{subject: subject, message: key.TestResults.Description})
		}
	}

	return warnings
}

// reportEncryptionWarnings raises a cached event for each warning, as they
// repeat every reconcile until the server stops reporting them.
func (c *Cluster) reportEncryptionWarnings(warnings []encryptionWarning) {
	for _, w := range warnings {
		c.raiseEventCached(k8sutil.EncryptionAtRestWarningEvent(c.cluster, w.subject, w.message))
	}
}

// encryptionDataStatus converts the server's report for one bucket or kind of data.
func encryptionDataStatus(name string, info *couchbaseutil.EncryptionAtRestInfo) couchbasev2.EncryptionDataStatus {
	status := couchbasev2.EncryptionDataStatus{
		Name:       name,
		DataStatus: encryptionDataState(info.DataStatus),
		DataKeys:   info.DEKNumber,
		Issues:     info.Issues,
	}

	if created, err := time.Parse(time.RFC3339, info.OldestDEKCreationDatetime); err == nil {
		status.OldestDataKeyCreated = &metav1.Time{Time: created}
	}

	return status
}

func encryptionDataState(dataStatus string) couchbasev2.EncryptionDataState {
	switch dataStatus {
	case couchbaseutil.EncryptionDataStatusEncrypted:
		return couchbasev2.EncryptionDataStateEncrypted
	case couchbaseutil.EncryptionDataStatusPartiallyEncrypted:
		return couchbasev2.EncryptionDataStatePartiallyEncrypted
	case couchbaseutil.EncryptionDataStatusUnencrypted:
		return couchbasev2.EncryptionDataStateUnencrypted
	}

	return couchbasev2.EncryptionDataStateUnknown
}

// encryptedCondition returns the Encrypted condition for a bucket's status.
func encryptedCondition(status couchbasev2.EncryptionDataStatus) (metav1.ConditionStatus, string, string) {
	var detail []string

	if status.DataKeys != nil {
		detail = append(detail, fmt.Sprintf("%d data keys in use", *status.DataKeys))
	}

	if status.OldestDataKeyCreated != nil {
		detail = append(detail, "oldest created "+status.OldestDataKeyCreated.UTC().Format(time.RFC3339))
	}

	if len(status.Issues) > 0 {
		detail = append(detail, "issues: "+strings.Join(status.Issues, ", "))
	}

	conditionStatus := metav1.ConditionFalse

	switch status.DataStatus {
	case couchbasev2.EncryptionDataStateEncrypted:
		conditionStatus = metav1.ConditionTrue
	case couchbasev2.EncryptionDataStateUnknown:
		conditionStatus = metav1.ConditionUnknown
	case couchbasev2.EncryptionDataStatePartiallyEncrypted, couchbasev2.EncryptionDataStateUnencrypted:
	}

	return conditionStatus, string(status.DataStatus), strings.Join(detail, ", ")
}

// updateBucketEncryptionConditions sets the Encrypted condition on each
// CouchbaseBucket this cluster selects from statuses, and removes this
// cluster's condition from buckets it no longer has a status for.
func (c *Cluster) updateBucketEncryptionConditions(statuses []couchbasev2.EncryptionDataStatus) {
	byName := make(map[string]couchbasev2.EncryptionDataStatus, len(statuses))
	for _, s := range statuses {
		byName[s.Name] = s
	}

	selector, err := c.cluster.GetBucketObjectSelector()
	if err != nil {
		c.log.Error(err, "Failed to get bucket selector", "cluster", c.namespacedName())
		return
	}

	clusterName := c.cluster.Name

	for _, cached := range c.k8s.CouchbaseBuckets.List() {
		bucket := cached.DeepCopy()

		var changed bool

		status, found := byName[bucket.GetCouchbaseName()]

		switch {
		case found && selector.Matches(bucket.GetName(), labels.Set(bucket.Labels)):
			conditionStatus, reason, detail := encryptedCondition(status)
			changed = couchbasev2.SetClusterCondition(bucket, couchbasev2.ConditionTypeEncrypted, clusterName,
				conditionStatus, reason, detail, bucket.Generation, metav1.Now())
		default:
			changed = couchbasev2.RemoveClusterCondition(bucket, couchbasev2.ConditionTypeEncrypted, clusterName)
		}

		if !changed {
			continue
		}

		if _, err := c.k8s.CouchbaseClient.CouchbaseV2().CouchbaseBuckets(bucket.Namespace).
			UpdateStatus(context.Background(), bucket, metav1.UpdateOptions{}); err != nil {
			// A conflict with another status write is retried next cycle.
			c.log.Info("Failed to update bucket Encrypted condition", "cluster", c.namespacedName(),
				"bucket", bucket.Name, "error", err)
		}
	}
}
