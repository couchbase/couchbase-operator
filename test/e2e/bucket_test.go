/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package e2e

import (
	"fmt"
	"testing"
	"time"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	pkgconstants "github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/eventschema"
	"github.com/couchbase/couchbase-operator/pkg/util/jsonpatch"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"
	"github.com/couchbase/couchbase-operator/test/e2e/constants"
	"github.com/couchbase/couchbase-operator/test/e2e/e2espec"
	"github.com/couchbase/couchbase-operator/test/e2e/e2eutil"
	"github.com/couchbase/couchbase-operator/test/e2e/e2eutil/cloud"
	"github.com/couchbase/couchbase-operator/test/e2e/framework"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestBucketHistoryRetentionDefaultValues tests the default history retention settings for buckets.
func TestBucketHistoryRetentionRetentionSettingsInCRD(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.2.0")

	// Static configuration
	clusterSize := 1

	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bucket-no-annotations",
		},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:        e2espec.NewResourceQuantityMi(1024),
			Replicas:           1,
			IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
			EvictionPolicy:     couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
			ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionSequenceNumber,
			EnableFlush:        true,
			EnableIndexReplica: false,
			CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
			StorageBackend:     couchbasev2.CouchbaseStorageBackendMagma,
			HistoryRetentionSettings: &couchbasev2.HistoryRetentionSettings{
				Seconds:           uint64(10),
				Bytes:             uint64(2147483648),
				CollectionDefault: &[]bool{false}[0],
			},
		},
	}

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(2048)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustNewBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	// check if mutation setting exists.
	e2eutil.MustVerifyBucketHistoryRetentionSettings(t, kubernetes, cluster, bucket.Name, 10, uint64(2147483648), false, 2*time.Minute)

	// validate whether magma block size settings are default as no related annotations where passed
	e2eutil.MustVerifyMagmaBucketBlockSizeSettings(t, kubernetes, cluster, bucket.Name, 4096, 4096, 2*time.Minute)
	// clean up.
	e2eutil.MustDeleteBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, bucket.Name, 2*time.Minute)

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	// Check events to verify no unnecessary events are emitted.
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated},
		eventschema.Optional{
			Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketEdited},
		},
		eventschema.Event{Reason: k8sutil.EventReasonBucketDeleted},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

/*
TestBucketHistoryRetentionWithAnnotations tests history retention server functionality in 7.2 and above.
Checks that setting the annotation results in the correct changes in Server.
*/
func TestBucketHistoryRetentionWithAnnotations(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.2.0")

	// Static configuration
	clusterSize := 1
	names := []string{
		"bucket1",
		"bucket2",
	}

	expected := []bool{
		false,
		true,
	}
	buckets := []metav1.Object{
		&couchbasev2.CouchbaseBucket{
			ObjectMeta: metav1.ObjectMeta{
				Name: names[0],
				Annotations: map[string]string{
					"cao.couchbase.com/historyRetention.seconds":                  "100",
					"cao.couchbase.com/historyRetention.bytes":                    "2147483648",
					"cao.couchbase.com/historyRetention.collectionHistoryDefault": "false",
					"cao.couchbase.com/magmaSeqTreeDataBlockSize":                 "5555",
					"cao.couchbase.com/magmaKeyTreeDataBlockSize":                 "6666",
				},
			},
			Spec: couchbasev2.CouchbaseBucketSpec{
				MemoryQuota:        e2espec.NewResourceQuantityMi(1024),
				Replicas:           1,
				IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
				EvictionPolicy:     couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
				ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionSequenceNumber,
				EnableFlush:        true,
				EnableIndexReplica: false,
				CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
				StorageBackend:     couchbasev2.CouchbaseStorageBackendMagma,
			},
		},
		&couchbasev2.CouchbaseBucket{
			ObjectMeta: metav1.ObjectMeta{
				Name: names[1],
				Annotations: map[string]string{
					"cao.couchbase.com/historyRetention.seconds":                  "100",
					"cao.couchbase.com/historyRetention.bytes":                    "2147483648",
					"cao.couchbase.com/historyRetention.collectionHistoryDefault": "true",
					"cao.couchbase.com/magmaSeqTreeDataBlockSize":                 "5555",
					"cao.couchbase.com/magmaKeyTreeDataBlockSize":                 "6666",
				},
			},
			Spec: couchbasev2.CouchbaseBucketSpec{
				MemoryQuota:        e2espec.NewResourceQuantityMi(1024),
				Replicas:           1,
				IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
				EvictionPolicy:     couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
				ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionSequenceNumber,
				EnableFlush:        true,
				EnableIndexReplica: false,
				CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
				StorageBackend:     couchbasev2.CouchbaseStorageBackendMagma,
			},
		},
	}

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(2048)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	for _, bucket := range buckets {
		e2eutil.MustNewBucket(t, kubernetes, bucket)
		e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
		e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
	}

	// check if mutation setting exists.
	for i := 1; i < len(buckets); i++ {
		e2eutil.MustVerifyBucketHistoryRetentionSettings(t, kubernetes, cluster, buckets[i].GetName(), 100, 2147483648, expected[i], 2*time.Minute)
		e2eutil.MustVerifyMagmaBucketBlockSizeSettings(t, kubernetes, cluster, buckets[i].GetName(), 5555, 6666, 2*time.Minute)
	}

	// clean up.
	for _, bucket := range buckets {
		e2eutil.MustDeleteBucket(t, kubernetes, bucket)
	}

	for _, name := range names {
		e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, name, 2*time.Minute)
	}

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
}

func TestBucketAddRemoveBasic(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration
	clusterSize := 3
	names := []string{
		"bucket1",
		"bucket2",
		"bucket3",
		"bucket4",
	}

	buckets := []metav1.Object{
		&couchbasev2.CouchbaseBucket{
			ObjectMeta: metav1.ObjectMeta{
				Name: names[0],
			},
			Spec: couchbasev2.CouchbaseBucketSpec{
				MemoryQuota:        e2espec.NewResourceQuantityMi(256),
				Replicas:           1,
				IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
				EvictionPolicy:     couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
				ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionSequenceNumber,
				EnableFlush:        true,
				EnableIndexReplica: false,
				CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
			},
		},
		&couchbasev2.CouchbaseEphemeralBucket{
			ObjectMeta: metav1.ObjectMeta{
				Name: names[2],
			},
			Spec: couchbasev2.CouchbaseEphemeralBucketSpec{
				MemoryQuota:        e2espec.NewResourceQuantityMi(101),
				Replicas:           1,
				IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
				EvictionPolicy:     couchbasev2.CouchbaseEphemeralBucketEvictionPolicyNoEviction,
				ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionTimestamp,
				EnableFlush:        true,
				CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
			},
		},
	}

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)

	if memcachedBucketSupported, err := couchbaseutil.VersionBefore(cbVersion, "8.0.0"); err != nil {
		e2eutil.Die(t, err)
	} else if memcachedBucketSupported {
		buckets = append(buckets,
			&couchbasev2.CouchbaseMemcachedBucket{
				ObjectMeta: metav1.ObjectMeta{
					Name: names[1],
				},
				Spec: couchbasev2.CouchbaseMemcachedBucketSpec{
					MemoryQuota: e2espec.NewResourceQuantityMi(256),
					EnableFlush: false,
				},
			})
	}

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(2048)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	for _, bucket := range buckets {
		e2eutil.MustNewBucket(t, kubernetes, bucket)
		e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
		e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
	}

	for _, bucket := range buckets {
		e2eutil.MustDeleteBucket(t, kubernetes, bucket)
	}

	for _, name := range names {
		e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, name, 2*time.Minute)
	}

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	// Check the events match what we expect:
	// * Cluster created
	// * Buckets added seqentially
	// * Buckets removed
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Repeat{Times: len(buckets), Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketCreated}},
		eventschema.Repeat{Times: len(buckets), Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketDeleted}},
	}
	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

