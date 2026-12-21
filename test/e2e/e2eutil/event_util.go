/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package e2eutil

import (
	"fmt"
	"testing"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/eventschema"
	"github.com/couchbase/couchbase-operator/pkg/util/k8sutil"

	v1 "k8s.io/api/core/v1"
)

type EventList []v1.Event

var SwapRebalanceSequence = eventschema.Sequence{
	Validators: []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
		eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
		eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
		eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
	},
}

func (e EventList) Len() int {
	return len(e)
}

func (e EventList) Less(a, b int) bool {
	return e[a].FirstTimestamp.Before(&e[b].FirstTimestamp)
}

func (e EventList) Swap(a, b int) {
	e[a], e[b] = e[b], e[a]
}

func EventExistsInEventList(event *v1.Event, eventList EventList) bool {
	for i := range eventList {
		e := eventList[i]

		if EqualEvent(event, &e) {
			return true
		}
	}

	return false
}

func EqualEvent(e1, e2 *v1.Event) bool {
	return (e1.Type == e2.Type && e1.Reason == e2.Reason && e1.Message == e2.Message)
}

func LooseEqualEvent(e1, e2 *v1.Event) bool {
	return (e1.Type == e2.Type && e1.Reason == e2.Reason)
}

func NewMemberCreationFailedEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberCreationFailedEvent(name, cl)
}

func NewMemberAddEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberAddEvent(name, cl)
}

func NewUpgradeFinishedEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.UpgradeFinishedEvent(cl)
}

func NewMemberRemoveEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberRemoveEvent(name, cl)
}

func FailedAddNodeEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.FailedAddNodeEvent(name, cl)
}

func NewMemberDownEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberDownEvent(name, cl)
}

func NewMemberFailedOverEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberFailedOverEvent(name, cl)
}

// RollbackBelowSizeEvent is raised when a constrained rollback removes members before
// creating their replacements. The message names them, which depends on how far the
// upgrade got, so pair this with MustObserveClusterEventIgnoringMessage.
func RollbackBelowSizeEvent(cl *couchbasev2.CouchbaseCluster, method couchbasev2.RollbackMethod) *v1.Event {
	return k8sutil.ClusterRollbackBelowSizeEvent(cl, string(method), nil)
}

func ServicesMismatchEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.EventReasonServicesMismatchEvent(cl)
}

func RebalanceStartedEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.RebalanceStartedEvent(cl)
}

func SecuritySettingsUpdatedEvent(cl *couchbasev2.CouchbaseCluster, message string) *v1.Event {
	return k8sutil.SecuritySettingsUpdatedEvent(cl, message)
}

func RebalanceCompletedEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.RebalanceCompletedEvent(cl)
}

func RebalanceIncompleteEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.RebalanceIncompleteEvent(cl)
}

func MemberRecoveredEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberRecoveredEvent(name, cl)
}

func TLSUpdatedEvent(cl *couchbasev2.CouchbaseCluster, name string) *v1.Event {
	return k8sutil.TLSUpdatedEvent(cl, name)
}

func TLSInvalidEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.TLSInvalidEvent(cl)
}

func ReplicationAddedEvent(c *couchbasev2.CouchbaseCluster, remoteClusterName, srcBucketName, dstBucketName string) *v1.Event {
	remoteClusterName = applyXDCRRemoteClusterName(remoteClusterName)
	name := fmt.Sprintf("%s/%s/%s", remoteClusterName, srcBucketName, dstBucketName)

	return k8sutil.ReplicationAddedEvent(c, name)
}

func ReplicationRemovedEvent(c *couchbasev2.CouchbaseCluster, remoteClusterName, srcBucketName, dstBucketName string) *v1.Event {
	remoteClusterName = applyXDCRRemoteClusterName(remoteClusterName)
	name := fmt.Sprintf("%s/%s/%s", remoteClusterName, srcBucketName, dstBucketName)

	return k8sutil.ReplicationRemovedEvent(c, name)
}

func RemoteClusterAddedEvent(c *couchbasev2.CouchbaseCluster, remoteClusterName string) *v1.Event {
	remoteClusterName = applyXDCRRemoteClusterName(remoteClusterName)

	return k8sutil.RemoteClusterAddedEvent(c, remoteClusterName)
}

