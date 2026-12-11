/*
Copyright 2021-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package couchbaseutil

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/couchbase/couchbase-operator/pkg/util/urlencoding"
)

func TestEmbedding(t *testing.T) {
	jsonString := `{
		"name": "John Doe",
		"counters": {
			"likes": 10,
			"dislikes": 5,
			"children": 2,
			"pets": 1
		}
	}`

	type ActivityCounters struct {
		Likes    int `json:"likes"`
		Dislikes int `json:"dislikes"`
	}

	type PersonalCounters struct {
		Children int `json:"children"`
		Pets     int `json:"pets"`
		Women    int `json:"women"`
	}

	type Counters struct {
		ActivityCounters
		PersonalCounters
	}

	type person struct {
		Name     string   `json:"name"`
		Counters Counters `json:"counters"`
	}

	data := []byte(jsonString)
	p := &person{}

	err := json.Unmarshal(data, &p)
	if err != nil {
		t.Errorf("Error while unmarshalling json %s", err)
	}
}

func TestCustomMarshallingOfUserRole(t *testing.T) {
	t.Parallel()

	jsonRole := `{
			"role": "data_reader",
			"bucket_name": "sample",
			"scope_name": "north_america",
			"collection_name": "users",
			"origins": [
			  {
				"type": "user"
			  }
			]
		  }`
	data := []byte(jsonRole)
	role := &UserRole{}

	err := json.Unmarshal(data, &role)
	if err != nil {
		t.Errorf("Error while unmarshalling json %s", err)
	}

	if role.Role != "data_reader" {
		t.Errorf("Role - Expected: %s, Got: %s", "data_reader", role.Role)
	}

	if role.BucketName != "sample" {
		t.Errorf("Bucket - Expected: %s, Got: %s", "sample", role.BucketName)
	}

	if role.ScopeName != "north_america" {
		t.Errorf("Scope - Expected: %s, Got: %s", "north_america", role.ScopeName)
	}

	if role.CollectionName != "users" {
		t.Errorf("Collection Expected: %s, Got: %s", "users", role.CollectionName)
	}
}

func TestCustomMarshallDoesNotFailifMissingFields(t *testing.T) {
	t.Parallel()

	jsonRole := `{
			"role": "data_reader",
			"origins": [
			  {
				"type": "user"
			  }
			]
		  }`
	data := []byte(jsonRole)
	role := &UserRole{}

	err := json.Unmarshal(data, &role)
	if err != nil {
		t.Errorf("Error while unmarshalling json %s", err)
	}

	if role.Role != "data_reader" {
		t.Errorf("Role - Expected: %s, Got: %s", "data_reader", role.Role)
	}
}

func TestCustomMarshallReplacesAsterickWithBlankOnCollection(t *testing.T) {
	t.Parallel()

	jsonRole := `{
			"role": "data_reader",
			"bucket_name": "sample",
			"scope_name": "north_america",
			"collection_name": "*",
			"origins": [
			  {
				"type": "user"
			  }
			]
		  }`
	data := []byte(jsonRole)
	role := &UserRole{}

	err := json.Unmarshal(data, &role)
	if err != nil {
		t.Errorf("Error while unmarshalling json %s", err)
	}

	if role.Role != "data_reader" {
		t.Errorf("Role - Expected: %s, Got: %s", "data_reader", role.Role)
	}

	if role.BucketName != "sample" {
		t.Errorf("Bucket - Expected: %s, Got: %s", "sample", role.BucketName)
	}

	if role.ScopeName != "north_america" {
		t.Errorf("Scope - Expected: %s, Got: %s", "north_america", role.ScopeName)
	}

	if role.CollectionName != "" {
		t.Errorf("Collection Expected: \"\", Got: %s", role.CollectionName)
	}
}

func TestCustomMarshallReplacesAsterickWithBlankOnScope(t *testing.T) {
	t.Parallel()

	jsonRole := `{
			"role": "data_reader",
			"bucket_name": "sample",
			"scope_name": "*",
			"collection_name": "*",
			"origins": [
			  {
				"type": "user"
			  }
			]
		  }`
	data := []byte(jsonRole)
	role := &UserRole{}

	err := json.Unmarshal(data, &role)
	if err != nil {
		t.Errorf("Error while unmarshalling json %s", err)
	}

	if role.Role != "data_reader" {
		t.Errorf("Role - Expected: %s, Got: %s", "data_reader", role.Role)
	}

	if role.BucketName != "sample" {
		t.Errorf("Bucket - Expected: %s, Got: %s", "sample", role.BucketName)
	}

	if role.ScopeName != "" {
		t.Errorf("Scope - Expected: \"\", Got: %s", role.ScopeName)
	}

	if role.CollectionName != "" {
		t.Errorf("Collection Expected: \"\", Got: %s", role.CollectionName)
	}
}

func TestIsBucketRoleReturnsTrueWhenRoleIsScopedToABucketOnly(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "",
		CollectionName: "",
	}

	if !role.IsBucketRole() {
		t.Errorf("Expected: true Got: %t", role.IsBucketRole())
	}
}

func TestIsBucketRoleReturnsFalseWhenRoleIsScopedToAScope(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "",
	}

	if role.IsBucketRole() {
		t.Errorf("Expected: false Got: %t", role.IsBucketRole())
	}
}

func TestIsBucketRoleReturnsFalseWhenRoleIsScopedToACollection(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "users",
	}

	if role.IsBucketRole() {
		t.Errorf("Expected: false Got: %t", role.IsBucketRole())
	}
}

func TestIsBucketRoleReturnsFalseWhenRoleIsNotScopedAtAll(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "",
		ScopeName:      "",
		CollectionName: "",
	}

	if role.IsBucketRole() {
		t.Errorf("Expected: false Got: %t", role.IsBucketRole())
	}
}

func TestIsScopeRoleReturnsTrueWhenRoleIsScopedToABucketOnly(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "",
		CollectionName: "",
	}

	if role.IsScopeRole() {
		t.Errorf("Expected: false Got: %t", role.IsScopeRole())
	}
}

func TestIsScopeRoleReturnsTrueWhenRoleIsScopedToAScope(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "",
	}

	if !role.IsScopeRole() {
		t.Errorf("Expected: true Got: %t", role.IsScopeRole())
	}
}

func TestIsScopeRoleReturnsFalseWhenRoleIsScopedToACollection(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "users",
	}

	if role.IsScopeRole() {
		t.Errorf("Expected: false Got: %t", role.IsScopeRole())
	}
}

func TestIsScopeRoleReturnsFalseWhenRoleIsNotScopedAtAll(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "",
		ScopeName:      "",
		CollectionName: "",
	}

	if role.IsScopeRole() {
		t.Errorf("Expected: false Got: %t", role.IsScopeRole())
	}
}

func TestIsCollectionRoleReturnsTrueWhenRoleIsScopedToABucketOnly(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "",
		CollectionName: "",
	}

	if role.IsCollectionRole() {
		t.Errorf("Expected: false Got: %t", role.IsCollectionRole())
	}
}

func TestIsCollectionRoleReturnsFalseWhenRoleIsScopedToAScope(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "",
	}

	if role.IsCollectionRole() {
		t.Errorf("Expected: false Got: %t", role.IsCollectionRole())
	}
}

func TestIsCollectionRoleReturnsFalseWhenRoleIsScopedToACollection(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "users",
	}

	if !role.IsCollectionRole() {
		t.Errorf("Expected: true Got: %t", role.IsCollectionRole())
	}
}

func TestIsCollectionRoleReturnsFalseWhenRoleIsNotScopedAtAll(t *testing.T) {
	role := &UserRole{
		Role:           "data_reader",
		BucketName:     "",
		ScopeName:      "",
		CollectionName: "",
	}

	if role.IsCollectionRole() {
		t.Errorf("Expected: false Got: %t", role.IsCollectionRole())
	}
}

func TestRoleToStrConvertsNonScopedRoleToCorrectStringRepresentation(t *testing.T) {
	role := UserRole{
		Role:           "data_reader",
		BucketName:     "",
		ScopeName:      "",
		CollectionName: "",
	}

	strRole := RoleToStr(role)

	if strRole != "data_reader" {
		t.Errorf("Expected: %s - Got: %s", "data_reader", strRole)
	}
}

func TestRoleToStrConvertsBucketScopedRoleToCorrectStringRepresentation(t *testing.T) {
	role := UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "",
		CollectionName: "",
	}

	if strRole := RoleToStr(role); strRole != "data_reader[sample]" {
		t.Errorf("Expected: %s - Got: %s", "data_reader[sample]", strRole)
	}
}

func TestRoleToStrConvertsScopeScopedRoleToCorrectStringRepresentation(t *testing.T) {
	role := UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "",
	}

	if strRole := RoleToStr(role); strRole != "data_reader[sample:north_america]" {
		t.Errorf("Expected: %s - Got: %s", "data_reader[sample:north_america]", strRole)
	}
}

func TestRoleToStrConvertsCollectionScopedRoleToCorrectStringRepresentation(t *testing.T) {
	role := UserRole{
		Role:           "data_reader",
		BucketName:     "sample",
		ScopeName:      "north_america",
		CollectionName: "users",
	}

	if strRole := RoleToStr(role); strRole != "data_reader[sample:north_america:users]" {
		t.Errorf("Expected: %s - Got: %s", "data_reader[sample:north_america:users]", strRole)
	}
}

func TestRolesToStrConvertsMultipleRolesCorrectlyAndSortsAccordingly(t *testing.T) {
	roles := []UserRole{
		{
			Role:           "data_writer",
			BucketName:     "sample",
			ScopeName:      "north_america",
			CollectionName: "user",
		},
		{
			Role:           "data_reader",
			BucketName:     "sample",
			ScopeName:      "north_america",
			CollectionName: "user",
		},
		{
			Role:           "bucket_admin",
			BucketName:     "sample",
			ScopeName:      "",
			CollectionName: "",
		},
		{
			Role:           "replication_admin",
			BucketName:     "",
			ScopeName:      "",
			CollectionName: "",
		},
	}

	sortedStrings := RolesToStr(roles)

	if sortedStrings[0] != "bucket_admin[sample]" {
		t.Errorf("Expected: %s - Got: %s", "bucket_admin[sample]", sortedStrings[0])
	}

	if sortedStrings[1] != "data_reader[sample:north_america:user]" {
		t.Errorf("Expected: %s - Got: %s", "data_reader[sample:north_america:user]", sortedStrings[1])
	}

	if sortedStrings[2] != "data_writer[sample:north_america:user]" {
		t.Errorf("Expected: %s - Got: %s", "data_writer[sample:north_america:user]", sortedStrings[2])
	}

	if sortedStrings[3] != "replication_admin" {
		t.Errorf("Expected: %s - Got: %s", "replication_admin", sortedStrings[3])
	}
}

func TestHandleUndefinedInt64(t *testing.T) {
	testcases := []struct {
		value       int64
		expected    string
		shouldExist bool
	}{
		{
			value:       0,
			expected:    "undefined",
			shouldExist: true,
		},
		{
			value:       -1,
			shouldExist: false,
		},
		{
			value:       10000,
			expected:    "10000",
			shouldExist: true,
		},
	}

	for _, testcase := range testcases {
		data := make(map[string]string)
		handleUndefinedInt64(&data, "urlFieldKey", testcase.value)
		testUndefinedMapTestCases(t, data, "urlFieldKey", testcase.expected, testcase.shouldExist)
	}
}

func TestHandleUndefinedInt(t *testing.T) {
	testcases := []struct {
		value       int
		expected    string
		shouldExist bool
	}{
		{
			value:       0,
			expected:    "undefined",
			shouldExist: true,
		},
		{
			value:       -1,
			shouldExist: false,
		},
		{
			value:       10000,
			expected:    "10000",
			shouldExist: true,
		},
	}

	for _, testcase := range testcases {
		data := make(map[string]string)
		handleUndefinedInt(&data, "urlFieldKey", testcase.value)
		testUndefinedMapTestCases(t, data, "urlFieldKey", testcase.expected, testcase.shouldExist)
	}
}

func testUndefinedMapTestCases(t *testing.T, data map[string]string, key, expected string, shouldExist bool) {
	result, exists := data[key]

	if shouldExist {
		if !exists {
			t.Errorf("expected key 'urlFieldKey' to exist in map but it doesn't")
		} else if result != expected {
			t.Errorf("expected %q but got %q", expected, result)
		}
	} else {
		if exists {
			t.Errorf("expected key 'urlFieldKey' to not exist in map, but it exists with value %q", result)
		}
	}
}

func TestSetAutoCompactionUndefinedFieldsForEncoding(t *testing.T) {
	testcases := []struct {
		isOver71 bool
		settings AutoCompactionAutoCompactionSettings
		expected AutoCompactionAutoCompactionSettings
	}{
		{
			isOver71: false,
			settings: AutoCompactionAutoCompactionSettings{},
			expected: AutoCompactionAutoCompactionSettings{
				DatabaseFragmentationThreshold: AutoCompactionDatabaseFragmentationThreshold{
					Percentage: -1,
					Size:       -1,
				},
				ViewFragmentationThreshold: AutoCompactionViewFragmentationThreshold{
					Percentage: -1,
					Size:       -1,
				},
			},
		},
		{
			isOver71: false,
			settings: AutoCompactionAutoCompactionSettings{
				DatabaseFragmentationThreshold: AutoCompactionDatabaseFragmentationThreshold{
					Percentage: 50,
					Size:       104857600,
				},
				ViewFragmentationThreshold: AutoCompactionViewFragmentationThreshold{
					Size: 104857600,
				},
			},
			expected: AutoCompactionAutoCompactionSettings{
				DatabaseFragmentationThreshold: AutoCompactionDatabaseFragmentationThreshold{
					Percentage: 50,
					Size:       104857600,
				},
				ViewFragmentationThreshold: AutoCompactionViewFragmentationThreshold{
					Percentage: -1,
					Size:       104857600,
				},
			},
		},
		{
			isOver71: true,
			// We don't need to set explicitly set anything here as the default values are 0
			settings: AutoCompactionAutoCompactionSettings{},
			expected: AutoCompactionAutoCompactionSettings{},
		},
	}

	for _, testcase := range testcases {
		testcase.settings.SetAutoCompactionUndefinedFieldsForEncoding(testcase.isOver71)

		if !reflect.DeepEqual(testcase.settings, testcase.expected) {
			t.Errorf("expected settings did not match actual settings")
		}
	}
}

func TestEncodeReplication(t *testing.T) {
	disabled := false
	replication := Replication{
		ToCluster:       "targetCluster",
		FromBucket:      "source",
		ToBucket:        "target",
		ReplicationType: ReplicationReplicationTypeContinuous,
		Type:            ReplicationTypeXMEM,
		ConflictLogging: &ConflictLoggingSettings{
			Disabled:   &disabled,
			Bucket:     "test",
			Collection: "test",
			LoggingRules: map[string]*ConflictLoggingLocation{
				"scope1": {
					Bucket:     "bucket1",
					Collection: "s1.c1",
				},
				"scope2": {},
				"scope3": nil,
			},
		},
	}

	encoded, err := urlencoding.Marshal(replication)
	if err != nil {
		t.Errorf("Error encoding ConflictLoggingSettings: %v", err)
	}

	expected := `conflictLogging=%7B%22disabled%22%3Afalse%2C%22bucket%22%3A%22test%22%2C%22collection%22%3A%22test%22%2C%22loggingRules%22%3A%7B%22scope1%22%3A%7B%22bucket%22%3A%22bucket1%22%2C%22collection%22%3A%22s1.c1%22%7D%2C%22scope2%22%3A%7B%7D%2C%22scope3%22%3Anull%7D%7D&fromBucket=source&replicationType=continuous&toBucket=target&toCluster=targetCluster&type=xmem`
	if string(encoded) != expected {
		t.Errorf("Expected: %s - Got: %s", expected, string(encoded))
	}
}

func TestUnmarshalEncryptionKeys(t *testing.T) {
	managedKeyJSONString := `{
        "data": {
            "keys": [
                {
                    "id": "14701477-02e9-4faf-800b-b73f4994c9a3",
                    "active": true,
                    "creationDateTime": "2025-08-21T10:39:32Z",
                    "keyMaterial": "******"
                }
            ],
            "encryptWith": "nodeSecretManager",
            "canBeCached": true,
            "autoRotation": false
        },
        "id": 27,
        "name": "testServerKey",
        "type": "cb-server-managed-aes-key-256",
        "usage": [
            "KEK-encryption",
            "bucket-encryption",
            "config-encryption",
            "log-encryption",
            "audit-encryption"
        ],
        "usedBy": [
            {"usage": "bucket-encryption-beer", "description": "bucket \"beer\""},
            {"usage": "config-encryption", "description": "configuration"}
        ],
        "creationDateTime": "2025-08-21T10:39:32Z"
    }`

	managedKey := EncryptionKeyInfo{}

	err := json.Unmarshal([]byte(managedKeyJSONString), &managedKey)

	if managedKey.ID != 27 {
		t.Errorf("Expected id to be %d but got %d", 27, managedKey.ID)
	}

	if err != nil {
		t.Errorf("Error unmarshalling managed key: %v", err)
	}

	if managedKey.Type != EncryptionKeyTypeCBServerManagedAES256 {
		t.Errorf("Expected type to be %s but got %s", EncryptionKeyTypeCBServerManagedAES256, managedKey.Type)
	}

	if managedKey.AutoGenerated == nil {
		t.Errorf("Expected autoGenerated to be set but it is nil")
	}

	// usage carries the wildcard, usedBy always names buckets individually.
	expectedUsedBy := []EncryptionKeyUsedBy{
		{Usage: "bucket-encryption-beer", Description: `bucket "beer"`},
		{Usage: "config-encryption", Description: "configuration"},
	}

	if !reflect.DeepEqual(managedKey.UsedBy, expectedUsedBy) {
		t.Errorf("Expected usedBy to be %v but got %v", expectedUsedBy, managedKey.UsedBy)
	}

	// usedBy is read-only, so it must never be sent back on create or update.
	encoded, err := json.Marshal(managedKey.EncryptionKey)
	if err != nil {
		t.Errorf("Error marshalling managed key: %v", err)
	}

	if strings.Contains(string(encoded), "usedBy") {
		t.Errorf("Expected marshalled key not to contain usedBy but got %s", string(encoded))
	}

	kmipKeyJSONString := `{
        "data": {
            "port": 1111,
            "host": "bestkmipservert",
            "reqTimeoutMs": 1900,
            "keyPath": "",
            "keyPassphrase": "******",
            "encryptionApproach": "useGet",
            "certPath": "",
            "caSelection": "skipServerCertVerification",
            "encryptWith": "nodeSecretManager",
            "historicalKeys": [],
            "activeKey": {
                "id": "26c1714d-3c4e-4b75-87e5-ab3aa4539e42",
                "kmipId": "12",
                "creationDateTime": "2025-08-21T10:39:01Z"
            },
            "encryptWithKeyId": -1
        },
        "id": 26,
        "name": "testKMIPKey",
        "type": "kmip-aes-key-256",
        "usage": [
            "KEK-encryption",
            "bucket-encryption",
            "config-encryption",
            "log-encryption",
            "audit-encryption"
        ],
        "creationDateTime": "2025-08-21T10:39:01Z"
    }`

	kmipKey := &EncryptionKeyInfo{}
	err = json.Unmarshal([]byte(kmipKeyJSONString), kmipKey)

	if err != nil {
		t.Errorf("Error unmarshalling kmip key: %v", err)
	}

	if kmipKey.Type != EncryptionKeyTypeKMIPAES256 {
		t.Errorf("Expected type to be %s but got %s", EncryptionKeyTypeKMIPAES256, kmipKey.Type)
	}

	if kmipKey.KMIP == nil {
		t.Errorf("Expected kmip to be set but it is nil")
	}

	awsKeyJSONString := `{
        "data": {
            "profile": "",
            "configFile": "",
            "useIMDS": true,
            "region": "us-east-11",
            "keyARN": "arn:aws:kms:us-west-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
            "credentialsFile": "",
            "storedKeyIds": [
                {
                    "id": "83badbec-cc11-4d37-a5fe-c6a9738a62a0",
                    "creationDateTime": "2025-08-21T10:38:15Z"
                }
            ]
        },
        "id": 25,
        "name": "testAWSKey",
        "type": "awskms-symmetric-key",
        "usage": [
            "KEK-encryption",
            "bucket-encryption",
            "config-encryption",
            "log-encryption",
            "audit-encryption"
        ],
        "creationDateTime": "2025-08-21T10:38:15Z"
    }`

	awsKey := &EncryptionKeyInfo{}

	err = json.Unmarshal([]byte(awsKeyJSONString), awsKey)

	if err != nil {
		t.Errorf("Error unmarshalling aws key: %v", err)
	}

	if awsKey.Type != EncryptionKeyTypeAWSKMSSymmetric {
		t.Errorf("Expected type to be %s but got %s", EncryptionKeyTypeAWSKMSSymmetric, awsKey.Type)
	}

	if awsKey.AWS == nil {
		t.Errorf("Expected aws to be set but it is nil")
	}
}

func TestMarshalEncryptionKeys(t *testing.T) {
	managedKey := EncryptionKey{
		Name: "testServerKey",
		Usage: []string{
			"KEK-encryption",
			"bucket-encryption",
			"config-encryption",
			"log-encryption",
			"audit-encryption",
		},
		Type: EncryptionKeyTypeCBServerManagedAES256,
		AutoGenerated: &AutoGeneratedKeyData{
			AutoRotation: false,
			CanBeCached:  true,
			EncryptWith:  EncryptionKeyEncryptWithNodeSecretManager,
		},
	}

	encoded, err := json.Marshal(managedKey)
	if err != nil {
		t.Errorf("Error marshalling managed key: %v", err)
	}

	expected := `{"type":"cb-server-managed-aes-key-256","name":"testServerKey","usage":["KEK-encryption","bucket-encryption","config-encryption","log-encryption","audit-encryption"],"data":{"autoRotation":false,"canBeCached":true,"encryptWith":"nodeSecretManager"}}`
	if string(encoded) != expected {
		t.Errorf("Expected: %s - Got: %s", expected, string(encoded))
	}

	awsKey := EncryptionKey{
		Name: "testAWSKey",
		Usage: []string{
			"KEK-encryption",
			"bucket-encryption",
			"config-encryption",
			"log-encryption",
			"audit-encryption",
		},
		Type: EncryptionKeyTypeAWSKMSSymmetric,
		AWS: &AWSKeyData{
			Profile:         "testProfile",
			ConfigFile:      "testConfigFile",
			CredentialsFile: "testCredentialsFile",
			UseIMDS:         true,
			Region:          "us-east-11",
			KeyARN:          "arn:aws:kms:us-west-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		},
	}

	encoded, err = json.Marshal(awsKey)
	if err != nil {
		t.Errorf("Error marshalling aws key: %v", err)
	}

	expected = `{"type":"awskms-symmetric-key","name":"testAWSKey","usage":["KEK-encryption","bucket-encryption","config-encryption","log-encryption","audit-encryption"],"data":{"keyARN":"arn:aws:kms:us-west-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab","region":"us-east-11","useIMDS":true,"credentialsFile":"testCredentialsFile","configFile":"testConfigFile","profile":"testProfile"}}`
	if string(encoded) != expected {
		t.Errorf("Expected: %s - Got: %s", expected, string(encoded))
	}

	kmipKey := EncryptionKey{
		Name: "testKMIPKey",
		Usage: []string{
			"KEK-encryption",
			"bucket-encryption",
			"config-encryption",
			"log-encryption",
			"audit-encryption",
		},
		Type: EncryptionKeyTypeKMIPAES256,
		KMIP: &KMIPKeyData{
			Host:          "testHost",
			Port:          1111,
			ReqTimeoutMs:  1900,
			KeyPath:       "testKeyPath",
			CertPath:      "testCertPath",
			KeyPassphrase: "testKeyPassphrase",
			ActiveKey: KMIPActiveKey{
				KMIPID: "testKmipId",
			},
		},
	}

	encoded, err = json.Marshal(kmipKey)
	if err != nil {
		t.Errorf("Error marshalling kmip key: %v", err)
	}

	expected = `{"type":"kmip-aes-key-256","name":"testKMIPKey","usage":["KEK-encryption","bucket-encryption","config-encryption","log-encryption","audit-encryption"],"data":{"host":"testHost","port":1111,"reqTimeoutMs":1900,"activeKey":{"kmipId":"testKmipId"},"keyPath":"testKeyPath","certPath":"testCertPath","keyPassphrase":"testKeyPassphrase"}}`
	if string(encoded) != expected {
		t.Errorf("Expected: %s - Got: %s", expected, string(encoded))
	}
}

// TestCanEncryptBucket checks that a key's usage is read as a permit for one named
// bucket, with the wildcard standing in for every bucket.
func TestCanEncryptBucket(t *testing.T) {
	cases := []struct {
		name   string
		usage  []string
		bucket string
		want   bool
	}{
		{name: "no usage", usage: nil, bucket: "beer", want: false},
		{name: "wildcard", usage: []string{"bucket-encryption"}, bucket: "beer", want: true},
		{name: "exact match", usage: []string{"bucket-encryption-beer"}, bucket: "beer", want: true},
		{name: "different bucket", usage: []string{"bucket-encryption-travel"}, bucket: "beer", want: false},
		{name: "prefix is not a match", usage: []string{"bucket-encryption-beersample"}, bucket: "beer", want: false},
		{name: "unrelated usage", usage: []string{"config-encryption"}, bucket: "beer", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := &EncryptionKeyInfo{EncryptionKey: EncryptionKey{Usage: tc.usage}}
			if got := key.CanEncryptBucket(tc.bucket); got != tc.want {
				t.Errorf("CanEncryptBucket(%q) = %v, want %v", tc.bucket, got, tc.want)
			}
		})
	}
}

// TestUsagesToRetain checks which usages have to be kept on an update because the
// server still reports DEKs for them, and would reject the whole update otherwise.
func TestUsagesToRetain(t *testing.T) {
	usedBy := func(usages ...string) []EncryptionKeyUsedBy {
		out := make([]EncryptionKeyUsedBy, 0, len(usages))
		for _, u := range usages {
			out = append(out, EncryptionKeyUsedBy{Usage: u})
		}

		return out
	}

	cases := []struct {
		name      string
		usedBy    []EncryptionKeyUsedBy
		requested []string
		want      []string
	}{
		{
			name:      "nothing in use",
			usedBy:    nil,
			requested: []string{"config-encryption"},
			want:      nil,
		},
		{
			name:      "everything already requested",
			usedBy:    usedBy("config-encryption", "bucket-encryption-beer"),
			requested: []string{"config-encryption", "bucket-encryption-beer"},
			want:      nil,
		},
		{
			name:      "bucket usage being dropped is retained",
			usedBy:    usedBy("bucket-encryption-beer"),
			requested: []string{"config-encryption"},
			want:      []string{"bucket-encryption-beer"},
		},
		{
			name:      "wildcard covers a bucket specific usage",
			usedBy:    usedBy("bucket-encryption-beer", "bucket-encryption-travel"),
			requested: []string{"bucket-encryption"},
			want:      nil,
		},
		{
			name:      "a bucket specific usage does not cover the wildcard",
			usedBy:    usedBy("bucket-encryption"),
			requested: []string{"bucket-encryption-beer"},
			want:      []string{"bucket-encryption"},
		},
		{
			name:      "duplicate KEK entries are collapsed",
			usedBy:    usedBy("KEK-encryption", "KEK-encryption"),
			requested: nil,
			want:      []string{"KEK-encryption"},
		},
		{
			name:      "config, log and audit are retained too",
			usedBy:    usedBy("config-encryption", "log-encryption", "audit-encryption"),
			requested: []string{"bucket-encryption"},
			want:      []string{"config-encryption", "log-encryption", "audit-encryption"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := &EncryptionKeyInfo{UsedBy: tc.usedBy}
			if got := key.UsagesToRetain(tc.requested); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("UsagesToRetain() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestFormEncodeDataServiceRebalanceType checks that the per bucket Data Service rebalance type is
// form encoded for the server.
func TestFormEncodeDataServiceRebalanceType(t *testing.T) {
	testcases := []struct {
		name             string
		rebalanceType    string
		update           bool
		duringMigration  bool
		expectedPresent  bool
		expectedEncoding string
	}{
		{
			name:             "auto is encoded on create",
			rebalanceType:    "auto",
			expectedPresent:  true,
			expectedEncoding: "auto",
		},
		{
			name:             "preferFileBased is encoded on create",
			rebalanceType:    "preferFileBased",
			expectedPresent:  true,
			expectedEncoding: "preferFileBased",
		},
		{
			name:             "preferDcp is encoded on create",
			rebalanceType:    "preferDcp",
			expectedPresent:  true,
			expectedEncoding: "preferDcp",
		},
		{
			name:             "the field is valid on update too, not just create",
			rebalanceType:    "preferDcp",
			update:           true,
			expectedPresent:  true,
			expectedEncoding: "preferDcp",
		},
		{
			name:            "an unset value is omitted entirely",
			rebalanceType:   "",
			expectedPresent: false,
		},
		{
			// A storage migration forces DCP moves regardless of the bucket's preference, and the
			// server only accepts a small whitelist of fields while one is in flight.
			name:            "the field is not sent during a bucket migration",
			rebalanceType:   "preferDcp",
			update:          true,
			duringMigration: true,
			expectedPresent: false,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			bucket := &Bucket{
				BucketName:               "test",
				BucketType:               "couchbase",
				DataServiceRebalanceType: tc.rebalanceType,
			}

			values, err := url.ParseQuery(string(bucket.FormEncode(tc.update, tc.duringMigration)))
			if err != nil {
				t.Fatalf("failed to parse the encoded form: %v", err)
			}

			encoded, present := values["dataServiceRebalanceType"]

			if present != tc.expectedPresent {
				t.Fatalf("expected dataServiceRebalanceType present=%v, got present=%v (form: %v)",
					tc.expectedPresent, present, values)
			}

			if tc.expectedPresent && encoded[0] != tc.expectedEncoding {
				t.Errorf("expected dataServiceRebalanceType=%q, got %q", tc.expectedEncoding, encoded[0])
			}
		})
	}
}

// TestServiceRoleString covers the bracketed form a service role is written in, which has to match
// what the same role is read back as or the reconcile would never settle.
func TestServiceRoleString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		role     ServiceRole
		expected string
	}{
		{
			name:     "credential consumer",
			role:     ServiceRole{Role: RoleCredentialConsumer, CredentialID: "cloud-1"},
			expected: "credential_consumer[cloud-1]",
		},
		{
			name:     "built by the constructor",
			role:     NewCredentialConsumerRole("kms-1"),
			expected: "credential_consumer[kms-1]",
		},
		{
			name:     "role without a credential",
			role:     ServiceRole{Role: "some_other_role"},
			expected: "some_other_role",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := test.role.String(); got != test.expected {
				t.Fatalf("expected %q, got %q", test.expected, got)
			}
		})
	}
}

// TestServiceRolesCredentialIDs covers reducing what the server reports to the set of credentials
// the backup service can resolve, which is the value the reconcile compares against.
func TestServiceRolesCredentialIDs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		roles    ServiceRoles
		expected []string
	}{
		{
			name:     "no roles",
			roles:    ServiceRoles{},
			expected: []string{},
		},
		{
			name: "one credential",
			roles: ServiceRoles{Roles: []ServiceRole{
				{Role: RoleCredentialConsumer, CredentialID: "cloud-1"},
			}},
			expected: []string{"cloud-1"},
		},
		{
			name: "other roles ignored",
			roles: ServiceRoles{Roles: []ServiceRole{
				{Role: "some_other_role"},
				{Role: RoleCredentialConsumer, CredentialID: "cloud-1"},
			}},
			expected: []string{"cloud-1"},
		},
		{
			name: "credential consumer without an id",
			roles: ServiceRoles{Roles: []ServiceRole{
				{Role: RoleCredentialConsumer, CredentialID: ""},
			}},
			expected: []string{},
		},
		{
			name: "several credentials",
			roles: ServiceRoles{Roles: []ServiceRole{
				{Role: RoleCredentialConsumer, CredentialID: "kms-1"},
				{Role: RoleCredentialConsumer, CredentialID: "cloud-1"},
				{Role: RoleCredentialConsumer, CredentialID: "cloud-1"},
			}},
			expected: []string{"cloud-1", "kms-1"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ids := test.roles.CredentialIDs()

			got := make([]string, 0, len(ids))
			for id := range ids {
				got = append(got, id)
			}

			sort.Strings(got)

			if !reflect.DeepEqual(got, test.expected) {
				t.Fatalf("expected %v, got %v", test.expected, got)
			}
		})
	}
}

// TestRemoteClusterClientCertificateRoundTrip pins which credential fields a GET can repopulate:
// goxdcr echoes the client certificate back but never the password or client key.
func TestRemoteClusterClientCertificateRoundTrip(t *testing.T) {
	t.Parallel()

	const (
		clientCert = "-----BEGIN CERTIFICATE-----\nclient\n-----END CERTIFICATE-----\n"
		caCert     = "-----BEGIN CERTIFICATE-----\nca\n-----END CERTIFICATE-----\n"
	)

	// Shaped like the real response: goxdcr omits password and clientKey entirely.
	body, err := json.Marshal(map[string]interface{}{
		"name":              "west-operator-managed",
		"uuid":              "f00d",
		"hostname":          "couchbases://cb-west.example.com",
		"username":          "xdcr_user",
		"deleted":           false,
		"secureType":        "full",
		"certificate":       caCert,
		"clientCertificate": clientCert,
	})
	if err != nil {
		t.Fatal(err)
	}

	remoteCluster := &RemoteCluster{}
	if err := json.Unmarshal(body, remoteCluster); err != nil {
		t.Fatal(err)
	}

	// Returned by the API, so it must survive a read and take part in the comparison.
	if remoteCluster.Certificate != clientCert {
		t.Errorf("clientCertificate: got %q, want %q", remoteCluster.Certificate, clientCert)
	}

	if remoteCluster.CA != caCert {
		t.Errorf("certificate: got %q, want %q", remoteCluster.CA, caCert)
	}

	// Withheld by the API, so these must stay empty for persistence to fill in.
	if remoteCluster.Password != "" {
		t.Errorf("password: got %q, want empty", remoteCluster.Password)
	}

	if remoteCluster.Key != "" {
		t.Errorf("clientKey: got %q, want empty", remoteCluster.Key)
	}

	// Both halves still have to go back out on a write, whatever the read gives us.
	data, err := urlencoding.Marshal(&RemoteCluster{RemoteClusterCredentials: RemoteClusterCredentials{Certificate: clientCert, Key: "key"}})
	if err != nil {
		t.Fatal(err)
	}

	values, err := url.ParseQuery(string(data))
	if err != nil {
		t.Fatal(err)
	}

	if values.Get("clientCertificate") != clientCert {
		t.Errorf("encoded clientCertificate: got %q, want %q", values.Get("clientCertificate"), clientCert)
	}

	if values.Get("clientKey") != "key" {
		t.Errorf("encoded clientKey: got %q, want %q", values.Get("clientKey"), "key")
	}
}

// TestRemoteClusterStage checks staged credentials decode and a stage request encodes them.
func TestRemoteClusterStage(t *testing.T) {
	t.Parallel()

	var r RemoteCluster

	if err := json.Unmarshal([]byte(`{"username":"u1","stage":{"username":"u2","clientCertificate":"cert"}}`), &r); err != nil {
		t.Fatal(err)
	}

	if want := (RemoteClusterCredentials{Username: "u2", Certificate: "cert"}); r.Username != "u1" || r.Stage == nil || *r.Stage != want {
		t.Fatalf("decoded username %q, stage %+v, want u1, %+v", r.Username, r.Stage, want)
	}

	for _, creds := range []RemoteClusterCredentials{{Username: "u", Password: "p"}, {Certificate: "cert", Key: "key"}} {
		body, err := url.ParseQuery(string(StageRemoteClusterCredentials(&RemoteCluster{Name: "west", RemoteClusterCredentials: creds}).Body))
		if err != nil {
			t.Fatal(err)
		}

		want := url.Values{"stage": {"true"}, "username": {creds.Username}, "password": {creds.Password}}
		if creds.Certificate != "" {
			want["clientCertificate"], want["clientKey"] = []string{creds.Certificate}, []string{creds.Key}
		}

		if !reflect.DeepEqual(body, want) {
			t.Errorf("stage body: got %v, want %v", body, want)
		}
	}
}

// TestMemcachedGlobalsUnlimitedNodeCapacity checks that we can read the value the server
// uses for an unlimited node capacity, and send the same value back.
func TestMemcachedGlobalsUnlimitedNodeCapacity(t *testing.T) {
	unlimited := uint64(math.MaxUint64)
	response := fmt.Sprintf(`{"node_capacity":%d}`, unlimited)
	expected := fmt.Sprintf("node_capacity=%d", unlimited)

	settings := MemcachedGlobals{}
	if err := json.Unmarshal([]byte(response), &settings); err != nil {
		t.Fatalf("failed to read node_capacity: %v", err)
	}

	data, err := urlencoding.Marshal(settings)
	if err != nil {
		t.Fatalf("failed to encode node_capacity: %v", err)
	}

	if string(data) != expected {
		t.Errorf("expected %s, got %s", expected, data)
	}
}

// TestVaultEncryptionKeyJSON checks that a Vault key is sent to the server in
// its own format, and that reading it back gives the same settings once the
// hidden passphrase is copied over, so a settled key is not updated again.
func TestVaultEncryptionKeyJSON(t *testing.T) {
	requested := EncryptionKey{
		Name:  "mykey",
		Usage: []string{"config-encryption"},
		Type:  EncryptionKeyTypeHashiCorpVault,
		Vault: &VaultKeyData{
			VaultURL:      "https://vault:8200",
			KeyName:       "mykey",
			MountPath:     "/transit",
			ReqTimeoutMs:  30000,
			CASelection:   CASelectionBoth,
			KeyPath:       "/keys/key.pem",
			CertPath:      "/keys/cert.pem",
			KeyPassphrase: "secret",
		},
	}

	encoded, err := json.Marshal(requested)
	if err != nil {
		t.Fatalf("Error marshalling vault key: %v", err)
	}

	expected := `{"type":"hashikms-key","name":"mykey","usage":["config-encryption"],"data":{"vaultURL":"https://vault:8200","keyName":"mykey","mountPath":"/transit","reqTimeoutMs":30000,"caSelection":"useSysAndCbCa","keyPath":"/keys/key.pem","certPath":"/keys/cert.pem","keyPassphrase":"secret"}}`
	if string(encoded) != expected {
		t.Errorf("Expected: %s - Got: %s", expected, string(encoded))
	}

	// What the server gives back for that key. The server hides the passphrase
	// and adds a few fields of its own.
	response := `{"data":{"keyName":"mykey","reqTimeoutMs":30000,"keyPath":"/keys/key.pem","keyPassphrase":"******","certPath":"/keys/cert.pem","caSelection":"useSysAndCbCa","vaultURL":"https://vault:8200","mountPath":"/transit","encryptWith":"nodeSecretManager","storedKeyIds":[{"id":"key1","creationDateTime":"2026-12-07T00:00:00Z"}]},"id":0,"name":"mykey","type":"hashikms-key","usage":["config-encryption"],"creationDateTime":"2026-12-07T00:00:00Z"}`

	var actual EncryptionKeyInfo
	if err := json.Unmarshal([]byte(response), &actual); err != nil {
		t.Fatalf("Error unmarshalling vault key: %v", err)
	}

	if actual.Vault == nil {
		t.Fatalf("Expected vault settings to be set but they are nil")
	}

	if actual.Vault.KeyPassphrase != "******" {
		t.Errorf("Expected the hidden passphrase, got %s", actual.Vault.KeyPassphrase)
	}

	requested.CopyWriteOnlyFields(&actual.EncryptionKey)

	if !reflect.DeepEqual(requested, actual.EncryptionKey) {
		t.Errorf("Expected the key read back to match the request\nrequested: %+v\nactual:    %+v", *requested.Vault, *actual.Vault)
	}
}

// TestGCPEncryptionKeyJSON checks a Google Cloud key is sent in the server's
// format, and that what the server sends back matches what we sent, so the
// key is not updated again and again.
func TestGCPEncryptionKeyJSON(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		sent     string
		returned string
	}{
		{
			name:     "key file",
			file:     "/keys/gcp.json",
			sent:     `{"type":"gcpkms-symmetric-key","name":"gcp","usage":["config-encryption"],"data":{"keyResourceId":"projects/test/locations/global/keyRings/ring/cryptoKeys/key","credentialsFile":"/keys/gcp.json","reqTimeoutMs":30000}}`,
			returned: `{"data":{"reqTimeoutMs":30000,"credentialsFile":"/keys/gcp.json","keyResourceId":"projects/test/locations/global/keyRings/ring/cryptoKeys/key","storedKeyIds":[{"id":"key1","creationDateTime":"2026-12-09T00:00:00Z"}]},"id":0,"name":"gcp","type":"gcpkms-symmetric-key","usage":["config-encryption"],"creationDateTime":"2026-12-09T00:00:00Z"}`,
		},
		{
			// With Workload Identity we send no file, and the server sends back an empty one.
			name:     "workload identity",
			sent:     `{"type":"gcpkms-symmetric-key","name":"gcp","usage":["config-encryption"],"data":{"keyResourceId":"projects/test/locations/global/keyRings/ring/cryptoKeys/key","reqTimeoutMs":30000}}`,
			returned: `{"data":{"reqTimeoutMs":30000,"credentialsFile":"","keyResourceId":"projects/test/locations/global/keyRings/ring/cryptoKeys/key","storedKeyIds":[{"id":"key1","creationDateTime":"2026-12-09T00:00:00Z"}]},"id":0,"name":"gcp","type":"gcpkms-symmetric-key","usage":["config-encryption"],"creationDateTime":"2026-12-09T00:00:00Z"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := EncryptionKey{
				Name:  "gcp",
				Usage: []string{"config-encryption"},
				Type:  EncryptionKeyTypeGCPKMS,
				GCP: &GCPKeyData{
					KeyResourceID:   "projects/test/locations/global/keyRings/ring/cryptoKeys/key",
					CredentialsFile: tc.file,
					ReqTimeoutMs:    30000,
				},
			}

			sent, err := json.Marshal(key)
			if err != nil {
				t.Fatalf("Error marshalling gcp key: %v", err)
			}

			if string(sent) != tc.sent {
				t.Errorf("Expected: %s - Got: %s", tc.sent, string(sent))
			}

			var returned EncryptionKeyInfo
			if err := json.Unmarshal([]byte(tc.returned), &returned); err != nil {
				t.Fatalf("Error unmarshalling gcp key: %v", err)
			}

			if !reflect.DeepEqual(key, returned.EncryptionKey) {
				t.Errorf("Expected the key read back to match what we sent\nsent:     %+v\nreturned: %+v", *key.GCP, *returned.GCP)
			}
		})
	}
}

// TestAzureEncryptionKeyJSON checks an Azure key is sent in the server's format,
// and that what the server sends back matches what we sent, so the key is not
// updated again and again.
func TestAzureEncryptionKeyJSON(t *testing.T) {
	cases := []struct {
		name     string
		chain    string
		sent     string
		returned string
	}{
		{
			name:     "chosen logins",
			chain:    "workloadIdentity,managedIdentity",
			sent:     `{"type":"azurekms-key","name":"azure","usage":["config-encryption"],"data":{"keyURL":"https://test.vault.azure.net/keys/key","encryptionAlgorithm":"RSAOAEP256","credentialsChain":"workloadIdentity,managedIdentity","reqTimeoutMs":30000}}`,
			returned: `{"data":{"reqTimeoutMs":30000,"keyURL":"https://test.vault.azure.net/keys/key","encryptionAlgorithm":"RSAOAEP256","credentialsChain":"workloadIdentity,managedIdentity","storedKeyIds":[{"id":"key1","creationDateTime":"2026-12-10T00:00:00Z"}]},"id":0,"name":"azure","type":"azurekms-key","usage":["config-encryption"],"creationDateTime":"2026-12-10T00:00:00Z"}`,
		},
		{
			name:     "default logins",
			chain:    "defaultCredentialsChain",
			sent:     `{"type":"azurekms-key","name":"azure","usage":["config-encryption"],"data":{"keyURL":"https://test.vault.azure.net/keys/key","encryptionAlgorithm":"RSAOAEP256","credentialsChain":"defaultCredentialsChain","reqTimeoutMs":30000}}`,
			returned: `{"data":{"reqTimeoutMs":30000,"keyURL":"https://test.vault.azure.net/keys/key","encryptionAlgorithm":"RSAOAEP256","credentialsChain":"defaultCredentialsChain","storedKeyIds":[{"id":"key1","creationDateTime":"2026-12-10T00:00:00Z"}]},"id":0,"name":"azure","type":"azurekms-key","usage":["config-encryption"],"creationDateTime":"2026-12-10T00:00:00Z"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := EncryptionKey{
				Name:  "azure",
				Usage: []string{"config-encryption"},
				Type:  EncryptionKeyTypeAzureKMS,
				Azure: &AzureKeyData{
					KeyURL:              "https://test.vault.azure.net/keys/key",
					EncryptionAlgorithm: "RSAOAEP256",
					CredentialsChain:    tc.chain,
					ReqTimeoutMs:        30000,
				},
			}

			sent, err := json.Marshal(key)
			if err != nil {
				t.Fatalf("Error marshalling azure key: %v", err)
			}

			if string(sent) != tc.sent {
				t.Errorf("Expected: %s - Got: %s", tc.sent, string(sent))
			}

			var returned EncryptionKeyInfo
			if err := json.Unmarshal([]byte(tc.returned), &returned); err != nil {
				t.Fatalf("Error unmarshalling azure key: %v", err)
			}

			if !reflect.DeepEqual(key, returned.EncryptionKey) {
				t.Errorf("Expected the key read back to match what we sent\nsent:     %+v\nreturned: %+v", *key.Azure, *returned.Azure)
			}
		})
	}
}
