/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package validationrunner

import (
	"slices"
	"testing"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/cluster"
	validationv2 "github.com/couchbase/couchbase-operator/pkg/validator/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// allocation is a terser spelling of cluster.BucketMemoryAllocation for the table
// below. A bucket with allocated == 0 has not been created yet.
func allocation(name string, requested, allocated int64) cluster.BucketMemoryAllocation {
	return cluster.BucketMemoryAllocation{
		BucketName:  name,
		RequestedMB: requested,
		AllocatedMB: allocated,
		Exists:      allocated > 0,
	}
}

// heldNames pulls the bucket names out of a verdict so the tests can compare
// against something readable.
func heldNames(held []validationv2.UnreconcilableBucket) []string {
	names := make([]string, 0, len(held))

	for _, bucket := range held {
		names = append(names, bucket.BucketName)
	}

	return names
}

func TestBucketsOverMemoryQuota(t *testing.T) {
	testcases := []struct {
		name        string
		quotaMB     int64
		allocations []cluster.BucketMemoryAllocation
		held        []string
	}{
		{
			name:        "everything fits, nothing is held",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 512, 0), allocation("b", 512, 0)},
		},
		{
			name:        "the bucket that does not fit is held, the one that does is not",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 600, 0), allocation("b", 600, 0)},
			held:        []string{"b"},
		},
		{
			name:        "holds are handed out in name order, whatever order they arrive in",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("z", 600, 0), allocation("a", 600, 0)},
			held:        []string{"z"},
		},
		{
			name:        "buckets already on the cluster are never held",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 900, 900), allocation("b", 900, 900)},
		},
		{
			name:        "a resize that does not fit is held while the live allocation stays",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 900, 500), allocation("b", 400, 400)},
			held:        []string{"a"},
		},
		{
			name:        "a resize that fits in the headroom goes through",
			quotaMB:     1024,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 600, 500), allocation("b", 400, 400)},
		},
		{
			name:        "shrinking is always allowed, even from over quota",
			quotaMB:     512,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 200, 900)},
		},
		{
			name:        "with the quota already oversubscribed, no increase gets through",
			quotaMB:     512,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 900, 900), allocation("b", 100, 0)},
			held:        []string{"b"},
		},
		{
			name:        "a single bucket larger than the whole quota is held",
			quotaMB:     512,
			allocations: []cluster.BucketMemoryAllocation{allocation("a", 1024, 0)},
			held:        []string{"a"},
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			got := heldNames(bucketsOverMemoryQuota(testcase.allocations, testcase.quotaMB))

			want := testcase.held
			if want == nil {
				want = []string{}
			}

			if !slices.Equal(got, want) {
				t.Errorf("held = %v, want %v", got, want)
			}
		})
	}
}

// reservation builds a cluster.BucketThrottleReservation for the table below.
func reservation(name string, requested, reserved int64, exists bool) cluster.BucketThrottleReservation {
	return cluster.BucketThrottleReservation{
		BucketName:     name,
		RequestedUnits: requested,
		ReservedUnits:  reserved,
		Exists:         exists,
	}
}

func TestBucketsOverThrottleCapacity(t *testing.T) {
	testcases := []struct {
		name         string
		nodeCapacity int64
		reservations []cluster.BucketThrottleReservation
		held         []string
	}{
		{
			name:         "everything fits, nothing is held",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 1000, 0, false), reservation("b", 1000, 0, false)},
		},
		{
			name:         "a raise that does not fit is held",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("b1", 2500, 500, true), reservation("b2", 0, 0, true)},
			held:         []string{"b1"},
		},
		{
			name:         "the first raise that fits goes through, the next one is held",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 1500, 0, true), reservation("b", 1500, 0, true)},
			held:         []string{"b"},
		},
		{
			name:         "holds go in name order, whatever order they come in",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("z", 1500, 0, true), reservation("a", 1500, 0, true)},
			held:         []string{"z"},
		},
		{
			name:         "lowering is always allowed, even when over capacity",
			nodeCapacity: 2000,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 1000, 2500, true)},
		},
		{
			name:         "a new bucket that reserves 0 is never held, even when full",
			nodeCapacity: 2000,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 2500, 2500, true), reservation("b", 0, 0, false)},
		},
		{
			name:         "a new bucket that wants more than is free is held",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 2000, 2000, true), reservation("b", 500, 0, false)},
			held:         []string{"b"},
		},
		{
			name:         "one bucket bigger than the whole capacity is held",
			nodeCapacity: 2200,
			reservations: []cluster.BucketThrottleReservation{reservation("a", 3000, 0, false)},
			held:         []string{"a"},
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			got := heldNames(bucketsOverThrottleCapacity(testcase.reservations, testcase.nodeCapacity))

			want := testcase.held
			if want == nil {
				want = []string{}
			}

			if !slices.Equal(got, want) {
				t.Errorf("held = %v, want %v", got, want)
			}
		})
	}
}

// TestSelectedBy checks that a cluster only validates the buckets it reconciles. Buckets are
// listed namespace wide, and judging another cluster's bucket against this one reports errors for
// a resource it never touches, for instance a field this cluster's server version cannot use.
func TestSelectedBy(t *testing.T) {
	bucket := func(name string, labels map[string]string) *couchbasev2.CouchbaseBucket {
		return &couchbasev2.CouchbaseBucket{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	}

	buckets := []*couchbasev2.CouchbaseBucket{
		bucket("cb80-bench", map[string]string{"bench": "cb80"}),
		bucket("cb85-bench", map[string]string{"bench": "cb85"}),
		bucket("no-labels", nil),
	}

	testcases := []struct {
		name     string
		selector *couchbasev2.ObjectSelector
		selected []string
	}{
		{
			name:     "no selector picks every bucket",
			selected: []string{"cb80-bench", "cb85-bench", "no-labels"},
		},
		{
			name:     "a label selector picks only the matching buckets",
			selector: &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"bench": "cb80"}},
			selected: []string{"cb80-bench"},
		},
		{
			name:     "a name selector picks by name",
			selector: &couchbasev2.ObjectSelector{MatchNames: []string{"no-labels"}},
			selected: []string{"no-labels"},
		},
		{
			name: "labels and names are a union",
			selector: &couchbasev2.ObjectSelector{
				MatchLabels: map[string]string{"bench": "cb85"},
				MatchNames:  []string{"no-labels"},
			},
			selected: []string{"cb85-bench", "no-labels"},
		},
		{
			name:     "a selector nothing matches picks nothing",
			selector: &couchbasev2.ObjectSelector{MatchLabels: map[string]string{"bench": "none"}},
			selected: []string{},
		},
	}

	for _, testcase := range testcases {
		t.Run(testcase.name, func(t *testing.T) {
			selector, err := testcase.selector.AsMatcher()
			if err != nil {
				t.Fatalf("unexpected selector error: %v", err)
			}

			got := []string{}

			for _, selected := range selectedBy(selector, buckets) {
				got = append(got, selected.Name)
			}

			if !slices.Equal(got, testcase.selected) {
				t.Errorf("selected = %v, want %v", got, testcase.selected)
			}
		})
	}
}
