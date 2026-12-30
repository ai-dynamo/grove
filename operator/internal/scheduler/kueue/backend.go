// /*
// Copyright 2026 The Grove Authors.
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
// */

package kueue

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	configv1beta1 "github.com/ai-dynamo/grove/operator/api/config/v1beta1"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/scheduler"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	groveschedulerv1alpha1 "github.com/ai-dynamo/grove/scheduler/api/core/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	kueuev1beta2 "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	kueuepod "sigs.k8s.io/kueue/pkg/util/pod"
	kueueresource "sigs.k8s.io/kueue/pkg/util/resource"
)

const (
	queueNameLabel                    = "kueue.x-k8s.io/queue-name"
	podGroupNameLabel                 = "kueue.x-k8s.io/pod-group-name"
	podGroupTotalCountAnnotation      = "kueue.x-k8s.io/pod-group-total-count"
	prebuiltWorkloadNameLabel         = "kueue.x-k8s.io/prebuilt-workload-name"
	podGroupServingAnnotation         = "kueue.x-k8s.io/pod-group-serving"
	podFinalizer                      = "kueue.x-k8s.io/managed"
	podSetRequiredTopologyAnnotation  = "kueue.x-k8s.io/podset-required-topology"
	podSetPreferredTopologyAnnotation = "kueue.x-k8s.io/podset-preferred-topology"
	podSetUnconstrainedAnnotation     = "kueue.x-k8s.io/podset-unconstrained-topology"
	roleHashAnnotation                = "kueue.x-k8s.io/role-hash"
	isGroupWorkloadAnnotation         = "kueue.x-k8s.io/is-group-workload"
	// priorityClassLabel on a PodCliqueSet names the Kueue WorkloadPriorityClass of its Workloads. Grove mirrors
	// PodCliqueSet labels onto its PodGangs, so the backend reads it from the PodGang.
	priorityClassLabel = "kueue.x-k8s.io/priority-class"
	// maxWorkloadPodSets is the maxItems of a Workload's spec.podSets in Kueue v0.20.1, the version this backend
	// supports (v0.17 caps it at 8).
	maxWorkloadPodSets = 18
)

type resolvedTopologyRequest struct {
	request     *kueuev1beta2.PodSetTopologyRequest
	annotations map[string]string
}

type schedulerBackend struct {
	client        client.Client
	directReader  client.Reader
	scheme        *runtime.Scheme
	name          string
	eventRecorder record.EventRecorder
	profile       configv1beta1.SchedulerProfile
	config        configv1beta1.KueueSchedulerConfiguration
}

var (
	_ scheduler.Backend                 = (*schedulerBackend)(nil)
	_ scheduler.PodCliqueScaleValidator = (*schedulerBackend)(nil)
	_ scheduler.Finalizer               = (*schedulerBackend)(nil)
)

// New creates a new Kueue backend instance. profile is the scheduler profile for kueue; schedulerBackend
// uses profile.Name and may unmarshal profile.Config into KueueSchedulerConfiguration.
func New(cl client.Client, scheme *runtime.Scheme, eventRecorder record.EventRecorder, profile configv1beta1.SchedulerProfile) scheduler.Backend {
	return &schedulerBackend{
		client:        cl,
		scheme:        scheme,
		name:          string(profile.Name),
		eventRecorder: eventRecorder,
		profile:       profile,
		config:        defaultConfig(),
	}
}

func (b *schedulerBackend) Name() string {
	return b.name
}