func TestBucketAddRemoveExtended(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration.
	clusterSize := 3

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).MustCreate(t, kubernetes)

	bucketTypes := []string{"couchbase", "ephemeral"}

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)

	if memcachedBucketSupported, err := couchbaseutil.VersionBefore(cbVersion, "8.0.0"); err != nil {
		e2eutil.Die(t, err)
	} else if memcachedBucketSupported {
		bucketTypes = append(bucketTypes, "memcached")
	}

	buckets := e2espec.GenerateValidBucketSettings(bucketTypes)
	for _, bucket := range buckets {
		name := bucket.GetName()
		e2eutil.MustNewBucket(t, kubernetes, bucket)
		e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
		e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
		e2eutil.MustDeleteBucket(t, kubernetes, bucket)
		e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, name, 2*time.Minute)
		e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
	}

	// Check the events match what we expect:
	// * Cluster created
	// * Buckets added then removed
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Repeat{
			Times: len(buckets),
			Validator: eventschema.Sequence{
				Validators: []eventschema.Validatable{
					eventschema.Event{Reason: k8sutil.EventReasonBucketCreated},
					eventschema.Event{Reason: k8sutil.EventReasonBucketDeleted},
				},
			},
		},
	}
	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestEditBucket tests modifying various bucket parameters and reverting them.
func TestEditBucket(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	// Constants
	enabled := true
	disabled := false

	// Create the cluster.
	bucket := e2eutil.MustGetBucket(f.BucketType, f.CompressionMode)
	bucket = e2eutil.MustNewBucket(t, kubernetes, bucket)
	cluster := clusterOptions().WithEphemeralTopology(1).MustCreate(t, kubernetes)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	// Create a direct connection to a couchbase node.
	// When healthy change the memory quota, replicas, whether flushes are allowed and the compression mode.
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/memoryQuota", e2espec.NewResourceQuantityMi(128)), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketMemoryQuota", int64(128)), time.Minute)
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/memoryQuota", e2espec.NewResourceQuantityMi(256)), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketMemoryQuota", int64(256)), time.Minute)

	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/replicas", 2), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketReplicas", 2), time.Minute)
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/replicas", 1), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketReplicas", 1), time.Minute)

	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/enableFlush", disabled), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/EnableFlush", disabled), time.Minute)
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/enableFlush", enabled), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/EnableFlush", enabled), time.Minute)

	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/compressionMode", couchbasev2.CouchbaseBucketCompressionModeActive), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/CompressionMode", couchbaseutil.CompressionModeActive), time.Minute)
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/compressionMode", couchbasev2.CouchbaseBucketCompressionModeOff), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/CompressionMode", couchbaseutil.CompressionModeOff), time.Minute)
	e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/compressionMode", couchbasev2.CouchbaseBucketCompressionModePassive), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/CompressionMode", couchbaseutil.CompressionModePassive), time.Minute)

	patchCycles := 9

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)

	if atleast76, err := couchbaseutil.VersionAfter(cbVersion, "7.6.0"); err != nil {
		e2eutil.Die(t, err)
	} else if atleast76 {
		rank := 100
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/rank", rank), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/Rank", &rank), time.Minute)

		rank = 0
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/rank", rank), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/Rank", &rank), time.Minute)

		enableCrossClusterVersioning := true
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/enableCrossClusterVersioning", enableCrossClusterVersioning), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/EnableCrossClusterVersioning", &enableCrossClusterVersioning), time.Minute)

		versionPruningWindowHrs := uint64(360)
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/versionPruningWindowHrs", versionPruningWindowHrs), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/VersionPruningWindowHrs", &versionPruningWindowHrs), time.Minute)

		patchCycles += 4
	}

	if isAtleast80, err := couchbaseutil.VersionAfter(cbVersion, "8.0.0"); err != nil {
		e2eutil.Die(t, err)
	} else if isAtleast80 {
		accessScannerEnabled := false
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/accessScannerEnabled", accessScannerEnabled), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/AccessScannerEnabled", &accessScannerEnabled), time.Minute)

		expiryPagerSleepTimeSeconds := uint64(900)
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/expiryPagerSleepTime", k8sutil.NewDurationS(900)), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ExpiryPagerSleepTime", &expiryPagerSleepTimeSeconds), time.Minute)

		warmupBehaviour := "blocking"
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/warmupBehavior", warmupBehaviour), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/WarmupBehavior", warmupBehaviour), time.Minute)

		memoryLowWatermark := 56
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/memoryLowWatermark", memoryLowWatermark), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/MemoryLowWatermark", &memoryLowWatermark), time.Minute)

		memoryHighWatermark := 83
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/memoryHighWatermark", memoryHighWatermark), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/MemoryHighWatermark", &memoryHighWatermark), time.Minute)

		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/durabilityImpossibleFallback", couchbasev2.DurabilityImpossibleFallbackActive), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/DurabilityImpossibleFallback", couchbaseutil.DurabilityImpossibleFallback(couchbasev2.DurabilityImpossibleFallbackActive)), time.Minute)

		patchCycles += 6
	}

	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if isAtleast85 {
		// KV rate limiting per bucket settings. Set throttleReserved and throttleHardLimit on the
		// bucket, then check the server reports the same values back. This proves the operator both
		// sends these fields and reads them back under the names the reconciler expects.
		throttleReserved := uint64(3000)
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/throttleReserved", throttleReserved), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ThrottleReserved", &throttleReserved), time.Minute)

		throttleHardLimit := uint64(6000)
		bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/throttleHardLimit", throttleHardLimit), time.Minute)
		e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ThrottleHardLimit", &throttleHardLimit), time.Minute)

		patchCycles += 2
	}

	// Avoid a race where Couchbase has been updated but the event not raise yet.
	time.Sleep(10 * time.Second)

	// Check the events match what we expect:
	// * Admin console service created
	// * Cluster created
	// * Bucket edited N times
	expectedEvents := []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated},
		eventschema.Repeat{Times: patchCycles, Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketEdited}},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestEditEphemeralBucketKVThrottle sets throttleReserved/throttleHardLimit on an ephemeral bucket
// and checks the server reports the same values back. TestEditBucket covers couchbase buckets, this
// covers the separate ephemeral path. Skipped below Couchbase Server 8.5.0.
func TestEditEphemeralBucketKVThrottle(t *testing.T) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("KV rate limiting requires Couchbase Server 8.5.0 or later")
	}

	bucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseEphemeralBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "throttle-ephemeral"},
		Spec: couchbasev2.CouchbaseEphemeralBucketSpec{
			MemoryQuota: e2espec.NewResourceQuantityMi(256),
		},
	})
	cluster := clusterOptions().WithEphemeralTopology(1).MustCreate(t, kubernetes)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	throttleReserved := uint64(3000)
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/throttleReserved", throttleReserved), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ThrottleReserved", &throttleReserved), time.Minute)

	throttleHardLimit := uint64(6000)
	e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/throttleHardLimit", throttleHardLimit), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ThrottleHardLimit", &throttleHardLimit), time.Minute)
}

// TestRaiseBucketThrottleReservedAboveHardLimit raises throttleReserved above the bucket's current
// throttleHardLimit, along with a new hard limit, in one edit. The node must stay healthy and the
// server must end with both new values. Skipped below Couchbase Server 8.5.0.
func TestRaiseBucketThrottleReservedAboveHardLimit(t *testing.T) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("KV rate limiting requires Couchbase Server 8.5.0 or later")
	}

	// Start the bucket at 1000 reserved under a 2000 hard limit.
	bucket := e2espec.DefaultBucket()
	bucket.Spec.ThrottleReserved = to.Ptr(int64(1000))
	bucket.Spec.ThrottleHardLimit = to.Ptr(int64(2000))
	created := e2eutil.MustNewBucket(t, kubernetes, bucket)

	nodeCapacity := int64(10000)
	cluster := clusterOptions().WithEphemeralTopology(constants.Size1).Generate(kubernetes)
	cluster.Spec.ClusterSettings.Data = &couchbasev2.CouchbaseClusterDataSettings{
		KVThrottle: &couchbasev2.KVThrottleSettings{Enabled: to.Ptr(true), NodeCapacity: &nodeCapacity},
	}
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	// Raise both in one edit, with the new reservation above the old hard limit.
	throttleReserved, throttleHardLimit := uint64(2500), uint64(3000)
	e2eutil.MustPatchBucket(t, kubernetes, created, jsonpatch.NewPatchSet().
		Replace("/spec/throttleReserved", throttleReserved).
		Replace("/spec/throttleHardLimit", throttleHardLimit), time.Minute)

	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.Name, jsonpatch.NewPatchSet().
		Test("/ThrottleReserved", &throttleReserved).
		Test("/ThrottleHardLimit", &throttleHardLimit), 2*time.Minute)

	// The node must stay healthy well past the time memcached takes to pick up bucket settings.
	e2eutil.MustHoldFor(t, time.Minute, func() error {
		return e2eutil.VerifyNodesHealthy(kubernetes, cluster, 5*time.Second)
	})
}