func RemoteClusterRemovedEvent(c *couchbasev2.CouchbaseCluster, remoteClusterName string) *v1.Event {
	remoteClusterName = applyXDCRRemoteClusterName(remoteClusterName)

	return k8sutil.RemoteClusterRemovedEvent(c, remoteClusterName)
}

func BucketEditedEvent(c *couchbasev2.CouchbaseCluster, bucket string) *v1.Event {
	return k8sutil.BucketEditEvent(bucket, c)
}

func BackupStartedEvent(c *couchbasev2.CouchbaseCluster, backup string) *v1.Event {
	return k8sutil.BackupStartEvent(backup, c)
}

func BackupCompletedEvent(c *couchbasev2.CouchbaseCluster, backup string) *v1.Event {
	return k8sutil.BackupCompleteEvent(backup, c)
}

func BackupMergeCompletedEvent(c *couchbasev2.CouchbaseCluster, backup string) *v1.Event {
	return k8sutil.BackupMergeCompletedEvent(backup, c)
}

func BackupFailedEvent(c *couchbasev2.CouchbaseCluster, backup string) *v1.Event {
	return k8sutil.BackupFailEvent(backup, c)
}

func BackupUpdatedEvent(c *couchbasev2.CouchbaseCluster, backup string) *v1.Event {
	return k8sutil.BackupUpdateEvent(backup, c)
}

func BackupRestoreStartedEvent(c *couchbasev2.CouchbaseCluster, restore string) *v1.Event {
	return k8sutil.BackupRestoreStartEvent(restore, c)
}

func BackupRestoreCompletedEvent(c *couchbasev2.CouchbaseCluster, restore string) *v1.Event {
	return k8sutil.BackupRestoreCompleteEvent(restore, c)
}

func BackupRestoreDeletedEvent(c *couchbasev2.CouchbaseCluster, restore string) *v1.Event {
	return k8sutil.BackupRestoreDeleteEvent(restore, c)
}

func AutoscaleUpEvent(cl *couchbasev2.CouchbaseCluster, configName string, from int, to int) *v1.Event {
	return k8sutil.AutoscaleUpEvent(cl, configName, from, to)
}

func AutoscaleDownEvent(cl *couchbasev2.CouchbaseCluster, configName string, from int, to int) *v1.Event {
	return k8sutil.AutoscaleDownEvent(cl, configName, from, to)
}

func ReconcileFailedEvent(cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.ReconcileFailedEvent(cl, fmt.Errorf("dummy error"))
}

func KVNodeCapacityHeldEvent(cl *couchbasev2.CouchbaseCluster, nodeCapacity, reserved uint64) *v1.Event {
	return k8sutil.KVNodeCapacityHeldEvent(cl, nodeCapacity, reserved)
}

func NewVolumeExpandStartedEvent(volumeName string, from string, to string, cl *couchbasev2.CouchbaseCluster) *v1.Event {
	return k8sutil.ExpandVolumeStartedEvent(volumeName, from, to, cl)
}

func NewMemberAddedEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberAddEvent(name, cl)
}

func NewMemberRemovedEvent(cl *couchbasev2.CouchbaseCluster, memberID int) *v1.Event {
	name := couchbaseutil.CreateMemberName(cl.Name, memberID)
	return k8sutil.MemberRemoveEvent(name, cl)
}

func UserEditedEvent(cl *couchbasev2.CouchbaseCluster, user *couchbasev2.CouchbaseUser) *v1.Event {
	return k8sutil.UserEditEvent(user.GetUserID(), cl)
}

func ClusterSettingsEditedEvent(cl *couchbasev2.CouchbaseCluster, settingName string) *v1.Event {
	return k8sutil.ClusterSettingsEditedEvent(settingName, cl)
}

func NewEncryptionKeyCreatedEvent(cl *couchbasev2.CouchbaseCluster, keyName string) *v1.Event {
	return k8sutil.EncryptionKeyCreatedEvent(cl, keyName)
}