func (b *schedulerBackend) Init(directClient client.Client) error {
	if err := kueuev1beta2.AddToScheme(b.scheme); err != nil {
		return fmt.Errorf("failed to add Kueue APIs to scheme: %w", err)
	}
	// Falls back to the cached client so tests that call Init(nil) keep working.
	b.directReader = directClient
	if b.directReader == nil {
		b.directReader = b.client
	}
	if b.profile.Config == nil || len(b.profile.Config.Raw) == 0 {
		return nil
	}
	// Unknown fields are rejected so that a misspelled option does not silently fall back to a default.
	var cfg configv1beta1.KueueSchedulerConfiguration
	dec := json.NewDecoder(bytes.NewReader(b.profile.Config.Raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("invalid kueue scheduler config: %w", err)
	}
	if err := validateConfiguration(cfg, field.NewPath("config")).ToAggregate(); err != nil {
		return err
	}
	b.config = withDefaults(cfg)
	return nil
}

// SyncPodGang builds a prebuilt Kueue Workload for every PodGang, mapping each PodGroup to a Kueue podSet.
// Standalone PodCliques express partial-gang semantics via minCount == minAvailable, while PodCliques that
// belong to a PodCliqueScalingGroup are all-or-nothing (minCount == count). The anchor PodGang's Workload holds
// every standalone PodClique and each PodCliqueScalingGroup's minAvailable replicas, so Kueue admits and evicts
// them together. Each replica above minAvailable has its own PodGang and Workload, created once the anchor is
// scheduled.
func (b *schedulerBackend) SyncPodGang(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang) error {
	if !podGang.DeletionTimestamp.IsZero() {
		return nil
	}
	pcsName := podGang.Labels[apicommon.LabelPartOfKey]
	if pcsName == "" {
		return fmt.Errorf("PodGang %s/%s must set label %q", podGang.Namespace, podGang.Name, apicommon.LabelPartOfKey)
	}
	return b.ensureWorkload(ctx, podGang, pcsName, b.client)
}

// ensureWorkload ensures a usable prebuilt Kueue Workload exists for podGang, creating it if absent once the
// PodGangs that podGang depends on are scheduled. An existing Workload that is no longer usable (Finished, or
// deactivated by Kueue) is deleted and rebuilt from scratch instead of repaired in place, since Kueue Workload
// podSets are immutable once admitted. A usable Workload only has its priority class kept in step with the PodGang.
// A Workload of the same name that podGang does not own belongs to an earlier PodGang of that name and is left to
// garbage collection (see workloadOwnedByPodGang).
// Grove has no watch on Workloads, so PreparePod also calls this for every Pod it prepares. It returns an
// error, so the caller requeues, while the old Workload is still being deleted.
//
// reader is used only for the existence/health Get: PreparePod passes b.directReader (uncached) since
// the cache can still show a pre-repair Workload immediately after Kueue writes Finished, while
// SyncPodGang passes b.client (cached), since a routine reconcile has no such freshness requirement.
func (b *schedulerBackend) ensureWorkload(ctx context.Context, podGang *groveschedulerv1alpha1.PodGang, pcsName string, reader client.Reader) error {
	existing := &kueuev1beta2.Workload{}
	err := reader.Get(ctx, client.ObjectKey{Namespace: podGang.Namespace, Name: podGang.Name}, existing)
	switch {
	case err == nil:
		usable, err := workloadUsableBy(existing, podGang)
		if err != nil {
			return err
		}
		if usable {
			return b.syncWorkloadPriorityClass(ctx, existing, podGang)
		}
		if existing.DeletionTimestamp != nil {
			return fmt.Errorf("prebuilt kueue Workload %s/%s is still being deleted", podGang.Namespace, podGang.Name)
		}
		// The preconditions keep a stale read from deleting a replacement that another caller already created.
		preconditions := client.Preconditions{UID: &existing.UID, ResourceVersion: &existing.ResourceVersion}
		if err := b.client.Delete(ctx, existing, preconditions); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete stale prebuilt kueue Workload %s/%s: %w", podGang.Namespace, podGang.Name, err)
		}
		log.FromContext(ctx).Info("Deleted stale prebuilt Kueue Workload", "workload", client.ObjectKeyFromObject(existing))
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("failed to get prebuilt kueue Workload %s/%s: %w", podGang.Namespace, podGang.Name, err)
	}

	// Grove holds podGang's pods until the PodGangs it depends on are scheduled, and Kueue reserves quota on
	// admission, so create the Workload only then. The PodGang controller resyncs podGang at that point.
	dependenciesScheduled, err := componentutils.PodGangDependenciesEverScheduled(ctx, b.client, podGang)
	if err != nil {
		return fmt.Errorf("failed to check the dependencies of PodGang %s/%s: %w", podGang.Namespace, podGang.Name, err)
	}
	if !dependenciesScheduled {
		log.FromContext(ctx).V(1).Info("Waiting for the PodGangs this PodGang depends on to be scheduled before creating its prebuilt Kueue Workload", "podGang", client.ObjectKeyFromObject(podGang))
		return nil
	}

	pcs := &grovecorev1beta1.PodCliqueSet{}
	if err := b.client.Get(ctx, client.ObjectKey{Namespace: podGang.Namespace, Name: pcsName}, pcs); err != nil {
		return fmt.Errorf("failed to get PodCliqueSet %s/%s for PodGang %s: %w", podGang.Namespace, pcsName, podGang.Name, err)
	}
	workload, err := b.buildPrebuiltWorkload(ctx, pcs, podGang)
	if err != nil {
		return err
	}
	if err = b.client.Create(ctx, workload); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create prebuilt kueue Workload %s/%s: %w", podGang.Namespace, podGang.Name, err)
		}
		// The Workload is either a concurrent caller's replacement or the old one still being deleted.
		current := &kueuev1beta2.Workload{}
		if err := b.directReader.Get(ctx, client.ObjectKeyFromObject(workload), current); err != nil {
			return fmt.Errorf("failed to get prebuilt kueue Workload %s/%s: %w", podGang.Namespace, podGang.Name, err)
		}
		usable, err := workloadUsableBy(current, podGang)
		if err != nil {
			return err
		}
		if !usable {
			return fmt.Errorf("prebuilt kueue Workload %s/%s is still being replaced", podGang.Namespace, podGang.Name)
		}
		log.FromContext(ctx).V(4).Info("Prebuilt Kueue Workload already recreated by a concurrent caller", "workload", client.ObjectKeyFromObject(workload))
		return nil
	}
	log.FromContext(ctx).Info("Created prebuilt Kueue Workload", "workload", client.ObjectKeyFromObject(workload))
	return nil
}

// workloadOwnedByPodGang reports whether wl was created for this incarnation of podGang. A scaled-in PodGang can be
// recreated under the same name while its Workload is still alive: Kueue adds the admitted Pods as owners, so
// garbage collection removes only the deleted PodGang's owner reference and keeps the Workload until those Pods are
// gone. Matching on the UID keeps the recreated PodGang from adopting that Workload and its admission.
func workloadOwnedByPodGang(wl *kueuev1beta2.Workload, podGang *groveschedulerv1alpha1.PodGang) bool {
	return slices.ContainsFunc(wl.OwnerReferences, func(ref metav1.OwnerReference) bool { return ref.UID == podGang.UID })
}