// TestKVNodeCapacityHeldUntilBucketsFit lowers nodeCapacity below what the buckets
// reserve on the server. nodeCapacity is held back with a Warning event, other
// changes still go through, and it is sent once the buckets fit.
func TestKVNodeCapacityHeldUntilBucketsFit(t *testing.T) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("KV rate limiting requires Couchbase Server 8.5.0 or later")
	}

	// A bucket that reserves 6000, on a cluster with room for 10000.
	reserved := int64(6000)
	bucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "throttle-held"},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:      e2espec.NewResourceQuantityMi(256),
			ThrottleReserved: &reserved,
		},
	})
	cluster := clusterOptions().WithEphemeralTopology(1).MustCreate(t, kubernetes)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	nodeCapacity := int64(10000)
	e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().Add("/spec/cluster/data", &couchbasev2.CouchbaseClusterDataSettings{
		KVThrottle: &couchbasev2.KVThrottleSettings{Enabled: to.Ptr(true), NodeCapacity: &nodeCapacity},
	}), time.Minute)
	e2eutil.MustVerifyKVThrottleSettings(t, kubernetes, cluster, true, 10000, 2*time.Minute)

	// Lower nodeCapacity to 3000, below the 6000 reserved. It is held back with a
	// Warning event, and the server keeps 10000.
	e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().Replace("/spec/cluster/data/kvThrottle/nodeCapacity", 3000), time.Minute)
	e2eutil.MustObserveClusterEvent(t, kubernetes, cluster, e2eutil.KVNodeCapacityHeldEvent(cluster, 3000, 6000), 2*time.Minute)
	e2eutil.MustVerifyKVThrottleSettings(t, kubernetes, cluster, true, 10000, time.Minute)

	// Other changes still go through.
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/compressionMode", couchbasev2.CouchbaseBucketCompressionModeActive), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/CompressionMode", couchbaseutil.CompressionModeActive), time.Minute)

	// Lower the bucket to 2000. The bucket goes first, then nodeCapacity follows
	// on the next loop.
	e2eutil.MustPatchBucket(t, kubernetes, bucket, jsonpatch.NewPatchSet().Replace("/spec/throttleReserved", 2000), time.Minute)

	onServer := uint64(2000)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/ThrottleReserved", &onServer), 2*time.Minute)
	e2eutil.MustVerifyKVThrottleSettings(t, kubernetes, cluster, true, 3000, 2*time.Minute)
}

// TestBucketContinuousBackup tests that the operator sends per bucket continuous backup settings to
// the server, and keeps sending the right thing when the user changes them.
func TestBucketContinuousBackup(t *testing.T) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("per bucket continuous backup requires Couchbase Server 8.5.0 or later")
	}

	const (
		clusterSize    = 1
		backupLocation = "/opt/couchbase/var/lib/couchbase/backup"

		defaultInterval        = uint32(2)
		defaultRetentionPeriod = uint32(1)

		updatedInterval        = uint32(10)
		updatedRetentionPeriod = uint32(24)

		changeHistorySeconds = uint64(1200)
	)

	configured := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "continuous-backup-configured"},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:    e2espec.NewResourceQuantityMi(100),
			StorageBackend: couchbasev2.CouchbaseStorageBackendMagma,
			HistoryRetentionSettings: &couchbasev2.HistoryRetentionSettings{
				Seconds: changeHistorySeconds,
			},
			ContinuousBackup: &couchbasev2.ContinuousBackupSettings{
				Enabled:  to.Ptr(true),
				Location: to.Ptr(backupLocation),
			},
		},
	})

	omitted := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "continuous-backup-omitted"},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:    e2espec.NewResourceQuantityMi(100),
			StorageBackend: couchbasev2.CouchbaseStorageBackendMagma,
		},
	})

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(300)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, configured, 2*time.Minute)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, omitted, 2*time.Minute)

	omittedExpectation := e2eutil.ContinuousBackupExpectation{
		Enabled: false,
	}

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, omitted.GetName(), omittedExpectation, 2*time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, configured.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled:         true,
		Location:        backupLocation,
		Interval:        defaultInterval,
		RetentionPeriod: defaultRetentionPeriod,
	}, 2*time.Minute)

	// Changing the schedule must reach the server.
	configuredBucket := e2eutil.MustPatchBucket(t, kubernetes, configured, jsonpatch.NewPatchSet().
		Replace("/spec/continuousBackup/interval", updatedInterval).
		Replace("/spec/continuousBackup/retentionPeriod", updatedRetentionPeriod), time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, configuredBucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled:         true,
		Location:        backupLocation,
		Interval:        updatedInterval,
		RetentionPeriod: updatedRetentionPeriod,
	}, 2*time.Minute)

	configuredBucket = e2eutil.MustPatchBucket(t, kubernetes, configuredBucket, jsonpatch.NewPatchSet().
		Replace("/spec/continuousBackup/enabled", false), time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, configuredBucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled: false,
	}, 2*time.Minute)

	// Editing one bucket must not have disturbed the other.
	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, omitted.GetName(), omittedExpectation, 2*time.Minute)

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)
}

// TestBucketContinuousBackupS3 checks that a bucket configured for continuous backup to object
// storage actually writes there.
func TestBucketContinuousBackupS3(t *testing.T) {
	testBucketContinuousBackupS3(t, false)
}

// TestBucketContinuousBackupS3KMS is TestBucketContinuousBackupS3 with the backups encrypted
// using a key management system key.
func TestBucketContinuousBackupS3KMS(t *testing.T) {
	testBucketContinuousBackupS3(t, true)
}