func NewEncryptionKeyUpdatedEvent(cl *couchbasev2.CouchbaseCluster, keyName string) *v1.Event {
	return k8sutil.EncryptionKeyUpdatedEvent(cl, keyName)
}

// ClusterCreateSequence is a common function for generating cluster creation events.
func ClusterCreateSequence(size int) eventschema.Validatable {
	if size == 1 {
		return eventschema.Sequence{
			Validators: []eventschema.Validatable{
				eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
				eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
			},
		}
	}

	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			// The first pod is CBS-initialized, then the post topology reconcilers run, so a
			// rebalance mode write lands here before the remaining pods are CBS-added.
			eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
			eventschema.Repeat{
				Times:     size - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
		},
	}
}

// ClusterCreateSequenceWithCNG is a common function for generating cluster creation events
// when Cloud Native Gateway is enabled.  The first pod is CBS-initialized, then the post topology
// reconcilers run, so the CNG admin user is created (raising UserCreated when RBAC is managed)
// before the remaining pods are CBS-added.  A rebalance mode write may land either side of it.
func ClusterCreateSequenceWithCNG(size int) eventschema.Validatable {
	validators := []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonUserCreated, FuzzyMessage: k8sutil.CngAdminUserNamePrefix}},
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
	}

	if size > 1 {
		validators = append(validators,
			eventschema.Repeat{
				Times:     size - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited, FuzzyMessage: "file based rebalance"}},
		)
	}

	return eventschema.Sequence{Validators: validators}
}

// ClusterCreateSequenceWithNetworkChange is a common function for generating cluster creation
// events, when the first pod's network settings are updated and/or N2N encryption is enabled.
// The first pod is CBS-initialized, then the post topology reconcilers run, updating its network
// settings and enabling N2N encryption before the remaining pods are CBS-added.
func ClusterCreateSequenceWithNetworkChange(size int, networkChange bool, n2n *couchbasev2.NodeToNodeEncryptionType) eventschema.Validatable {
	validators := []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
	}

	if networkChange {
		validators = append(validators, eventschema.Event{Reason: k8sutil.EventNetworkSettingsModified})
	}

	return eventschema.Sequence{
		Validators: append(validators,
			EnableN2NEncryptionSequence(n2n),
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
			eventschema.Repeat{
				Times:     size - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
		),
	}
}

// ClusterCreateSequenceWithExposedFeatures is a common function for generating cluster
// creation events, with specific featuresets.
// With async pod creation, BucketCreated timing relative to rebalance is
// non-deterministic — it may fire before or after the initial rebalance
// depending on reconciler scheduling.
func ClusterCreateSequenceWithExposedFeatures(size int, _ ...couchbasev2.ExposedFeature) eventschema.Validatable {
	schema := eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
		},
	}

	if size > 1 {
		schema.Validators = append(schema.Validators,
			eventschema.Repeat{
				Times:     size - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketCreated}},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		)
	}

	// A single node cluster never rebalances on creation, so the bucket is created
	// straight after the member is added rather than around a rebalance. Callers
	// that pre create a bucket see the event here either way, so allow it for every
	// size.
	schema.Validators = append(schema.Validators,
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonBucketCreated}},
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
	)

	return schema
}

// ClusterCreateSequenceWithMutualTLS is a common function for generating cluster
// creation events, when mTLS is enabled.
//
// With async pod creation the operator CBS-initializes the first pod, then
// immediately enables mTLS client-auth (ClusterSettingsEdited) in that same
// reconcile cycle — before the remaining pods are CBS-added.  The expected
// event order is therefore:
//
//	NewMemberAdded(0) → ClusterSettingsEdited → NewMemberAdded(1…N-1) → Rebalance
func ClusterCreateSequenceWithMutualTLS(size int) eventschema.Validatable {
	if size == 1 {
		return eventschema.Sequence{
			Validators: []eventschema.Validatable{
				eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
				eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited},
				// A rebalance mode write is a second settings edit, either side of the mTLS one.
				eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
			},
		}
	}

	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			// First pod is CBS-initialized; enableMutualTLS fires on that reconcile cycle.
			eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited},
			// A rebalance mode write is a second settings edit, either side of the mTLS one.
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
			// Remaining pods are created and CBS-added asynchronously.
			eventschema.Repeat{
				Times:     size - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
		},
	}
}