// workloadUsableBy reports whether wl, the Workload found under podGang's name, can serve podGang as it is. It is false
// while wl is being deleted or needs replacement (see workloadNeedsReplacement). It returns an error, so the caller
// requeues, while wl belongs to an earlier PodGang of the same name: Grove neither uses nor deletes that Workload, and
// leaves it to garbage collection, which removes it once the Pods it admitted are gone. Ownership is checked first so
// that such a Workload is never deleted as stale.
func workloadUsableBy(wl *kueuev1beta2.Workload, podGang *groveschedulerv1alpha1.PodGang) (bool, error) {
	if !workloadOwnedByPodGang(wl, podGang) {
		return false, fmt.Errorf("prebuilt kueue Workload %s/%s is not owned by PodGang UID %s; waiting for the Workload of an earlier PodGang of the same name to be garbage collected", podGang.Namespace, podGang.Name, podGang.UID)
	}
	return wl.DeletionTimestamp == nil && !workloadNeedsReplacement(wl), nil
}

// workloadNeedsReplacement reports whether wl is permanently unusable and must be deleted and rebuilt.
// Kueue never transitions a Finished or deactivated Workload back to a usable state.
func workloadNeedsReplacement(wl *kueuev1beta2.Workload) bool {
	if apimeta.IsStatusConditionTrue(wl.Status.Conditions, kueuev1beta2.WorkloadFinished) {
		return true
	}
	return wl.Spec.Active != nil && !*wl.Spec.Active
}

// buildPrebuiltWorkload constructs a prebuilt Kueue Workload from a PodGang, mapping each PodGroup to a Kueue
// podSet. The podSet name is the PodGroup FQN so scaling-group replicas of the same clique stay unique. count
// is the clique replicas; minCount is the PodGroup minReplicas for standalone cliques and is forced to count
// for scaling-group cliques.
func (b *schedulerBackend) buildPrebuiltWorkload(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, podGang *groveschedulerv1alpha1.PodGang) (*kueuev1beta2.Workload, error) {
	queueName, err := queueNameForPodCliqueSet(pcs)
	if err != nil {
		return nil, err
	}

	// Kueue permits at most one podSet per Workload to set minCount (partial admission is limited to a single
	// podSet). Grove therefore only sets minCount on the first podSet whose minCount is strictly less than its
	// count; all other podSets (including every PodCliqueScalingGroup clique, which is all-or-nothing) omit
	// minCount, which Kueue defaults to count.
	minCountUsed := false
	podSets := make([]kueuev1beta2.PodSet, 0, len(podGang.Spec.PodGroups))
	for _, podGroup := range podGang.Spec.PodGroups {
		cliqueTemplate, err := b.resolveCliqueTemplate(ctx, pcs, podGroup.Name)
		if err != nil {
			return nil, err
		}
		topologyRequest := b.topologyRequestForPodGroup(podGang, podGroup.Name)
		template := corev1.PodTemplateSpec{Spec: *cliqueTemplate.Spec.PodSpec.DeepCopy()}
		if topologyRequest != nil {
			template.Annotations = topologyRequest.annotations
		}

		count := cliqueTemplate.Spec.Replicas
		minCount := podGroup.MinReplicas
		if minCount <= 0 || minCount > count {
			return nil, fmt.Errorf("PodGroup %q in PodGang %s/%s has minReplicas %d outside the valid range [1, %d]", podGroup.Name, podGang.Namespace, podGang.Name, minCount, count)
		}

		podSet := kueuev1beta2.PodSet{
			Name:     kueuev1beta2.NewPodSetReference(podGroup.Name),
			Count:    count,
			Template: template,
		}
		isPartiallyAdmittedStandalonePodGroup := !isCliqueInScalingGroup(pcs, cliqueTemplate.Name) && minCount < count
		if isPartiallyAdmittedStandalonePodGroup {
			if minCountUsed {
				return nil, fmt.Errorf("PodGang %s/%s has more than one partially admitted standalone PodGroup", podGang.Namespace, podGang.Name)
			}
			podSet.MinCount = &minCount
			minCountUsed = true
		}
		if topologyRequest != nil {
			podSet.TopologyRequest = topologyRequest.request
		} else if cliqueTemplate.Annotations[podSetUnconstrainedAnnotation] == "true" {
			// Kueue derives this request from the Pod annotation only for Workloads it builds itself.
			podSet.TopologyRequest = &kueuev1beta2.PodSetTopologyRequest{Unconstrained: ptr.To(true)}
			podSet.Template.Annotations = map[string]string{podSetUnconstrainedAnnotation: "true"}
		}
		podSets = append(podSets, podSet)
	}
	if ptr.Deref(b.config.EnablePodSetGroupTopology, false) {
		applyTopologyGroups(ctx, podGang, podSets)
	}
	// Kueue checks a prebuilt Workload against its pods' PodSets sorted by name, and finishes it as OutOfSync
	// if the Workload lists them in another order.
	slices.SortFunc(podSets, func(a, b kueuev1beta2.PodSet) int { return cmp.Compare(a.Name, b.Name) })

	workload := &kueuev1beta2.Workload{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: podGang.Namespace,
			Name:      podGang.Name,
			// Required for Kueue to route Workload events to the pod-group reconciler; see commit message.
			Annotations: map[string]string{isGroupWorkloadAnnotation: "true"},
		},
		Spec: kueuev1beta2.WorkloadSpec{
			QueueName: kueuev1beta2.LocalQueueName(queueName),
			PodSets:   podSets,
		},
	}
	if name := podGang.Labels[priorityClassLabel]; name != "" {
		priority, err := b.workloadPriorityClassValue(ctx, name)
		if err != nil {
			return nil, err
		}
		workload.Spec.PriorityClassRef = kueuev1beta2.NewWorkloadPriorityClassRef(name)
		workload.Spec.Priority = &priority
	}
	// Own the Workload by the PodGang so Kubernetes garbage collection removes it once the PodGang and all
	// member Pods (which Kueue adds as owners on admission) are gone.
	if err := controllerutil.SetOwnerReference(podGang, workload, b.scheme); err != nil {
		return nil, fmt.Errorf("failed to set owner reference on prebuilt kueue Workload %s/%s: %w", podGang.Namespace, podGang.Name, err)
	}
	return workload, nil
}