func testBucketContinuousBackupS3(t *testing.T, withKMS bool) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	requirements := framework.Requires(t, kubernetes).CouchbaseBucket().HasS3Parameters()

	kmsKeyURL := ""

	if withKMS {
		// KMS keys are not straightforward to create and delete for the test since they're usually scheduled for deletion
		// So multiple test runs can leave a lot of them behind eventually costing money and consuming quota.
		// So this is "one key to rule them all". KMS keys are also safe for use concurrently, so one key is enough for all the test runs.
		// The key is present in cao-qe aws account.
		requirements.HasKmsKey()

		kmsKeyURL = f.KmsKeyURL
	}

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("per bucket continuous backup requires Couchbase Server 8.5.0 or later")
	}

	const (
		clusterSize = 1

		bucketName = "continuous-backup-s3"

		s3BucketPrefix = "cao-continuous-backup-e2e-tests"

		credentialID = "continuous-backup-s3"

		kmsCredentialID = "continuous-backup-s3-kms"

		backupInterval = uint32(2)

		retentionPeriod = uint32(1)

		changeHistorySeconds = uint64(1200)

		docCount = 500

		backupTimeout = 10 * time.Minute
	)

	// Node to node encryption is what makes the server willing to hold a credential, so the
	// cluster has to have it on before the credential is stored.
	encryption := couchbasev2.NodeToNodeControlPlaneOnly

	store, err := cloud.NewAWSObjectStore(f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)
	if err != nil {
		e2eutil.Die(t, err)
	}

	s3Bucket := s3BucketPrefix + "-" + e2eutil.RandomString(8)
	location := "s3://" + s3Bucket

	if err := store.CreateBucket(s3Bucket); err != nil {
		e2eutil.Die(t, err)
	}

	// obviously delete the bucket so it doesn't keep piling up in the account and consume the
	// quota.
	defer func() {
		if err := store.DeleteBucket(s3Bucket); err != nil {
			t.Logf("unable to delete S3 bucket %q, it may need removing by hand: %v", s3Bucket, err)
		}
	}()

	tlsCtx := e2eutil.MustInitClusterTLS(t, kubernetes, &e2eutil.TLSOpts{})

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Name = tlsCtx.ClusterName
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(300)
	cluster.Spec.Networking.TLS = &couchbasev2.TLSPolicy{
		Static: &couchbasev2.StaticTLS{
			ServerSecret:   tlsCtx.ClusterSecretName,
			OperatorSecret: tlsCtx.OperatorSecretName,
		},
		NodeToNodeEncryption: &encryption,
	}
	cluster.Spec.Security.Credentials = &couchbasev2.CouchbaseCredentialsSpec{}
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustCheckN2NEnabled(t, kubernetes, cluster, encryption, tlsCtx, 5*time.Minute)

	continuousBackup := &couchbasev2.ContinuousBackupSettings{
		Enabled:         to.Ptr(true),
		Location:        to.Ptr(location),
		Interval:        to.Ptr(backupInterval),
		RetentionPeriod: to.Ptr(retentionPeriod),
		CloudCredential: to.Ptr(credentialID),
	}

	expectedKmsCredentialID := ""

	if withKMS {
		continuousBackup.KmsKeyURL = to.Ptr(kmsKeyURL)
		continuousBackup.KmsCredential = to.Ptr(kmsCredentialID)

		expectedKmsCredentialID = kmsCredentialID
	}

	bucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: bucketName},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:    e2espec.NewResourceQuantityMi(100),
			StorageBackend: couchbasev2.CouchbaseStorageBackendMagma,
			HistoryRetentionSettings: &couchbasev2.HistoryRetentionSettings{
				Seconds: changeHistorySeconds,
			},
			ContinuousBackup: continuousBackup,
		},
	})

	// The bucket waits until the credentials it names are stored.
	e2eutil.MustAssertFor(t, time.Minute, conditionIs(func() (*metav1.Condition, error) {
		return bucketCondition(kubernetes, bucket.GetName(), cluster.Name)
	}, metav1.ConditionTrue, "DependencyMissing"))

	e2eutil.MustNewAWSCredential(t, kubernetes, credentialID, f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)

	if withKMS {
		e2eutil.MustNewAWSCredential(t, kubernetes, kmsCredentialID, f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)
	}

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)

	// The key management fields are asserted in both cases. Unencrypted, the server reports them
	// as the empty string, so passing them through checks that no key was sent just as much as it
	// checks the right one was.
	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, bucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled:           true,
		Location:          location,
		Interval:          backupInterval,
		RetentionPeriod:   retentionPeriod,
		KmsKeyURL:         kmsKeyURL,
		CloudCredentialID: credentialID,
		KmsCredentialID:   expectedKmsCredentialID,
	}, 2*time.Minute)

	e2eutil.NewDocumentSet(bucket.GetName(), docCount).MustCreate(t, kubernetes, cluster)
	e2eutil.MustVerifyDocCountInBucket(t, kubernetes, cluster, bucket.GetName(), docCount, time.Minute)

	store.MustWaitForObjects(t, s3Bucket, backupTimeout)

	// Stop the backups before returning, so that emptying and deleting the S3 bucket is not racing
	// the next scheduled write.
	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket,
		jsonpatch.NewPatchSet().Replace("/spec/continuousBackup/enabled", false), time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, bucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled: false,
	}, 2*time.Minute)
}

// TestBucketContinuousBackupS3RestoreAll writes documents to a bucket backing up continuously to
// object storage, empties the bucket, and recovers everything the backup location holds.
func TestBucketContinuousBackupS3RestoreAll(t *testing.T) {
	testBucketContinuousBackupS3RestoreAll(t, false)
}

func TestBucketContinuousBackupS3RestoreAllWithKMS(t *testing.T) {
	testBucketContinuousBackupS3RestoreAll(t, true)
}

func testBucketContinuousBackupS3RestoreAll(t *testing.T, withKMS bool) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	requirements := framework.Requires(t, kubernetes).CouchbaseBucket().HasS3Parameters()

	kmsKeyURL := ""

	if withKMS {
		requirements.HasKmsKey()

		kmsKeyURL = f.KmsKeyURL
	}

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("per bucket continuous backup requires Couchbase Server 8.5.0 or later")
	}

	const (
		clusterSize = 1

		bucketName = "continuous-backup-restore"

		s3BucketPrefix = "cao-continuous-backup-e2e-tests"

		continuousPrefix = "continuous"

		credentialID = "continuous-backup-restore"

		kmsCredentialID = "continuous-backup-restore-kms"

		kmsSecretName = "continuous-backup-restore-kms-creds"

		backupInterval = uint32(2)

		retentionPeriod = uint32(1)

		changeHistorySeconds = uint64(1200)

		docCount = 500

		backupTimeout = 10 * time.Minute

		continuousBackupSettleIntervals = 3
	)

	encryption := couchbasev2.NodeToNodeControlPlaneOnly

	store, err := cloud.NewAWSObjectStore(f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)
	if err != nil {
		e2eutil.Die(t, err)
	}

	s3Bucket := s3BucketPrefix + "-" + e2eutil.RandomString(8)
	archive := store.PrefixBucket(s3Bucket)
	location := archive + "/" + continuousPrefix

	if err := store.CreateBucket(s3Bucket); err != nil {
		e2eutil.Die(t, err)
	}

	defer func() {
		if err := store.DeleteBucket(s3Bucket); err != nil {
			t.Logf("unable to delete S3 bucket %q, it may need removing by hand: %v", s3Bucket, err)
		}
	}()

	objStoreSecret, err := store.CreateSecret(kubernetes)
	if err != nil {
		e2eutil.Die(t, err)
	}

	tlsCtx := e2eutil.MustInitClusterTLS(t, kubernetes, &e2eutil.TLSOpts{})

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Name = tlsCtx.ClusterName
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(300)
	cluster.Spec.Networking.TLS = &couchbasev2.TLSPolicy{
		Static: &couchbasev2.StaticTLS{
			ServerSecret:   tlsCtx.ClusterSecretName,
			OperatorSecret: tlsCtx.OperatorSecretName,
		},
		NodeToNodeEncryption: &encryption,
	}
	cluster.Spec.Security.Credentials = &couchbasev2.CouchbaseCredentialsSpec{}
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustCheckN2NEnabled(t, kubernetes, cluster, encryption, tlsCtx, 5*time.Minute)

	e2eutil.MustNewAWSCredential(t, kubernetes, credentialID, f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)

	continuousBackup := &couchbasev2.ContinuousBackupSettings{
		Enabled:         to.Ptr(true),
		Location:        to.Ptr(location),
		Interval:        to.Ptr(backupInterval),
		RetentionPeriod: to.Ptr(retentionPeriod),
		CloudCredential: to.Ptr(credentialID),
	}

	expectedKmsCredentialID := ""

	// The key URL and the credential that reaches it have to be set together or not at all, which
	// the admission controller enforces, so neither is set when the backups are unencrypted.
	if withKMS {
		e2eutil.MustNewAWSCredential(t, kubernetes, kmsCredentialID, f.S3AccessKey, f.S3SecretID, f.S3Region, f.S3SessionToken)

		continuousBackup.KmsKeyURL = to.Ptr(kmsKeyURL)
		continuousBackup.KmsCredential = to.Ptr(kmsCredentialID)

		expectedKmsCredentialID = kmsCredentialID
	}

	bucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: bucketName},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:    e2espec.NewResourceQuantityMi(100),
			StorageBackend: couchbasev2.CouchbaseStorageBackendMagma,
			EnableFlush:    true,
			HistoryRetentionSettings: &couchbasev2.HistoryRetentionSettings{
				Seconds: changeHistorySeconds,
			},
			ContinuousBackup: continuousBackup,
		},
	})

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, bucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled:           true,
		Location:          location,
		Interval:          backupInterval,
		RetentionPeriod:   retentionPeriod,
		KmsKeyURL:         kmsKeyURL,
		CloudCredentialID: credentialID,
		KmsCredentialID:   expectedKmsCredentialID,
	}, 2*time.Minute)

	backup := e2eutil.NewFullBackup(e2eutil.DefaultSchedule()).
		ToObjStore(archive).
		WithObjStoreSecret(objStoreSecret).
		WithStorageClass(f.StorageClassName).
		MustCreate(t, kubernetes)

	e2eutil.MustWaitForBackup(t, kubernetes, backup, 2*time.Minute)
	e2eutil.MustWaitForBackupEvent(t, kubernetes, backup, e2eutil.BackupStartedEvent(cluster, backup.Name), 5*time.Minute)
	e2eutil.MustWaitForBackupEvent(t, kubernetes, backup, e2eutil.BackupCompletedEvent(cluster, backup.Name), 10*time.Minute)

	e2eutil.NewDocumentSet(bucket.GetName(), docCount).MustCreate(t, kubernetes, cluster)
	e2eutil.MustVerifyDocCountInBucket(t, kubernetes, cluster, bucket.GetName(), docCount, time.Minute)

	store.MustWaitForObjects(t, s3Bucket+"/"+continuousPrefix, backupTimeout)

	// An object appearing only shows that an interval fired, and that interval may well have fired
	// part way through the writes above. Turning the backups off now would strand whatever it did
	// not cover, and the count at the end would come up short.
	//
	// So wait out a few more intervals, by which point one of them has certainly both begun and
	// ended after the last document was written, and so covered all of them. This is a guess
	// dressed up as arithmetic: if the server reports how far its continuous backup has got, that
	// reading should replace this.
	time.Sleep(continuousBackupSettleIntervals * time.Duration(backupInterval) * time.Minute)

	bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket,
		jsonpatch.NewPatchSet().Replace("/spec/continuousBackup/enabled", false), time.Minute)

	e2eutil.MustVerifyBucketContinuousBackupSettings(t, kubernetes, cluster, bucket.GetName(), e2eutil.ContinuousBackupExpectation{
		Enabled: false,
	}, 2*time.Minute)

	e2eutil.MustFlushBucket(t, kubernetes, cluster, bucket, time.Minute)
	e2eutil.MustVerifyDocCountInBucket(t, kubernetes, cluster, bucket.GetName(), 0, time.Minute)

	restoreBuilder := e2eutil.NewRestore(backup).
		FromObjStore(archive).
		WithObjStoreSecret(objStoreSecret).
		WithContinuousBackupAll(location)

	if withKMS {
		kmsSecret, err := store.CreateKMSSecret(kubernetes, kmsSecretName)
		if err != nil {
			e2eutil.Die(t, err)
		}

		// The key is assumed to live in the same region as the object storage, which is all the one
		// set of framework credentials can describe. A key somewhere else would need its own flag.
		restoreBuilder = restoreBuilder.WithContinuousBackupKMS(kmsKeyURL, f.S3Region, kmsSecret)
	}

	restore := restoreBuilder.MustCreate(t, kubernetes)

	e2eutil.MustObserveRestoreEventFrom(t, kubernetes, restore, e2eutil.BackupRestoreStartedEvent(cluster, restore.Name), time.Minute, 5*time.Minute)
	e2eutil.MustObserveRestoreEventFrom(t, kubernetes, restore, e2eutil.BackupRestoreCompletedEvent(cluster, restore.Name), time.Minute, 15*time.Minute)

	// 5. Everything written before the backups were turned off is back.
	e2eutil.MustVerifyDocCountInBucket(t, kubernetes, cluster, bucket.GetName(), docCount, 5*time.Minute)

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 5*time.Minute)
}

