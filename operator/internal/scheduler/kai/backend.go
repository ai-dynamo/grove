// Copyright 2025 The Grove Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package kai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"sort"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apicommonconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	"github.com/ai-dynamo/grove/operator/internal/utils"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	kaitopologyv1alpha1 "github.com/kai-scheduler/api/kai/v1alpha1"
	kaischedulingv2alpha2 "github.com/kai-scheduler/api/scheduling/v2alpha2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/keymutex"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// schedulerBackend implements the scheduler Backend interface (Backend in scheduler package) for KAI scheduler.
type schedulerBackend struct {
	client client.Client
	scheme *runtime.Scheme
	// name is the pod-facing scheduler name. It keys the scheduler registry, so it must be the value
	// pods carry in spec.schedulerName.
	name             string
	queueLabelKey    string
	nodePoolLabelKey string
	eventRecorder    record.EventRecorder
	profile          configv1beta1.SchedulerProfile
	// configErr is the error from decoding and validating profile.Config, returned by Init.
	configErr    error
	replicaLocks keymutex.KeyMutex
}

var _ scheduler.Backend = (*schedulerBackend)(nil)

const (
	replicaLockStripes = 64

	labelKeyQueueName = "kai.scheduler/queue"
	// labelKeyPreemptibility is the key KAI's podgrouper reads from a workload's top owner.
	labelKeyPreemptibility = "kai.scheduler/preemptibility"
	labelKeyNodePoolName   = "kai.scheduler/node-pool"
	annotationKeySkipPGR   = "kai.scheduler/skip-podgrouper"
	annotationValSkipPGR   = "true"
	annotationKeyTopology  = "kai.scheduler/topology"
	annotationPodGroup     = "pod-group-name"
	labelSubGroup          = "kai.scheduler/subgroup-name"
	podGangFinalizer       = "kai.scheduler/pcs-replica-podgroup"

	annotationKeyTopologySource = "topology.kai/source"
	topologySourceSystem        = "system"

	// stalenessGracePeriodNeverEvict disables KAI stale gang eviction, because Grove terminates gangs itself.
	stalenessGracePeriodNeverEvict = -1 * time.Second
)

// Reasons of the events that the KAI backend records.
const (
	// reasonKAIBackendMappingFailed is the reason of an event recorded when a PodGang cannot be mapped to a KAI PodGroup.
	reasonKAIBackendMappingFailed = "KAIBackendMappingFailed"
	// reasonKAIBackendSyncFailed is the reason of an event recorded when the KAI PodGroup of a PodGang cannot be synced.
	reasonKAIBackendSyncFailed = "KAIBackendSyncFailed"
	// reasonInvalidKAIPreemptibility is the reason of an event recorded when a PodCliqueSet has an invalid KAI
	// preemptibility, which is then left unset.
	reasonInvalidKAIPreemptibility = "InvalidKAIPreemptibility"
	// reasonUnsupportedKAIPreemptibility is the reason of an event recorded when a PodCliqueSet has a KAI
	// preemptibility that Grove does not support, which is then left unset.
	reasonUnsupportedKAIPreemptibility = "UnsupportedKAIPreemptibility"
)

// New creates a new KAI backend instance. profile is the scheduler profile for kai-scheduler;
// the optional profile.Config is decoded into KaiSchedulerConfiguration. An invalid config is
// reported by Init, which the registry calls at operator startup.
func New(cl client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder, profile configv1beta1.SchedulerProfile) scheduler.Backend {
	cfg, err := resolveConfiguration(profile)
	return &schedulerBackend{
		client:           cl,
		scheme:           scheme,
		name:             cfg.SchedulerName,
		queueLabelKey:    cfg.QueueLabelKey,
		nodePoolLabelKey: cfg.NodePoolLabelKey,
		eventRecorder:    eventRecorder,
		profile:          profile,
		configErr:        err,
		replicaLocks:     keymutex.NewHashed(replicaLockStripes),
	}
}