// syncWorkloadPriorityClass points an existing Workload at the WorkloadPriorityClass that its PodGang's
// priorityClassLabel names, so that changing the label on the PodCliqueSet reprioritizes its Workloads in place.
// Kueue allows a Workload to switch WorkloadPriorityClass even while it holds quota, so nothing is evicted.
// Kueue keeps spec.priority in step with the class's value from then on, so only a change of class is acted on.
func (b *schedulerBackend) syncWorkloadPriorityClass(ctx context.Context, wl *kueuev1beta2.Workload, podGang *groveschedulerv1alpha1.PodGang) error {
	desired := podGang.Labels[priorityClassLabel]
	var current string
	if ref := wl.Spec.PriorityClassRef; ref != nil {
		if ref.Group != kueuev1beta2.WorkloadPriorityClassGroup || ref.Kind != kueuev1beta2.WorkloadPriorityClassKind {
			// Grove only ever sets a WorkloadPriorityClass; leave any other priority source alone.
			return nil
		}
		current = ref.Name
	}
	if desired == current {
		return nil
	}
	// Kueue rejects adding or removing a priorityClassRef once a Workload has reserved quota. Adding or removing the
	// label is still allowed, since tools that generate PodCliqueSets often derive it from a priority setting and set
	// it only when that is non-zero; such a Workload keeps its priority, and Workloads built later follow the label.
	if (desired == "" || current == "") && apimeta.IsStatusConditionTrue(wl.Status.Conditions, kueuev1beta2.WorkloadQuotaReserved) {
		log.FromContext(ctx).V(1).Info("Leaving the priority class of a Workload that has reserved quota unchanged, since Kueue does not allow adding or removing it",
			"workload", client.ObjectKeyFromObject(wl), "current", current, "desired", desired)
		return nil
	}
	patch := client.MergeFrom(wl.DeepCopy())
	if desired == "" {
		wl.Spec.PriorityClassRef = nil
		wl.Spec.Priority = nil
	} else {
		priority, err := b.workloadPriorityClassValue(ctx, desired)
		if err != nil {
			return err
		}
		wl.Spec.PriorityClassRef = kueuev1beta2.NewWorkloadPriorityClassRef(desired)
		wl.Spec.Priority = &priority
	}
	if err := b.client.Patch(ctx, wl, patch); err != nil {
		return fmt.Errorf("failed to update the priority class of prebuilt kueue Workload %s/%s: %w", wl.Namespace, wl.Name, err)
	}
	log.FromContext(ctx).Info("Updated the priority class of prebuilt Kueue Workload", "workload", client.ObjectKeyFromObject(wl), "from", current, "to", desired)
	return nil
}

// workloadPriorityClassValue returns the value of the named WorkloadPriorityClass. Kueue only resolves a class to
// spec.priority for Workloads it builds itself, and requires spec.priority whenever spec.priorityClassRef is set,
// so Grove resolves it for its prebuilt Workloads. A missing class is an error rather than a fallback to the
// default priority, so a Workload is never admitted at a priority other than the one asked for.
func (b *schedulerBackend) workloadPriorityClassValue(ctx context.Context, name string) (int32, error) {
	wpc := &kueuev1beta2.WorkloadPriorityClass{}
	if err := b.client.Get(ctx, client.ObjectKey{Name: name}, wpc); err != nil {
		return 0, fmt.Errorf("failed to get WorkloadPriorityClass %q: %w", name, err)
	}
	return wpc.Value, nil
}

// queueNameForPodCliqueSet returns the Kueue local queue name for the given PodCliqueSet, derived from
// its queueNameLabel label.
func queueNameForPodCliqueSet(pcs *grovecorev1beta1.PodCliqueSet) (string, error) {
	queueName := pcs.Labels[queueNameLabel]
	if queueName == "" {
		return "", fmt.Errorf("PodCliqueSet %s/%s must set label %q for Kueue queue selection", pcs.Namespace, pcs.Name, queueNameLabel)
	}
	return queueName, nil
}

// isCliqueInScalingGroup reports whether the named clique is a member of any PodCliqueScalingGroup.
func isCliqueInScalingGroup(pcs *grovecorev1beta1.PodCliqueSet, cliqueName string) bool {
	for _, config := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		for _, name := range config.CliqueNames {
			if name == cliqueName {
				return true
			}
		}
	}
	return false
}

