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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSetAndRemoveClusterCondition(t *testing.T) {
	bucket := &CouchbaseBucket{}
	t0 := metav1.NewTime(time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC))
	t1 := metav1.NewTime(t0.Add(time.Minute))

	// Each type and each cluster gets its own entry.
	if !SetUnreconcilable(bucket, "a", metav1.ConditionTrue, "Clash", "detail", 1, t0) {
		t.Fatal("expected Unreconcilable to be added")
	}

	if !SetClusterCondition(bucket, ConditionTypeEncrypted, "a", metav1.ConditionFalse, "Unencrypted", "", 1, t0) {
		t.Fatal("expected Encrypted to be added")
	}

	if !SetClusterCondition(bucket, ConditionTypeEncrypted, "b", metav1.ConditionTrue, "Encrypted", "", 1, t0) {
		t.Fatal("expected a second cluster's Encrypted to be added")
	}

	if got := len(bucket.Status.Conditions); got != 3 {
		t.Fatalf("expected 3 conditions, got %d", got)
	}

	// Writing the same verdict again is not a change.
	if SetClusterCondition(bucket, ConditionTypeEncrypted, "a", metav1.ConditionFalse, "Unencrypted", "", 1, t1) {
		t.Error("expected no change for an identical condition")
	}

	// A new message keeps the transition time; a new status moves it.
	SetClusterCondition(bucket, ConditionTypeEncrypted, "a", metav1.ConditionFalse, "Unencrypted", "x", 1, t1)

	condition, _ := GetClusterCondition(bucket, ConditionTypeEncrypted, "a")
	if !condition.LastTransitionTime.Equal(&t0) {
		t.Errorf("expected transition time kept, got %v", condition.LastTransitionTime)
	}

	SetClusterCondition(bucket, ConditionTypeEncrypted, "a", metav1.ConditionTrue, "Encrypted", "x", 1, t1)

	condition, _ = GetClusterCondition(bucket, ConditionTypeEncrypted, "a")
	if !condition.LastTransitionTime.Equal(&t1) {
		t.Errorf("expected transition time moved, got %v", condition.LastTransitionTime)
	}

	// Removing one cluster's Encrypted leaves everything else.
	if !RemoveClusterCondition(bucket, ConditionTypeEncrypted, "a") {
		t.Fatal("expected Encrypted for cluster a to be removed")
	}

	if RemoveClusterCondition(bucket, ConditionTypeEncrypted, "a") {
		t.Error("expected nothing left to remove")
	}

	if _, found := GetUnreconcilable(bucket, "a"); !found {
		t.Error("expected Unreconcilable for cluster a to be kept")
	}

	if _, found := GetClusterCondition(bucket, ConditionTypeEncrypted, "b"); !found {
		t.Error("expected Encrypted for cluster b to be kept")
	}
}