// ClusterCreateSequenceWithN2N is a common function for generating cluster
// creation events, when N2N is enabled.
func ClusterCreateSequenceWithN2N(size int, encryptionType couchbasev2.NodeToNodeEncryptionType, ipv6 bool) eventschema.Validatable {
	validators := make([]eventschema.Validatable, 0, size+4)

	for i := 0; i < size; i++ {
		validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded})
	}

	if size > 1 {
		validators = append(validators,
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		)
	}

	if ipv6 {
		validators = append(validators, eventschema.Event{Reason: k8sutil.EventNetworkSettingsModified})
	}

	validators = append(validators, eventschema.Event{
		Reason:       k8sutil.EventReasonSecuritySettingsUpdated,
		FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModified,
	})

	// Control Plane Only is the default, anything else will change the mode.
	if encryptionType != couchbasev2.NodeToNodeControlPlaneOnly {
		validators = append(validators, eventschema.Event{
			Reason:       k8sutil.EventReasonSecuritySettingsUpdated,
			FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModeModified,
		})
	}

	// The Operator raises a ClusterSettingsEdited event when it applies the run's -rebalance-mode
	// to a new cluster, and where that lands relative to these events depends on how the reconcile
	// cycles fall.  It is optional because the write only happens when the requested mode differs
	// from what the server is already doing, and it goes last so that it is only tried once no
	// other member matches the event under the cursor, i.e. only for an event nothing else claims.
	validators = append(validators,
		eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonClusterSettingsEdited}},
	)

	// Note Set must only be given validators that consume a single event, as it
	// doesn't roll the event index back when a member fails to match.  Optional satisfies that:
	// it consumes exactly one event or none, rolling the index back itself on a miss.
	return eventschema.Set{Validators: validators}
}

// ClusterScaleUpSequence is a common function for generating cluster scaling up events.
func ClusterScaleUpSequence(size int) eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Repeat{
				Times:     size,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

func ClusterScaleUpSequenceWithMemberNames(names []string) eventschema.Validatable {
	var validators []eventschema.Validatable

	for _, name := range names {
		validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded, FuzzyMessage: name})
	}

	validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted})
	validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted})

	return eventschema.Sequence{
		Validators: validators,
	}
}

// ClusterScaleDownSequence is a common function for generating cluster scaling down events.
func ClusterScaleDownSequence(size int) eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Repeat{
				Times:     size,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

func ClusterScaleDownSequenceWithMemberNames(names []string) eventschema.Validatable {
	validators := []eventschema.Validatable{
		eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
	}

	for _, name := range names {
		validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved, FuzzyMessage: name})
	}

	validators = append(validators, eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted})

	return eventschema.Sequence{
		Validators: validators,
	}
}

// PodDownFailoverRecoverySequence is a common function for generating down/failover/recovery events.
// Observing the pod go down is optional, and not of any real consequence.  It's entirely possible
// that the pod is failed while the Operator is inactive for whatever reason.
// With async pod creation, the replacement pod (NewMemberAdded) may be created before
// or after MemberFailedOver completes.
func PodDownFailoverRecoverySequence() eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
			},
			eventschema.AnyOf{
				Validators: []eventschema.Validatable{
					// Pattern 1: Failover completes before replacement pod is added
					eventschema.Sequence{
						Validators: []eventschema.Validatable{
							eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
							eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
						},
					},
					// Pattern 2: Replacement pod added before failover completes (async)
					eventschema.Sequence{
						Validators: []eventschema.Validatable{
							eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
							eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
						},
					},
				},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

// PodRecoverySequenceAfterKilled checks the sequence in which pods goes down without removing
// the volumes and how they recover, followed by the rebalalnce which takes place.
func PodRecoverySequenceAfterKilled() eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
			},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
			},
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceIncomplete},
			},
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			},
		},
	}
}