// basePodGangPodGroupCount returns how many PodGroups pcs's base PodGang has: one per standalone clique, plus one per
// clique for each of a scaling group's minAvailable replicas (see buildBootstrapAnchorEntry).
func basePodGangPodGroupCount(pcs *grovecorev1beta1.PodCliqueSet) int {
	count := 0
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if cliqueTemplate != nil && !isCliqueInScalingGroup(pcs, cliqueTemplate.Name) {
			count++
		}
	}
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		count += int(ptr.Deref(pcsgConfig.MinAvailable, 1)) * len(pcsgConfig.CliqueNames)
	}
	return count
}

func (b *schedulerBackend) resolveCliqueTemplate(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, podCliqueName string) (*grovecorev1beta1.PodCliqueTemplateSpec, error) {
	pclq := &grovecorev1beta1.PodClique{}
	if err := b.client.Get(ctx, client.ObjectKey{Namespace: pcs.Namespace, Name: podCliqueName}, pclq); err != nil {
		return nil, fmt.Errorf("failed to get PodClique %s/%s: %w", pcs.Namespace, podCliqueName, err)
	}
	templateName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve template name for PodClique %s/%s: %w", pclq.Namespace, pclq.Name, err)
	}
	cliqueTemplate := componentutils.FindPodCliqueTemplateSpecByName(pcs, templateName)
	if cliqueTemplate == nil {
		return nil, fmt.Errorf("no clique template %q found for PodClique %s/%s in PodCliqueSet %s/%s", templateName, pclq.Namespace, pclq.Name, pcs.Namespace, pcs.Name)
	}
	return cliqueTemplate, nil
}

func (b *schedulerBackend) PreparePod(pod *corev1.Pod) error {
	pcsName := pod.Labels[apicommon.LabelPartOfKey]
	if pcsName == "" {
		return fmt.Errorf("kueue backend requires pod label %q", apicommon.LabelPartOfKey)
	}
	podCliqueName := pod.Labels[apicommon.LabelPodClique]
	if podCliqueName == "" {
		return fmt.Errorf("kueue backend requires pod label %q", apicommon.LabelPodClique)
	}
	podGangName := pod.Labels[apicommon.LabelPodGang]
	if podGangName == "" {
		return fmt.Errorf("kueue backend requires pod label %q", apicommon.LabelPodGang)
	}
	pcs := &grovecorev1beta1.PodCliqueSet{}
	if err := b.client.Get(context.Background(), client.ObjectKey{Namespace: pod.Namespace, Name: pcsName}, pcs); err != nil {
		return fmt.Errorf("failed to get PodCliqueSet %s/%s when preparing Pod: %w", pod.Namespace, pcsName, err)
	}
	podGang := &groveschedulerv1alpha1.PodGang{}
	if err := b.client.Get(context.Background(), client.ObjectKey{Namespace: pod.Namespace, Name: podGangName}, podGang); err != nil {
		return fmt.Errorf("failed to get PodGang %s/%s when preparing Pod: %w", pod.Namespace, podGangName, err)
	}
	// Repair a Workload that Kueue permanently finished or deactivated out from under this PodGang
	// (see ensureWorkload) before preparing this replacement Pod.
	if err := b.ensureWorkload(context.Background(), podGang, pcsName, b.directReader); err != nil {
		return fmt.Errorf("failed to ensure prebuilt kueue Workload for PodGang %s/%s when preparing Pod: %w", pod.Namespace, podGangName, err)
	}
	queueName, err := queueNameForPodCliqueSet(pcs)
	if err != nil {
		return err
	}

	pod.Spec.SchedulerName = b.config.UnderlyingSchedulerName
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}
	pod.Labels[queueNameLabel] = queueName
	pod.Labels[podGroupNameLabel] = podGangName
	pod.Labels[prebuiltWorkloadNameLabel] = podGangName
	totalPodCount, err := b.podGangTotalPodCount(context.Background(), pcs, podGang)
	if err != nil {
		return err
	}
	pod.Annotations[podGroupTotalCountAnnotation] = strconv.Itoa(totalPodCount)
	pod.Annotations[roleHashAnnotation] = podCliqueName
	// A serving group never finishes, so evicting or preempting it always requeues the same Workload. Kueue
	// then never releases its pod finalizer, so Grove does (RemovePodFinalizers).
	pod.Annotations[podGroupServingAnnotation] = "true"
	if topologyRequest := b.topologyRequestForPodGroup(podGang, podCliqueName); topologyRequest != nil {
		for k, v := range topologyRequest.annotations {
			if pod.Annotations[k] == "" {
				pod.Annotations[k] = v
			}
		}
	}
	return nil
}

// RemovePodFinalizers removes the finalizer Kueue's pod webhook adds to every Pod it manages.
func (b *schedulerBackend) RemovePodFinalizers(ctx context.Context, pod *corev1.Pod) error {
	if !controllerutil.ContainsFinalizer(pod, podFinalizer) {
		return nil
	}
	patched := pod.DeepCopy()
	controllerutil.RemoveFinalizer(patched, podFinalizer)
	if err := b.client.Patch(ctx, patched, client.MergeFromWithOptions(pod, client.MergeFromWithOptimisticLock{})); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to remove finalizer %q from Pod %s: %w", podFinalizer, client.ObjectKeyFromObject(pod), err)
	}
	return nil
}

// IsPodFinalized mirrors Kueue's isPodRunnableOrSucceeded: Kueue stops counting a deleted pod once it has
// failed, or if it never got a node.
func (b *schedulerBackend) IsPodFinalized(pod *corev1.Pod) bool {
	return pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodFailed
}