// TestBucketDataServiceRebalanceType tests that the operator sends the correct rebalance type to the server for both couchbase and ephemeral buckets.
func TestBucketDataServiceRebalanceType(t *testing.T) {
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)
	if isAtleast85, err := couchbaseutil.VersionAfter(cbVersion, "8.5.0"); err != nil {
		e2eutil.Die(t, err)
	} else if !isAtleast85 {
		t.Skip("per bucket Data Service rebalance type requires Couchbase Server 8.5.0 or later")
	}

	// The values a user can explicitly ask for but "auto" since it's the default behaviour.
	rebalanceTypes := []couchbasev2.DataServiceRebalanceType{
		couchbasev2.DataServiceRebalanceTypePreferDcp,
		couchbasev2.DataServiceRebalanceTypePreferFileBased,
	}

	couchbaseBucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "rebalance-type-couchbase"},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota: e2espec.NewResourceQuantityMi(100),
		},
	})

	ephemeralBucket := e2eutil.MustNewBucket(t, kubernetes, &couchbasev2.CouchbaseEphemeralBucket{
		ObjectMeta: metav1.ObjectMeta{Name: "rebalance-type-ephemeral"},
		Spec: couchbasev2.CouchbaseEphemeralBucketSpec{
			MemoryQuota: e2espec.NewResourceQuantityMi(100),
		},
	})

	cluster := clusterOptions().
		WithClusterAnnotations(map[string]string{pkgconstants.AnnotationDataServiceFileBasedRebalanceEnabled: "true"}).
		WithEphemeralTopology(1).
		Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(300)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, couchbaseBucket, time.Minute)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, ephemeralBucket, time.Minute)

	for _, testcase := range []struct {
		name   string
		bucket metav1.Object
	}{
		{name: "couchbase", bucket: couchbaseBucket},
		{name: "ephemeral", bucket: ephemeralBucket},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			bucket := testcase.bucket

			e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(),
				jsonpatch.NewPatchSet().Test("/DataServiceRebalanceType", string(couchbasev2.DataServiceRebalanceTypeAuto)), time.Minute)

			// 4. Patch each explicit value onto the bucket and check the server reports it back.
			for _, rebalanceType := range rebalanceTypes {
				bucket = e2eutil.MustPatchBucket(t, kubernetes, bucket,
					jsonpatch.NewPatchSet().Replace("/spec/dataServiceRebalanceType", rebalanceType), time.Minute)
				e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(),
					jsonpatch.NewPatchSet().Test("/DataServiceRebalanceType", string(rebalanceType)), time.Minute)
			}
		})
	}
}

// Tests that the operator reverts bucket edits not made by the operator
// 1. Create a one node cluster with one bucket
// 2. Create a node port service so we can access the cluster externally
// 3. Use an external client to update the bucket flush enabled parameter to false
// 4. Verify that the operator reverts the change
// 5. Use an external client to update the bucket replicas parameter to 3
// 6. Verify that the operator reverts the change
// 7. Use an external client to update the bucket IO priority parameter to default
// 8. Verify that the operator reverts the change
// 9. Check the events to make sure the operator took the correct actions.
func TestRevertExternalBucketUpdates(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	// Create the cluster.
	bucket := e2eutil.MustGetCouchstoreBucket(f.CompressionMode)
	e2eutil.MustNewBucket(t, kubernetes, bucket)
	cluster := clusterOptions().WithEphemeralTopology(1).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(1431)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	// Once ready, alter a few parameters and ensure they are reverted by the operator.
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Replace("/EnableFlush", false), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/EnableFlush", true), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Replace("/BucketReplicas", 3), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketReplicas", 1), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Replace("/IoPriority", couchbaseutil.IoPriorityTypeLow), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/IoPriority", couchbaseutil.IoPriorityTypeHigh), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Replace("/BucketMemoryQuota", int64(1024)), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Replace("/BucketStorageBackend", couchbaseutil.CouchbaseStorageBackendMagma), time.Minute)
	e2eutil.MustPatchBucketInfo(t, kubernetes, cluster, bucket.GetName(), jsonpatch.NewPatchSet().Test("/BucketStorageBackend", couchbaseutil.CouchbaseStorageBackendCouchstore), 3*time.Minute)
	time.Sleep(10 * time.Second) // Wait for event to become visible

	// Check the events match what we expect:
	// * Admin console service created
	// * Cluster created
	// * Bucket edited N times
	expectedEvents := []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated},
		eventschema.Repeat{Times: 4, Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketEdited}},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestBucketUnmanaged ensures the operator doesn't touch buckets when they are
