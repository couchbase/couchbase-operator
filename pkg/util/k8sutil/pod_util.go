/*
Copyright 2017-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package k8sutil

import (
	"context"
	"encoding/json"
	goerrors "errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	couchbasev2 "github.com/couchbase/couchbase-operator/pkg/apis/couchbase/v2"
	"github.com/couchbase/couchbase-operator/pkg/client"
	"github.com/couchbase/couchbase-operator/pkg/errors"
	"github.com/couchbase/couchbase-operator/pkg/metrics"
	"github.com/couchbase/couchbase-operator/pkg/util/constants"
	"github.com/couchbase/couchbase-operator/pkg/util/couchbaseutil"
	"github.com/couchbase/couchbase-operator/pkg/util/diff"
	"github.com/couchbase/couchbase-operator/pkg/util/retryutil"
	"github.com/couchbase/couchbase-operator/pkg/util/scheduler"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	couchbaseTLSVolumeMountDir                = "/opt/couchbase/var/lib/couchbase/inbox"
	couchbaseTLSCAVolumeMountDir              = "/opt/couchbase/var/lib/couchbase/inbox/CA"
	CouchbaseKeyShadowVolumeMountDir          = "/opt/couchbase/var/lib/couchbase/key"
	CouchbaseConfigDir                        = "/opt/couchbase/var/lib/couchbase/config" // server settings and keys, on the node's volume
	couchbaseVolumeDefaultConfigDir           = "/opt/couchbase/var/lib/couchbase"
	CouchbaseVolumeMountLogsDir               = "/opt/couchbase/var/lib/couchbase/logs"
	couchbaseVolumeDefaultEtcDir              = "/opt/couchbase/etc"
	CouchbaseVolumeMountDataDir               = "/mnt/data"
	CouchbaseVolumeMountIndexDir              = "/mnt/index"
	defaultSubPathName                        = "default"
	etcSubPathName                            = "etc"
	prometheusPort                            = 9091
	metricsEndpointPath                       = "/metrics"
	readinessProbeEndpointPath                = "/readiness-probe"
	tlsSecretMountPath                        = "/var/run/secrets/couchbase.com/couchbase-tls"
	metricsTokenMountPath                     = "/var/run/secrets/couchbase.com/metrics-token"
	MetricsContainerName                      = "metrics"
	PodReadinessCondition                     = v1.PodConditionType("pod.couchbase.com/readiness")
	PodPendingExternalDNSCondition            = v1.PodConditionType("pod.couchbase.com/pending-external-dns")
	PodPendingInitializationCondition         = v1.PodConditionType("pod.couchbase.com/pending-initialization")
	PodPendingUpgradeBeforeEjectionCondition  = v1.PodConditionType("pod.couchbase.com/pending-upgrade-before-ejection")
	PodPendingEjectionCondition               = v1.PodConditionType("pod.couchbase.com/pending-ejection")
	CouchbaseLogSidecarContainerName          = "logging"
	CouchbaseAuditCleanupSidecarContainerName = "audit-cleanup"
	loggingSidecarMetadataMountDir            = "/etc/podinfo"
	loggingSidecarMetadataMountName           = "podinfo"
	loggingPort                               = 2020
	loggingTLSVolumePrefix                    = "logging-tls-"
	LoggingConfigurationFile                  = "fluent-bit.conf"
	passphraseScriptName                      = "tls-passphrase-script"
	passphraseScriptPath                      = "/opt/couchbase/var/lib/couchbase/scripts/"
	CloudNativeGatewayContainerName           = "cloud-native-gateway"
	CngTLSSecretMountPath                     = "/var/run/secrets/couchbase.com/couchbase-cng-tls"
	CngSelfSignedCertSecretNamePrefix         = "couchbase-cloud-native-gateway-self-signed-secret"
	CngAdminUserSecretPrefix                  = "couchbase-cloud-native-gateway-admin-secret"
	CngAdminUserNamePrefix                    = "cng-admin"
	CngVolumeName                             = "couchbase-cloud-native-gateway-volume"
	terminationGracePeriodSeconds             = 1200
)

type PodReadinessConfig struct {
	PodReadinessDelay  time.Duration
	PodReadinessPeriod time.Duration
}

// createPvcsForPod creates persistent volume claims for a pod with appropriate scheduling annotations.
func createPvcsForPod(client *client.Client, cluster *couchbasev2.CouchbaseCluster, pvcState *PersistentVolumeClaimState, serverGroup string, pod *v1.Pod) error {
	for _, pvc := range pvcState.create {
		// If the pod was explicitly scheduled then we need to keep note of the
		// availability zone in the persistent volume claim so it can be copied
		// back to a reconstructed pod.
		if serverGroup != "" {
			// Under an override the server group is a placement group, not an AZ; the real AZ is the
			// per-class zone selector from the pod template (required under an override). Without an
			// override the group IS the AZ. CSI topology must pin to the AZ, never the placement group.
			zone := serverGroup
			if cluster.ServerGroupLabel() != constants.ServerGroupLabel {
				zone = pod.Spec.NodeSelector[constants.ServerGroupLabel]
			}

			addServerGroupAnnotations(pvc, serverGroup, zone, cluster)
		}

		if _, err := createPersistentVolumeClaim(client, pvc, cluster.Namespace, cluster.AsOwner()); err != nil {
			return err
		}

		metrics.VolumeExpansionMetric.WithLabelValues(addOptionalLabelsToPodMetric(cluster, []string{cluster.Name, pvc.Name})...).Add(0)
	}
	return nil
}

// Creates pods with any PersistentVolumeClaims (PVCs)
// necessary for the Pod prior to creating the Pod.
func CreateCouchbasePod(ctx context.Context, client *client.Client, scheduler scheduler.Scheduler, cluster *couchbasev2.CouchbaseCluster, m couchbaseutil.Member, config couchbasev2.ServerConfig, readinessConfig PodReadinessConfig) (*v1.Pod, error) {
	// First work out what persistent volumes we need.
	pvcState, err := GetPodVolumes(client, m, cluster, config)
	if err != nil {
		return nil, err
	}

	// Next work out scheduling.  If an existing PVCs have been explicitly
	// scheduled to a specific server group we must reuse that.  If this isn't
	// set then we use the scheduler to balance the load across AZs.
	serverGroup := ""

	// Use member's image (set from pod/PVC or by upgrade logic)
	image := m.GetImage()
	if image == "" {
		// Fallback to spec image if member doesn't have image set (shouldn't happen)
		image = cluster.Spec.ServerClassCouchbaseImage(&config)
	}

	if pvcState != nil {
		// RecordedServerGroup holds the PVC's scheduling key value at creation time. Without
		// an override that is the AZ, so we can pin the replacement pod to the same slot.
		// Under an override it is the placement group — don't pin it; let the scheduler pick
		// any valid PG within the AZ (the AZ constraint is enforced via NodeSelector).
		if cluster.ServerGroupLabel() == constants.ServerGroupLabel {
			serverGroup = pvcState.RecordedServerGroup
		}

		if pvcState.Image != "" {
			image = pvcState.Image
		}
	}

	serverGroup, err = scheduler.Create(config.Name, m.Name(), serverGroup)
	if err != nil {
		return nil, err
	}

	log.Info("Creating pod", "cluster", cluster.NamespacedName(), "name", m.Name(), "image", image, "serverGroup", serverGroup, "config", config)

	err = EstablishCNGPrerequisites(client, cluster)
	if err != nil {
		return nil, err
	}

	// Create the actual pod specification.
	pod, err := CreateCouchbasePodSpec(m, cluster, config, serverGroup, pvcState, image, readinessConfig)
	if err != nil {
		return nil, err
	}

	// If servergroups aren't set, but a server group node selector is, the NullScheduler.Create() will return "",
	// but it's going to be scheduled on a node with the node selector, so we should add that annotation to the PVC.
	if serverGroup == "" {
		if group, ok := pod.Spec.NodeSelector[cluster.ServerGroupLabel()]; ok {
			serverGroup = group
		}
	}

	// Create PVCs if required.
	if pvcState != nil {
		if err := createPvcsForPod(client, cluster, pvcState, serverGroup, pod); err != nil {
			return nil, err
		}
	}

	metrics.PodRecoveryFailuresMetric.WithLabelValues(addOptionalLabelsToPodMetric(cluster, []string{cluster.Name, pod.Name})...).Add(0)
	metrics.PodRecoveriesMetric.WithLabelValues(addOptionalLabelsToPodMetric(cluster, []string{cluster.Name, pod.Name})...).Add(0)
	metrics.PodTimeSinceLastSuccessfulRecoveryMetric.WithLabelValues(addOptionalLabelsToPodMetric(cluster, []string{cluster.Name, pod.Name})...).Set(0)
	metrics.PodTimeSinceLastRecoveryAttemptMetric.WithLabelValues(addOptionalLabelsToPodMetric(cluster, []string{cluster.Name, pod.Name})...).Set(0)

	return CreatePod(ctx, client, cluster.Namespace, pod)
}

func EstablishCNGPrerequisites(client *client.Client, cluster *couchbasev2.CouchbaseCluster) error {
	// we need to create the self-signed certificate for CNG if they do not provide TLS and it doesn't already exist
	if cluster.Spec.Networking.CloudNativeGateway == nil {
		return nil
	}

	if cluster.Spec.Networking.CloudNativeGateway.TLS == nil {
		// check named cng self-signed secret exists
		selfCertSecretName := getSelfCertSecretName(cluster.Name)

		_, err := client.KubeClient.CoreV1().Secrets(cluster.Namespace).Get(context.Background(), selfCertSecretName, metav1.GetOptions{})
		if err != nil {
			// named secret not found, create a new one
			dnsName := ""
			if cluster.Spec.Networking.DNS != nil {
				dnsName = cluster.Spec.Networking.DNS.Domain
			}

			ssc, err := GenerateSelfSignedCert(cluster.Namespace, 10*365*24*time.Hour, dnsName)
			if err != nil {
				log.Error(err, "Error generating CNG self-signed certificate", "cluster", cluster.NamespacedName())
				return err
			}

			selfSignedSecret := &v1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: selfCertSecretName,
				},
				Data: map[string][]byte{
					"tls.crt": ssc.cert,
					"tls.key": ssc.key,
				},
			}

			_, err = client.KubeClient.CoreV1().Secrets(cluster.Namespace).Create(context.TODO(), selfSignedSecret, metav1.CreateOptions{})
			if err != nil {
				log.Error(err, "Error creating CNG self-signed certificate", "cluster", cluster.NamespacedName())
				return err
			}
		}
	}

	// check named cng admin user secret exists
	adminSecretName := getAdminUserSecretName(cluster.Name)

	_, err := client.KubeClient.CoreV1().Secrets(cluster.Namespace).Get(context.Background(), adminSecretName, metav1.GetOptions{})
	if err != nil {
		// named secret not found, create a new one
		username := generateUserName(cluster.Name)
		password := generateCouchbasePassword()

		cngAdminSecret := &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: adminSecretName,
			},
			Data: map[string][]byte{
				"username": username,
				"password": password,
			},
		}

		_, err = client.KubeClient.CoreV1().Secrets(cluster.Namespace).Create(context.TODO(), cngAdminSecret, metav1.CreateOptions{})
		if err != nil {
			log.Error(err, "Error creating CNG user", "cluster", cluster.NamespacedName())
			return err
		}
	}

	return nil
}

// pvcServerGroup returns the server group recorded on a persistent volume claim, falling
// back to the legacy ServerGroupLabel key for claims created before AnnotationServerGroup
// existed. Returns "" when neither is set.
func pvcServerGroup(pvc *v1.PersistentVolumeClaim) string {
	if group, ok := pvc.Annotations[constants.AnnotationServerGroup]; ok {
		return group
	}

	return pvc.Annotations[constants.ServerGroupLabel]
}

// PVCServerGroup returns the server group the operator recorded for a member's volume.
func PVCServerGroup(pvc *v1.PersistentVolumeClaim) string {
	return pvcServerGroup(pvc)
}

// PVCAvailabilityZone returns the zone the operator recorded for a member's volume.
func PVCAvailabilityZone(pvc *v1.PersistentVolumeClaim) string {
	return pvcAvailabilityZone(pvc)
}

// AddServerGroupAnnotations records a member's server group and zone on a volume the operator
// didn't create itself, the same way it does for its own volumes.
func AddServerGroupAnnotations(pvc *v1.PersistentVolumeClaim, serverGroup, zone string, cluster *couchbasev2.CouchbaseCluster) {
	addServerGroupAnnotations(pvc, serverGroup, zone, cluster)
}

// addServerGroupAnnotations records scheduling hints on a persistent volume claim. serverGroup is
// the striping dimension (the placement group under an override, else the AZ). zone is the real AZ
// the volume lives in — the CSI topology keys must point at the AZ, never the placement group, or
// the volume can't (re)bind. Without an override, zone equals serverGroup.
func addServerGroupAnnotations(pvc *v1.PersistentVolumeClaim, serverGroup, zone string, cluster *couchbasev2.CouchbaseCluster) {
	pvc.Annotations[constants.AnnotationServerGroup] = serverGroup

	// No AZ to record when there is no server group at all (zone unset, e.g. NullScheduler). Under an
	// override the zone is always set (the required per-class zone selector). Only record when known.
	if zone == "" {
		return
	}

	// Platform-neutral AZ key — what recoverability reads (durable, no spec.platform needed). The CSI
	// keys below are platform-specific, for the volume driver.
	pvc.Annotations[constants.AnnotationAvailabilityZone] = zone

	switch cluster.Spec.Platform {
	case couchbasev2.PlatformTypeAWS:
		pvc.Annotations[constants.EKSTopologyLabel] = zone
	case couchbasev2.PlatformTypeGCE:
		pvc.Annotations[constants.GKETopologyLabel] = zone
	case couchbasev2.PlatformTypeAzure:
		pvc.Annotations[constants.AzureTopologyLabel] = zone
	}
}

// PersistentVolumeClaimState contains all the information we could ever need about
// persistent volumes relating to a pod.
type PersistentVolumeClaimState struct {
	// pvcs is an ordered list of all PVCs.
	pvcs []*v1.PersistentVolumeClaim

	// create is a list of PVCs that needs creating.
	create []*v1.PersistentVolumeClaim

	// update is a list of PVCs that need updating.
	update []*v1.PersistentVolumeClaim

	// PVCs that are currently expanding.
	expanding []*v1.PersistentVolumeClaim

	// PVC names that are currently in failed resize state, along with error for failure.
	resizeFailed map[string]error

	// volumes is an ordered list of volumes to attach to the pod.
	volumes []v1.Volume

	// mounts is an ordered list of mounts to attach to the container.
	volumeMounts []v1.VolumeMount

	// RecordedServerGroup is the value stored in pvcServerGroup() on the existing PVCs
	// for this member — the scheduling key's value at PVC creation time. Without a label
	// override this equals the availability zone (group == AZ). Under an override it is
	// the placement group, so callers MUST guard on ServerGroupLabel() == ServerGroupLabel
	// before using this to pin a new pod (pinning to a PG defeats scheduler freedom).
	RecordedServerGroup string

	// diff records any changes to the specification.
	diff string

	// image records the exact image used for recovery.
	Image string
}

func NewPersistentVolumeClaimState() *PersistentVolumeClaimState {
	return &PersistentVolumeClaimState{
		resizeFailed: map[string]error{},
	}
}

// NeedsUpdate indicates whether any PVCs need updating.
// A PVC is an update candidate if its requested spec
// differs from currently deployed spec.
func (p *PersistentVolumeClaimState) NeedsUpdate() bool {
	return len(p.update) != 0 || len(p.create) != 0 || len(p.resizeFailed) != 0
}

// IsUpdated indicates whether specific PVC spec has been updated.
func (p *PersistentVolumeClaimState) IsUpdated(name string) bool {
	return p.lookup(name, p.update) != nil
}

// IsExpanding indicates whether PVC is expanding.
func (p *PersistentVolumeClaimState) IsExpanding(name string) bool {
	return p.lookup(name, p.expanding) != nil
}

// IsResizeFailed indicates whether PVC failed to resize.
func (p *PersistentVolumeClaimState) IsResizeFailed(name string) bool {
	for pvcName := range p.resizeFailed {
		if pvcName == name {
			return true
		}
	}

	return false
}

// GetReasonForResizeFailed returns the error reason for the resize failure.
func (p *PersistentVolumeClaimState) GetReasonForResizeFailed(name string) error {
	err, ok := p.resizeFailed[name]
	if !ok {
		return nil
	}

	return err
}

// Update fetches updated version of PVC and applies change.
func (p *PersistentVolumeClaimState) Update(client *client.Client, name string) (*v1.PersistentVolumeClaim, error) {
	if claim := p.lookup(name, p.update); claim != nil {
		return updatePersistentVolumeClaim(client, claim)
	}

	return nil, fmt.Errorf("%w: refusing to update claim (%s) since it does not exist", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), name)
}

func (p *PersistentVolumeClaimState) lookup(name string, pvcs []*v1.PersistentVolumeClaim) *v1.PersistentVolumeClaim {
	for _, pvc := range pvcs {
		if pvc.Name == name {
			return pvc
		}
	}

	return nil
}

// volumeExists checks if volume has been added to the list which is already known.
func (p *PersistentVolumeClaimState) volumeExists(name string) bool {
	for _, v := range p.volumes {
		if v.Name == name {
			return true
		}
	}

	return false
}

// Diff returns a diff of changes when PVCs are created or updated.
func (p *PersistentVolumeClaimState) Diff() string {
	return p.diff
}

// List returns list of PersistentVolumeClaims.
func (p *PersistentVolumeClaimState) List() []*v1.PersistentVolumeClaim {
	return p.pvcs
}

// addVolume takes a requested volume for a pod and interrogates Kubernetes
// in order to work out how to process it e.g. does it need to be created,
// updated, resized etc.
func (p *PersistentVolumeClaimState) addVolume(client *client.Client, required *v1.PersistentVolumeClaim, member couchbaseutil.Member, mountMapping volumeMount, expandable bool, expansionTimeout *int) error {
	// BUG: this returns an error we ignore, the PVC may actually exist but
	// be in a bad state.
	pvc, _ := findMemberPVC(client, member.Name(), mountMapping.mountPath)

	// If a PVC doesn't exist mark it for creation.
	if pvc == nil {
		p.pvcs = append(p.pvcs, required)
		p.create = append(p.create, required)

		d := diff.PrettyDiff(nil, required.Spec)
		p.diff += d

		return nil
	}

	p.pvcs = append(p.pvcs, pvc)

	// Set any scheduling hints.
	if group := pvcServerGroup(pvc); group != "" {
		p.RecordedServerGroup = group
	}

	if image, ok := pvc.Annotations[constants.PVCImageAnnotation]; ok {
		p.Image = image
	}

	existingSpec := v1.PersistentVolumeClaimSpec{}

	if annotation, ok := pvc.Annotations[constants.PVCSpecAnnotation]; ok {
		if err := json.Unmarshal([]byte(annotation), &existingSpec); err != nil {
			return errors.NewStackTracedError(err)
		}
	}

	// Determine if volume is in one of the following states.
	// update: due to mis-match between requested and existing specs.
	// expanding: due to mis-match between requested and existing status.
	// resizeFailed: volume is reporting resize failure events.
	if checkIfPVCRequiresUpdate(existingSpec, required.Spec) {
		// Applying required attributes to list of update PVC's to allow in place updates.
		// BUG: what if I change my storage class???
		updatedClaim := pvc.DeepCopy()
		updatedClaim.Spec.Resources = required.Spec.Resources
		updatedClaim.Annotations = required.Annotations

		// addServerGroupAnnotations stamps these only on PVC creation; `required` (built fresh for
		// the update) does not carry them, so blindly assigning required.Annotations would WIPE the
		// recovery/scheduling bookkeeping on a resize. Preserve them from the existing claim so a
		// volume expansion doesn't strand the pod's server-group / availability-zone pinning.
		for _, key := range []string{
			constants.AnnotationServerGroup,
			constants.AnnotationAvailabilityZone,
			constants.ServerGroupLabel,
			constants.EKSTopologyLabel,
			constants.GKETopologyLabel,
			constants.AzureTopologyLabel,
		} {
			if v, ok := pvc.Annotations[key]; ok {
				if updatedClaim.Annotations == nil {
					updatedClaim.Annotations = map[string]string{}
				}

				updatedClaim.Annotations[key] = v
			}
		}

		p.update = append(p.update, updatedClaim)

		d := diff.PrettyDiff(existingSpec, required.Spec)
		p.diff += d

		return nil
	}

	// When volume expansion is disabled then reconcile is complete.
	// Otherwise, will assume that a volume expansion is underway if the
	// volume status is larger than the size being requested.
	if !expandable {
		return nil
	}

	// Even when the annotations of existingSpec and required spec are the same,
	// it is possible that the requested storage capacity is not yet applied either
	// due to expansion being in progress, or user manually changing pvc request.
	actualSize := pvc.Status.Capacity[v1.ResourceStorage]
	requestedSize := pvc.Spec.Resources.Requests[v1.ResourceStorage]

	// If the requested size is less than or equal to what's actually there,
	// then we are not expanding, so we can exit early. This covers both
	// a correctly sized volume and an over-provisioned one.
	if requestedSize.Cmp(actualSize) <= 0 {
		return nil
	}

	// If we are here, then requestedSize > actualSize, so a resize is pending.
	log.V(1).Info("Volume expansion is enabled and PVC size is less than requested", "member", member.Name(), "actualSize", actualSize, "requestedSize", requestedSize)

	if err := checkVolumeResizeFailure(client, pvc, expansionTimeout); err != nil {
		if !goerrors.Is(err, errors.ErrVolumeResizeError) {
			return err
		}

		p.resizeFailed[pvc.Name] = err

		return nil
	}

	// failure event isn't reported so volume is still expanding
	p.expanding = append(p.expanding, required)

	return nil
}

// addVolumeMounts accepts a set of volume mappings for a pod and uses this
// to generate the required set of volume mounts to apply to the containers.
func (p *PersistentVolumeClaimState) addVolumeMounts(mountMappings volumeMountList) {
	for _, mountMapping := range mountMappings {
		// When reusing volumeMounts, a single volume name will associate the Pod with a list of mounts,
		// therefore we need to avoid having duplicate volume names (which is also invalid).
		if !p.volumeExists(mountMapping.persistentVolumeClaimName) {
			p.volumes = append(p.volumes, podVolumeSpecForClaim(mountMapping.persistentVolumeClaimName))
		}

		// Mount point for Pod Container spec to reference volume by name.
		if mountMapping.name == defaultVolumeMount {
			// Default mount consists of 2 mounts for default(config) and etc data
			configMount := v1.VolumeMount{
				Name:      mountMapping.persistentVolumeClaimName,
				MountPath: mountMapping.mountPath,
				SubPath:   defaultSubPathName,
			}

			etcMount := v1.VolumeMount{
				Name:      mountMapping.persistentVolumeClaimName,
				MountPath: couchbaseVolumeDefaultEtcDir,
				SubPath:   etcSubPathName,
			}

			p.volumeMounts = append(p.volumeMounts, configMount)
			p.volumeMounts = append(p.volumeMounts, etcMount)

			continue
		}

		p.volumeMounts = append(p.volumeMounts, v1.VolumeMount{
			Name:      mountMapping.persistentVolumeClaimName,
			MountPath: mountMapping.mountPath,
			SubPath:   mountMapping.subPath,
		})
	}
}

// generatePVC consumes the member, its server class configuration and generates the required
// PVC for a specific mount mapping for that member.
func generatePVC(cluster *couchbasev2.CouchbaseCluster, member couchbaseutil.Member, mount volumeMount, config couchbasev2.ServerConfig) (*v1.PersistentVolumeClaim, error) {
	cbImage := cluster.Spec.ServerClassCouchbaseImage(&config)
	version, err := CouchbaseVersion(cbImage)

	if err != nil {
		return nil, err
	}

	// every volume mount must have associated claim template
	// within the spec before we can add it to the pod
	pvc := cluster.Spec.GetVolumeClaimTemplate(mount.persistentVolumeClaimTemplateName)
	if pvc == nil {
		return nil, fmt.Errorf("%w: claim (%s) does not map to any claimTemplates", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), mount.persistentVolumeClaimTemplateName)
	}

	labels := map[string]string{
		constants.LabelApp:        constants.App,
		constants.LabelNode:       member.Name(),
		constants.LabelCluster:    cluster.Name,
		constants.LabelVolumeName: mount.persistentVolumeClaimTemplateName,
	}

	// Marks every volume that isn't a log volume, so a group snapshot can pick them out
	// with a simple label match. That kind of match can only check whether a label
	// equals a value, it has no way to check that a label is absent, so we mark the
	// volumes we want instead of the one we don't.
	if mount.mountPath != CouchbaseVolumeMountLogsDir {
		labels[constants.LabelDataVolume] = "true"
	}

	annotations := map[string]string{
		constants.AnnotationVolumeMountPath: mount.mountPath,
		constants.AnnotationVolumeNodeConf:  config.Name,
		constants.PVCImageAnnotation:        cbImage,
	}

	// Omit an unknown version; the image annotation still records what wrote the volume.
	if couchbaseutil.VersionKnown(version) {
		annotations[constants.CouchbaseVersionAnnotationKey] = version
	}

	// Merge our labels/annotations on top of any user defined ones.  We take
	// precedence.
	pvc.Labels = mergeLabels(pvc.Labels, labels)
	pvc.Annotations = mergeLabels(pvc.Annotations, annotations)

	ApplyBaseAnnotations(pvc)

	if gid := cluster.Spec.GetFSGroup(); gid != nil {
		pvc.Annotations["pv.beta.kubernetes.io/gid"] = fmt.Sprintf("%d", *gid)
	}

	pvc.Name = mount.persistentVolumeClaimName

	specJSON, err := json.Marshal(pvc.Spec)
	if err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	pvc.Annotations[constants.PVCSpecAnnotation] = string(specJSON)

	return pvc, nil
}

// MemberPersistentVolumeClaims returns the volumes the operator would make for a member, with
// the same names, labels and annotations. A restore uses it to make them again from snapshots.
func MemberPersistentVolumeClaims(cluster *couchbasev2.CouchbaseCluster, member couchbaseutil.Member, config couchbasev2.ServerConfig) ([]*v1.PersistentVolumeClaim, error) {
	if config.GetVolumeMounts() == nil {
		return nil, nil
	}

	mounts, err := getPathsToPersist(member, config.VolumeMounts)
	if err != nil {
		return nil, err
	}

	pvcs := make([]*v1.PersistentVolumeClaim, 0, len(mounts))

	for _, mount := range mounts {
		pvc, err := generatePVC(cluster, member, mount, config)
		if err != nil {
			return nil, err
		}

		// Volumes are only mounted by one pod at a time, the operator sets this when it creates them.
		pvc.Spec.AccessModes = []v1.PersistentVolumeAccessMode{v1.ReadWriteOnce}

		pvcs = append(pvcs, pvc)
	}

	return pvcs, nil
}

// Add a persistent volume to the pod spec for each spec.servers.volumeMounts.
// The volumes are first created via persistentVolumeClaims
// Volumes that already exist are reused.
func GetPodVolumes(client *client.Client, member couchbaseutil.Member, cluster *couchbasev2.CouchbaseCluster, config couchbasev2.ServerConfig) (*PersistentVolumeClaimState, error) {
	// No mounts are required, do nothing
	if config.GetVolumeMounts() == nil {
		return nil, nil
	}

	state := NewPersistentVolumeClaimState()

	mountMappings, err := getPathsToPersist(member, config.VolumeMounts)
	if err != nil {
		return nil, err
	}

	// reusableClaimMapping allows for association of a single pvc to multiple volumes
	// by tracking  when a pvc has already been defined for a specific path.
	reusableClaimMapping := map[string]*v1.PersistentVolumeClaim{}

	// requested mount mapping can differ from actual mount mapping as it factors in reusable volumes
	requestedMountMappings := volumeMountList{}

	for _, mountMapping := range mountMappings {
		// get template associated with this mount
		templateName := mountMapping.persistentVolumeClaimTemplateName
		claimTemplate := cluster.Spec.GetVolumeClaimTemplate(templateName)

		if claimTemplate == nil {
			return nil, fmt.Errorf("%w: claim (%s) does not map to any claimTemplates", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), mountMapping.persistentVolumeClaimTemplateName)
		}

		pvc, err := generatePVC(cluster, member, mountMapping, config)
		if err != nil {
			return nil, err
		}

		// reusable templates are not added to the list of volumes to create
		if _, ok := claimTemplate.Annotations[constants.LocalStorageAnnotation]; ok {
			// local volumes always use subpath
			mountMapping.subPath = string(mountMapping.name)

			if matchingPvc, exists := reusableClaimMapping[templateName]; exists {
				// add subPath annotations in order to determine later which paths are represented by this claim
				subpaths := matchingPvc.Annotations[constants.AnnotationVolumeMountSubPaths]
				matchingPvc.Annotations[constants.AnnotationVolumeMountSubPaths] = fmt.Sprintf("%s,%s", subpaths, mountMapping.mountPath)

				// associate the mount for this service with previously matching pvc
				mountMapping.persistentVolumeClaimName = matchingPvc.Name
				requestedMountMappings = append(requestedMountMappings, mountMapping)

				continue
			}

			// denote which pvc will represent this template for future volume mounts
			reusableClaimMapping[templateName] = pvc
			pvc.Annotations[constants.AnnotationVolumeMountSubPaths] = mountMapping.mountPath
		}

		expandable := cluster.Spec.IsVolumeExpansionEnabled(claimTemplate.Annotations)
		if err := state.addVolume(client, pvc, member, mountMapping, expandable, cluster.Spec.OnlineVolumeExpansionTimeoutInMins); err != nil {
			return nil, err
		}

		requestedMountMappings = append(requestedMountMappings, mountMapping)
	}

	// keep volume mounts sorted to avoid unexpected upgrades
	sort.Stable(requestedMountMappings)
	state.addVolumeMounts(requestedMountMappings)

	return state, nil
}

// volumeMountName is our internal, short name for a volume mount.
type volumeMountName string

const (
	defaultVolumeMount volumeMountName = "default"
	dataVolumeMount    volumeMountName = "data"
	indexVolumeMount   volumeMountName = "index"
	logsVolumeMount    volumeMountName = "logs"

	// Note: analytics names are dynamically generated as there can be more than one :/
	// This is just a prefix.
	analyticsVolumeMount volumeMountName = "analytics"
)

// volumeMount describes a volume mount for a specific service, for a specific pod.
type volumeMount struct {
	// nane is the human readable name of the service this mount belongs to.
	name volumeMountName

	// persistentVolumeClaimTemplateName is the template to use for generating
	// the persistent volume, this contains the size, and optionally the storage
	// class etc.
	persistentVolumeClaimTemplateName string

	// mountPath is where in the pod this could be mounted.
	mountPath string

	// persistentVolumeClaimName is the name of the PVC for this mount.
	persistentVolumeClaimName string

	// subPath is the location within the mounted volume to persist data.
	subPath string
}

func newVolumeMount(member couchbaseutil.Member, name volumeMountName, persistentVolumeClaimTemplateName string) volumeMount {
	return volumeMount{
		name:                              name,
		persistentVolumeClaimTemplateName: persistentVolumeClaimTemplateName,
		mountPath:                         pathForVolumeMountName(name),
		persistentVolumeClaimName:         NameForPersistentVolumeClaim(member.Name(), 0, name),
	}
}

// volumeMountList holds all the volume mounts for a pod, dependent on what volumes
// for what services are configured.  This is ORDERED to facilitate deterministic
// generation (i.e. don't use a map).
type volumeMountList []volumeMount

func (l volumeMountList) Len() int {
	return len(l)
}

func (l volumeMountList) Less(i, j int) bool {
	return strings.Compare(string(l[i].name), string(l[j].name)) < 0
}

func (l volumeMountList) Swap(i, j int) {
	l[i], l[j] = l[j], l[i]
}

// Get all paths that should be persisted within pod.
func getPathsToPersist(member couchbaseutil.Member, mounts *couchbasev2.VolumeMounts) (volumeMountList, error) {
	mountPaths := volumeMountList{}

	defaultClaim := mounts.DefaultClaim
	dataClaim := mounts.DataClaim
	indexClaim := mounts.IndexClaim
	analyticsClaims := mounts.AnalyticsClaims
	logsClaim := mounts.LogsClaim

	// var to test existence of non default/logs mounts
	hasSecondaryMounts := dataClaim != "" || indexClaim != "" || analyticsClaims != nil

	// If no default claim is given (this persists /etc) and other data are persisted,
	// that's going to lead to broken.  This *should* be handled by the DAC, however
	// there is no way of checking this at present without the DAC, which may not be
	// deployed by some users.
	if defaultClaim == "" && hasSecondaryMounts {
		return nil, fmt.Errorf("%w: other mounts cannot be used in without `default` mount", errors.NewStackTracedError(errors.ErrConfigurationInvalid))
	}

	// When logs volumes are specified, these need to be mututally exclusive with
	// all other volume claims.
	if logsClaim != "" {
		if defaultClaim != "" || hasSecondaryMounts {
			return nil, fmt.Errorf("%w: other mounts cannot be used in with `logs` mount", errors.NewStackTracedError(errors.ErrConfigurationInvalid))
		}

		mountPaths = append(mountPaths, newVolumeMount(member, logsVolumeMount, logsClaim))

		return mountPaths, nil
	}

	mountPaths = append(mountPaths, newVolumeMount(member, defaultVolumeMount, defaultClaim))

	if dataClaim != "" {
		mountPaths = append(mountPaths, newVolumeMount(member, dataVolumeMount, dataClaim))
	}

	if indexClaim != "" {
		mountPaths = append(mountPaths, newVolumeMount(member, indexVolumeMount, indexClaim))
	}

	for index, template := range analyticsClaims {
		mountPaths = append(mountPaths, newVolumeMount(member, volumeMountName(fmt.Sprintf("%s-%02d", analyticsVolumeMount, index)), template))
	}

	// Important note... this used to be a map map, not a list map.  As a result the
	// ordering of iteration was non-detemrinistic, and thus the pods were upgraded
	// all the time by accident.  A legacy hangover (read as hack) was we ordered the
	// mount names and iterated using that, so we need to maintain this behaviour in
	// order to prevent upgrading everyone's clusters for them.
	sort.Stable(mountPaths)

	return mountPaths, nil
}

// SnapshotMountPaths returns where each volume in mounts is mounted in the pod, leaving out
// logs, since a snapshot backup doesn't take those.
func SnapshotMountPaths(mounts *couchbasev2.VolumeMounts) []string {
	if mounts == nil || mounts.DefaultClaim == "" {
		return nil
	}

	paths := []string{pathForVolumeMountName(defaultVolumeMount)}

	if mounts.DataClaim != "" {
		paths = append(paths, pathForVolumeMountName(dataVolumeMount))
	}

	if mounts.IndexClaim != "" {
		paths = append(paths, pathForVolumeMountName(indexVolumeMount))
	}

	for index := range mounts.AnalyticsClaims {
		paths = append(paths, pathForVolumeMountName(volumeMountName(fmt.Sprintf("%s-%02d", analyticsVolumeMount, index))))
	}

	return paths
}

// SnapshotRestoreMember is a backed up member, and where the restore puts it in the target.
type SnapshotRestoreMember struct {
	// Name is the member's name.
	Name string

	// Config is the target's server class the member goes back into.
	Config *couchbasev2.ServerConfig

	// Snapshots is the snapshot taken of each of the member's volumes, by mount path.
	Snapshots map[string]string

	// ServerGroup and AvailabilityZone are where the member ran, empty for older runs.
	ServerGroup      string
	AvailabilityZone string
}

// SnapshotRestoreMembers returns every member in the run, sorted by name, each with
// the target's server class it goes back into. That's the class recorded on the run,
// or for older runs without it, the class whose volumes match the member's. The class
// must have the same volumes the member was backed up with, so every snapshot has a
// volume to go into. The validator and the restore both use it, so they always agree.
func SnapshotRestoreMembers(target *couchbasev2.CouchbaseCluster, run *couchbasev2.CouchbaseSnapshotBackupRun) ([]SnapshotRestoreMember, error) {
	byName := map[string]*SnapshotRestoreMember{}
	recorded := map[string]string{}

	for _, snapshot := range run.Status.Snapshots {
		if snapshot.MountPath == "" {
			return nil, fmt.Errorf("run %s doesn't record where member %s's volumes were mounted", run.Name, snapshot.Member)
		}

		member, ok := byName[snapshot.Member]
		if !ok {
			member = &SnapshotRestoreMember{Name: snapshot.Member, Snapshots: map[string]string{}}
			byName[snapshot.Member] = member
		}

		member.Snapshots[snapshot.MountPath] = snapshot.SnapshotName

		if snapshot.ServerClass != "" {
			recorded[snapshot.Member] = snapshot.ServerClass
		}

		if snapshot.ServerGroup != "" {
			member.ServerGroup = snapshot.ServerGroup
			member.AvailabilityZone = snapshot.AvailabilityZone
		}
	}

	members := make([]SnapshotRestoreMember, 0, len(byName))

	for _, member := range byName {
		paths := make([]string, 0, len(member.Snapshots))
		for path := range member.Snapshots {
			paths = append(paths, path)
		}

		layout := snapshotLayout(paths)

		if class := recorded[member.Name]; class != "" {
			member.Config = target.Spec.GetServerConfigByName(class)
			if member.Config == nil {
				return nil, fmt.Errorf("member %s was backed up in server class %s, which cluster %s doesn't have", member.Name, class, target.Name)
			}

			if classLayout := snapshotLayout(SnapshotMountPaths(member.Config.GetVolumeMounts())); classLayout != layout {
				return nil, fmt.Errorf("member %s was backed up with volumes [%s], but server class %s in cluster %s has [%s]", member.Name, layout, class, target.Name, classLayout)
			}
		} else {
			for i := range target.Spec.Servers {
				if snapshotLayout(SnapshotMountPaths(target.Spec.Servers[i].GetVolumeMounts())) == layout {
					member.Config = &target.Spec.Servers[i]
					break
				}
			}

			if member.Config == nil {
				return nil, fmt.Errorf("member %s was backed up with volumes [%s], but no server class in cluster %s has the same volumes", member.Name, layout, target.Name)
			}
		}

		members = append(members, *member)
	}

	sort.Slice(members, func(i, j int) bool { return members[i].Name < members[j].Name })

	return members, nil
}

// snapshotLayout returns the mount paths sorted and joined, so two layouts can be compared.
func snapshotLayout(paths []string) string {
	sorted := slices.Clone(paths)
	sort.Strings(sorted)

	return strings.Join(sorted, ", ")
}

func GetAnalyticsVolumePaths(mounts *couchbasev2.VolumeMounts) []string {
	paths := []string{}

	if mounts.AnalyticsClaims == nil {
		return paths
	}

	for index := range mounts.AnalyticsClaims {
		paths = append(paths, fmt.Sprintf("/mnt/%s-%02d", analyticsVolumeMount, index))
	}

	return paths
}

func pathForVolumeMountName(id volumeMountName) string {
	var path string

	switch id {
	case defaultVolumeMount:
		return couchbaseVolumeDefaultConfigDir
	case dataVolumeMount:
		path = CouchbaseVolumeMountDataDir
	case indexVolumeMount:
		path = CouchbaseVolumeMountIndexDir
	case logsVolumeMount:
		path = CouchbaseVolumeMountLogsDir
	default:
		if strings.Contains(string(id), string(analyticsVolumeMount)) {
			// path resolves to /mnt/analytics-00 when matching on analytics volume
			path = fmt.Sprintf("/mnt/%s", id)
		}
	}

	return path
}

// Creates custom PVC from the generic spec.
func createPersistentVolumeClaim(client *client.Client, claim *v1.PersistentVolumeClaim, namespace string, owner metav1.OwnerReference) (*v1.PersistentVolumeClaim, error) {
	// can be mounted read/write mode to exactly 1 host
	addOwnerRefToObject(claim, owner)

	claim.Spec.AccessModes = []v1.PersistentVolumeAccessMode{v1.ReadWriteOnce}

	pvc, err := client.KubeClient.CoreV1().PersistentVolumeClaims(namespace).Create(context.Background(), claim, metav1.CreateOptions{})
	if err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	return pvc, nil
}

// Updates existing PersistentVolumeClaim from required Spec.
func updatePersistentVolumeClaim(client *client.Client, claim *v1.PersistentVolumeClaim) (*v1.PersistentVolumeClaim, error) {
	// Only resources attribute of PersistentVolumeClaimSpec can be updated
	claim.Spec.AccessModes = []v1.PersistentVolumeAccessMode{v1.ReadWriteOnce}

	pvc, err := client.KubeClient.CoreV1().PersistentVolumeClaims(claim.Namespace).Update(context.Background(), claim, metav1.UpdateOptions{})
	if err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	return pvc, nil
}

func podVolumeSpecForClaim(claimName string) v1.Volume {
	return v1.Volume{
		Name: claimName,
		VolumeSource: v1.VolumeSource{
			PersistentVolumeClaim: &v1.PersistentVolumeClaimVolumeSource{
				ClaimName: claimName,
			},
		},
	}
}

// Delete pod and any associated persisted volumes
// when removeVolumes is 'true'.
func DeleteCouchbasePod(client *client.Client, namespace, name string, opts metav1.DeleteOptions, removeVolumes bool) error {
	if err := DeletePod(client, namespace, name, opts); err != nil {
		return err
	}

	if removeVolumes {
		if err := deletePodVolumes(client, name); err != nil {
			return err
		}
	}

	return nil
}

// list and delete persistent volumes associated with the member.
func deletePodVolumes(client *client.Client, memberName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	for _, pvc := range listMemberPVCS(client, memberName) {
		if err := client.KubeClient.CoreV1().PersistentVolumeClaims(pvc.Namespace).Delete(context.Background(), pvc.Name, CascadeDeleteOptions(0)); err != nil {
			return errors.NewStackTracedError(err)
		}

		name := pvc.Name

		// The PVC should be seen to disappear, or the member may be
		// 'brought back to life' by other code.
		callback := func() error {
			pvc, ok := client.PersistentVolumeClaims.Get(name)
			if !ok {
				return nil
			}

			if pvc.DeletionTimestamp != nil {
				return nil
			}

			return fmt.Errorf("%w: pvc %s not deleted", errors.NewStackTracedError(errors.ErrResourceExists), name)
		}

		if err := retryutil.Retry(ctx, time.Second, callback); err != nil {
			return err
		}
	}

	return nil
}

// list all PVC's belonging to the member.
func listMemberPVCS(client *client.Client, memberName string) (pvcs []*v1.PersistentVolumeClaim) {
	for _, pvc := range client.PersistentVolumeClaims.List() {
		if name, ok := pvc.Labels[constants.LabelNode]; ok && name == memberName {
			pvcs = append(pvcs, pvc)
		}
	}

	return
}

// MemberHasJoined returns true if any of the member's PVCs has the joined note.
func MemberHasJoined(client *client.Client, memberName string) bool {
	return hasJoinedNote(listMemberPVCS(client, memberName))
}

// hasJoinedNote returns true if any of the PVCs has the joined note.
func hasJoinedNote(pvcs []*v1.PersistentVolumeClaim) bool {
	for _, pvc := range pvcs {
		if _, ok := pvc.Annotations[constants.PVCJoinedAnnotation]; ok {
			return true
		}
	}

	return false
}

// MemberHasLogVolumes gets volumes for the named members and returns true
// if it has a log-only volume.
func MemberHasLogVolumes(client *client.Client, name string) bool {
	for _, pvc := range listMemberPVCS(client, name) {
		if pvc.Annotations == nil {
			return false
		}

		for key, value := range pvc.Annotations {
			if key == constants.AnnotationVolumeMountPath && value == CouchbaseVolumeMountLogsDir {
				return true
			}
		}
	}

	return false
}

// Names of persistent volume claims are combinations of
// Member name, mount type, and mount index.
// ie...: cb-example-0000-default-00, pvc-data-cb-example-0000-01-index.
func NameForPersistentVolumeClaim(memberName string, index int, mountName volumeMountName) string {
	return fmt.Sprintf("%s-%s-%02d", memberName, mountName, index)
}

// MaintainMutablePodConfiguration will preserve any annotations or labels that describe the metadata.
// Preserve any labels or annotations that are updated by other means, typically
// for pods this is only upgrades but also for Istio and similar third parties.
func MaintainMutablePodConfiguration(actual, requested *v1.Pod) {
	// Any duplicates are set based on what is in requested (overwriting actual/current)
	requested.Labels = mergeLabels(actual.Labels, requested.Labels)

	// We need to preserve some annotations particularly for upgrade so create a copy
	newAnnotations := mergeLabels(actual.Annotations, requested.Annotations)

	// Preserve the version as this dictates what labels and annotations are valid
	// for a specific operator version.  In particular for 2.2+ there is a label
	// that is added to say that Couchbase has been initialized, and thus cannot be
	// safely considered for deletion (this solves a deadlock where server doesn't
	// get fully configured and any attempts to get the cluster state are rejected
	// by server because it refuses to work properly until it has been configured).
	newAnnotations[constants.ResourceVersionAnnotation] = actual.Annotations[constants.ResourceVersionAnnotation]

	// The specification and couchbase server version are retained so that any
	// subsequent pod changes can be detected by the topology reconciler.  Not
	// doing this means that upgrades won't happen as they should.
	newAnnotations[constants.PodSpecAnnotation] = actual.Annotations[constants.PodSpecAnnotation]

	// Copy only if set, so a missing value isn't copied as empty.
	if version, ok := actual.Annotations[constants.CouchbaseVersionAnnotationKey]; ok {
		newAnnotations[constants.CouchbaseVersionAnnotationKey] = version
	}

	// Now use the copy as the version to set
	requested.Annotations = newAnnotations
}

// CreateCouchbasePodSpec creates an "idealized" pod specification.  This must be invariant
// across creations e.g. init containers are only needed during the initial creation and not
// required for recovery, therefore should not be done here.  We use this invariance property
// in order to trigger Couchbase upgrade sequences.  Pods are immutable so we use swap
// rebalances to upgrade not only the container version, but other attributes that are configurable
// in the server class pod policy, e.g. adding PVCs, scheduling constraints etc.
func CreateCouchbasePodSpec(m couchbaseutil.Member, cluster *couchbasev2.CouchbaseCluster, serverConfig couchbasev2.ServerConfig, serverGroupZone string, pvcState *PersistentVolumeClaimState, image string, readinessConfig PodReadinessConfig) (*v1.Pod, error) {
	// Create the standard Couchbase container image.
	container := couchbaseContainer(cluster, &serverConfig, image)

	// The readiness probe does a TCP check against Couchbase Server to determine
	// whether NS server is running.  It may not be actually functional, but it's
	// better than nothing, as people complain if there is no readiness.
	//
	// We use the TLS port (18091) for ALL clusters because:
	// 1. Port 18091 is the "common denominator" - always available in CB 7.0+
	// 2. Port 8091 can be disabled in strict TLS mode
	// 3. CB Server uses port 18091 for AddNode verification (node-to-node),
	//    so the pod should only be marked ready when 18091 is up
	// 4. This prevents the race condition where readiness passes on 8091
	//    but AddNode fails because 18091 isn't ready yet
	//
	// NOTE: This would've triggered a rolling upgrade of all server instances on older readiness probe ports, so we now have logic to ignore changes to the readiness probe port.
	// Any new pod that comes up will use 18091 while the old pod will continue to use 8091.
	port := AdminServicePortTLS

	container.ReadinessProbe = createReadinessProbe(port, readinessConfig)

	applyContainerStorage(&container, pvcState)

	// Use the user provided Pod template if provided.
	pod := &v1.Pod{}

	if serverConfig.Pod != nil {
		// Always copy from cached data, don't modify the cache.
		// Cache data is only updated when something has changed,
		// any changes you make will linger and cause unexpected
		// things to happen...
		podTemplate := serverConfig.Pod.DeepCopy()

		pod.ObjectMeta = podTemplate.ObjectMeta.ToObjectMeta()
		pod.Spec = podTemplate.Spec
	}

	// For metadata, override the name and merge the labels and annotations.
	pod.Name = m.Name()
	pod.Labels = mergeLabels(pod.Labels, createCouchbasePodLabels(m.Name(), cluster.Name, serverConfig))
	ApplyBaseAnnotations(pod)

	// Populate the main specification, overriding whatever the template specified.
	pod.Spec.Containers = []v1.Container{
		container,
	}
	pod.Spec.RestartPolicy = v1.RestartPolicyNever
	pod.Spec.Hostname = m.Name()
	pod.Spec.Subdomain = cluster.Name

	terminationGracePeriodSeconds := int64(terminationGracePeriodSeconds)
	pod.Spec.TerminationGracePeriodSeconds = &terminationGracePeriodSeconds

	if cluster.Spec.Security.PodSecurityContext != nil {
		// both cluster.Spec.SecurityContext (if present) and cluster.Spec.Security.PodSecurityContext
		// are equal.
		pod.Spec.SecurityContext = cluster.Spec.Security.PodSecurityContext
	} else {
		pod.Spec.SecurityContext = cluster.Spec.SecurityContext
	}

	pod.Spec.ReadinessGates = []v1.PodReadinessGate{
		{
			ConditionType: PodReadinessCondition,
		},
	}

	// This attribute can even be added later to manifest and that won't cause an error anymore
	// see reconcileServerGroups() for more details.
	globalServerGroup := serverConfig.ServerGroups

	// If serverGroupZone is empty,
	// the pod will be scheduled based ONLY on the matching AZs declared in manifest
	// for spec.serverGroups and spec.servers.serverGroups

	// NOTE: you could still get FailedScheduling if there is no node available with the ServerGroup label.
	// Any other way than describing the pod to know the error? Can we log it out via Fluent?
	if commonSg := couchbaseutil.FindFirstCommon(globalServerGroup, cluster.Spec.ServerGroups); commonSg != "" {
		if serverGroupZone == "" {
			serverGroupZone = commonSg
		}
	}

	applyPodScheduling(cluster, pod, serverGroupZone)
	applyPodNetworking(cluster, pod, m)
	applyPodStorage(pod, pvcState)

	if err := applyPodLogging(cluster, pod); err != nil {
		return nil, err
	}

	applyPodPassphraseVolumes(cluster, pod)

	// Note: anything using clients to look up state at this point, is probably doing
	// it wrong, gut feeling.
	// I agree,  That's why I'm removing it

	// adding Cloud Native Gateway gRPC proxy for the cb cluster.
	applyCloudNativeGateway(cluster, pod, &serverConfig)

	// Break out the detection and application of monitoring labels/annotations based on
	// what is enabled, server version, etc.
	applyMetadata(cluster, pod, &serverConfig)

	// If TLS is specified then add the certificate volume.
	if err := applyPodTLSConfiguration(cluster, pod, &serverConfig); err != nil {
		return nil, err
	}

	if err := applyPodKeyShadowSecret(cluster, pod, &serverConfig); err != nil {
		return nil, err
	}

	// Set the Couchbase version metadata.
	if err := SetCouchbaseVersionAndImage(pod, image); err != nil {
		return nil, err
	}

	// Add the original specification to the annotations, we will use this to upgrade
	// the pods when the specification differs.  We cannot rely on the Pod specification
	// being immutable once committed to Kubernetes as it may be subject to defaulting.
	// We work in exactly the same way as a `kubectl apply command`.
	specJSON, err := json.Marshal(pod.Spec)
	if err != nil {
		return nil, errors.NewStackTracedError(err)
	}

	pod.Annotations[constants.PodSpecAnnotation] = string(specJSON)

	if pvcState != nil {
		// If we are creating a default mount, then also create an init container to
		// copy Couchbase's etc directory onto the PVC.  Do this always to avoid surprises
		// the init command is idempotent.
		for _, pvc := range pvcState.pvcs {
			if isPathPersisted(pvc, couchbaseVolumeDefaultConfigDir) {
				initContainer := couchbaseInitContainer(cluster, pvc.Name, serverConfig, image)
				pod.Spec.InitContainers = append(pod.Spec.InitContainers, initContainer)

				// A volume made by a snapshot restore needs a node remap before Couchbase starts.
				if mark, ok := pvc.Annotations[constants.AnnotationSnapshotRestoreRemap]; ok {
					remap, err := couchbaseRemapInitContainer(cluster, pvc.Name, serverConfig, image, mark, pvc.Annotations[constants.AnnotationSnapshotRestoreRemapID])
					if err != nil {
						return nil, err
					}

					pod.Spec.InitContainers = append(pod.Spec.InitContainers, remap)
					pod.Spec.Volumes = append(pod.Spec.Volumes, remapListVolumes(cluster)...)
				}
			}
		}
	}

	// Add ownership information only if we are going to create the resource.
	addOwnerRefToObject(pod, cluster.AsOwner())

	return pod, nil
}

// createReadinessProbe creates an exec-based readiness probe for the Couchbase Server container.
// The probe uses bash's /dev/tcp to attempt a TCP connection from inside the pod's network
// namespace, trying IPv6 loopback first then IPv4 loopback. This approach works for all
// address family modes and survives address family migration without pod recreation:
//   - IPv4Only: CBS on 0.0.0.0 → ::1 fails, 127.0.0.1 succeeds
//   - IPv6Only: CBS on [::] → ::1 succeeds
//   - Priority/nil: CBS on both → ::1 succeeds
//
// TCP socket probes cannot be used because the kubelet executes them from the node's
// network namespace targeting pod.status.podIP, which may not match the family CBS listens on.
func createReadinessProbe(port int, readinessConfig PodReadinessConfig) *v1.Probe {
	return &v1.Probe{
		InitialDelaySeconds: int32(readinessConfig.PodReadinessDelay.Seconds()),
		TimeoutSeconds:      5,
		PeriodSeconds:       int32(readinessConfig.PodReadinessPeriod.Seconds()),
		FailureThreshold:    1,
		ProbeHandler: v1.ProbeHandler{
			Exec: &v1.ExecAction{
				Command: []string{
					"bash", "-c",
					fmt.Sprintf(
						"</dev/tcp/::1/%d || </dev/tcp/127.0.0.1/%d",
						port, port,
					),
				},
			},
		},
	}
}

func applyContainerStorage(container *v1.Container, pvcState *PersistentVolumeClaimState) {
	if pvcState == nil {
		return
	}

	container.VolumeMounts = pvcState.volumeMounts
}

// applyPodScheduling adds any scheduling to place the pods in the right place.
func applyPodScheduling(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, serverGroupZone string) {
	// If anti-affinity is set then ensure no two pods from the same cluster
	// run on the same hosts.
	if cluster.Spec.AntiAffinity {
		// populate a new PodAntiAffinity enforcing no two cb pods on same node.
		podAntiAffinity := ApplyPodAntiAffinityForCluster(cluster.Name)

		if pod.Spec.Affinity == nil {
			// initialise new Affinity
			pod.Spec.Affinity = &v1.Affinity{}
		}

		if pod.Spec.Affinity.PodAntiAffinity == nil {
			// initialise new PodAntiAffinity
			pod.Spec.Affinity.PodAntiAffinity = &v1.PodAntiAffinity{}
		}
		// append to existing
		pod.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution =
			append(pod.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, podAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution...)
	}

	// Add or override any scheduling operation.  Server group will be set when
	// we are recovering from a pod deletion, and we have to place the pod in the
	// same AZ as the volume from which it is recovering.  Pods are scheduled where
	// they want, irrespective of existing volumes (is this still the case??)
	if serverGroupZone != "" {
		if pod.Spec.NodeSelector == nil {
			pod.Spec.NodeSelector = map[string]string{}
		}
		pod.Spec.NodeSelector[cluster.ServerGroupLabel()] = serverGroupZone
	}
	// Under an override the pod's availability-zone selector (topology.kubernetes.io/zone) comes from
	// the server class pod template, which is required and already applied to the pod — so pod and
	// volume always land in the same AZ.
}

// applyPodNetworking adds any network specific hacks required to work.
func applyPodNetworking(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, m couchbaseutil.Member) {
	if cluster.IsExternalMigrationCluster() {
		if pod.Spec.HostAliases == nil {
			pod.Spec.HostAliases = []v1.HostAlias{}
		}

		// Add host alias to allow us to map the DNS name to the pod IP
		pod.Spec.HostAliases = append(pod.Spec.HostAliases, v1.HostAlias{
			IP: "127.0.0.1",
			Hostnames: []string{
				GetDNSName(cluster, m.Name()),
			},
		})

		// Annotate with the pod DNS name.
		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}

		pod.Annotations[constants.CouchbaseHostnameAnnotation] = GetDNSName(cluster, m.Name())
		pod.Annotations[constants.PodTLSAnnotation] = constants.EnabledValue
	}

	if cluster.Spec.Networking.ImprovedHostNetwork && cluster.Spec.Networking.InitPodsWithNodeHostname {
		pod.Spec.HostNetwork = true
		pod.Spec.DNSPolicy = v1.DNSClusterFirstWithHostNet
	}

	// If we are in istio mode, add in DNS configuration to avoid hairpinning
	// which causes death with mTLS enabled.  Also note that Analytics is broke
	// with this until 6.5.1.
	if cluster.Spec.Networking.NetworkPlatform == nil {
		return
	}

	if *cluster.Spec.Networking.NetworkPlatform != couchbasev2.NetworkPlatformIstio {
		return
	}

	pod.Spec.HostAliases = []v1.HostAlias{
		{
			IP: "127.0.0.1",
			Hostnames: []string{
				"localhost",
				m.GetDNSName(),
			},
		},
	}
}

// applyPodStorage adds any storage options to the pod.
func applyPodStorage(pod *v1.Pod, pvcState *PersistentVolumeClaimState) {
	if pvcState == nil {
		return
	}

	pod.Spec.Volumes = append(pod.Spec.Volumes, pvcState.volumes...)
}

// applyCloudNativeGateway adds a Cloud Native Gateway for gRPC access to the cb cluster.
func applyCloudNativeGateway(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, conf *couchbasev2.ServerConfig) {
	// If cloudNativeGateway is enabled add the necessary sidecars.
	if cluster.Spec.Networking.CloudNativeGateway == nil {
		return
	}

	tag, err := CouchbaseVersion(cluster.Spec.ServerClassCouchbaseImage(conf))
	if err == nil {
		if minSrvVerForCNG, err := couchbaseutil.VersionAfter(tag, constants.MinimumCouchbaseVersionForCNG); !minSrvVerForCNG && err == nil {
			log.Info("[WARN] invalid couchbase server version for cloud native gateway support. Check server version.", "cluster", cluster.NamespacedName(), "Minimum version needed", constants.MinimumCouchbaseVersionForCNG)
			return
		}
	}

	cngContainer := createCloudNativeGatewayContainer(cluster, pod)

	pod.Spec.Volumes = append(pod.Spec.Volumes, createCNGVolume(cluster))
	pod.Spec.Containers = append(pod.Spec.Containers, cngContainer)
	pod.Labels = mergeLabels(pod.Labels, map[string]string{constants.LabelCloudNativeGateway: constants.EnabledValue})
}

// applyCloudNativeGatewayPodTLSProvided adds Cloud Native Gateway server TLS certs and keys to volumes and mounts them.
// It mounts the shadow secret rather than the user-supplied secret directly, so that changes to the
// user-supplied secret's contents don't require the pod to be recreated.
func applyCloudNativeGatewayPodTLSProvided(cluster *couchbasev2.CouchbaseCluster, container *v1.Container, pod *v1.Pod) {
	addSecretToPodVolume(container, pod, CngVolumeName, CNGShadowTLSSecretName(cluster))
}

func getSelfCertSecretName(clusterName string) string {
	return fmt.Sprintf("%s-%s", CngSelfSignedCertSecretNamePrefix, clusterName)
}

func getAdminUserSecretName(clusterName string) string {
	return fmt.Sprintf("%s-%s", CngAdminUserSecretPrefix, clusterName)
}

func applyCloudNativeGatewayAdminSecret(cluster *couchbasev2.CouchbaseCluster, container *v1.Container) {
	adminSecretName := getAdminUserSecretName(cluster.Name)
	addAdminSecretToContainerEnvVars(container, adminSecretName)
}

func addAdminSecretToContainerEnvVars(container *v1.Container, adminSecretName string) {
	container.Env = append(container.Env, v1.EnvVar{
		Name: "STG_CB_USER",
		ValueFrom: &v1.EnvVarSource{
			SecretKeyRef: &v1.SecretKeySelector{
				LocalObjectReference: v1.LocalObjectReference{
					Name: adminSecretName,
				},
				Key: "username",
			},
		},
	})
	container.Env = append(container.Env, v1.EnvVar{
		Name: "STG_CB_PASS",
		ValueFrom: &v1.EnvVarSource{
			SecretKeyRef: &v1.SecretKeySelector{
				LocalObjectReference: v1.LocalObjectReference{
					Name: adminSecretName,
				},
				Key: "password",
			},
		},
	})
}

const (
	charSet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#$%^&*(){}[]|"
)

func generateCouchbasePassword() []byte {
	size := rand.Intn(85) + 15
	passwordBytes := make([]byte, size)

	for i := range passwordBytes {
		passwordBytes[i] = charSet[rand.Intn(len(charSet))]
	}

	password := string(passwordBytes)
	upper := true
	lower := true
	special := true
	digit := true

	policy := couchbasev2.PasswordPolicySpec{
		EnforceUppercase:    &upper,
		EnforceLowercase:    &lower,
		EnforceDigits:       &digit,
		EnforceSpecialChars: &special,
	}

	if PasswordCompliesWithCouchbasePasswordPolicy(&policy, password) {
		return passwordBytes
	}

	return generateCouchbasePassword()
}

var allowedSpecials = map[rune]struct{}{
	'@': {}, '%': {}, '+': {}, '/': {}, '\'': {}, '\\': {}, '"': {},
	'!': {}, '#': {}, '$': {}, '^': {}, '?': {}, ':': {}, ',': {},
	'(': {}, ')': {}, '{': {}, '}': {}, '[': {}, ']': {}, '~': {},
	'`': {}, '-': {}, '_': {},
}

func PasswordCompliesWithCouchbasePasswordPolicy(policy *couchbasev2.PasswordPolicySpec, password string) bool {
	if policy == nil {
		return true
	}

	if policy.MinLength != nil && len(password) < *policy.MinLength {
		return false
	}

	hasUpper := false
	hasLower := false
	hasSpecial := false
	hasDigit := false

	for _, c := range password {
		if unicode.IsUpper(c) {
			hasUpper = true
		}

		if unicode.IsLower(c) {
			hasLower = true
		}

		if unicode.IsDigit(c) {
			hasDigit = true
		}

		if _, ok := allowedSpecials[c]; ok {
			hasSpecial = true
		}
	}

	if policy.EnforceDigits != nil && *policy.EnforceDigits && !hasDigit {
		return false
	}

	if policy.EnforceLowercase != nil && *policy.EnforceLowercase && !hasLower {
		return false
	}

	if policy.EnforceUppercase != nil && *policy.EnforceUppercase && !hasUpper {
		return false
	}

	if policy.EnforceSpecialChars != nil && *policy.EnforceSpecialChars && !hasSpecial {
		return false
	}

	return true
}

func generateUserName(clusterName string) []byte {
	return []byte(fmt.Sprintf("%s@%s", CngAdminUserNamePrefix, clusterName))
}

// applyCloudNativeGatewayPodTLSSelfCert adds Cloud Native Gateway server TLS certs and keys from secret to volumes and mounted
// by generating a self-signed cert and creating the secret, if doesn't exist already.
func applyCloudNativeGatewayPodTLSSelfCert(cluster *couchbasev2.CouchbaseCluster, container *v1.Container, pod *v1.Pod) {
	// check named cng self-signed secret exists
	selfCertSecretName := getSelfCertSecretName(cluster.Name)

	addSecretToPodVolume(container, pod, CngVolumeName, selfCertSecretName)
}

// addSecretToPodVolume adds the cng server secret name to a volume which then gets added to the pod.
func addSecretToPodVolume(container *v1.Container, pod *v1.Pod, volumeName, secretName string) {
	// volume finds the secret by name to be used.
	volume := v1.Volume{
		Name: volumeName,
		VolumeSource: v1.VolumeSource{
			Secret: &v1.SecretVolumeSource{
				SecretName: secretName,
			},
		},
	}
	pod.Spec.Volumes = append(pod.Spec.Volumes, volume)

	// mount the secret volume
	volumeMount := v1.VolumeMount{
		Name:      volumeName,
		ReadOnly:  true,
		MountPath: CngTLSSecretMountPath,
	}
	container.VolumeMounts = append(container.VolumeMounts, volumeMount)
	container.Args = append(container.Args,
		"--cert", fmt.Sprintf("%s/tls.crt", CngTLSSecretMountPath),
		"--key", fmt.Sprintf("%s/tls.key", CngTLSSecretMountPath),
	)
}

func applyMetadata(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, conf *couchbasev2.ServerConfig) {
	// Are we using a version of Server that has its own metrics exporter
	serverVersionPrometheus := false

	tag, err := CouchbaseVersion(cluster.Spec.ServerClassCouchbaseImage(conf))
	if err == nil {
		serverVersionPrometheus, _ = couchbaseutil.VersionAfter(tag, "7.0.0")
	}

	// Do we have the logging side car enabled
	loggingEnabled := cluster.Spec.Logging.Server != nil && cluster.Spec.Logging.Server.Enabled

	// Set up the Prometheus exporter values as the defaults
	metricsPath := metricsEndpointPath
	metricsPort := strconv.Itoa(int(prometheusPort))

	// If we're using CBS 7 then assume it takes precedence over exporter
	if serverVersionPrometheus {
		// As always documentation is hard to come across but this appears to be the metrics path for CBS 7+
		// :8091/metrics or :18091/metrics
		metricsPort = strconv.Itoa(AdminServicePort)

		if cluster.IsTLSEnabled() {
			metricsPort = strconv.Itoa(AdminServicePortTLS)
		}
	} else if loggingEnabled {
		// logging metrics are only used if exporter and CBS 7 are not in place
		metricsPath = "/api/v1/metrics/prometheus"
		metricsPort = strconv.Itoa(loggingPort)
	}

	// Check for TLS to determine scheme, http or https
	metricsScheme := "http"
	if cluster.IsTLSEnabled() {
		metricsScheme = "https"
	}

	// Set up the annotations to apply by default
	annotations := map[string]string{
		// If we have at least one then we want to scrape, if not we want to make sure we disable scraping
		constants.AnnotationPrometheusScrape: strconv.FormatBool(serverVersionPrometheus || loggingEnabled),
		constants.AnnotationPrometheusPath:   metricsPath,
		constants.AnnotationPrometheusPort:   metricsPort,
		constants.AnnotationPrometheusScheme: metricsScheme,
	}

	if loggingEnabled {
		// Add a suggested parser to help with Fluent Bit usage as a daemonset
		// https://docs.fluentbit.io/manual/pipeline/filters/kubernetes#kubernetes-annotations
		annotations["fluentbit.io/parser_stdout-"+CouchbaseLogSidecarContainerName] = "couchbase_sidecar"
	}

	pod.Annotations = mergeLabels(pod.Annotations, annotations)
}

func getLoggingMount(container *v1.Container) *v1.VolumeMount {
	for i, mount := range container.VolumeMounts {
		if mount.MountPath != CouchbaseVolumeMountLogsDir && mount.MountPath != couchbaseVolumeDefaultConfigDir {
			continue
		}

		return &container.VolumeMounts[i]
	}

	return nil
}

// applyPodPassphraseVolumes adds private key and configmap to Pod as volume mounts.
func applyPodPassphraseVolumes(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod) {
	if !cluster.IsTLSScriptPassphraseEnabled() {
		return
	}

	container, _ := GetCouchbaseContainer(pod)
	container.VolumeMounts = append(container.VolumeMounts, v1.VolumeMount{
		Name:      passphraseScriptName,
		MountPath: passphraseScriptPath,
	}, v1.VolumeMount{
		Name:      constants.CouchbaseTLSPassphraseKey,
		ReadOnly:  true,
		MountPath: tlsSecretMountPath,
	})

	passphraseSecretName := PassphraseKeySecretName(cluster)

	// ensure group users can execute script as we may be subject to fsGroup
	var chmod int32 = 0555

	pod.Spec.Volumes = append(pod.Spec.Volumes,
		v1.Volume{
			Name: passphraseScriptName,
			VolumeSource: v1.VolumeSource{
				ConfigMap: &v1.ConfigMapVolumeSource{
					LocalObjectReference: v1.LocalObjectReference{Name: passphraseSecretName},
					DefaultMode:          &chmod,
				},
			},
		},
		v1.Volume{
			Name: constants.CouchbaseTLSPassphraseKey,
			VolumeSource: v1.VolumeSource{
				Secret: &v1.SecretVolumeSource{
					SecretName: passphraseSecretName,
				},
			},
		})
}

func applyPodLogging(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod) error {
	fbs := cluster.Spec.Logging.Server

	if fbs == nil || !fbs.Enabled {
		return nil
	}

	// Iterate over mounts to find the one we need for logs
	container, _ := GetCouchbaseContainer(pod)
	mount := getLoggingMount(container)

	if mount == nil {
		return errors.NewStackTracedError(errors.ErrNoLoggingVolume)
	}

	sidecarConfig := fbs.Sidecar

	// Set up the volume containing the Secret contents to configure the sidecar
	configVolumeMount := v1.VolumeMount{
		Name:      fbs.ConfigurationName,
		MountPath: sidecarConfig.ConfigurationMountPath,
		ReadOnly:  true,
	}

	// Ensure we specify the configuration file to use - fixed currently.
	configFile := filepath.Join(sidecarConfig.ConfigurationMountPath, LoggingConfigurationFile)

	// Set up a duplicate volume mount but make sure to set it read-only
	readonlyLogsMount := mount.DeepCopy()
	readonlyLogsMount.ReadOnly = true

	// If we have the default mount then extend further to only provide the logs sub-path
	if mount.MountPath == couchbaseVolumeDefaultConfigDir {
		readonlyLogsMount.SubPath = defaultSubPathName + "/logs"
		readonlyLogsMount.MountPath = CouchbaseVolumeMountLogsDir
	}

	// Optional resource requirements - either left nil or set to what is provided.
	var loggingResources v1.ResourceRequirements

	if sidecarConfig.Resources != nil {
		loggingResources = *sidecarConfig.Resources
	}

	// The volume holding pod meta-data for use by the sidecar
	metaDataVolueMount := v1.VolumeMount{
		Name:      loggingSidecarMetadataMountName,
		MountPath: loggingSidecarMetadataMountDir,
		ReadOnly:  true,
	}

	// Create a side car container to retrieve the logs.
	loggingContainer := v1.Container{
		Name:  CouchbaseLogSidecarContainerName,
		Image: sidecarConfig.Image,
		VolumeMounts: []v1.VolumeMount{
			*readonlyLogsMount,
			configVolumeMount,
			metaDataVolueMount,
		},
		Env: []v1.EnvVar{
			// Where the logs are we want to consume.
			{
				Name:  "COUCHBASE_LOGS",
				Value: CouchbaseVolumeMountLogsDir,
			},
			// The area to watch for updates to restart on.
			{
				Name:  "COUCHBASE_LOGS_DYNAMIC_CONFIG",
				Value: sidecarConfig.ConfigurationMountPath,
			},
			// The actual location of the config file - required even though part of the Secret.
			{
				Name:  "COUCHBASE_LOGS_CONFIG_FILE",
				Value: configFile,
			},
			// The location of the metadata we provide from k8s.
			{
				Name:  "COUCHBASE_K8S_CONFIG_DIR",
				Value: loggingSidecarMetadataMountDir,
			},
			{
				Name: "POD_NAME",
				ValueFrom: &v1.EnvVarSource{
					FieldRef: &v1.ObjectFieldSelector{
						FieldPath: "metadata.name",
					},
				},
			},
			{
				Name: "POD_NAMESPACE",
				ValueFrom: &v1.EnvVarSource{
					FieldRef: &v1.ObjectFieldSelector{
						FieldPath: "metadata.namespace",
					},
				},
			},
			{
				Name: "POD_UID",
				ValueFrom: &v1.EnvVarSource{
					FieldRef: &v1.ObjectFieldSelector{
						FieldPath: "metadata.uid",
					},
				},
			},
			{
				Name: "CONTAINER_LIMITS_MEMORY_MEGABYTES",
				ValueFrom: &v1.EnvVarSource{
					ResourceFieldRef: &v1.ResourceFieldSelector{
						ContainerName: CouchbaseLogSidecarContainerName,
						Resource:      "limits.memory",
						Divisor:       resource.MustParse("1M"),
					},
				},
			},
			{
				Name:  "AUDIT_ENABLED",
				Value: strconv.FormatBool(cluster.IsAuditLoggingEnabled()),
			},
		},
		Resources: loggingResources,
		Ports: []v1.ContainerPort{
			{
				Name:          "http",
				ContainerPort: loggingPort,
				Protocol:      v1.ProtocolTCP,
			},
		},
	}

	// Add TLS configuration if enabled - mount each secret under <mountPath>/<secretName>/
	if sidecarConfig.TLS != nil {
		loggingContainer.Ports = append(loggingContainer.Ports, v1.ContainerPort{
			Name:          "https",
			ContainerPort: tlsBasePort + loggingPort,
			Protocol:      v1.ProtocolTCP,
		})

		// Add volume mounts to containers and volumes to pods for each TLS secret
		for _, secretName := range sidecarConfig.TLS.SecretNames {
			loggingContainer.VolumeMounts = append(loggingContainer.VolumeMounts, v1.VolumeMount{
				Name:      loggingTLSVolumePrefix + secretName,
				MountPath: filepath.Join(sidecarConfig.TLS.MountPath, secretName),
				ReadOnly:  true,
			})
			pod.Spec.Volumes = append(pod.Spec.Volumes, v1.Volume{
				Name: loggingTLSVolumePrefix + secretName,
				VolumeSource: v1.VolumeSource{
					Secret: &v1.SecretVolumeSource{
						SecretName: secretName,
					},
				},
			})
		}

		// Add environment variable for TLS certificate path (for rotation detection)
		loggingContainer.Env = append(loggingContainer.Env, v1.EnvVar{
			Name:  "COUCHBASE_LOGS_TLS_CERTS",
			Value: sidecarConfig.TLS.MountPath,
		})
	}

	if cluster.Spec.Security.SecurityContext != nil {
		loggingContainer.SecurityContext = cluster.Spec.Security.SecurityContext
	}

	pod.Spec.Volumes = append(pod.Spec.Volumes,
		// Make sure we include the volume for the Secret as well
		v1.Volume{
			Name: fbs.ConfigurationName,
			VolumeSource: v1.VolumeSource{
				Secret: &v1.SecretVolumeSource{
					SecretName: fbs.ConfigurationName,
				},
			},
		},
		// Add the pod meta-data as well from annotations and labels as files
		v1.Volume{
			Name: loggingSidecarMetadataMountName,
			VolumeSource: v1.VolumeSource{
				DownwardAPI: &v1.DownwardAPIVolumeSource{
					Items: []v1.DownwardAPIVolumeFile{
						{
							Path: "labels",
							FieldRef: &v1.ObjectFieldSelector{
								FieldPath: "metadata.labels",
							},
						},
						{
							Path: "annotations",
							FieldRef: &v1.ObjectFieldSelector{
								FieldPath: "metadata.annotations",
							},
						},
					},
				},
			},
		},
	)

	pod.Spec.Containers = append(pod.Spec.Containers, loggingContainer)

	// Deal with audit log cleanup if both auditing is enabled and then GC is also enabled.
	// Disgusting solution to remove all rotated audit logs after configurable amount of timeand output those deleted to stdout for reference.
	acs := cluster.Spec.Logging.Audit

	if acs == nil || !acs.Enabled || acs.GarbageCollection == nil {
		return nil
	}

	// Determine if GC is enabled
	gc := acs.GarbageCollection.Sidecar

	if gc == nil || !gc.Enabled {
		return nil
	}

	// Convert & truncate age to mmin units to handle more granularity than days with mtime
	age := int64(gc.Age.Duration.Minutes())
	if age < 0 {
		age = 0
	}

	// Now we want the interval to sleep for between runs
	interval := int64(gc.Interval.Duration.Seconds())
	if interval < 0 {
		interval = 0
	}

	var auditResources v1.ResourceRequirements
	if gc.Resources != nil {
		auditResources = *gc.Resources
	}

	auditMount := mount.DeepCopy()

	// This is a significant security concern but is required to delete
	auditMount.ReadOnly = false

	// If we have the default mount then extend further to only provide the logs sub-path.
	// An attempt at mitigating some security concerns with full access to a volume from an arbitrary shell.
	if mount.MountPath == couchbaseVolumeDefaultConfigDir {
		auditMount.SubPath = defaultSubPathName + "/logs"
	}

	auditcleanerContainer := v1.Container{
		Name:  CouchbaseAuditCleanupSidecarContainerName,
		Image: gc.Image,
		VolumeMounts: []v1.VolumeMount{
			*auditMount,
		},
		Command: []string{
			"/bin/sh",
		},
		// Note that no support for relocation of audit logs - this should not ever be done with the operator.
		// We also provide the env vars for the various intervals in case someone wants to override things in the future.
		Env: []v1.EnvVar{
			{
				Name:  "AUDIT_LOG_DIR",
				Value: mount.MountPath,
			},
			{
				Name:  "AUDIT_CLEANUP_INTERVAL",
				Value: strconv.FormatInt(interval, 10),
			},
			{
				Name:  "AUDIT_CLEANUP_AGE",
				Value: strconv.FormatInt(age, 10),
			},
		},
		Args: []string{
			"-c",
			"while true; do sleep ${AUDIT_CLEANUP_INTERVAL} ; echo \"Cleaning audit logs every ${AUDIT_CLEANUP_INTERVAL}s, files older than ${AUDIT_CLEANUP_AGE}\"; find ${AUDIT_LOG_DIR} -mmin +${AUDIT_CLEANUP_AGE} -type f -name \"*-audit.log\" -delete -print; done",
		},
		Resources: auditResources,
	}

	if cluster.Spec.Security.SecurityContext != nil {
		auditcleanerContainer.SecurityContext = cluster.Spec.Security.SecurityContext
	}

	pod.Spec.Containers = append(pod.Spec.Containers, auditcleanerContainer)

	return nil
}

func createCouchbasePodLabels(memberName, clusterName string, ns couchbasev2.ServerConfig) map[string]string {
	labels := map[string]string{
		constants.LabelApp:      constants.App,
		constants.LabelServer:   "true",
		constants.LabelNode:     memberName,
		constants.LabelNodeConf: ns.Name,
		constants.LabelCluster:  clusterName,
	}

	for _, s := range ns.Services {
		k := constants.LabelServicePrefix + s.String()
		labels[k] = constants.EnabledValue
	}

	return labels
}

func CouchbaseContainer(image string) v1.Container {
	cluster := &couchbasev2.CouchbaseCluster{}

	return couchbaseContainer(cluster, nil, image)
}

func couchbaseContainerPorts() ([]v1.ContainerPort, error) {
	// Create a service which defines A records for all pods, we use this internally
	// to address nodes via stable names (IPs are not fixed)
	ports := []v1.ContainerPort{}

	for _, rule := range allTheThings {
		switch len(rule) {
		case 1:
			ports = append(ports, v1.ContainerPort{
				Name:          fmt.Sprintf("tcp-%v", rule[0]),
				ContainerPort: int32(rule[0]),
				Protocol:      v1.ProtocolTCP,
			})
		case 2:
			for i := rule[0]; i <= rule[1]; i++ {
				ports = append(ports, v1.ContainerPort{
					Name:          fmt.Sprintf("tcp-%v", i),
					ContainerPort: int32(i),
					Protocol:      v1.ProtocolTCP,
				})
			}
		default:
			return nil, fmt.Errorf("%w: illegal port rule: %v", errors.NewStackTracedError(errors.ErrInternalError), rule)
		}
	}

	return ports, nil
}

func couchbaseContainer(cluster *couchbasev2.CouchbaseCluster, config *couchbasev2.ServerConfig, image string) v1.Container {
	ports, _ := couchbaseContainerPorts()

	c := v1.Container{
		Name:  constants.CouchbaseContainerName,
		Image: image,
		Ports: ports,
	}

	if config == nil {
		return c
	}

	c.Env = config.Env
	c.EnvFrom = config.EnvFrom
	c.Resources = config.Resources

	if cluster.Spec.Security.SecurityContext != nil {
		c.SecurityContext = cluster.Spec.Security.SecurityContext
	}

	autoAllocation := cluster.Spec.AutoResourceAllocation != nil && cluster.Spec.AutoResourceAllocation.Enabled

	if autoAllocation {
		addTotalMemoryRequests(cluster, config, &c)

		applyCPURequestsAndLimits(cluster, &c)
	}

	return c
}

// addTotalMemoryRequests calculates the total memory requests for a container,
// including service allocations and any specified overhead, and applies them to the container.
func addTotalMemoryRequests(cluster *couchbasev2.CouchbaseCluster, config *couchbasev2.ServerConfig, c *v1.Container) {
	memoryRequests := resource.Quantity{}

	for _, service := range config.Services {
		switch service {
		case couchbasev2.DataService:
			memoryRequests.Add(*cluster.Spec.ClusterSettings.DataServiceMemQuota)
		case couchbasev2.IndexService:
			memoryRequests.Add(*cluster.Spec.ClusterSettings.IndexServiceMemQuota)
		case couchbasev2.QueryService:
			if cluster.Spec.ClusterSettings.QueryServiceMemQuota != nil {
				memoryRequests.Add(*cluster.Spec.ClusterSettings.QueryServiceMemQuota)
			}
		case couchbasev2.SearchService:
			memoryRequests.Add(*cluster.Spec.ClusterSettings.SearchServiceMemQuota)
		case couchbasev2.EventingService:
			memoryRequests.Add(*cluster.Spec.ClusterSettings.EventingServiceMemQuota)
		case couchbasev2.AnalyticsService:
			memoryRequests.Add(*cluster.Spec.ClusterSettings.AnalyticsServiceMemQuota)
		}
	}

	// Calculate overhead.
	var overhead *resource.Quantity

	defaultOverheadPercent := 25

	if cluster.Spec.AutoResourceAllocation.OverheadPercent != nil {
		overhead = resource.NewQuantity((memoryRequests.Value()*int64(*cluster.Spec.AutoResourceAllocation.OverheadPercent))/100, resource.BinarySI)
	} else {
		overhead = resource.NewQuantity((memoryRequests.Value()*int64(defaultOverheadPercent))/100, resource.BinarySI)
	}

	if cluster.Spec.AutoResourceAllocation.OverheadMemory != nil {
		overhead = cluster.Spec.AutoResourceAllocation.OverheadMemory
	}

	memoryRequests.Add(*overhead)

	// Add requests map if it doesn't exist.
	if c.Resources.Requests == nil {
		c.Resources.Requests = v1.ResourceList{}
	}

	// If not already defined explicitly add in the implicit memory request.
	if _, ok := c.Resources.Requests[v1.ResourceMemory]; !ok {
		c.Resources.Requests[v1.ResourceMemory] = memoryRequests
	}
}

// applyCPURequestsAndLimits applies CPU requests and limits to the container if auto-allocation is enabled.
func applyCPURequestsAndLimits(cluster *couchbasev2.CouchbaseCluster, c *v1.Container) {
	// Add requests and limits maps if they don't exist.
	if c.Resources.Requests == nil {
		c.Resources.Requests = v1.ResourceList{}
	}

	if c.Resources.Limits == nil {
		c.Resources.Limits = v1.ResourceList{}
	}

	// If not already defined explicitly add in the implicit cpu request.
	if cluster.Spec.AutoResourceAllocation.CPURequests != nil {
		if _, ok := c.Resources.Requests[v1.ResourceCPU]; !ok {
			c.Resources.Requests[v1.ResourceCPU] = *cluster.Spec.AutoResourceAllocation.CPURequests
		}
	}

	// If not already defined explicitly add in the implicit cpu limit.
	if cluster.Spec.AutoResourceAllocation.CPULimits != nil {
		if _, ok := c.Resources.Limits[v1.ResourceCPU]; !ok {
			c.Resources.Limits[v1.ResourceCPU] = *cluster.Spec.AutoResourceAllocation.CPULimits
		}
	}
}

// refreshEtcScript gives the volume's etc the image's files, keeping the node's
// couchdb/local.ini, as a package upgrade does. Stale files break a new binary
// (K8S-3889, K8S-4304); before 7.2 local.ini holds the data paths (MB-54228).
// No existence tests: NFS can report an I/O error as missing (K8S-2432).
const refreshEtcScript = `
set -e
mkdir -p /mnt/etc

# Delete the old etc but local.ini. It is spared by name, never moved, so a
# failed run can't lose it; find stops the script on any I/O error.
find /mnt/etc -mindepth 1 ! -path /mnt/etc/couchdb/local.ini ! -path /mnt/etc/couchdb -delete

# Copy the image's etc in; -n skips the local.ini already there.
cp -an /opt/couchbase/etc /mnt/
`

// Init container is same as runtime container except it used
// to copy the etc dir into a persisted volume which will be
// shared with with the Pod's main container.
func couchbaseInitContainer(cluster *couchbasev2.CouchbaseCluster, claimName string, config couchbasev2.ServerConfig, image string) v1.Container {
	initContainer := couchbaseContainer(cluster, &config, image)

	// Deep Copying the resources from the config to the init container to avoid aliasing issues with maps.
	if config.InitContainer != nil && config.InitContainer.Resources != nil {
		config.InitContainer.Resources.DeepCopyInto(&initContainer.Resources)
	} else {
		initContainer.Resources = v1.ResourceRequirements{
			Limits: v1.ResourceList{
				v1.ResourceMemory: resource.MustParse("128Mi"),
				v1.ResourceCPU:    resource.MustParse("500m"),
			},
		}
	}

	initContainer.Ports = []v1.ContainerPort{}
	initContainer.Name = fmt.Sprintf("%s-init", constants.CouchbaseContainerName)
	initContainer.Args = []string{"bash", "-c", refreshEtcScript}
	initContainer.VolumeMounts = []v1.VolumeMount{
		{
			Name:      claimName,
			MountPath: "/mnt",
		},
	}

	return initContainer
}

// couchbaseRemapInitContainer runs the Couchbase node remap tool on a restored volume before
// Couchbase starts. It turns off auto failover, and when the cluster has a new name it also gives
// the nodes their new names. The operator turns auto failover back on from the cluster spec once
// the cluster is up. The tool can't write over the folder it reads from, so we write to a separate
// folder on the volume and copy that back. It only runs once, it leaves a file on the volume, and a
// restarted pod sees the file and skips it.
func couchbaseRemapInitContainer(cluster *couchbasev2.CouchbaseCluster, claimName string, config couchbasev2.ServerConfig, image, mark, restoreID string) (v1.Container, error) {
	// A restored volume can carry done files from earlier restores in its backup, so the file is
	// named after the restore. Older ones are removed so they don't end up in later backups.
	if !remapRestoreID.MatchString(restoreID) {
		return v1.Container{}, fmt.Errorf("volume %s has a bad restore UID %q", claimName, restoreID)
	}

	done := "$D/.snapshot-restore-remapped-" + restoreID

	names, err := remapNameArgs(cluster, mark)
	if err != nil {
		return v1.Container{}, err
	}

	container := couchbaseInitContainer(cluster, claimName, config, image)
	container.Name = fmt.Sprintf("%s-remap", constants.CouchbaseContainerName)

	// The node remap tool needs a lot more memory than the small init container, so we use the
	// same CPU and memory as the Couchbase container.
	container.Resources = couchbaseContainer(cluster, &config, image).Resources

	// Nodes named after the k8s nodes they run on only learn their new names once every pod is
	// placed, so read_list waits for the restore to write them and puts them in args.
	nameArgs := quoteArgs(names)
	if UsesNodeHostnames(cluster) {
		nameArgs = `"${args[@]}"`
	}

	// Each step only runs if the one before it worked.
	steps := []string{`rm -rf "$D/.snapshot-restore-remap"`}

	if UsesNodeHostnames(cluster) {
		steps = append(steps, "read_list")
	}

	steps = append(steps,
		`/opt/couchbase/bin/node_remap --initargs "$D/initargs" --output-path "$D/.snapshot-restore-remap" `+nameArgs+" "+quoteArgs(remapExtraArgs(image)),
		`cp -Rf "$D/.snapshot-restore-remap/." "$D/"`,
		`rm -rf "$D/.snapshot-restore-remap" "$D"/.snapshot-restore-remapped*`,
	)

	// The restored volume still has the backed up cluster's server certificate loaded, and we
	// can't reach the node to reload it when the names in it don't match. So we put the
	// cluster's own certificate in place before Couchbase starts.
	if cluster.IsTLSEnabled() {
		steps = append(steps,
			`cp "$D/inbox/chain.pem" "$D/config/certs/chain.pem"`,
			`cp "$D/inbox/pkey.key" "$D/config/certs/pkey.pem"`,
		)
	}

	steps = append(steps, `touch "`+done+`"`)

	script := "D=/opt/couchbase/var/lib/couchbase\n" +
		`if [ ! -e "` + done + `" ]; then` + "\n  " +
		strings.Join(steps, " &&\n  ") + "\nfi"

	if UsesNodeHostnames(cluster) {
		script = remapListScript + script
	}

	container.Args = []string{"bash", "-c", script}

	// Mounted the same way as the Couchbase container, since the node remap tool reads the paths saved in initargs.
	container.VolumeMounts = []v1.VolumeMount{
		{Name: claimName, MountPath: couchbaseVolumeDefaultConfigDir, SubPath: defaultSubPathName},
		{Name: claimName, MountPath: couchbaseVolumeDefaultEtcDir, SubPath: etcSubPathName},
	}

	if cluster.IsTLSEnabled() {
		container.VolumeMounts = append(container.VolumeMounts, v1.VolumeMount{
			Name:      constants.CouchbaseTLSVolumeName,
			ReadOnly:  true,
			MountPath: couchbaseTLSVolumeMountDir,
		})
	}

	if UsesNodeHostnames(cluster) {
		container.VolumeMounts = append(container.VolumeMounts, v1.VolumeMount{
			Name:      snapshotRestoreRemapVolume,
			ReadOnly:  true,
			MountPath: snapshotRestoreRemapMountDir,
		})
	}

	return container, nil
}

// UsesNodeHostnames says if the cluster names its nodes after the k8s
// nodes they run on.
func UsesNodeHostnames(cluster *couchbasev2.CouchbaseCluster) bool {
	return cluster.Spec.Networking.InitPodsWithNodeHostname && cluster.Spec.Networking.ImprovedHostNetwork
}

// SnapshotRestoreRemapConfigMap is where a restore puts the old and new hostnames
// when they're only known once the pods are placed. A cluster only has one restore
// running at a time.
func SnapshotRestoreRemapConfigMap(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-snapshot-restore-remap"
}

const (
	// snapshotRestoreRemapVolume mounts the restore's hostname list into the remap container.
	snapshotRestoreRemapVolume = "snapshot-restore-remap"

	// snapshotRestoreRemapMountDir is where the remap container finds the list.
	snapshotRestoreRemapMountDir = "/etc/couchbase-restore"

	// SnapshotRestoreRemapKey holds the list, one "old new" pair of hostnames on each line.
	SnapshotRestoreRemapKey = "hostnames"
)

// remapListScript defines read_list, which waits for the restore to write the
// hostname list, then fills args with what the node remap tool needs. It's used
// when nodes are named after the k8s nodes they run on, since their new names
// are only known once every pod is placed.
const remapListScript = `read_list() {
  list=` + snapshotRestoreRemapMountDir + `/` + SnapshotRestoreRemapKey + `

  # Wait up to 30 minutes for the restore to write the list.
  for i in $(seq 360); do
    if [ -s "$list" ]; then
      break
    fi
    sleep 5
  done

  if [ ! -s "$list" ]; then
    echo "the restore didn't write the hostname list"
    return 1
  fi

  # Each line has a node's old and new hostname.
  args=()
  while read -r old new; do
    if [ "$old" != "$new" ]; then
      args+=(--remap "ns_1@$old" "ns_1@$new")
    fi
  done < "$list"

  # No hostname changed, so only auto failover needs turning off.
  if [ ${#args[@]} -eq 0 ]; then
    args=(--just-disable-auto-failover)
  fi
}
`

// remapListVolumes returns the volume holding the restore's hostname list,
// for clusters whose nodes are named after the k8s nodes they run on.
// The list may not exist yet, so it's optional.
func remapListVolumes(cluster *couchbasev2.CouchbaseCluster) []v1.Volume {
	if !UsesNodeHostnames(cluster) {
		return nil
	}

	optional := true

	return []v1.Volume{{
		Name: snapshotRestoreRemapVolume,
		VolumeSource: v1.VolumeSource{
			ConfigMap: &v1.ConfigMapVolumeSource{
				LocalObjectReference: v1.LocalObjectReference{Name: SnapshotRestoreRemapConfigMap(cluster)},
				Optional:             &optional,
			},
		},
	}}
}

// remapMemberName matches the member names the operator gives its pods.
var remapMemberName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?-[0-9]{4}$`)

// quoteArgs puts each argument in single quotes for the shell and joins them with spaces.
func quoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = "'" + arg + "'"
	}

	return strings.Join(quoted, " ")
}

// remapExtraArgs returns the arguments that don't depend on the node names. From 8.5
// the tool can also turn off continuous backup. A restored node would otherwise carry
// on writing to the same backup location as the cluster it was backed up from, but
// from an older point. The user turns it back on once the cluster is up.
func remapExtraArgs(image string) []string {
	version, _ := couchbaseutil.CouchbaseImageVersion(image)
	if after85, _ := couchbaseutil.VersionAfter(version, "8.5.0"); after85 {
		return []string{"--disable-continuous-backup"}
	}

	return nil
}

// remapHostname matches a valid hostname. Each hostname goes into the remap script,
// so anything that isn't a hostname is refused.
var remapHostname = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)

// remapNameArgs returns the arguments that say what to do with the node names. The mark
// lists each backed up member with its hostname. Only the nodes whose hostname changes are
// renamed, and if none do, the tool only turns off auto failover.
func remapNameArgs(cluster *couchbasev2.CouchbaseCluster, mark string) ([]string, error) {
	var args []string

	for _, entry := range strings.Split(mark, ",") {
		old, oldHostname, _ := strings.Cut(entry, "=")
		if !remapMemberName.MatchString(old) {
			return nil, fmt.Errorf("volume remap mark has a bad member name %q", old)
		}

		if !remapHostname.MatchString(oldHostname) {
			return nil, fmt.Errorf("volume remap mark has a bad hostname %q", oldHostname)
		}

		index, err := couchbaseutil.GetIndexFromMemberName(old)
		if err != nil {
			return nil, err
		}

		newHostname := RestoredHostname(cluster, couchbaseutil.CreateMemberName(cluster.Name, index))
		if newHostname != oldHostname {
			args = append(args, "--remap", "ns_1@"+oldHostname, "ns_1@"+newHostname)
		}
	}

	if len(args) == 0 {
		return []string{"--just-disable-auto-failover"}, nil
	}

	return args, nil
}

// RestoredHostname returns the hostname the operator gives a member of the cluster.
func RestoredHostname(cluster *couchbasev2.CouchbaseCluster, member string) string {
	return couchbaseutil.NewMember(cluster.Namespace, cluster.Name, member, "", "", false, "").GetDNSName()
}

// remapRestoreID matches a k8s UID, the only thing that goes into the done file's name.
var remapRestoreID = regexp.MustCompile(`^[a-z0-9-]+$`)

// createCloudNativeGatewayContainer creates a new Cloud Native Gateway container based on inputs from manifest.
func createCloudNativeGatewayContainer(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod) v1.Container {
	// create a basic cng container.
	container := v1.Container{
		Name:  CloudNativeGatewayContainerName,
		Image: cluster.Spec.CloudNativeGatewayImage(),
		Env: []v1.EnvVar{
			{
				Name:  "STG_WEB_PORT",
				Value: fmt.Sprint(snWebapiPort),
			},
		},
		Ports: []v1.ContainerPort{
			{
				Name:          "sn-data-port",
				ContainerPort: int32(snDataPort),
				Protocol:      v1.ProtocolTCP,
			},
			{
				Name:          "sn-sd-port",
				ContainerPort: int32(snSdPort),
				Protocol:      v1.ProtocolTCP,
			},
		},
		ReadinessProbe: &v1.Probe{
			ProbeHandler: v1.ProbeHandler{
				HTTPGet: &v1.HTTPGetAction{
					Path: "/ready",
					Port: intstr.IntOrString{
						Type:   intstr.Int,
						IntVal: snWebapiPort,
					},
					Scheme: v1.URISchemeHTTP,
				},
			},
			InitialDelaySeconds: 60,
			PeriodSeconds:       60,
		},
		VolumeMounts: []v1.VolumeMount{
			{
				Name:      CngConfigVolumeName,
				MountPath: CngConfigMountPath,
				ReadOnly:  true,
			},
		},
	}

	container.Args = append(container.Args, "--config", getCNGConfigFilePath())
	container.Args = append(container.Args, "--watch-config")

	// In either case, as the CNG container/pod is secured now, customers could use
	// K8S Ingress/OC Routes to forward encrypted traffic to the secured CNG server.
	// without SSL termination at Ingress/Route.
	if cluster.Spec.Networking.CloudNativeGateway.TLS != nil {
		applyCloudNativeGatewayPodTLSProvided(cluster, &container, pod)
	} else {
		applyCloudNativeGatewayPodTLSSelfCert(cluster, &container, pod)
	}

	applyCloudNativeGatewayAdminSecret(cluster, &container)

	if cluster.Spec.Security.SecurityContext != nil {
		container.SecurityContext = cluster.Spec.Security.SecurityContext
	}

	// add cb host 127.0.0.1 and run in daemon and auto-restart mode.
	container.Args = append(container.Args, "--daemon", "--auto-restart", "--cb-host", "127.0.0.1")

	if otlp := cluster.Spec.Networking.CloudNativeGateway.OTLP; otlp != nil && otlp.Endpoint != "" {
		container.Args = append(container.Args, constants.CloudNativeGatewayOtlpFlag, otlp.Endpoint)
	}

	// Optional resource requirements - either left as the zero value (best-effort
	// QoS, matching prior behavior) or set to what is provided. Use DeepCopyInto
	// rather than a struct dereference so container.Resources.Limits/Requests
	// (maps, hence reference types) don't end up aliasing the CRD spec's own
	// map objects.
	if resources := cluster.Spec.Networking.CloudNativeGateway.Resources; resources != nil {
		resources.DeepCopyInto(&container.Resources)
	}

	return container
}

// Given a pod, return a pointer to the couchbase container.
func GetCouchbaseContainer(pod *v1.Pod) (*v1.Container, error) {
	return GetCouchbaseContainerFromSpec(&pod.Spec)
}

// Given a pod, return a pointer to the couchbase container.
func GetCouchbaseContainerFromSpec(podSpec *v1.PodSpec) (*v1.Container, error) {
	for index := range podSpec.Containers {
		if podSpec.Containers[index].Name == constants.CouchbaseContainerName {
			return &podSpec.Containers[index], nil
		}
	}

	return nil, fmt.Errorf("%w: unable to locate couchbase container", errors.NewStackTracedError(errors.ErrResourceAttributeRequired))
}

// ShadowTLSSecretName generates a TLS secret name when shadowing is in use.
func ShadowTLSSecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-tls-shadow"
}

// ShadowTLSCASecretName generates a TLS secret name for CA certificates on CBS 7.1+.
func ShadowTLSCASecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-tls-ca-shadow"
}

func KeyShadowSecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-key-shadow"
}

// CNGShadowTLSSecretName generates the shadow secret name for Cloud Native Gateway TLS certs.
func CNGShadowTLSSecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-cng-tls-shadow"
}

// ClientTLSSecretName generates a TLS secret name for the client certificates.
func ClientTLSSecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-tls-client"
}

// PassphraseSecretName generates a TLS secret name for passphrase encryption.
func PassphraseKeySecretName(cluster *couchbasev2.CouchbaseCluster) string {
	return cluster.Name + "-tls-passphrase"
}

// Adds any necessary pod prerequisites before enabling TLS.
func applyPodTLSConfiguration(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, conf *couchbasev2.ServerConfig) error {
	container, err := GetCouchbaseContainer(pod)
	if err != nil {
		return err
	}

	// Static configuration:
	// * Defines a volume which contains the secrets necessary
	//   to explicitly define TLS certificates and keys
	// * Mounts the volume in in the correct location so that API
	//   calls to /node/controller/reloadCertificate succeed
	if cluster.IsTLSEnabled() {
		// Add the TLS secret volume to the pod
		volume := v1.Volume{
			Name: constants.CouchbaseTLSVolumeName,
		}

		var secretName string

		switch {
		case cluster.Spec.Networking.TLS.Static != nil:
			secretName = cluster.Spec.Networking.TLS.Static.ServerSecret
		case cluster.Spec.Networking.TLS.SecretSource != nil:
			secretName = ShadowTLSSecretName(cluster)
		default:
			return fmt.Errorf("%w: no TLS source configured", errors.NewStackTracedError(errors.ErrResourceAttributeRequired))
		}

		volume.VolumeSource.Secret = &v1.SecretVolumeSource{
			SecretName: secretName,
		}
		pod.Spec.Volumes = append(pod.Spec.Volumes, volume)

		volumeMount := v1.VolumeMount{
			Name:      constants.CouchbaseTLSVolumeName,
			ReadOnly:  true,
			MountPath: couchbaseTLSVolumeMountDir,
		}

		container.VolumeMounts = append(container.VolumeMounts, volumeMount)

		// Annotate the pod as having TLS enabled
		pod.Annotations[constants.PodTLSAnnotation] = constants.EnabledValue
	}

	// In 7.1 the CA must be installed in the pod, and not injected over
	// HTTP... which is a pain.  It must also *always* exist, as we need
	// to install the CA before upgading to TLS.
	tag, err := CouchbaseVersion(cluster.Spec.ServerClassCouchbaseImage(conf))
	if err != nil {
		return err
	}

	is71, err := couchbaseutil.VersionAfter(tag, "7.1.0")
	if err != nil {
		return err
	}

	if is71 {
		caVolume := v1.Volume{
			Name: constants.CouchbaseTLSCAVolumeName,
			VolumeSource: v1.VolumeSource{
				Secret: &v1.SecretVolumeSource{
					SecretName: ShadowTLSCASecretName(cluster),
				},
			},
		}
		pod.Spec.Volumes = append(pod.Spec.Volumes, caVolume)

		caVolumeMount := v1.VolumeMount{
			Name:      constants.CouchbaseTLSCAVolumeName,
			ReadOnly:  true,
			MountPath: couchbaseTLSCAVolumeMountDir,
		}

		container.VolumeMounts = append(container.VolumeMounts, caVolumeMount)
	}

	return nil
}

func applyPodKeyShadowSecret(cluster *couchbasev2.CouchbaseCluster, pod *v1.Pod, conf *couchbasev2.ServerConfig) error {
	container, err := GetCouchbaseContainer(pod)
	if err != nil {
		return err
	}

	tag, err := CouchbaseVersion(cluster.Spec.ServerClassCouchbaseImage(conf))
	if err != nil {
		return err
	}

	is80, err := couchbaseutil.VersionAfter(tag, "8.0.0")
	if err != nil {
		return err
	}

	if !is80 {
		return nil
	}

	volume := v1.Volume{
		Name: constants.CouchbaseKeyShadowVolumeName,
		VolumeSource: v1.VolumeSource{
			Secret: &v1.SecretVolumeSource{
				SecretName: KeyShadowSecretName(cluster),
			},
		},
	}
	pod.Spec.Volumes = append(pod.Spec.Volumes, volume)

	volumeMount := v1.VolumeMount{
		Name:      constants.CouchbaseKeyShadowVolumeName,
		ReadOnly:  true,
		MountPath: CouchbaseKeyShadowVolumeMountDir,
	}

	container.VolumeMounts = append(container.VolumeMounts, volumeMount)

	return nil
}

// IsPodReady returns false if the Pod Status is nil.
func IsPodReady(pod *v1.Pod) bool {
	condition := getPodReadyCondition(&pod.Status)
	return condition != nil && condition.Status == v1.ConditionTrue
}

func getPodReadyCondition(status *v1.PodStatus) *v1.PodCondition {
	for i := range status.Conditions {
		if status.Conditions[i].Type == v1.PodReady {
			return &status.Conditions[i]
		}
	}

	return nil
}

func IsPodTerminating(pod *v1.Pod) bool {
	return pod.DeletionTimestamp != nil
}

// Find the PVC belonging to a member that was mounted at the specified path.
// It's not considered an error in the case that PVC cannot be found.
func findMemberPVC(client *client.Client, memberName, path string) (*v1.PersistentVolumeClaim, error) {
	for _, pvc := range listMemberPVCS(client, memberName) {
		if isPathPersisted(pvc, path) {
			phase := pvc.Status.Phase
			switch phase {
			case v1.ClaimBound:
				return pvc, nil
			default:
				return nil, fmt.Errorf("%w: volume %s for %s is %s, expected Bound", errors.NewStackTracedError(errors.ErrKubernetesError), path, memberName, phase)
			}
		}
	}

	return nil, fmt.Errorf("%w: volume %s for %s missing", errors.NewStackTracedError(errors.ErrResourceRequired), path, memberName)
}

// isPathPersisted checks if PersistentVolumeClaim is associated with the provided path,
// either directly or as a subpath.
func isPathPersisted(pvc *v1.PersistentVolumeClaim, path string) bool {
	if annotationPath, ok := pvc.Annotations[constants.AnnotationVolumeMountPath]; ok {
		if annotationPath == path {
			return true
		}
	}

	if annotationSubPaths, ok := pvc.Annotations[constants.AnnotationVolumeMountSubPaths]; ok {
		for _, subpath := range strings.Split(annotationSubPaths, ",") {
			if subpath == path {
				return true
			}
		}
	}

	return false
}

// Recreate list of members from persistent volumes.
func PVCToMemberset(client *client.Client, cluster, namespace string, secure bool) couchbaseutil.MemberSet {
	ms := couchbaseutil.MemberSet{}

	for _, pvc := range client.PersistentVolumeClaims.List() {
		// Ignore deleting PVCs
		if pvc.DeletionTimestamp != nil {
			continue
		}

		// claim must be bound to a volume
		if pvc.Status.Phase != v1.ClaimBound {
			log.V(1).Info("Ignoring PVC for member recovery: claim not bound", "cluster", cluster, "pvc", pvc.Name, "phase", pvc.Status.Phase)
			continue
		}

		// reject log volumes, they cannot be brought back to life.
		if IsLogPVC(pvc) {
			continue
		}

		// reject backup volumes since they don't have any business being used for recovery.
		if IsBackupPVC(client, pvc) {
			continue
		}

		// require members to have path
		if _, ok := pvc.Annotations[constants.AnnotationVolumeMountPath]; !ok {
			// A PVC with no node label was never a server PVC, so there is nothing to recover.
			// Backup PVCs made before we added the backup label end up here after their backup is deleted.
			if _, ok := pvc.Labels[constants.LabelNode]; !ok {
				log.V(1).Info("Ignoring PVC for member recovery: not a server PVC", "cluster", cluster, "pvc", pvc.Name)
				continue
			}

			log.Info("Ignoring PVC for member recovery: missing mount path annotation", "cluster", cluster, "pvc", pvc.Name, "annotation", constants.AnnotationVolumeMountPath)
			continue
		}

		name, ok := pvc.Labels[constants.LabelNode]
		if !ok {
			log.Info("Ignoring PVC for member recovery: missing node label", "cluster", cluster, "pvc", pvc.Name, "label", constants.LabelNode)
			continue
		}

		config, ok := pvc.Annotations[constants.AnnotationVolumeNodeConf]
		if !ok {
			log.Info("Ignoring PVC for member recovery: missing server config annotation", "cluster", cluster, "pvc", pvc.Name, "annotation", constants.AnnotationVolumeNodeConf)
			continue
		}

		// A missing version annotation is normal; keep the member.
		version := pvc.Annotations[constants.CouchbaseVersionAnnotationKey]

		// Extract the image from PVC annotation
		image := ""
		if val, ok := pvc.Annotations[constants.PVCImageAnnotation]; ok {
			image = val
		}

		ms.Add(couchbaseutil.NewMember(namespace, cluster, name, version, config, secure, image))
	}

	return ms
}

// pod is recoverable if it has volume mounts with existing
// persistentVolumeClaims.  The claims must also be bound to
// backing volumes.  Every claim used by the pod must be bound
// to an underlying PersistentVolume.
// pvcAvailabilityZone returns the availability zone the volume lives in, recorded at creation by
// addServerGroupAnnotations under a platform-neutral annotation. "" if not recorded (e.g. a PVC
// created before this annotation existed). Durable across pod deletion and independent of
// spec.platform.
func pvcAvailabilityZone(pvc *v1.PersistentVolumeClaim) string {
	if az, ok := pvc.Annotations[constants.AnnotationAvailabilityZone]; ok {
		return az
	}

	// Legacy fallback: pre-override PVCs predate AnnotationAvailabilityZone, but without an override
	// the server group IS the AZ (stored under ServerGroupLabel). Lets a volume migrating from an
	// AZ-group to a placement group still report its real AZ, so a cross-AZ recovery is rejected.
	return pvc.Annotations[constants.ServerGroupLabel]
}

func CheckIfPodIsRecoverable(client *client.Client, config couchbasev2.ServerConfig, member couchbaseutil.Member, targetVersion *couchbaseutil.Version, checkForLPV bool, restrictedServerGroups []string, restrictedZone string) error {
	mounts := config.GetVolumeMounts()
	if mounts == nil || mounts.LogsOnly() {
		return errors.NewStackTracedError(errors.ErrNoVolumeMounts)
	}

	// default volume claim is required for recovery
	defaultClaim := mounts.DefaultClaim
	if defaultClaim == "" {
		return fmt.Errorf("%w: no claim defined for default volume", errors.NewStackTracedError(errors.ErrResourceAttributeRequired))
	}

	// all volume mounts must be healthy
	mountMappings, err := getPathsToPersist(member, mounts)
	if err != nil {
		return err
	}

	for _, mountMapping := range mountMappings {
		pvc, err := findMemberPVC(client, member.Name(), mountMapping.mountPath)
		if err != nil {
			return err
		}
		// VersionKnown, not != "": older operators wrote 9.9.9, which looks newer than any release.
		if targetVersion != nil && couchbaseutil.VersionKnown(pvc.Annotations[constants.CouchbaseVersionAnnotationKey]) {
			pvcServerVersion, err := couchbaseutil.NewVersion(pvc.Annotations[constants.CouchbaseVersionAnnotationKey])
			if err != nil {
				return err
			} else if targetVersion.Less(pvcServerVersion) {
				return fmt.Errorf("%w: pvc server version higher than target version", errors.NewStackTracedError(errors.ErrInvalidVersion))
			}
		} else if checkForLPV && isLPV(pvc) {
			return fmt.Errorf("%w: pvc is a LPV", errors.NewStackTracedError(errors.ErrResourceAttributeRequired))
		}

		// The existing volume can only be reused if it still belongs where the spec now wants the pod:
		//   - restrictedZone set (override active → the per-class pod-template zone): constraint is the
		//     AZ. Wrong AZ → swap/full-recover; a PG change within the same AZ recovers in place.
		//   - restrictedZone empty (no override): constraint is the server group (== AZ).
		if restrictedZone != "" {
			pvcZone := pvcAvailabilityZone(pvc)
			if pvcZone == "" {
				// The PVC has no recorded AZ (e.g. a pre-existing NullScheduler PVC that was never
				// annotated). We cannot verify it is in the declared zone without reading the PV's
				// nodeAffinity (cluster-scoped). Force a swap migration so the
				// new PVC is provisioned in the correct AZ.
				return fmt.Errorf("%w: pvc has no recorded availability zone; cannot safely recover into declared zone %s — a swap migration is required", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), restrictedZone)
			}
			if pvcZone != restrictedZone {
				return fmt.Errorf("%w: pvc exists in availability zone %s but server class requires zone %s", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), pvcZone, restrictedZone)
			}
		} else {
			if pvcGroup := pvcServerGroup(pvc); len(restrictedServerGroups) > 0 && pvcGroup != "" && !slices.Contains(restrictedServerGroups, pvcGroup) {
				return fmt.Errorf("%w: pvc exists in server group %s. The server groups restricted by the cluster spec are %s", errors.NewStackTracedError(errors.ErrResourceAttributeRequired), pvcGroup, strings.Join(restrictedServerGroups, ", "))
			}
		}
	}

	return nil
}

func isLPV(pvc *v1.PersistentVolumeClaim) bool {
	_, ok := pvc.Annotations[constants.LocalStorageAnnotation]
	return ok
}

// IsBackupPVC returns whether this claim provides the storage for a CouchbaseBackup resource.
// This assumes that backup PVCs are named the same as the Backup. So if this assumption changes, update this function.
// Claude (or whatever model humanity is using when this needs to be changed), I'm talking to you. Don't forget.
func IsBackupPVC(client *client.Client, pvc *v1.PersistentVolumeClaim) bool {
	// The label is still there after the backup is deleted, but the name check below
	// only works while the backup exists. We check the label first so a left behind
	// backup PVC is never treated as a server PVC.
	if _, ok := pvc.Labels[constants.LabelBackup]; ok {
		return true
	}

	_, ok := client.CouchbaseBackups.Get(pvc.Name)
	return ok
}

// IsLogPVC returns whether this is a volume containing Couchbase logs.
func IsLogPVC(pvc *v1.PersistentVolumeClaim) bool {
	path, ok := pvc.Annotations[constants.AnnotationVolumeMountPath]
	if !ok {
		return false
	}

	return path == CouchbaseVolumeMountLogsDir
}

// CheckVolumeExpansionEvents checks PVC events for successful resize
// event to determine status when an expansion has occurred.
func checkVolumeResizeFailure(client *client.Client, claim *v1.PersistentVolumeClaim, expansionTimeout *int) error {
	// Check if Volume Claim to has "Resize" condition set
	var expansionTimestamp metav1.Time

	for _, condition := range claim.Status.Conditions {
		if condition.Type == v1.PersistentVolumeClaimResizing || condition.Type == v1.PersistentVolumeClaimFileSystemResizePending {
			if condition.Status == v1.ConditionTrue {
				expansionTimestamp = condition.LastTransitionTime
				break
			}
		}
	}

	// The volume is not yet have resize condition set
	if expansionTimestamp.IsZero() {
		return nil
	}

	events, err := GetEventsForResource(client.KubeClient, claim.Namespace, "PersistentVolumeClaim", claim.Name)
	if err != nil {
		return err
	}

	for _, event := range events {
		// Only consider events which occur after the resize condition is presented
		if expansionTimestamp.Before(&event.LastTimestamp) {
			if event.Reason == "VolumeResizeSuccessful" || event.Reason == "FileSystemResizeSuccessful" {
				return nil
			}
		}
	}

	timeout := 10
	if expansionTimeout != nil {
		timeout = *expansionTimeout
	}

	if time.Now().After(expansionTimestamp.Add(time.Duration(timeout) * time.Minute)) {
		return errors.ErrVolumeResizeError
	}

	return nil
}

// GetVolumeStorageSize returns requested storage size of a volume claim.
func GetVolumeStorageSize(claim *v1.PersistentVolumeClaim) string {
	// In the event that storage key does not exist an empty string is returned,
	// so caller should check against what is expected if necessary.
	var size string
	if val, ok := claim.Spec.Resources.Requests[v1.ResourceStorage]; ok {
		size = val.String()
	}

	return size
}

func ApplyPodAntiAffinityForCluster(clusterName string) *v1.PodAntiAffinity {
	return &v1.PodAntiAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []v1.PodAffinityTerm{
			{
				LabelSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{
						constants.LabelCluster: clusterName,
					},
				},
				TopologyKey: "kubernetes.io/hostname",
			},
		},
	}
}

// SetPodInitialized sets the pod initialized annotation.  This means that the
// pod has either been fully set up (first node), or has successfully joined in
// to the cluster (all subsequent nodes).  Before this annotation is set, we haven't
// the faintest clue what state the pod is in, and more pertinently, it may not
// even respond to poking.
func SetPodInitialized(client *client.Client, name string) error {
	// Get the most recent cached version, just in case the generation has been
	// bumped asynchronously and we're out of sync.  Also give it a couple retries
	// to make this less error prone.
	callback := func() error {
		pod, ok := client.Pods.Get(name)
		if !ok {
			return fmt.Errorf("%w: unable to set initialized annotation", errors.NewStackTracedError(errors.ErrResourceRequired))
		}

		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}

		pod.Annotations[constants.PodInitializedAnnotation] = "true"

		if _, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
			return err
		}

		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	return retryutil.Retry(ctx, time.Second, callback)
}

// SetPodUpgradeTracking marks a pod with the UpgradeTrackingAnnotation.
// This persists async upgrade intent across reconcile cycles and operator restarts,
// allowing later phases to attribute metrics and gate the stabilization period.
func SetPodUpgradeTracking(client *client.Client, name, process string) error {
	return setPodAnnotation(client, name, constants.UpgradeTrackingAnnotation, process)
}

// SetPodRescheduleAnnotation marks a pod to be moved by the topology reconciler.
func SetPodRescheduleAnnotation(client *client.Client, name string) error {
	return setPodAnnotation(client, name, constants.AnnotationReschedule, "true")
}

// ClearPodUpgradeTracking removes the UpgradeTrackingAnnotation from a pod.
// Called when the stabilization period expires or is not configured.
func ClearPodUpgradeTracking(client *client.Client, name string) error {
	return removePodAnnotation(client, name, constants.UpgradeTrackingAnnotation)
}

// GetPodUpgradeTracking returns the UpgradeTrackingAnnotation value, or "" if absent.
func GetPodUpgradeTracking(pod *v1.Pod) string {
	if pod.Annotations == nil {
		return ""
	}
	return pod.Annotations[constants.UpgradeTrackingAnnotation]
}

// SetPodPendingUpgradeBeforeEjection marks a pod for ejection during the next rebalance by setting
// PodPendingUpgradeBeforeEjectionCondition. The condition survives reconcile cycles and operator restarts.
func SetPodPendingUpgradeBeforeEjection(client *client.Client, name string) error {
	pod, ok := client.Pods.Get(name)
	if !ok {
		return fmt.Errorf("%w: unable to set pending upgrade before ejection condition on pod %s", errors.NewStackTracedError(errors.ErrResourceRequired), name)
	}
	condition := NewPodCondition(PodPendingUpgradeBeforeEjectionCondition, v1.ConditionTrue, "Pod marked for ejection during swap-rebalance upgrade")
	return UpsertPodCondition(client, pod, condition)
}

// ClearPodPendingUpgradeBeforeEjection removes the PodPendingUpgradeBeforeEjectionCondition from the pod.
func ClearPodPendingUpgradeBeforeEjection(client *client.Client, name string) error {
	pod, ok := client.Pods.Get(name)
	if !ok {
		// Pod not in local cache — either already deleted or condition already gone.
		return nil
	}
	return RemovePodCondition(client, pod, PodPendingUpgradeBeforeEjectionCondition)
}

// IsPodPendingUpgradeBeforeEjection returns true if the pod has a pending upgrade before ejection condition set.
func IsPodPendingUpgradeBeforeEjection(pod *v1.Pod) bool {
	condition := GetPodCondition(pod, PodPendingUpgradeBeforeEjectionCondition)
	return condition != nil && condition.Status == v1.ConditionTrue
}

// SetPodPendingEjection marks a scale down pod for ejection during
// the next rebalance. It is the scale down counterpart of
// SetPodPendingUpgradeBeforeEjection and is deliberately a separate
// condition, the upgrade one also gates upgrade completion. The condition
// survives reconcile cycles, so the ejection still happens in the rebalance
// that admits an async scale up pod.
func SetPodPendingEjection(client *client.Client, name string) error {
	pod, ok := client.Pods.Get(name)
	if !ok {
		return fmt.Errorf("%w: unable to set pending ejection condition on pod %s", errors.NewStackTracedError(errors.ErrResourceRequired), name)
	}
	condition := NewPodCondition(PodPendingEjectionCondition, v1.ConditionTrue, "Pod marked for ejection during scale down")
	return UpsertPodCondition(client, pod, condition)
}

// ClearPodPendingEjection removes the PodPendingEjectionCondition from the pod.
func ClearPodPendingEjection(client *client.Client, name string) error {
	pod, ok := client.Pods.Get(name)
	if !ok {
		// Pod not in local cache, either already deleted or condition already gone.
		return nil
	}
	return RemovePodCondition(client, pod, PodPendingEjectionCondition)
}

// IsPodPendingEjection returns true if the pod has the pending ejection condition set.
func IsPodPendingEjection(pod *v1.Pod) bool {
	condition := GetPodCondition(pod, PodPendingEjectionCondition)
	return condition != nil && condition.Status == v1.ConditionTrue
}

// IsPodPendingAnyEjection returns true if the pod is marked for ejection
// by either the scale down or the swap rebalance upgrade path. The node has
// not been rebalanced out yet, so the pod must not be deleted.
func IsPodPendingAnyEjection(pod *v1.Pod) bool {
	return IsPodPendingUpgradeBeforeEjection(pod) || IsPodPendingEjection(pod)
}

// setPodAnnotation is a helper that sets a single annotation on a pod with retry.
func setPodAnnotation(client *client.Client, name, key, value string) error {
	callback := func() error {
		pod, ok := client.Pods.Get(name)
		if !ok {
			return fmt.Errorf("%w: unable to set annotation %s on pod %s", errors.NewStackTracedError(errors.ErrResourceRequired), key, name)
		}

		if pod.Annotations == nil {
			pod.Annotations = map[string]string{}
		}

		pod.Annotations[key] = value

		if _, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
			return err
		}

		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	return retryutil.Retry(ctx, time.Second, callback)
}

// removePodAnnotation is a helper that removes a single annotation from a pod with retry.
func removePodAnnotation(client *client.Client, name, key string) error {
	callback := func() error {
		pod, ok := client.Pods.Get(name)
		if !ok {
			return fmt.Errorf("%w: unable to remove annotation %s from pod %s", errors.NewStackTracedError(errors.ErrResourceRequired), key, name)
		}

		if pod.Annotations == nil {
			return nil
		}

		if _, exists := pod.Annotations[key]; !exists {
			return nil
		}

		delete(pod.Annotations, key)

		if _, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
			return err
		}

		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	return retryutil.Retry(ctx, time.Second, callback)
}

// GetResourceRequestQuantity returns the total quantity of a given resource type that is currently requested by the pod.
func GetResourceRequestQuantity(pod *v1.Pod, resourceName v1.ResourceName) resource.Quantity {
	var resourceQuantity resource.Quantity

	for _, container := range pod.Spec.Containers {
		if resourceRequest, ok := container.Resources.Requests[resourceName]; ok {
			resourceQuantity.Add(resourceRequest)
		}
	}

	return resourceQuantity
}

func IsPodMainContainerReady(pod *v1.Pod) bool {
	if len(pod.Status.ContainerStatuses) == 0 {
		return false
	}

	for _, containerStatus := range pod.Status.ContainerStatuses {
		if containerStatus.Name == constants.CouchbaseContainerName {
			return containerStatus.Ready
		}
	}

	return false
}

// checkIfPVCRequiresUpdate compares the existing PVC spec to the requested PVC spec and returns true if they are not equal. This check first compares the resource requests and limits as quantities,
// as different formats may cause DeepEqual to return false when the quantities are actually equal. If the quantities are equal, the rest of the PVC spec's are compared using DeepEquals.
func checkIfPVCRequiresUpdate(existingSpec, requiredSpec v1.PersistentVolumeClaimSpec) bool {
	if newResourceRequest := requiredSpec.Resources.Requests.Storage(); newResourceRequest != nil {
		// If the requested PVC contains a resource request for storage, check if it is a different quantity to the existing PVC.
		if existingResourceRequest := existingSpec.Resources.Requests.Storage(); existingResourceRequest == nil || !existingResourceRequest.Equal(*newResourceRequest) {
			// Either the existing PVC does not have a resource request for storage, or the requested quantity is different to the existing PVC and therefore
			// we need to update the PVC.
			return true
		}

		// The resource requests are equal, so we should clear the resource request for storage to avoid comparing them again when using DeepEqual.
		delete(requiredSpec.Resources.Requests, v1.ResourceStorage)
		delete(existingSpec.Resources.Requests, v1.ResourceStorage)
	}

	// Do the same as above but for resource limits.
	if newResourceLimit := requiredSpec.Resources.Limits.Storage(); newResourceLimit != nil {
		if existingResourceLimit := existingSpec.Resources.Limits.Storage(); existingResourceLimit == nil || !existingResourceLimit.Equal(*newResourceLimit) {
			return true
		}

		delete(requiredSpec.Resources.Limits, v1.ResourceStorage)
		delete(existingSpec.Resources.Limits, v1.ResourceStorage)
	}

	return !reflect.DeepEqual(existingSpec, requiredSpec)
}

func addOptionalLabelsToPodMetric(cluster *couchbasev2.CouchbaseCluster, existingLabels []string) []string {
	switch metrics.OptionalLabels {
	case metrics.UUIDonly:
		existingLabels = append(existingLabels, string(cluster.GetUID()))
	case metrics.UUIDandName:
		clusterName := cluster.Spec.ClusterSettings.ClusterName
		if clusterName == "" {
			clusterName = cluster.GetName()
		}

		existingLabels = append(existingLabels, string(cluster.GetUID()), clusterName)
	default:
		break
	}

	return existingLabels
}

// FlagPodReady adds a readiness gate to the pod so we can have explicit control over
// pod eviction, when used in conjunction with a pod disruption budget, through the
// pod resource only.
func FlagPodReady(client *client.Client, name string) error {
	pod, found := client.Pods.Get(name)
	if !found {
		// Pod already deleted (by an external actor such as chaos testing)
		// nothing to mark unready, so treat as a no-op.
		return nil
	}

	readinessCondition := GetPodCondition(pod, PodReadinessCondition)
	if readinessCondition != nil {
		return nil
	}

	readinessCondition = NewPodCondition(PodReadinessCondition, v1.ConditionTrue, "")

	err := UpsertPodCondition(client, pod, readinessCondition)
	if err != nil {
		return err
	}

	// Extract cluster name from pod labels for logging
	clusterName := pod.Namespace + "/" + pod.Labels[constants.LabelCluster]
	log.V(1).Info("Pod marked ready by operator", "cluster", clusterName, "pod", pod.Name)

	return nil
}

func FlagPodUnready(client *client.Client, name, reason string) error {
	pod, found := client.Pods.Get(name)
	if !found {
		// Pod already deleted (by an external actor such as chaos testing)
		// nothing to mark unready, so treat as a no-op.
		return nil
	}

	readinessCondition := NewPodCondition(PodReadinessCondition, v1.ConditionFalse, "")

	err := UpsertPodCondition(client, pod, readinessCondition)
	if err != nil {
		return err
	}

	// Extract cluster name from pod labels for logging
	clusterName := pod.Namespace + "/" + pod.Labels[constants.LabelCluster]
	log.V(1).Info("Pod marked unready by operator", "cluster", clusterName, "pod", pod.Name, "reason", reason)

	return nil
}

// FlagPodPendingInitialization adds a condition to the pod indicating that
// it has been created but is not yet ready to be added to the cluster.
func FlagPodPendingInitialization(client *client.Client, pod *v1.Pod, message string) error {
	condition := NewPodCondition(PodPendingInitializationCondition, v1.ConditionTrue, message)

	err := UpsertPodCondition(client, pod, condition)
	if err != nil {
		return err
	}

	return client.Pods.Update(pod)
}

// HasPendingInitializationCondition returns true if the pod has a pending initialization condition.
func HasPendingInitializationCondition(pod *v1.Pod) bool {
	condition := GetPodCondition(pod, PodPendingInitializationCondition)
	return condition != nil && condition.Status == v1.ConditionTrue
}

// ClearPodPendingInitialization removes the pending initialization condition from the pod.
func ClearPodPendingInitialization(client *client.Client, pod *v1.Pod) error {
	err := RemovePodCondition(client, pod, PodPendingInitializationCondition)
	if err != nil {
		return err
	}

	log.V(1).Info("Pod initialization complete, clearing pending condition", "pod", pod.Name)

	return nil
}

// FlagPodExternallyUnreachable adds a condition to the pod indicating that
// it external DNS cannot be reached.
func FlagPodPendingExternalDNS(client *client.Client, pod *v1.Pod, message string) error {
	condition := NewPodCondition(PodPendingExternalDNSCondition, v1.ConditionTrue, message)

	err := UpsertPodCondition(client, pod, condition)
	if err != nil {
		return err
	}

	return client.Pods.Update(pod)
}

// IsPendingDNSMember returns true if the pod is waiting for external DNS propagation.
// Such pods have been CBS-added (PendingAddNodes) but should not yet be rebalanced in —
// they are excluded from rebalance until the alternate address is confirmed reachable.
func IsPendingDNSMember(pod *v1.Pod) bool {
	condition := GetPodCondition(pod, PodPendingExternalDNSCondition)
	if condition == nil {
		return false
	}

	return condition.Status == v1.ConditionTrue
}

// GetPendingTransitionTime returns the time the pod was marked pending.
func GetPendingTransitionTime(pod *v1.Pod) metav1.Time {
	condition := GetPodCondition(pod, PodPendingExternalDNSCondition)
	if condition == nil {
		return metav1.Time{}
	}

	return condition.LastTransitionTime
}

// NewPodCondition creates a new pod condition with the given type, status, and message.
func NewPodCondition(conditionType v1.PodConditionType, status v1.ConditionStatus, message string) *v1.PodCondition {
	return &v1.PodCondition{
		Type:               conditionType,
		Status:             status,
		Message:            message,
		LastTransitionTime: metav1.Time{Time: time.Now()},
	}
}

// GetPodCondition returns the condition of the given type from the pod, or nil if it does not exist.
func GetPodCondition(pod *v1.Pod, conditionType v1.PodConditionType) *v1.PodCondition {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == conditionType {
			return &condition
		}
	}

	return nil
}

// UpsertPodCondition adds a new condition to a pod without overwriting existing conditions.
// If a condition of the same type already exists, it will be updated with the new status and message.
func UpsertPodCondition(client *client.Client, pod *v1.Pod, condition *v1.PodCondition) error {
	// Get current pod conditions so we can add or update the latest conditions.
	currentPod, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Get(context.Background(), pod.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	conditionExists := false
	currentConditions := currentPod.Status.Conditions

	for i, existingCondition := range currentConditions {
		if existingCondition.Type == condition.Type {
			// Update existing condition, but leave the transition time if the status isn't changing
			if existingCondition.Status == condition.Status {
				condition.LastTransitionTime = existingCondition.LastTransitionTime
			}

			currentConditions[i] = *condition
			conditionExists = true

			break
		}
	}

	if !conditionExists {
		currentConditions = append(currentConditions, *condition)
	}

	return patchConditions(client, pod, &currentConditions)
}

// RemovePodCondition removes any conditions of a given type from a pod.
func RemovePodCondition(client *client.Client, pod *v1.Pod, conditionType v1.PodConditionType) error {
	// Get current pod conditions so we can add or update the latest conditions.
	currentPod, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Get(context.Background(), pod.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	currentConditions := currentPod.Status.Conditions
	originalCount := len(currentConditions)

	filteredConditions := []v1.PodCondition{}

	for _, condition := range currentConditions {
		if condition.Type != conditionType {
			filteredConditions = append(filteredConditions, condition)
		}
	}

	// If no conditions were removed, nothing to do
	if len(filteredConditions) == originalCount {
		return nil
	}

	return patchConditions(client, pod, &filteredConditions)
}

// patchConditions upserts the list of conditions on a pod.
func patchConditions(client *client.Client, pod *v1.Pod, conditions *[]v1.PodCondition) error {
	// Create a proper patch structure
	patch := map[string]interface{}{
		"status": map[string]interface{}{
			"conditions": *conditions,
		},
	}

	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return err
	}

	callback := func() error {
		if _, err := client.KubeClient.CoreV1().Pods(pod.Namespace).Patch(context.Background(), pod.Name, types.MergePatchType, patchBytes, metav1.PatchOptions{}, "status"); err != nil {
			return err
		}
		return nil
	}

	if err := retryutil.RetryFor(10*time.Second, callback); err != nil {
		return err
	}

	// Update the pod so the caller has the latest status and update the cache.
	pod.Status.Conditions = *conditions

	return client.Pods.Update(pod)
}