func (b *schedulerBackend) topologyRequestForPodGroup(podGang *groveschedulerv1alpha1.PodGang, podGroupName string) *resolvedTopologyRequest {
	requiredKey := scheduler.RequiredTopologyKeyForPodGroup(podGang, podGroupName, "")
	preferredKey := scheduler.PreferredTopologyKeyForPodGroup(podGang, podGroupName)
	if requiredKey == "" && preferredKey == "" {
		return nil
	}
	request := &kueuev1beta2.PodSetTopologyRequest{}
	annotations := make(map[string]string, 2)
	if requiredKey != "" {
		request.Required = &requiredKey
		annotations[podSetRequiredTopologyAnnotation] = requiredKey
	}
	if preferredKey != "" {
		request.Preferred = &preferredKey
		annotations[podSetPreferredTopologyAnnotation] = preferredKey
	}
	return &resolvedTopologyRequest{request: request, annotations: annotations}
}

func (b *schedulerBackend) podGangTotalPodCount(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet, podGang *groveschedulerv1alpha1.PodGang) (int, error) {
	total := 0
	for _, podGroup := range podGang.Spec.PodGroups {
		cliqueTemplate, err := b.resolveCliqueTemplate(ctx, pcs, podGroup.Name)
		if err != nil {
			return 0, err
		}
		total += int(cliqueTemplate.Spec.Replicas)
	}
	return total, nil
}

// ValidatePodCliqueSet rejects PodCliqueSets that cannot be represented as a valid Kueue Workload.
// Grove builds one prebuilt Kueue Workload per PodGang and maps each standalone PodClique with
// minAvailable < replicas to a Kueue podSet that sets minCount. Kueue permits at most one podSet per
// Workload to set minCount, so at most one standalone PodClique may declare partial-gang
// (minAvailable < replicas) semantics. The PodCliques that belong to a PodCliqueScalingGroup are
// always all-or-nothing and must not declare minAvailable < replicas.
func (b *schedulerBackend) ValidatePodCliqueSet(_ context.Context, pcs *grovecorev1beta1.PodCliqueSet, opts ...scheduler.ValidateOption) error {
	queueName, err := queueNameForPodCliqueSet(pcs)
	if err != nil {
		return err
	}
	// Neither Grove nor Kueue moves an existing Workload of a serving pod group to another queue, so only new
	// Workloads would use the new queue.
	oldPCS := scheduler.NewValidateOptions(opts...).OldPCS
	if oldPCS != nil && oldPCS.Labels[queueNameLabel] != queueName {
		return fmt.Errorf("kueue backend does not support changing label %q (%q -> %q) because existing Kueue Workloads stay in their queue; recreate the PodCliqueSet to move it to another queue", queueNameLabel, oldPCS.Labels[queueNameLabel], queueName)
	}
	if oldPCS != nil {
		if err := validateSchedulingUpdate(oldPCS, pcs); err != nil {
			return err
		}
	}

	// Grove materializes an HPA per clique declaring autoScalingConfig, which would scale the PodClique
	// and be denied by ValidatePodCliqueScale on every attempt. Reject it up front instead.
	var autoScaledCliques []string
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if cliqueTemplate == nil {
			continue
		}
		if cliqueTemplate.Spec.ScaleConfig != nil {
			autoScaledCliques = append(autoScaledCliques, cliqueTemplate.Name)
		}
	}
	if len(autoScaledCliques) > 0 {
		return fmt.Errorf("kueue backend does not support autoScalingConfig on a PodClique because scaling a PodClique reshapes an existing PodGang whose Kueue Workload podSets are immutable, but the following declare it: %s; declare autoscaling on a PodCliqueScalingGroup instead", strings.Join(autoScaledCliques, ", "))
	}

	var (
		partialGangCliques     []string
		partialGangPCSGCliques []string
	)
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if cliqueTemplate == nil {
			continue
		}
		minAvailable := cliqueTemplate.Spec.MinAvailable
		// A nil minAvailable defaults to replicas, so it is a full gang.
		if minAvailable == nil {
			continue
		}
		isPartialGang := *minAvailable > 0 && *minAvailable < cliqueTemplate.Spec.Replicas
		if !isPartialGang {
			continue
		}
		if isCliqueInScalingGroup(pcs, cliqueTemplate.Name) {
			partialGangPCSGCliques = append(partialGangPCSGCliques, cliqueTemplate.Name)
			continue
		}
		partialGangCliques = append(partialGangCliques, cliqueTemplate.Name)
	}

	// PodCliques that belong to a PodCliqueScalingGroup are treated as all-or-nothing by the Kueue backend:
	// their podSets never set minCount, so a member clique's minAvailable < replicas would be silently
	// ignored. Reject it so an accepted PodCliqueSet behaves as specified.
	if len(partialGangPCSGCliques) > 0 {
		return fmt.Errorf("kueue backend requires PodCliques that are members of a PodCliqueScalingGroup to set minAvailable == replicas (all-or-nothing), but the following set minAvailable < replicas: %s", strings.Join(partialGangPCSGCliques, ", "))
	}

	// Grove maps each standalone PodClique with minAvailable < replicas to a Kueue podSet that sets minCount,
	// and Kueue permits minCount on at most one podSet per Workload.
	if len(partialGangCliques) > 1 {
		return fmt.Errorf("kueue backend allows at most one standalone PodClique with minAvailable < replicas because Kueue permits minCount on at most one podSet per Workload, but found %d: %s", len(partialGangCliques), strings.Join(partialGangCliques, ", "))
	}

	// Each PodGroup becomes a Workload podSet, and the base PodGang has the most PodGroups.
	if podGroups := basePodGangPodGroupCount(pcs); podGroups > maxWorkloadPodSets {
		return fmt.Errorf("kueue backend allows at most %d PodGroups per PodGang because Kueue permits at most %d podSets per Workload, but this PodCliqueSet's base PodGang would have %d (one per standalone PodClique, plus minAvailable times the cliques of each PodCliqueScalingGroup)", maxWorkloadPodSets, maxWorkloadPodSets, podGroups)
	}

	// Kueue rejects a pod whose podSet carries more than one topology annotation, so a PodGroup cannot
	// resolve both a required and a preferred topology domain. Resolve them as topologyRequestForPodGroup will.
	preview := podGangTopologyPreview(pcs)
	var bothRequiredAndPreferredCliques []string
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if cliqueTemplate == nil {
			continue
		}
		required := scheduler.RequiredTopologyKeyForPodGroup(preview, cliqueTemplate.Name, "")
		preferred := scheduler.PreferredTopologyKeyForPodGroup(preview, cliqueTemplate.Name)
		if required != "" && preferred != "" {
			bothRequiredAndPreferredCliques = append(bothRequiredAndPreferredCliques, cliqueTemplate.Name)
		}
	}
	if len(bothRequiredAndPreferredCliques) > 0 {
		return fmt.Errorf("kueue backend does not support a PodClique resolving both a required and a preferred topology domain because Kueue rejects a pod with more than one topology annotation, but the following resolve both: %s", strings.Join(bothRequiredAndPreferredCliques, ", "))
	}

	// With enablePodSetGroupTopology, a required group constraint is honoured as one group or rejected.
	if errs, _ := b.checkTopologyGroups(pcs, opts...); len(errs) > 0 {
		return fmt.Errorf("kueue backend with enablePodSetGroupTopology enabled cannot honour a required PodCliqueScalingGroup topology constraint: %s", strings.Join(errs, "; "))
	}
	return nil
}