// resolveConfiguration returns the effective KAI configuration for a profile: the options in
// profile.Config with defaults filled in. Unknown fields are rejected so that a misspelled option
// does not silently fall back to a default. On error, the defaults are returned with the error.
func resolveConfiguration(profile configv1beta1.SchedulerProfile) (configv1beta1.KaiSchedulerConfiguration, error) {
	cfg := configv1beta1.KaiSchedulerConfiguration{}
	var err error
	if profile.Config != nil && len(profile.Config.Raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(profile.Config.Raw))
		dec.DisallowUnknownFields()
		if decodeErr := dec.Decode(&cfg); decodeErr != nil {
			cfg = configv1beta1.KaiSchedulerConfiguration{}
			err = fmt.Errorf("invalid kai-scheduler config: %w", decodeErr)
		} else {
			err = validateConfiguration(cfg, field.NewPath("config")).ToAggregate()
		}
	}
	if cfg.SchedulerName == "" {
		cfg.SchedulerName = string(configv1beta1.SchedulerNameKai)
	}
	if cfg.QueueLabelKey == "" {
		cfg.QueueLabelKey = labelKeyQueueName
	}
	if cfg.NodePoolLabelKey == "" {
		cfg.NodePoolLabelKey = labelKeyNodePoolName
	}
	return cfg, err
}

// validateConfiguration validates the options set in a KaiSchedulerConfiguration.
func validateConfiguration(cfg configv1beta1.KaiSchedulerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if cfg.SchedulerName != "" {
		for _, msg := range utilvalidation.IsDNS1123Subdomain(cfg.SchedulerName) {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("schedulerName"), cfg.SchedulerName, msg))
		}
	}
	for _, opt := range []struct{ name, key string }{{"queueLabelKey", cfg.QueueLabelKey}, {"nodePoolLabelKey", cfg.NodePoolLabelKey}} {
		if opt.key == "" {
			continue
		}
		for _, msg := range utilvalidation.IsQualifiedName(opt.key) {
			allErrs = append(allErrs, field.Invalid(fldPath.Child(opt.name), opt.key, msg))
		}
	}
	return allErrs
}

// Name returns the pod-facing scheduler name ("kai-scheduler" unless overridden in the profile
// config), for lookup and logging.
func (b *schedulerBackend) Name() string {
	return b.name
}

// Init rejects an invalid profile config, then registers the KAI API types into b.scheme. It must
// be called before that scheme is used to serialize or deserialize KAI objects.
func (b *schedulerBackend) Init(_ client.Client) error {
	if b.configErr != nil {
		return b.configErr
	}
	if err := kaitopologyv1alpha1.AddToScheme(b.scheme); err != nil {
		return err
	}
	return kaischedulingv2alpha2.AddToScheme(b.scheme)
}

// SyncPodGang converts PodGang to KAI PodGroup and synchronizes it
func (b *schedulerBackend) SyncPodGang(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) error {
	if podGang == nil {
		return fmt.Errorf("podGang is nil")
	}

	pcs, err := componentutils.GetOwningPodCliqueSetForPodGang(ctx, b.client, podGang)
	if err != nil {
		if apierrors.IsNotFound(err) && !podGang.DeletionTimestamp.IsZero() {
			return b.removePodGangFinalizer(ctx, podGang)
		}
		b.recordWarning(podGang, reasonKAIBackendMappingFailed, err)
		return err
	}
	if !pcs.DeletionTimestamp.IsZero() {
		return b.removePodGangFinalizer(ctx, podGang)
	}
	if podGang.Labels[apicommon.LabelEpoch] == "" {
		// Pre-epoch PodGangs are migration inputs, not PodGangMap materializations. Remove any finalizer
		// left by an interrupted migration attempt so it cannot strand legacy objects.
		return b.removePodGangFinalizer(ctx, podGang)
	}

	pcsReplicaIndex, err := podCliqueSetReplicaFromObjectMeta(podGang.ObjectMeta)
	if err != nil {
		b.recordWarning(podGang, reasonKAIBackendMappingFailed, err)
		return err
	}
	lockKey := replicaPodGroupKey(pcs, pcsReplicaIndex).String()
	b.replicaLocks.LockKey(lockKey)
	defer func() { _ = b.replicaLocks.UnlockKey(lockKey) }()

	if err = b.syncPodCliqueSetReplica(ctx, pcs, pcsReplicaIndex, podGang); err != nil {
		return err
	}
	if !podGang.DeletionTimestamp.IsZero() {
		return b.removePodGangFinalizer(ctx, podGang)
	}
	return nil
}