// unmanaged.
func TestBucketUnmanaged(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration.
	clusterSize := 3

	// Create a bucket.
	bucket := e2eutil.MustGetBucket(f.BucketType, f.CompressionMode)
	e2eutil.MustNewBucket(t, kubernetes, bucket)

	// Create a cluster with buckets unmanaged.
	couchbase := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	couchbase.Spec.Buckets.Managed = false
	couchbase = e2eutil.MustNewClusterFromSpec(t, kubernetes, couchbase)

	// Ensure the bucket doesn't get created.
	if err := e2eutil.WaitUntilBucketExists(kubernetes, couchbase, bucket, time.Minute); err == nil {
		e2eutil.Die(t, fmt.Errorf("bucket created unexpectedly"))
	}

	// Check the events match what we expect:
	// * Cluster created
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
	}

	ValidateEvents(t, kubernetes, couchbase, expectedEvents)
}

// TestBucketSelection ensures the operator only touches buckets that match the
// label selector.
func TestBucketSelection(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration.
	clusterSize := 3
	bucketName := "simba"
	labels := map[string]string{
		"loves": "nala",
	}

	// Create a default bucket and a labelled bucket.
	e2eutil.MustNewBucket(t, kubernetes, e2espec.DefaultBucket())
	bucket := e2espec.DefaultBucket()
	bucket.Name = bucketName
	bucket.Labels = labels
	e2eutil.MustNewBucket(t, kubernetes, bucket)

	// Create a cluster that selects only labelled buckets.
	couchbase := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	couchbase.Spec.Buckets.Selector = &couchbasev2.ObjectSelector{
		MatchLabels: labels,
	}
	couchbase = e2eutil.MustNewClusterFromSpec(t, kubernetes, couchbase)

	// Ensure the unlabelled bucket doesn't get created.
	if err := e2eutil.WaitUntilBucketExists(kubernetes, couchbase, e2espec.DefaultBucket(), time.Minute); err == nil {
		e2eutil.Die(t, fmt.Errorf("bucket created unexpectedly"))
	}

	// Check the events match what we expect:
	// * Cluster created
	// * Only the labelled bucket is created
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucketName},
	}

	ValidateEvents(t, kubernetes, couchbase, expectedEvents)
}

// TestBucketWithExplicitName checks that overriding the resource name works.
func TestBucketWithExplicitName(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Constants
	clusterSize := 1
	bucketName := "Sweet_Carabine_Bah_Bah_Bah"

	// Create the cluster.
	bucketTyped := e2espec.DefaultBucket()
	bucketTyped.Spec.Name = couchbasev2.BucketName(bucketName)
	e2eutil.MustNewBucket(t, kubernetes, bucketTyped)
	cluster := clusterOptions().WithEphemeralTopology(clusterSize).MustCreate(t, kubernetes)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucketTyped, time.Minute)

	// Check the events match what we expect:
	// * Cluster created
	// * Bucket added with the correct name
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucketName},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestBucketWithSameExplicitNameAndDifferentType checks that buckets can have different
// types but the same name in the same namespace.
func TestBucketWithSameExplicitNameAndDifferentType(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Constants
	clusterSize := 1
	bucketName := "Sweet_Carabine_Bah_Bah_Bah"
	labels1 := map[string]string{
		"name": "thor",
	}
	labels2 := map[string]string{
		"name": "scarlet-witch",
	}

	// Create the first cluster with a couchbase bucket.
	bucketTyped1 := e2espec.DefaultBucket()
	bucketTyped1.Name = ""
	bucketTyped1.GenerateName = "bucket-"
	bucketTyped1.Labels = labels1
	bucketTyped1.Spec.Name = couchbasev2.BucketName(bucketName)

	var bucketUntyped1 metav1.Object = bucketTyped1

	bucketUntyped1 = e2eutil.MustNewBucket(t, kubernetes, bucketUntyped1)

	cluster1 := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster1.Spec.Buckets.Selector = &couchbasev2.ObjectSelector{
		MatchLabels: labels1,
	}
	cluster1 = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster1)

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster1, bucketUntyped1, time.Minute)

	// Create the second cluster with an ephemeral bucket.
	bucketTyped2 := e2espec.DefaultEphemeralBucket()
	bucketTyped2.Name = ""
	bucketTyped2.GenerateName = "bucket-"
	bucketTyped2.Labels = labels2
	bucketTyped2.Spec.Name = couchbasev2.BucketName(bucketName)

	var bucketUntyped2 metav1.Object = bucketTyped2

	bucketUntyped2 = e2eutil.MustNewBucket(t, kubernetes, bucketUntyped2)

	cluster2 := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster2.Spec.Buckets.Selector = &couchbasev2.ObjectSelector{
		MatchLabels: labels2,
	}
	cluster2 = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster2)

	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster2, bucketUntyped2, time.Minute)

	// Check the events match what we expect:
	// * Cluster created
	// * Bucket added with the correct name
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucketName},
	}

	ValidateEvents(t, kubernetes, cluster1, expectedEvents)
	ValidateEvents(t, kubernetes, cluster2, expectedEvents)
}

func TestBucketSelectionWithMatchNames(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration.
	clusterSize := 3
	bucketName := "madeira-manchester-madrid-turin-and-manchester-again"

	// Create a default bucket and a named bucket.
	e2eutil.MustNewBucket(t, kubernetes, e2espec.DefaultBucket())
	bucket := e2espec.DefaultBucket()
	bucket.Name = bucketName
	e2eutil.MustNewBucket(t, kubernetes, bucket)

	// Create a cluster that selects only selected named buckets.
	couchbase := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	couchbase.Spec.Buckets.Selector = &couchbasev2.ObjectSelector{
		MatchNames: []string{
			bucketName,
		},
	}
	couchbase = e2eutil.MustNewClusterFromSpec(t, kubernetes, couchbase)

	// Ensure the unselected bucket doesn't get created.
	if err := e2eutil.WaitUntilBucketExists(kubernetes, couchbase, e2espec.DefaultBucket(), time.Minute); err == nil {
		e2eutil.Die(t, fmt.Errorf("bucket created unexpectedly"))
	}

	// Check the events match what we expect:
	// * Cluster created
	// * Only the named bucket is created
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucketName},
	}

	ValidateEvents(t, kubernetes, couchbase, expectedEvents)
}

func TestBucketSelectionWithMatchNamesAndLabels(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration.
	clusterSize := 3
	bucket1Name := "fergie-time"
	bucket2Name := "invincibles"

	labels1 := map[string]string{
		"stadium": "old-trafford",
	}

	labels2 := map[string]string{
		"stadium": "highburry",
	}

	// Create 3 buckets. 2 with name and labels and a default bucket
	e2eutil.MustNewBucket(t, kubernetes, e2espec.DefaultBucket())

	bucket1 := e2espec.DefaultBucket()
	bucket1.Name = bucket1Name
	bucket1.Labels = labels1
	e2eutil.MustNewBucket(t, kubernetes, bucket1)

	bucket2 := e2espec.DefaultBucket()
	bucket2.Name = bucket2Name
	bucket2.Labels = labels2
	e2eutil.MustNewBucket(t, kubernetes, bucket2)

	// Create a cluster that selects only labelled buckets.
	couchbase := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	couchbase.Spec.Buckets.Selector = &couchbasev2.ObjectSelector{
		MatchNames: []string{
			"^fergie-.*",
		},
		MatchLabels: labels2,
	}
	couchbase.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(1024)
	couchbase = e2eutil.MustNewClusterFromSpec(t, kubernetes, couchbase)

	// Ensure the unlabelled bucket doesn't get created.
	if err := e2eutil.WaitUntilBucketExists(kubernetes, couchbase, e2espec.DefaultBucket(), time.Minute); err == nil {
		e2eutil.Die(t, fmt.Errorf("bucket created unexpectedly"))
	}

	// Check the events match what we expect:
	// * Cluster created
	// * Only the selected bucket is created
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucket1Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucket2Name},
	}

	ValidateEvents(t, kubernetes, couchbase, expectedEvents)
}

