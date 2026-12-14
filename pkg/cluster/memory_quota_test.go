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

	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
)

func TestDataQuotaCutNeedsBucketShrink(t *testing.T) {
	t.Parallel()

	testcases := []struct {
		name                              string
		current, requested, bucketQuotaMB int64
		expected                          bool
	}{
		{name: "cut below current bucket total waits", current: 4096, requested: 1024, bucketQuotaMB: 3072, expected: true},
		{name: "cut that buckets already fit is applied", current: 4096, requested: 3072, bucketQuotaMB: 3072},
		{name: "raise is applied", current: 1024, requested: 4096, bucketQuotaMB: 3072},
		{name: "no change", current: 4096, requested: 4096, bucketQuotaMB: 4096},
		{name: "no buckets", current: 4096, requested: 256},
	}

	for _, testcase := range testcases {
		if got := dataQuotaCutNeedsBucketShrink(testcase.current, testcase.requested, testcase.bucketQuotaMB); got != testcase.expected {
			t.Errorf("%s: expected %v, got %v", testcase.name, testcase.expected, got)
		}
	}
}

// TestClusterInfoBucketQuota checks the per node bucket quota total is read from /pools/default.
func TestClusterInfoBucketQuota(t *testing.T) {
	t.Parallel()

	body := `{"memoryQuota": 4096, "storageTotals": {"ram": {"quotaUsedPerNode": 3221225472, "quotaTotalPerNode": 4294967296}}}`

	info := &couchbaseutil.ClusterInfo{}
	if err := json.Unmarshal([]byte(body), info); err != nil {
		t.Fatal(err)
	}

	if got := info.StorageTotals.RAM.QuotaUsedPerNode >> 20; got != 3072 {
		t.Errorf("expected 3072MB of bucket quota, got %d", got)
	}
}