func (b *schedulerBackend) syncPodCliqueSetReplica(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, replica int, podGang *groveschedulerv1alpha1.PodGang) error {
	sourceScheduler := podGang.Labels[apicommon.LabelSchedulerName]
	if sourceScheduler != b.Name() && sourceScheduler != string(configv1beta1.SchedulerNameLPX) {
		return fmt.Errorf("unsupported KAI replica PodGroup source scheduler %q", sourceScheduler)
	}
	var err error
	if isReplicaBeingRemoved(pcs, replica) {
		err = b.deleteReplicaPodGroup(ctx, pcs, replica, sourceScheduler)
	} else {
		materialized, loadErr := b.loadCurrentPodGangs(ctx, pcs, replica, podGang)
		if loadErr != nil {
			return loadErr
		}
		if len(materialized) == 0 {
			err = b.deleteReplicaPodGroup(ctx, pcs, replica, sourceScheduler)
		} else {
			err = b.reconcileReplicaPodGroup(ctx, pcs, replica, materialized, sourceScheduler)
		}
	}
	if err != nil {
		b.recordWarning(podGang, reasonKAIBackendSyncFailed, err)
	}
	return err
}

// isReplicaBeingRemoved checks the shared cleanup projection using persisted PCS status.
// Replica indices can be sparse, so spec.replicas cannot identify removals.
func isReplicaBeingRemoved(pcs *grovecorev1beta1.PodCliqueSet, replica int) bool {
	var scaleInReplicaIndices []int
	if progress := pcs.Status.ScalingProgress; progress != nil {
		scaleInReplicaIndices = make([]int, len(progress.ScaleInReplicaIndices))
		for i, index := range progress.ScaleInReplicaIndices {
			scaleInReplicaIndices[i] = int(index)
		}
	}
	cleanupReplicaIndices := componentutils.ComputePCSReplicaCleanupIndices(pcs, scaleInReplicaIndices)
	return cleanupReplicaIndices.Has(replica)
}

func (b *schedulerBackend) loadCurrentPodGangs(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, replica int, podGang *groveschedulerv1alpha1.PodGang) ([]componentutils.MaterializedPodGang, error) {
	pgm, err := componentutils.GetPodGangMap(ctx, b.client, client.ObjectKeyFromObject(pcs), replica)
	if err != nil {
		return nil, fmt.Errorf("get PodGangMap for PodCliqueSet %s/%s replica %d: %w", pcs.Namespace, pcs.Name, replica, err)
	}
	if int(pgm.Spec.PodCliqueSetReplicaIndex) != replica {
		return nil, fmt.Errorf("PodGangMap %s/%s has replica index %d, expected %d", pgm.Namespace, pgm.Name, pgm.Spec.PodCliqueSetReplicaIndex, replica)
	}
	materialized, err := componentutils.LoadMaterializedPodGangs(ctx, b.client, pcs, pgm, podGang.Labels[apicommon.LabelSchedulerName])
	if err != nil {
		return nil, err
	}
	if podGang.DeletionTimestamp.IsZero() && !containsMaterializedPodGang(materialized, podGang) {
		return nil, fmt.Errorf("triggering PodGang %s/%s UID %q is not a current PodGangMap materialization", podGang.Namespace, podGang.Name, podGang.UID)
	}
	return materialized, nil
}

func containsMaterializedPodGang(materialized []componentutils.MaterializedPodGang, podGang *groveschedulerv1alpha1.PodGang) bool {
	for _, item := range materialized {
		if item.PodGang.Name == podGang.Name && item.PodGang.UID == podGang.UID {
			return true
		}
	}
	return false
}