// TestCouchbaseBucketStorageBackendMagmaInvalidForFtsAnalyticsEventing tests whether the dac will correctly accept or reject
// magma buckets where the server version is above or below 7.1.2, which is a requirement for FTS, analytics and eventing services.
func TestCouchbaseBucketStorageBackendMagmaInvalidForFtsAnalyticsEventing(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	// Static configuration
	clusterSize := constants.Size1

	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name: "bucket-magma",
		},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:        e2espec.NewResourceQuantityMi(1024),
			StorageBackend:     couchbasev2.CouchbaseStorageBackendMagma,
			Replicas:           1,
			IoPriority:         couchbasev2.CouchbaseBucketIOPriorityHigh,
			EvictionPolicy:     couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
			ConflictResolution: couchbasev2.CouchbaseBucketConflictResolutionSequenceNumber,
			EnableFlush:        true,
			EnableIndexReplica: false,
			CompressionMode:    couchbasev2.CouchbaseBucketCompressionModePassive,
		},
	}

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(1431)
	cluster.Spec.Servers[0].Services = append(cluster.Spec.Servers[0].Services, couchbasev2.SearchService)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	cbVersion := e2eutil.MustGetCouchbaseVersion(t, f.CouchbaseServerImage, f.CouchbaseServerImageVersion)

	magmaServicesSupported, err := couchbaseutil.VersionAfter(cbVersion, "7.1.0")
	if err != nil {
		e2eutil.Die(t, err)
	}

	additionMagmaServicesSupported := false
	if magmaServicesSupported {
		additionMagmaServicesSupported, err = couchbaseutil.VersionAfter(cbVersion, "7.1.2")
		if err != nil {
			e2eutil.Die(t, err)
		}
	}

	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
	}

	switch {
	case magmaServicesSupported && additionMagmaServicesSupported:
		e2eutil.MustNewBucket(t, kubernetes, bucket)
		e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
		expectedEvents = append(expectedEvents, eventschema.Event{Reason: k8sutil.EventReasonBucketCreated})
	case !magmaServicesSupported:
		e2eutil.MustGetAdmissionFailureOnCreateBucket(t, kubernetes, bucket, fmt.Sprintf("magma storage backend requires Couchbase Server version 7.1.0 or later for cluster: %s", cluster.NamespacedName()))
		e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, bucket.GetName(), 2*time.Minute)
	default:
		// Bucket should not be created if we don't have a high enough cb version when running the services
		e2eutil.MustGetAdmissionFailureOnCreateBucket(t, kubernetes, bucket, "search, eventing or analytics services cannot be used with magma buckets below CB Server 7.1.2.")
		e2eutil.MustWaitUntilBucketNotExists(t, kubernetes, cluster, bucket.GetName(), 2*time.Minute)
	}

	// Check the cluster is still healthy after trying to add a bucket.
	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

func TestSampleBucket(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.1.0")

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).MustCreate(t, kubernetes)

	// Static configuration
	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "beer-sample",
			Annotations: map[string]string{"cao.couchbase.com/sampleBucket": "true"},
		},
	}

	e2eutil.MustNewBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	e2eutil.MustVerifyDocCountInBucketGreaterThan(t, kubernetes, cluster, bucket.GetName(), 7300, time.Minute)
}

// TestUpdateSampleBucket will check that sample buckets aren't updated to match the CRD spec until the sampleBucket annotation is false.
func TestUpdateSampleBucket(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.6.0")

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.Buckets.EnableBucketMigrationRoutines = true
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	// Static configuration
	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "beer-sample",
			Annotations: map[string]string{"cao.couchbase.com/sampleBucket": "true"},
		},
	}

	bucketObj := e2eutil.MustNewBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)
	e2eutil.MustVerifyDocCountInBucketGreaterThan(t, kubernetes, cluster, bucket.GetName(), 7300, time.Minute)

	beerSampleDefaultMemoryQuota := e2espec.NewResourceQuantityMi(200)
	updatedMemoryQuota := e2espec.NewResourceQuantityMi(256)

	// Update the memory quota with a value that is different to the sample bucket default
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().Add("/spec/memoryQuota", updatedMemoryQuota), time.Minute)

	// Validate that the sample bucket's memory quota has not been updated
	e2eutil.MustVerifyCouchbaseBucketMemoryQuota(t, kubernetes, cluster, bucketObj.GetName(), beerSampleDefaultMemoryQuota, time.Minute)

	// Set the sampleBucket annotation to false
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().Replace("/metadata/annotations", map[string]string{"cao.couchbase.com/sampleBucket": "false"}), time.Minute)

	// We now expect the memory quota to be updated
	e2eutil.MustVerifyCouchbaseBucketMemoryQuota(t, kubernetes, cluster, bucketObj.GetName(), updatedMemoryQuota, time.Minute)

	// Check the events contain a single bucket edited event where the memory quota was updated
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucket.Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketEdited, FuzzyMessage: bucket.Name},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestCreateEditDeleteCouchbaseBucketAutoCompactionSettingsCouchstoreBackend tests that auto-compaction settings configured at the bucket level are set on the couchbase bucket
// and that editing and removing settings will be correctly reflected by the bucket when it has a couchstore storage backend.
func TestCreateEditDeleteCouchbaseBucketAutoCompactionSettingsCouchstoreBackend(t *testing.T) {
	// Platform configuration
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.0.0")

	clusterSize := constants.Size1

	// Configure initial bucket auto-compaction settings
	// Initial bucket auto-compaction settings
	crdAutoCompactionSettings := couchbasev2.AutoCompactionSpecBucket{DatabaseFragmentationThreshold: &couchbasev2.DatabaseFragmentationThresholdBucket{Percent: to.Ptr(15), Size: k8sutil.NewResourceQuantityMi(int64(512))},
		ViewFragmentationThreshold: &couchbasev2.ViewFragmentationThresholdBucket{Percent: to.Ptr(45), Size: k8sutil.NewResourceQuantityMi(int64(256))},
		TombstonePurgeInterval:     &metav1.Duration{Duration: time.Duration(48) * time.Hour},
		TimeWindow: &couchbasev2.TimeWindow{AbortCompactionOutsideWindow: true,
			Start: to.Ptr("10:00"),
			End:   to.Ptr("12:30")}}

	// Expected bucket details after creation on couchbase server
	expectedAutoCompactionSettings := couchbaseutil.BucketAutoCompactionSettings{
		Enabled: true,
		Settings: &couchbaseutil.AutoCompactionAutoCompactionSettings{
			DatabaseFragmentationThreshold: couchbaseutil.AutoCompactionDatabaseFragmentationThreshold{Percentage: 15, Size: e2eutil.MiToByteQuantity(512)},
			ViewFragmentationThreshold:     couchbaseutil.AutoCompactionViewFragmentationThreshold{Percentage: 45, Size: e2eutil.MiToByteQuantity(256)},
			ParallelDBAndViewCompaction:    false,
			AllowedTimePeriod: &couchbaseutil.AutoCompactionAllowedTimePeriod{
				AbortOutside: true,
				FromMinute:   0,
				FromHour:     10,
				ToMinute:     30,
				ToHour:       12,
			},
		}}

	// Initial requested bucket as CRD
	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name: "couchbase-bucket-autocompaction-couchstore",
		},
		Spec: couchbasev2.CouchbaseBucketSpec{
			AutoCompaction: &crdAutoCompactionSettings,
			StorageBackend: couchbasev2.CouchbaseStorageBackendCouchstore,
		},
	}

	expectedPurgeInterval := to.Ptr(float64(2))

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	// Create the bucket
	bucketObj := e2eutil.MustNewBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	// Verify the initial settings are correct
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, expectedPurgeInterval, time.Minute)

	// Mutate the bucket auto-compaction setting
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().Remove("/spec/autoCompaction/databaseFragmentationThreshold/percent").Remove("/spec/autoCompaction/viewFragmentationThreshold/size").Replace("/spec/autoCompaction/viewFragmentationThreshold/percent", 65).Replace("/spec/autoCompaction/timeWindow/end", "17:30").Remove("/spec/autoCompaction/tombstonePurgeInterval"), time.Minute)

	// Update the expected settings to the new values. Values removed from the CRD should not be changed on the bucket
	expectedAutoCompactionSettings.Settings.DatabaseFragmentationThreshold.Percentage = 0 // Removed databaseFragmentationThreshold/percent
	expectedAutoCompactionSettings.Settings.ViewFragmentationThreshold.Size = 0           // Removed viewFragmentationThreshold/size
	expectedAutoCompactionSettings.Settings.ViewFragmentationThreshold.Percentage = 65    // Replaced viewFragmentationThreshold/percent with 65
	expectedAutoCompactionSettings.Settings.AllowedTimePeriod.ToHour = 17                 // Replaced timeWindow/end with 17:30
	expectedPurgeInterval = to.Ptr(float64(3))                                            // Removed tombstonePurgeInterval, value will be set to cluster default

	// Verify the settings have been correctly updated, with those that are removed inheriting values from the cluster
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, expectedPurgeInterval, time.Minute)

	// Delete the auto-compaction settings from the bucket CRD and expected settings
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().Remove("/spec/autoCompaction"), time.Minute)

	expectedAutoCompactionSettings.Enabled = false
	expectedAutoCompactionSettings.Settings = nil

	// Verify the auto-compaction settings have been removed from the cb bucket
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, nil, time.Minute)

	// Check the events match what we expect
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucket.Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketEdited, FuzzyMessage: bucket.Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketEdited, FuzzyMessage: bucket.Name},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestCreateEditDeleteCouchbaseBucketAutoCompactionSettingsMagmaBackend tests that auto-compaction settings configured at the bucket level are set on the couchbase bucket
// and that editing and removing settings will be correctly reflected by the bucket when it has a magma storage backend.
func TestCreateEditDeleteCouchbaseBucketAutoCompactionSettingsMagmaBackend(t *testing.T) {
	// Platform configuration
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).AtLeastVersion("7.1.0")

	clusterSize := constants.Size1

	// Expected bucket details after creation on couchbase server
	expectedAutoCompactionSettings := couchbaseutil.BucketAutoCompactionSettings{
		Enabled: true,
		Settings: &couchbaseutil.AutoCompactionAutoCompactionSettings{
			MagmaFragmentationThresholdPercentage: 15,
		}}

	// Initial requested bucket as CRD
	bucket := &couchbasev2.CouchbaseBucket{
		ObjectMeta: metav1.ObjectMeta{
			Name: "couchbase-bucket-autocompaction-magma",
			Annotations: map[string]string{
				"cao.couchbase.com/autoCompaction.magmaFragmentationPercentage": "15",
			},
		},
		Spec: couchbasev2.CouchbaseBucketSpec{
			MemoryQuota:    e2espec.NewResourceQuantityMi(1024),
			EvictionPolicy: couchbasev2.CouchbaseBucketEvictionPolicyFullEviction,
			StorageBackend: couchbasev2.CouchbaseStorageBackendMagma,
		},
	}

	// The default purge interval is 3 days.
	expectedPurgeInterval := to.Ptr(float64(3))

	cluster := clusterOptions().WithEphemeralTopology(clusterSize).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(1024)
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)

	// Create the bucket
	bucketObj := e2eutil.MustNewBucket(t, kubernetes, bucket)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, 2*time.Minute)
	e2eutil.MustWaitClusterStatusHealthy(t, kubernetes, cluster, 2*time.Minute)

	// Verify the initial settings are correct
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, expectedPurgeInterval, time.Minute)

	// Mutate the bucket auto-compaction setting
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().
		Replace("/metadata/annotations", map[string]string{"cao.couchbase.com/autoCompaction.magmaFragmentationPercentage": "45"}).
		Add("/spec/autoCompaction", &couchbasev2.AutoCompactionSpecBucket{TombstonePurgeInterval: &metav1.Duration{Duration: time.Duration(24) * time.Hour}}), time.Minute)

	// Update the expected settings to the new values.
	expectedAutoCompactionSettings.Settings.MagmaFragmentationThresholdPercentage = 45 // Updated the expected magma fragmentation percentage to the new expected value
	expectedPurgeInterval = to.Ptr(float64(1))                                         // Updated the expected purge interval to the new expected value

	// Verify the settings have been correctly updated, with those that are removed inheriting values from the cluster
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, expectedPurgeInterval, time.Minute)

	// Delete the auto-compaction settings from the bucket CRD and expected settings
	e2eutil.MustPatchBucket(t, kubernetes, bucketObj, jsonpatch.NewPatchSet().Remove("/spec/autoCompaction").Remove("/metadata/annotations"), time.Minute)

	expectedAutoCompactionSettings.Enabled = false
	expectedAutoCompactionSettings.Settings = nil

	// Verify the auto-compaction settings have been removed from the cb bucket
	e2eutil.MustVerifyCouchbaseBucketAutoCompactionSettings(t, kubernetes, cluster, bucket.Name, expectedAutoCompactionSettings, nil, time.Minute)

	// Check the events match what we expect
	expectedEvents := []eventschema.Validatable{
		e2eutil.ClusterCreateSequence(clusterSize),
		eventschema.Event{Reason: k8sutil.EventReasonBucketCreated, FuzzyMessage: bucket.Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketEdited, FuzzyMessage: bucket.Name},
		eventschema.Event{Reason: k8sutil.EventReasonBucketEdited, FuzzyMessage: bucket.Name},
	}

	ValidateEvents(t, kubernetes, cluster, expectedEvents)
}