// KubernetesUpgradeSequenceEphemeral is the expected even sequence for a Kubernets upgrade with
// an epehemeral cluster.  Note the down even is optional as the Operator may get evicted at
// the same time as a pod and miss the event as Couchbase has already failed over the pod.
func KubernetesUpgradeSequenceEphemeral(clusterSize int) eventschema.Validatable {
	return eventschema.RepeatAtLeast{
		Times: clusterSize,
		Validator: eventschema.Sequence{
			Validators: []eventschema.Validatable{
				eventschema.Optional{
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
				},
				eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
				eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
				eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			},
		},
	}
}

// ServerCrashRecoverySequence is generated when you kill NS server. Some older server versions may wait for a rebalance during recovery.
func ServerCrashRecoverySequence() eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			// The server instance may come back before being registered as down,
			// especially if the operator is dead that time.
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
			},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted}},
			eventschema.Optional{Validator: eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted}},
		},
	}
}

// PodDownWithPVCRecoverySequence is a common sequence when some pods are nuked with PVC
// storage attached and they can delta-recover.
func PodDownWithPVCRecoverySequence(clusterSize, victims int) eventschema.Validatable {
	events := eventschema.Sequence{}

	// With every pod gone the operator recreates all members at once, so none
	// are reported down.
	if victims == clusterSize {
		events.Validators = append(events.Validators, eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered}})
		victims = 0
	}

	events.Validators = append(events.Validators, eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Repeat{
				Times:     victims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
			},
			eventschema.Repeat{
				Times:     victims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
			},
			eventschema.Optional{
				Validator: eventschema.Sequence{
					Validators: []eventschema.Validatable{
						eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
						eventschema.Event{Reason: k8sutil.EventReasonRebalanceIncomplete},
						eventschema.Optional{
							Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed},
						},
					},
				},
			},
			// This may or may not happen on 6.5.0... :/
			eventschema.Optional{
				Validator: eventschema.Sequence{
					Validators: []eventschema.Validatable{
						eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
						eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
					},
				},
			},
		},
	})

	return events
}

// PodFailedOverWithPVCRecoverySequence is a common sequence when some pods are nuked with PVC
// storage attached and they can delta-recover after a failover event occurs.
func PodFailedOverWithPVCRecoverySequence(victims int) eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}}},
			// Depending on either server version, auto-failover timeout and where the reconciliation loop
			// is at when pods are failed over, we may or may not see member down events for the victims
			eventschema.Optional{
				Validator: eventschema.Repeat{
					Times:     victims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
				},
			},
			eventschema.Repeat{
				Times:     victims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
			},
			eventschema.Repeat{
				Times: victims,
				Validator: eventschema.Sequence{
					Validators: []eventschema.Validatable{
						eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
						eventschema.Optional{
							Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed},
						},
					},
				},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