// PreparePod adds KAI scheduler-specific configuration to the Pod.
// It sets externally-created PodGroup membership because KAI's podgrouper is skipped.
func (b *schedulerBackend) PreparePod(pod *corev1.Pod) error {
	pcsName := pod.Labels[apicommon.LabelPartOfKey]
	if pcsName == "" {
		return fmt.Errorf("KAI scheduler requires pod label %q", apicommon.LabelPartOfKey)
	}
	pcsReplicaIndex, err := podCliqueSetReplicaFromObjectMeta(pod.ObjectMeta)
	if err != nil {
		return fmt.Errorf("KAI scheduler requires valid pod label %q: %w", apicommon.LabelPodCliqueSetReplicaIndex, err)
	}
	podGangName := pod.Labels[apicommon.LabelPodGang]
	if podGangName == "" {
		return fmt.Errorf("KAI scheduler requires pod label %q", apicommon.LabelPodGang)
	}
	subGroupName := pod.Labels[apicommon.LabelPodClique]
	if subGroupName == "" {
		return fmt.Errorf("KAI scheduler requires pod label %q", apicommon.LabelPodClique)
	}

	names, err := newSubGroupNamer(pcsName, pcsReplicaIndex).forPodGang(podGangName)
	if err != nil {
		return fmt.Errorf("KAI scheduler requires valid pod label %q: %w", apicommon.LabelPodGang, err)
	}

	pod.Spec.SchedulerName = b.Name()
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	pod.Annotations[annotationKeySkipPGR] = annotationValSkipPGR
	pod.Annotations[annotationPodGroup] = replicaPodGroupName(pcsName, pcsReplicaIndex)
	pod.Labels[labelSubGroup] = names.podGroupLeaf(subGroupName)
	return nil
}

// ValidatePodCliqueSet runs KAI-specific validations on the PodCliqueSet.
func (b *schedulerBackend) ValidatePodCliqueSet(_ context.Context, pcs *grovecorev1beta1.PodCliqueSet, _ ...scheduler.ValidateOption) error {
	if _, err := resolveQueueNameForPodCliqueSet(pcs, b.queueLabelKey); err != nil {
		return err
	}
	_, err := resolvePreemptibilityForPodCliqueSet(pcs)
	return err
}

func (b *schedulerBackend) ensurePodGangMetadata(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) error {
	if podGang.Annotations[annotationKeySkipPGR] == annotationValSkipPGR && controllerutil.ContainsFinalizer(podGang, podGangFinalizer) {
		return nil
	}
	// Patch metadata separately: LPX may pass a projected spec that must not be refreshed.
	updated := &groveschedulerv1alpha1.PodGang{ObjectMeta: *podGang.ObjectMeta.DeepCopy()}
	before := updated.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[annotationKeySkipPGR] = annotationValSkipPGR
	controllerutil.AddFinalizer(updated, podGangFinalizer)
	if err := b.client.Patch(ctx, updated, client.MergeFrom(before)); err != nil {
		return err
	}
	podGang.Annotations = updated.Annotations
	podGang.Finalizers = updated.Finalizers
	return nil
}

func (b *schedulerBackend) removePodGangFinalizer(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) error {
	if !controllerutil.ContainsFinalizer(podGang, podGangFinalizer) {
		return nil
	}
	before := podGang.DeepCopy()
	controllerutil.RemoveFinalizer(podGang, podGangFinalizer)
	return b.client.Patch(ctx, podGang, client.MergeFrom(before))
}

func (b *schedulerBackend) recordWarning(obj runtime.Object, reason string, err error) {
	if b.eventRecorder != nil && obj != nil && err != nil {
		b.eventRecorder.Eventf(obj, corev1.EventTypeWarning, reason, "%v", err)
	}
}

// getTopologyName resolves topology name from PodGang annotations with fallback keys.
func getTopologyName(podGang *groveschedulerv1alpha1.PodGang) string {
	if podGang.Annotations == nil {
		return ""
	}
	if topologyName := podGang.Annotations[apicommonconstants.AnnotationTopologyName]; topologyName != "" {
		return topologyName
	}
	// Backward compatibility with KAI annotation key.
	return podGang.Annotations[annotationKeyTopology]
}