// TestLowerBucketAndDataQuotaTogether lowers a bucket's memory quota and the data service
// quota in one change, and gives the memory to the index service. Server refuses a data quota
// below the buckets' current total, and an index raise that doesn't fit on the node until the data
// quota drops, so the bucket must shrink first and the quotas follow.
func TestLowerBucketAndDataQuotaTogether(t *testing.T) {
	// Platform configuration.
	f := framework.Global

	kubernetes, cleanup := f.SetupTest(t)
	defer cleanup()

	framework.Requires(t, kubernetes).CouchbaseBucket()

	// Create a 768Mi bucket on a 1024Mi data service quota.
	bucket := e2espec.DefaultBucket()
	bucket.Spec.MemoryQuota = e2espec.NewResourceQuantityMi(768)
	created := e2eutil.MustNewBucket(t, kubernetes, bucket)

	cluster := clusterOptions().WithEphemeralTopology(constants.Size1).Generate(kubernetes)
	cluster.Spec.ClusterSettings.DataServiceMemQuota = e2espec.NewResourceQuantityMi(1024)
	// Server allows 2048Mi of quotas in 2560Mi: the old data and new index quotas don't fit together.
	// The explicit request stops auto allocation swapping the pod when the quotas change.
	memory := corev1.ResourceList{corev1.ResourceMemory: *e2espec.NewResourceQuantityMi(2560)}
	cluster.Spec.Servers[0].Resources = corev1.ResourceRequirements{Requests: memory, Limits: memory}
	cluster = e2eutil.MustNewClusterFromSpec(t, kubernetes, cluster)
	e2eutil.MustWaitUntilBucketExists(t, kubernetes, cluster, bucket, time.Minute)

	// Pause so the operator sees every change in one reconcile, as if applied together.
	cluster = e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().Replace("/spec/paused", true), time.Minute)
	cluster = e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().Test("/status/controlPaused", true), time.Minute)
	e2eutil.MustPatchBucket(t, kubernetes, created, jsonpatch.NewPatchSet().Replace("/spec/memoryQuota", e2espec.NewResourceQuantityMi(256)), time.Minute)
	cluster = e2eutil.MustPatchCluster(t, kubernetes, cluster, jsonpatch.NewPatchSet().
		Replace("/spec/cluster/dataServiceMemoryQuota", e2espec.NewResourceQuantityMi(512)).
		Replace("/spec/cluster/indexServiceMemoryQuota", e2espec.NewResourceQuantityMi(1280)).
		Replace("/spec/paused", false), time.Minute)

	e2eutil.MustVerifyCouchbaseBucketMemoryQuota(t, kubernetes, cluster, bucket.Name, e2espec.NewResourceQuantityMi(256), 5*time.Minute)
	e2eutil.MustPatchCouchbaseInfo(t, kubernetes, cluster, jsonpatch.NewPatchSet().
		Test("/DataMemoryQuotaMB", int64(512)).
		Test("/IndexMemoryQuotaMB", int64(1280)), 10*time.Minute)
	e2eutil.MustWaitClusterStatusHealthyWithoutError(t, kubernetes, cluster, 5*time.Minute)
}
