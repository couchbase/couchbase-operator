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
	"encoding/json"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Responses shaped as ns_server formats them (menelaus_web_encr_at_rest.erl
// format_encr_at_rest_info, menelaus_web_secrets.erl format_test_results).
func TestDecodeEncryptionStatusResponses(t *testing.T) {
	settingsBody := `{
		"config": {"encryptionMethod": "nodeSecretManager", "encryptionKeyId": -1,
			"dekLifetime": 31536000, "dekRotationInterval": 2592000,
			"info": {"dataStatus": "encrypted", "dekNumber": 2,
				"oldestDekCreationDatetime": "2026-11-20T10:00:00+05:30", "issues": []},
			"warnings": ["master password not configured"]},
		"log": {"encryptionMethod": "disabled",
			"info": {"dataStatus": "unencrypted", "issues": ["keys read failed"]}}
	}`

	settings := couchbaseutil.AllEncryptionAtRestStatus{}
	require.NoError(t, json.Unmarshal([]byte(settingsBody), &settings))

	config := settings["config"]
	require.NotNil(t, config.Info)
	assert.Equal(t, "encrypted", config.Info.DataStatus)
	assert.Equal(t, 2, *config.Info.DEKNumber)
	assert.Equal(t, []string{"master password not configured"}, config.Warnings)
	assert.Nil(t, settings["log"].Info.DEKNumber)
	assert.Equal(t, []string{"keys read failed"}, settings["log"].Info.Issues)

	bucketsBody := `[{"name": "default", "bucketType": "membase",
		"encryptionAtRestInfo": {"dataStatus": "partiallyEncrypted", "dekNumber": 1}},
		{"name": "old"}]`

	buckets := couchbaseutil.BucketEncryptionStatusList{}
	require.NoError(t, json.Unmarshal([]byte(bucketsBody), &buckets))
	require.Len(t, buckets, 2)
	assert.Equal(t, "partiallyEncrypted", buckets[0].EncryptionAtRestInfo.DataStatus)
	assert.Nil(t, buckets[1].EncryptionAtRestInfo)

	keyBody := `{"id": 3, "name": "kms", "type": "awskms-symmetric-key", "usage": ["config-encryption"],
		"data": {"keyARN": "arn:aws:kms:us-east-1:1:key/x", "region": "us-east-1", "useIMDS": false},
		"testResults": {"status": "error", "description": "Access denied",
			"errorNodes": ["cb-0000.cb.default.svc"], "successNodes": [], "missingNodes": []},
		"warnings": ["node to node encryption is disabled"]}`

	key := couchbaseutil.EncryptionKeyInfo{}
	require.NoError(t, json.Unmarshal([]byte(keyBody), &key))
	require.NotNil(t, key.TestResults)
	assert.Equal(t, couchbaseutil.EncryptionKeyTestResultError, key.TestResults.Status)
	assert.Equal(t, []string{"cb-0000.cb.default.svc"}, key.TestResults.ErrorNodes)
	assert.Equal(t, []string{"node to node encryption is disabled"}, key.Warnings)
}

func TestEncryptionDataStatus(t *testing.T) {
	two := 2

	status := encryptionDataStatus("default", &couchbaseutil.EncryptionAtRestInfo{
		DataStatus:                couchbaseutil.EncryptionDataStatusPartiallyEncrypted,
		DEKNumber:                 &two,
		OldestDEKCreationDatetime: "2026-11-20T10:00:00+05:30",
		Issues:                    []string{"keys update pending"},
	})

	assert.Equal(t, "default", status.Name)
	assert.Equal(t, couchbasev2.EncryptionDataStatePartiallyEncrypted, status.DataStatus)
	assert.Equal(t, 2, *status.DataKeys)
	require.NotNil(t, status.OldestDataKeyCreated)
	assert.True(t, status.OldestDataKeyCreated.Time.Equal(time.Date(2026, 11, 20, 4, 30, 0, 0, time.UTC)))
	assert.Equal(t, []string{"keys update pending"}, status.Issues)

	// No keys yet: nothing to parse, and an unknown state is not guessed at.
	status = encryptionDataStatus("default", &couchbaseutil.EncryptionAtRestInfo{DataStatus: "unknown"})
	assert.Equal(t, couchbasev2.EncryptionDataStateUnknown, status.DataStatus)
	assert.Nil(t, status.OldestDataKeyCreated)
}

func TestEncryptedCondition(t *testing.T) {
	one := 1
	created := metav1.NewTime(time.Date(2026, 11, 20, 4, 30, 0, 0, time.UTC))

	testcases := []struct {
		name   string
		status couchbasev2.EncryptionDataStatus
		want   metav1.ConditionStatus
		detail string
	}{
		{
			name: "encrypted",
			status: couchbasev2.EncryptionDataStatus{
				DataStatus: couchbasev2.EncryptionDataStateEncrypted, DataKeys: &one, OldestDataKeyCreated: &created,
			},
			want:   metav1.ConditionTrue,
			detail: "1 data keys in use, oldest created 2026-11-20T04:30:00Z",
		},
		{
			name: "partially encrypted with issues",
			status: couchbasev2.EncryptionDataStatus{
				DataStatus: couchbasev2.EncryptionDataStatePartiallyEncrypted, Issues: []string{"keys read failed"},
			},
			want:   metav1.ConditionFalse,
			detail: "issues: keys read failed",
		},
		{
			name:   "unencrypted",
			status: couchbasev2.EncryptionDataStatus{DataStatus: couchbasev2.EncryptionDataStateUnencrypted},
			want:   metav1.ConditionFalse,
		},
		{
			name:   "unknown",
			status: couchbasev2.EncryptionDataStatus{DataStatus: couchbasev2.EncryptionDataStateUnknown},
			want:   metav1.ConditionUnknown,
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			status, reason, detail := encryptedCondition(testcase.status)

			assert.Equal(t, testcase.want, status)
			assert.Equal(t, string(testcase.status.DataStatus), reason)
			assert.Equal(t, testcase.detail, detail)
		})
	}
}

func TestEncryptionKeyWarnings(t *testing.T) {
	keys := couchbaseutil.EncryptionKeyList{
		{EncryptionKey: couchbaseutil.EncryptionKey{Name: "ok"}, Warnings: []string{"master password not configured"},
			TestResults: &couchbaseutil.EncryptionKeyTestResults{Status: "ok", Description: "Test passed"}},
		{EncryptionKey: couchbaseutil.EncryptionKey{Name: "broken"},
			TestResults: &couchbaseutil.EncryptionKeyTestResults{Status: "error", Description: "Access denied"}},
		{EncryptionKey: couchbaseutil.EncryptionKey{Name: "pending"},
			TestResults: &couchbaseutil.EncryptionKeyTestResults{Status: "unknown"}},
	}

	assert.Equal(t, []encryptionWarning{
		{subject: "encryption key `ok`", message: "master password not configured"},
		{subject: "encryption key `broken`", message: "Access denied"},
	}, encryptionKeyWarnings(keys))
}