// resolveTopologyName resolves the KAI-facing topology resource name for a ClusterTopologyBinding.
// bindingName is the ClusterTopologyBinding's own resource name, as recorded on the PodGang's
// topology-name annotation. When the binding declares an externally-managed SchedulerTopologyBinding
// for this backend, that binding's TopologyReference is returned instead, since the externally-managed
// KAI Topology resource may be named differently from the ClusterTopologyBinding itself. Otherwise
// bindingName is returned unchanged. The admission webhook requires the referenced ClusterTopologyBinding
// to exist, but it could have been deleted since admission; treat that as an error rather than silently
// scheduling against an unresolved (and possibly wrong) topology name.
func (b *schedulerBackend) resolveTopologyName(ctx context.Context, bindingName string) (string, error) {
	if bindingName == "" {
		return "", nil
	}
	ct := &grovecorev1beta1.ClusterTopologyBinding{}
	if err := b.client.Get(ctx, client.ObjectKey{Name: bindingName}, ct); err != nil {
		return "", fmt.Errorf("get ClusterTopologyBinding %s: %w", bindingName, err)
	}
	for _, ref := range ct.Spec.SchedulerTopologyBindings {
		if ref.SchedulerName == b.name && ref.TopologyReference != "" {
			return ref.TopologyReference, nil
		}
	}
	return bindingName, nil
}

// toKAITopologyConstraint converts Grove topology constraint to KAI topology constraint.
func toKAITopologyConstraint(topologyConstraint *groveschedulerv1alpha1.TopologyConstraint, topologyName string) (*kaischedulingv2alpha2.TopologyConstraint, error) {
	if topologyConstraint == nil || topologyConstraint.PackConstraint == nil {
		return nil, nil
	}
	if topologyName == "" {
		return nil, fmt.Errorf("topology name cannot be empty when topology constraints are defined")
	}
	result := &kaischedulingv2alpha2.TopologyConstraint{
		Topology: topologyName,
	}
	if topologyConstraint.PackConstraint.Preferred != nil {
		result.PreferredTopologyLevel = *topologyConstraint.PackConstraint.Preferred
	}
	if topologyConstraint.PackConstraint.Required != nil {
		result.RequiredTopologyLevel = *topologyConstraint.PackConstraint.Required
	}
	return result, nil
}

// resolveQueueNameForPodCliqueSet returns the KAI queue configured by a PodCliqueSet.
// A queue set on the PodCliqueSet establishes the queue for the scheduling unit, so
// every explicitly configured PodClique template queue must resolve to the same value.
func resolveQueueNameForPodCliqueSet(pcs *grovecorev1beta1.PodCliqueSet, queueLabelKey string) (string, error) {
	if queueName := resolveQueueNameFromMetadata(pcs.Labels, pcs.Annotations, queueLabelKey); queueName != "" {
		for _, clique := range pcs.Spec.Template.Cliques {
			if clique == nil {
				continue
			}
			if templateQueueName := resolveQueueNameFromMetadata(clique.Labels, clique.Annotations, queueLabelKey); templateQueueName != "" && templateQueueName != queueName {
				return "", fmt.Errorf("KAI queue on PodCliqueSet %s/%s is %q but PodClique template %q resolves to %q", pcs.Namespace, pcs.Name, queueName, clique.Name, templateQueueName)
			}
		}
		return queueName, nil
	}

	queueNames := map[string]struct{}{}
	for _, clique := range pcs.Spec.Template.Cliques {
		if clique == nil {
			continue
		}
		if queueName := resolveQueueNameFromMetadata(clique.Labels, clique.Annotations, queueLabelKey); queueName != "" {
			queueNames[queueName] = struct{}{}
		}
	}

	switch len(queueNames) {
	case 0:
		return "", fmt.Errorf("no KAI queue is configured on PodCliqueSet %s/%s or its PodClique templates", pcs.Namespace, pcs.Name)
	case 1:
		for queueName := range queueNames {
			return queueName, nil
		}
	}

	queueNamesList := make([]string, 0, len(queueNames))
	for queueName := range queueNames {
		queueNamesList = append(queueNamesList, queueName)
	}
	sort.Strings(queueNamesList)
	return "", fmt.Errorf("conflicting KAI queues on PodCliqueSet %s/%s PodClique templates: %v", pcs.Namespace, pcs.Name, queueNamesList)
}