// RollingRecreate and OnDelete replace Pods within the same PodGang. Its Workload keeps the
// original PodSets, so replacement Pods must still fit the same quota and placement.
func validateSchedulingUpdate(oldPCS, pcs *grovecorev1beta1.PodCliqueSet) error {
	strategy := componentutils.ResolveUpdateStrategyType(pcs)
	if strategy == grovecorev1beta1.CoherentStrategy {
		return nil
	}
	// The stored Coherent template can already contain new requests while the old
	// Workload still serves Pods. Switching strategies now would keep that Workload.
	if componentutils.IsCoherentStrategy(oldPCS) &&
		(!ptr.Equal(oldPCS.Status.ObservedGeneration, &oldPCS.Generation) || componentutils.IsCoherentUpdateInProgress(oldPCS)) {
		return fmt.Errorf("kueue backend cannot switch from Coherent to %s until Grove has observed the current PodCliqueSet generation and finished the Coherent update; recreate the PodCliqueSet if the update cannot finish", strategy)
	}
	if oldPCS.Spec.Template.PriorityClassName != pcs.Spec.Template.PriorityClassName {
		return fmt.Errorf("kueue backend does not support changing spec.template.priorityClassName with %s because the Workload keeps its original PodSets; recreate the PodCliqueSet to change the priority class", strategy)
	}

	oldSpecs := make(map[string]*corev1.PodSpec, len(oldPCS.Spec.Template.Cliques))
	for _, clique := range oldPCS.Spec.Template.Cliques {
		if clique != nil {
			oldSpecs[clique.Name] = &clique.Spec.PodSpec
		}
	}
	for _, clique := range pcs.Spec.Template.Cliques {
		if clique == nil {
			continue
		}
		// The PodCliqueSet webhook validates changes to clique membership.
		oldSpec := oldSpecs[clique.Name]
		if oldSpec == nil {
			continue
		}
		if fields := changedSchedulingFields(oldSpec, &clique.Spec.PodSpec); len(fields) > 0 {
			return fmt.Errorf("kueue backend does not support changing %s of PodClique %q with %s because the Workload keeps its original PodSets; recreate the PodCliqueSet to change these fields", strings.Join(fields, ", "), clique.Name, strategy)
		}
	}
	return nil
}

func changedSchedulingFields(oldSpec, newSpec *corev1.PodSpec) []string {
	before, after := schedulingShape(oldSpec), schedulingShape(newSpec)
	// Pod-level resources can be present on only one side of the update.
	fields := sets.KeySet(before).Union(sets.KeySet(after))
	for key := range fields {
		if apiequality.Semantic.DeepEqual(before[key], after[key]) {
			fields.Delete(key)
		}
	}
	return sets.List(fields)
}