// PodDownWithPVCRecoverySequenceWithEphemeral is shat to expect when the platform
// goes down with some ephemeral pods in the cluster.  The persistent pods will
// be recovered first, then the operator needs to failover the ephemeral pods and
// recreate them, they are gone as it is.
func PodDownWithPVCRecoverySequenceWithEphemeral(t *testing.T, clusterSize, persistentVictims, ephemeralVictims int, serverImage string) eventschema.Validatable {
	tag, err := k8sutil.CouchbaseVersion(serverImage)
	if err != nil {
		Die(t, err)
	}

	version, err := couchbaseutil.NewVersion(tag)
	if err != nil {
		Die(t, err)
	}

	// In CBS7 a forced failover ejects the member due to metadata inconsistencies,
	// so it behaves differently.
	if version.GreaterEqualString("7.0.0") {
		// With every pod gone the operator recreates all persistent members at once,
		// so only the ephemeral members are reported down.
		return eventschema.Sequence{
			Validators: []eventschema.Validatable{
				eventschema.Repeat{
					Times:     persistentVictims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
				},
				eventschema.Repeat{
					Times:     ephemeralVictims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
				},
				eventschema.Repeat{
					Times:     ephemeralVictims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
				},
				eventschema.Repeat{
					Times:     ephemeralVictims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
				},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			},
		}
	}

	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
			eventschema.Repeat{
				Times:     clusterSize - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
			},
			eventschema.Repeat{
				Times:     persistentVictims - 1,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
			},
			eventschema.Repeat{
				Times:     ephemeralVictims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
			},
			eventschema.Repeat{
				Times:     ephemeralVictims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Repeat{
				Times:     ephemeralVictims,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

// PodDownFailedWithPVCRecoverySequence is a common sequence when stateful pods are
// failed over but Couchbase before Operator recovery.
func PodDownFailedWithPVCRecoverySequence(victims int) eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Optional{
				Validator: eventschema.RepeatAtLeast{Times: 1, Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed}},
			},
			eventschema.Optional{
				Validator: eventschema.Repeat{
					Times:     victims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown},
				},
			},
			eventschema.Optional{
				Validator: eventschema.Repeat{
					Times:     victims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver},
				},
			},
			eventschema.Optional{
				Validator: eventschema.Repeat{
					Times:     victims,
					Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRecovered},
				},
			},
			eventschema.Optional{
				Validator: eventschema.Event{Reason: k8sutil.EventReasonReconcileFailed},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

func PodDownEphemeralWithForcedFailover(t *testing.T, victims int, serverImage string) eventschema.Validatable {
	tag, err := k8sutil.CouchbaseVersion(serverImage)
	if err != nil {
		Die(t, err)
	}

	version, err := couchbaseutil.NewVersion(tag)
	if err != nil {
		Die(t, err)
	}

	// In CBS7 a forced failover ejects the member due to metadata inconsistencies,
	// so it behaves differently.
	if version.GreaterEqualString("7.0.0") {
		return eventschema.Sequence{
			Validators: []eventschema.Validatable{
				eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown}},
				eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded}},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
				eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
			},
		}
	}

	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberDown}},
			eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberFailedOver}},
			eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded}},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Repeat{Times: victims, Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved}},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

func MultiNodeSwapRebalanceSequence(nodes int) eventschema.Validatable {
	return eventschema.Sequence{
		Validators: []eventschema.Validatable{
			eventschema.Repeat{
				Times:     nodes,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonNewMemberAdded},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceStarted},
			eventschema.Repeat{
				Times:     nodes,
				Validator: eventschema.Event{Reason: k8sutil.EventReasonMemberRemoved},
			},
			eventschema.Event{Reason: k8sutil.EventReasonRebalanceCompleted},
		},
	}
}

func EnableN2NEncryptionSequence(n2n *couchbasev2.NodeToNodeEncryptionType) eventschema.Validatable {
	if n2n == nil {
		return eventschema.Sequence{}
	}

	var enableEncryptionSequence []eventschema.Validatable
	if *n2n == couchbasev2.NodeToNodeControlPlaneOnly {
		enableEncryptionSequence = []eventschema.Validatable{
			eventschema.Event{Reason: k8sutil.EventReasonSecuritySettingsUpdated, FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModified},
		}
	} else {
		// Control Plane Only is the default, anything else means we change the mode back.
		enableEncryptionSequence = []eventschema.Validatable{
			eventschema.Event{Reason: k8sutil.EventReasonSecuritySettingsUpdated, FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModified},
			eventschema.Event{Reason: k8sutil.EventReasonSecuritySettingsUpdated, FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModeModified},
		}
	}

	return eventschema.Sequence{
		Validators: enableEncryptionSequence,
	}
}

func DisableN2NEncryptionSequence(n2n *couchbasev2.NodeToNodeEncryptionType) eventschema.Validatable {
	if n2n == nil {
		return eventschema.Sequence{}
	}

	var disableEncryptionSequence []eventschema.Validatable
	if *n2n != couchbasev2.NodeToNodeControlPlaneOnly {
		// Strict and All must be downgraded to Control Plane Only before disabling encryption.
		disableEncryptionSequence = append(disableEncryptionSequence, eventschema.Event{Reason: k8sutil.EventReasonSecuritySettingsUpdated, FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModeModified})
	}
	disableEncryptionSequence = append(disableEncryptionSequence, eventschema.Event{Reason: k8sutil.EventReasonSecuritySettingsUpdated, FuzzyMessage: k8sutil.SecuritySettingUpdatedN2NEncryptionModified})

	return eventschema.Sequence{
		Validators: disableEncryptionSequence,
	}
}