// resolvePreemptibilityForPodCliqueSet returns the KAI preemptibility set by the PodCliqueSet's
// label, or "" when none is set, which leaves KAI to derive it from the priority class. Like KAI's
// podgrouper, it reads labels only.
func resolvePreemptibilityForPodCliqueSet(pcs *grovecorev1beta1.PodCliqueSet) (kaischedulingv2alpha2.Preemptibility, error) {
	preemptibility, err := kaischedulingv2alpha2.ParsePreemptibility(pcs.Labels[labelKeyPreemptibility])
	if err != nil {
		return "", fmt.Errorf("KAI preemptibility on PodCliqueSet %s/%s: %w", pcs.Namespace, pcs.Name, err)
	}
	return preemptibility, nil
}

// resolveQueueNameFromMetadata returns queue from labels first, then falls back to annotations.
func resolveQueueNameFromMetadata(labels, annotations map[string]string, queueLabelKey string) string {
	if labels != nil && labels[queueLabelKey] != "" {
		return labels[queueLabelKey]
	}
	if annotations != nil {
		return annotations[queueLabelKey]
	}
	return ""
}

// inheritRuntimeManagedFields preserves fields that are managed by KAI runtime components.
func (b *schedulerBackend) inheritRuntimeManagedFields(oldPodGroup, newPodGroup *kaischedulingv2alpha2.PodGroup) *kaischedulingv2alpha2.PodGroup {
	newPodGroupCopy := newPodGroup.DeepCopy()
	// These fields are managed by KAI components after initial creation.
	newPodGroupCopy.Spec.MarkUnschedulable = oldPodGroup.Spec.MarkUnschedulable
	newPodGroupCopy.Spec.SchedulingBackoff = oldPodGroup.Spec.SchedulingBackoff
	newPodGroupCopy.Spec.Queue = oldPodGroup.Spec.Queue
	// A node pool can supply a default after creation. Explicit workload placement takes precedence.
	if oldPodGroup.Annotations[annotationKeyTopologySource] == topologySourceSystem &&
		newPodGroupCopy.Spec.TopologyConstraint == (kaischedulingv2alpha2.TopologyConstraint{}) {
		newPodGroupCopy.Spec.TopologyConstraint = oldPodGroup.Spec.TopologyConstraint
	}

	if newPodGroupCopy.Labels == nil {
		newPodGroupCopy.Labels = map[string]string{}
	}
	if nodePoolName := oldPodGroup.Labels[b.nodePoolLabelKey]; nodePoolName != "" {
		newPodGroupCopy.Labels[b.nodePoolLabelKey] = nodePoolName
	}
	if queueName := oldPodGroup.Labels[b.queueLabelKey]; queueName != "" {
		newPodGroupCopy.Labels[b.queueLabelKey] = queueName
	}
	return newPodGroupCopy
}

// podGroupsEqual compares spec plus source-owned metadata fields for update decisions.
func podGroupsEqual(oldPodGroup, newPodGroup *kaischedulingv2alpha2.PodGroup) bool {
	return reflect.DeepEqual(oldPodGroup.Spec, newPodGroup.Spec) &&
		reflect.DeepEqual(oldPodGroup.OwnerReferences, newPodGroup.OwnerReferences) &&
		utils.MapContainsAll(oldPodGroup.Labels, newPodGroup.Labels) &&
		utils.MapContainsAll(oldPodGroup.Annotations, newPodGroup.Annotations)
}

// updatePodGroup copies desired fields from newPodGroup into existing object.
func updatePodGroup(oldPodGroup, newPodGroup *kaischedulingv2alpha2.PodGroup) {
	if newPodGroup.Annotations != nil {
		if oldPodGroup.Annotations == nil {
			oldPodGroup.Annotations = map[string]string{}
		}
		maps.Copy(oldPodGroup.Annotations, newPodGroup.Annotations)
	}
	if newPodGroup.Labels != nil {
		if oldPodGroup.Labels == nil {
			oldPodGroup.Labels = map[string]string{}
		}
		maps.Copy(oldPodGroup.Labels, newPodGroup.Labels)
	}
	oldPodGroup.Spec = newPodGroup.Spec
	oldPodGroup.OwnerReferences = newPodGroup.OwnerReferences
}