// Match Kueue's UseLimitsAsMissingRequestsInPod before comparing Pod templates.
// An explicit request takes precedence over the limit for that resource.
func schedulingShape(spec *corev1.PodSpec) map[string]any {
	spec = spec.DeepCopy()
	fillRequests := func(res *corev1.ResourceRequirements) {
		res.Requests = kueueresource.MergeResourceListKeepFirst(res.Requests, res.Limits)
	}
	for i := range spec.Containers {
		fillRequests(&spec.Containers[i].Resources)
	}
	if spec.Resources != nil {
		fillRequests(spec.Resources)
	}
	// Kubernetes counts restartable init containers alongside the regular containers.
	sidecars := make([]bool, len(spec.InitContainers))
	for i := range spec.InitContainers {
		fillRequests(&spec.InitContainers[i].Resources)
		sidecars[i] = ptr.Deref(spec.InitContainers[i].RestartPolicy, "") == corev1.ContainerRestartPolicyAlways
	}
	shape := kueuepod.SpecShape(spec)
	// The rollout hash uses the PCS priority class, but replacement Pods and
	// the original Workload's PodSets copy the clique's PodSpec directly.
	shape["priorityClassName"] = spec.PriorityClassName
	shape["initContainers[].restartPolicy"] = sidecars
	// Kueue's SpecShape omits nodeName, but replacement Pods copy it from the
	// clique's PodSpec, so a change would move them to another node.
	shape["nodeName"] = spec.NodeName
	return shape
}

// podGangTopologyPreview lays out pcs's topology constraints the way the PodCliqueSet controller lays them out on a
// PodGang, with clique names for PodGroup names and topology domains for node label keys.
func podGangTopologyPreview(pcs *grovecorev1beta1.PodCliqueSet) *groveschedulerv1alpha1.PodGang {
	preview := &groveschedulerv1alpha1.PodGang{}
	preview.Spec.TopologyConstraint = packConstraintForDomains(pcs.Spec.Template.TopologyConstraint)
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if cliqueTemplate == nil {
			continue
		}
		preview.Spec.PodGroups = append(preview.Spec.PodGroups, groveschedulerv1alpha1.PodGroup{
			Name:               cliqueTemplate.Name,
			TopologyConstraint: packConstraintForDomains(cliqueTemplate.TopologyConstraint),
		})
	}
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		if constraint := packConstraintForDomains(pcsgConfig.TopologyConstraint); constraint != nil {
			preview.Spec.TopologyConstraintGroupConfigs = append(preview.Spec.TopologyConstraintGroupConfigs, groveschedulerv1alpha1.TopologyConstraintGroupConfig{
				Name:               pcsgConfig.Name,
				PodGroupNames:      pcsgConfig.CliqueNames,
				TopologyConstraint: constraint,
			})
		}
	}
	return preview
}

// packConstraintForDomains returns constraint's required and preferred domains as a PodGang topology constraint,
// or nil if it sets neither.
func packConstraintForDomains(constraint *grovecorev1beta1.TopologyConstraint) *groveschedulerv1alpha1.TopologyConstraint {
	required, preferred := string(constraint.RequiredDomain()), string(constraint.PreferredDomain())
	if required == "" && preferred == "" {
		return nil
	}
	packConstraint := &groveschedulerv1alpha1.TopologyPackConstraint{}
	if required != "" {
		packConstraint.Required = &required
	}
	if preferred != "" {
		packConstraint.Preferred = &preferred
	}
	return &groveschedulerv1alpha1.TopologyConstraint{PackConstraint: packConstraint}
}

// ValidatePodCliqueScale rejects any change to a PodClique's replica count. Scaling a PodClique
// reshapes its PodGang in place, but the prebuilt Workload is created once and never updated (see
// SyncPodGang), so its podSets would no longer describe the PodGang. Scaling a PodCliqueScalingGroup
// stays supported: it adds or removes whole PodGangs, each getting its own Workload.
// Admitting the added Pods as separate Workloads would let Kueue preempt the gang while they keep
// holding quota. Lifting this needs Kueue workload slices, which do not yet support plain Pods.
func (b *schedulerBackend) ValidatePodCliqueScale(_ context.Context, oldReplicas, newReplicas int32) error {
	if oldReplicas == newReplicas {
		return nil
	}
	return fmt.Errorf("kueue backend does not support scaling a PodClique (%d -> %d) because its Kueue Workload podSets are fixed when the PodGang is created and are never updated; scale the PodCliqueScalingGroup that owns it instead", oldReplicas, newReplicas)
}

// validateConfiguration validates the options set in a KueueSchedulerConfiguration.
func validateConfiguration(cfg configv1beta1.KueueSchedulerConfiguration, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	if cfg.UnderlyingSchedulerName != "" {
		for _, msg := range utilvalidation.IsDNS1123Subdomain(cfg.UnderlyingSchedulerName) {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("underlyingSchedulerName"), cfg.UnderlyingSchedulerName, msg))
		}
	}
	return allErrs
}

func defaultConfig() configv1beta1.KueueSchedulerConfiguration {
	return configv1beta1.KueueSchedulerConfiguration{
		UnderlyingSchedulerName:   string(configv1beta1.SchedulerNameKube),
		EnablePodSetGroupTopology: ptr.To(false),
	}
}

func withDefaults(cfg configv1beta1.KueueSchedulerConfiguration) configv1beta1.KueueSchedulerConfiguration {
	defaults := defaultConfig()
	if cfg.UnderlyingSchedulerName == "" {
		cfg.UnderlyingSchedulerName = defaults.UnderlyingSchedulerName
	}
	if cfg.EnablePodSetGroupTopology == nil {
		cfg.EnablePodSetGroupTopology = defaults.EnablePodSetGroupTopology
	}
	return cfg
}
