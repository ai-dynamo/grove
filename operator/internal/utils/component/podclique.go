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

package component

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	"github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// IsStandalonePCLQ reports whether the PodClique is controlled by a PodCliqueSet.
func IsStandalonePCLQ(pclq *grovecorev1beta1.PodClique) bool {
	controllerRef := metav1.GetControllerOfNoCopy(pclq)
	return controllerRef != nil &&
		controllerRef.APIVersion == grovecorev1beta1.SchemeGroupVersion.String() &&
		controllerRef.Kind == constants.KindPodCliqueSet
}

// GetPCLQsByOwner returns label-matching PodCliques controlled by the owner's UID.
// ownerObjectMeta must include the existing owner's API-server-assigned UID.
func GetPCLQsByOwner(ctx context.Context, cl client.Client, ownerObjectMeta metav1.ObjectMeta, selectorLabels map[string]string) ([]grovecorev1beta1.PodClique, error) {
	pclqs, err := ListPCLQsMatchingLabels(ctx, cl, ownerObjectMeta.Namespace, selectorLabels)
	if err != nil {
		return nil, err
	}
	filteredPCLQs := lo.Filter(pclqs, func(pclq grovecorev1beta1.PodClique, _ int) bool {
		return metav1.IsControlledBy(&pclq, &ownerObjectMeta)
	})
	return filteredPCLQs, nil
}

// ListPCLQsMatchingLabels lists all the PodClique's in a given namespace matching selectorLabels.
func ListPCLQsMatchingLabels(ctx context.Context, cl client.Client, namespace string, selectorLabels map[string]string) ([]grovecorev1beta1.PodClique, error) {
	podCliqueList := &grovecorev1beta1.PodCliqueList{}
	if err := cl.List(ctx,
		podCliqueList,
		client.InNamespace(namespace),
		client.MatchingLabels(selectorLabels)); err != nil {
		return nil, err
	}
	return podCliqueList.Items, nil
}

// GroupPCLQsByPodGangName filters PCLQs that have a PodGang label and groups them by the PodGang name.
func GroupPCLQsByPodGangName(pclqs []grovecorev1beta1.PodClique) map[string][]grovecorev1beta1.PodClique {
	// since the conversion function is nil, there can be no error returned, so ignoring it.
	grouped, _ := groupPCLQsByLabelValue[string](pclqs, apicommon.LabelPodGang, func(s string) (string, error) { return s, nil })
	return grouped
}

// GroupPCLQsByPCSGReplicaIndex filters PCLQs that have a PodCliqueScalingGroupReplicaIndex label and groups them by the PCSG replica.
func GroupPCLQsByPCSGReplicaIndex(pclqs []grovecorev1beta1.PodClique) (map[int][]grovecorev1beta1.PodClique, error) {
	return groupPCLQsByLabelValue[int](pclqs, apicommon.LabelPodCliqueScalingGroupReplicaIndex, strconv.Atoi)
}

// GetStandalonePCLQsByPCSReplicaIndex lists standalone PodCliques controlled by the PCS and groups them by PCS replica index.
func GetStandalonePCLQsByPCSReplicaIndex(ctx context.Context, cl client.Client, pcsObjMeta metav1.ObjectMeta) (map[int][]grovecorev1beta1.PodClique, error) {
	pclqs, err := GetPodCliquesWithParentPCS(ctx, cl, pcsObjMeta)
	if err != nil {
		return nil, err
	}
	return GroupPCLQsByPCSReplicaIndex(pclqs)
}

// GroupPCLQsByPCSReplicaIndex filters PCLQs that have a PodCliqueSetReplicaIndex label and groups them by the PCS replica index.
// A PodCliqueSetReplicaIndex label that is not a valid integer is a contract violation and returns an error.
func GroupPCLQsByPCSReplicaIndex(pclqs []grovecorev1beta1.PodClique) (map[int][]grovecorev1beta1.PodClique, error) {
	return groupPCLQsByLabelValue(pclqs, apicommon.LabelPodCliqueSetReplicaIndex, strconv.Atoi)
}

// InitialScheduleGrace is the small window after PodCliqueScalingGroup creation in which a flipped
// status condition is treated as the first-time-set rather than a transition from a different state.
// WasPCSGEverHealthy uses it to absorb the gap between the apiserver setting CreationTimestamp and
// the first reconcile that mutates the MinAvailableBreached condition.
const InitialScheduleGrace = 5 * time.Second

// WasPCLQEverScheduled reports whether the PodClique has ever reached the PodCliqueScheduled=True
// state. It reads Status.LastScheduled, a durable marker stamped in the same status reconcile that
// first sets PodCliqueScheduled to True and never reset once set. A nil value means no reconcile has
// yet observed the PodClique meet its scheduled count.
func WasPCLQEverScheduled(pclq *grovecorev1beta1.PodClique) bool {
	return pclq.Status.LastScheduled != nil
}

// WasPCSGEverHealthy reports whether the PodCliqueScalingGroup has ever reached the
// MinAvailableBreached=False state since creation. Mirrors WasPCLQEverScheduled but reads the
// PCSG's own MinAvailableBreached condition (PCSGs have no PodCliqueScheduled equivalent).
// Used to gate gang-termination so an initial-startup PCSG that has not yet stabilized is left
// alone — only regressions from a previously-healthy state get recycled.
// Shares the observed-transitions-only limitation documented on WasPCLQEverScheduled.
func WasPCSGEverHealthy(pcsg *grovecorev1beta1.PodCliqueScalingGroup) bool {
	cond := meta.FindStatusCondition(pcsg.Status.Conditions, constants.ConditionTypeMinAvailableBreached)
	if cond == nil {
		return false
	}
	if cond.Status == metav1.ConditionFalse {
		return true
	}
	return cond.LastTransitionTime.After(pcsg.CreationTimestamp.Add(InitialScheduleGrace))
}

// GetMinAvailableBreachedPCLQInfo filters PodCliques that have grovecorev1beta1.ConditionTypeMinAvailableBreached set to true.
// For each such PodClique it returns the name of the PodClique a duration to wait for before terminationDelay is breached.
//
// PodCliques that have never been scheduled (per WasPCLQEverScheduled) are excluded — the
// MinAvailableBreached condition is still True on them (operators can observe the state) but
// gang-termination would only churn-loop Pending pods against a cluster that already cannot
// schedule them. Recycling makes sense only after a workload has been healthy and then regressed.
func GetMinAvailableBreachedPCLQInfo(pclqs []grovecorev1beta1.PodClique, terminationDelay time.Duration, since time.Time) ([]string, time.Duration) {
	pclqCandidateNames := make([]string, 0, len(pclqs))
	waitForDurations := make([]time.Duration, 0, len(pclqs))
	for _, pclq := range pclqs {
		cond := meta.FindStatusCondition(pclq.Status.Conditions, constants.ConditionTypeMinAvailableBreached)
		if cond == nil {
			continue
		}
		if cond.Status != metav1.ConditionTrue {
			continue
		}
		if !WasPCLQEverScheduled(&pclq) {
			continue
		}
		pclqCandidateNames = append(pclqCandidateNames, pclq.Name)
		waitFor := terminationDelay - since.Sub(cond.LastTransitionTime.Time)
		waitForDurations = append(waitForDurations, waitFor)
	}
	if len(pclqCandidateNames) == 0 {
		return nil, 0
	}
	slices.Sort(waitForDurations)
	return pclqCandidateNames, waitForDurations[0]
}

// GetPodCliquesWithParentPCS retrieves PodClique objects that are not part of any PodCliqueScalingGroup for the given PodCliqueSet.
// GetPodCliquesWithParentPCS retrieves PodClique objects that are not part of any PodCliqueScalingGroup for the given PodCliqueSet.
func GetPodCliquesWithParentPCS(ctx context.Context, cl client.Client, pcsObjMeta metav1.ObjectMeta) ([]grovecorev1beta1.PodClique, error) {
	pclqList := &grovecorev1beta1.PodCliqueList{}
	err := cl.List(ctx,
		pclqList,
		client.InNamespace(pcsObjMeta.Namespace),
		client.MatchingLabels(lo.Assign(
			apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcsObjMeta.Name),
			map[string]string{
				apicommon.LabelComponentKey: apicommon.LabelComponentNamePodCliqueSetPodClique,
			},
		)),
	)
	if err != nil {
		return nil, err
	}
	// Exclude PodCliques controlled by an older PodCliqueSet of the same name, so a recreated
	// PodCliqueSet does not ingest a deleted one's leftover children.
	return lo.Filter(pclqList.Items, func(pclq grovecorev1beta1.PodClique, _ int) bool {
		return metav1.IsControlledBy(&pclq, &pcsObjMeta)
	}), nil
}

// groupPCLQsByLabelValue groups PodCliques by the value of the specified label key.
// The caller should pass a key conversion function that takes in a string (label-value) and converts it
// into the desired type T. In case no conversion is required just pass an identity function that just returns the same type
// without any conversion. An error is returned if the conversion fails.
func groupPCLQsByLabelValue[T comparable](pclqs []grovecorev1beta1.PodClique, labelKey string, keyConversionFn func(string) (T, error)) (map[T][]grovecorev1beta1.PodClique, error) {
	grouped := make(map[T][]grovecorev1beta1.PodClique)
	for _, pclq := range pclqs {
		labelValue, exists := pclq.Labels[labelKey]
		if !exists {
			continue
		}
		var (
			key T
			err error
		)
		key, err = keyConversionFn(labelValue)
		if err != nil {
			return nil, err
		}
		grouped[key] = append(grouped[key], pclq)
	}
	return grouped, nil
}

// ComputePCLQPodTemplateHash computes the pod template hash for the PCLQ pod spec.
func ComputePCLQPodTemplateHash(pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec, priorityClassName string) string {
	podTemplateSpec := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      pclqTemplateSpec.Labels,
			Annotations: pclqTemplateSpec.Annotations,
		},
		Spec: pclqTemplateSpec.Spec.PodSpec,
	}
	podTemplateSpec.Spec.PriorityClassName = priorityClassName
	return k8sutils.ComputeHash(&podTemplateSpec)
}

// IsPCLQRollingUpdateInProgress checks if PodClique is under a rolling update.
func IsPCLQRollingUpdateInProgress(pclq *grovecorev1beta1.PodClique) bool {
	return pclq.Status.UpdateProgress != nil && pclq.Status.UpdateProgress.UpdateEndedAt == nil
}

// IsLastPCLQUpdateCompleted checks if the last update of PodClique is completed.
// For rolling update strategies, it returns if all Pods of the PodClique have been updated with the new specification.
// For the OnDelete strategy, it returns whether the PodClique controller has processed the update by refreshing all hash fields in the PodCliqueStatus, based on which PodCliqueStatus.UpdatedReplicas are calculated.
func IsLastPCLQUpdateCompleted(pclq *grovecorev1beta1.PodClique) bool {
	return pclq.Status.UpdateProgress != nil && pclq.Status.UpdateProgress.UpdateEndedAt != nil
}

// IsPCLQUpdateComplete reports whether the PodClique fully realizes the generation currently requested
// by its owning PodCliqueSet. CurrentPodCliqueSetGenerationHash records the last generation that completed,
// but a later active update may already have replaced some Pods without completing. An active update
// therefore means the PodClique is not complete, even if that stored generation matches the PCS again.
func IsPCLQUpdateComplete(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) bool {
	// A PodCliqueSet without a current generation hash has no target for its children to converge to, so
	// no PodClique can be complete. computePCLQsStatus reaches here for a freshly created PodCliqueSet
	// before its first generation hash is recorded.
	if !HasPCLQMaterializedCurrentGeneration(pcs, pclq) {
		return false
	}
	expectedPodTemplateHash, err := GetPCLQTargetPodTemplateHash(pcs, pclq)
	if err != nil || expectedPodTemplateHash == "" {
		return false
	}
	podTemplateHashConverged := pclq.Labels[apicommon.LabelPodTemplateHash] == expectedPodTemplateHash &&
		pclq.Status.CurrentPodTemplateHash != nil && *pclq.Status.CurrentPodTemplateHash == expectedPodTemplateHash
	pcsGenerationHashConverged := pclq.Status.CurrentPodCliqueSetGenerationHash != nil &&
		*pclq.Status.CurrentPodCliqueSetGenerationHash == *pcs.Status.CurrentGenerationHash
	// A PodClique scaled to zero has no pods to make Ready, so hash convergence alone completes it. Its
	// resource spec still advances to the new revision, so a later scale-out launches new-spec pods.
	minAvailablePodsUpdatedAndReady := pclq.Spec.Replicas == 0 ||
		(pclq.Status.UpdatedReplicas >= *pclq.Spec.MinAvailable &&
			pclq.Status.ReadyReplicas >= *pclq.Spec.MinAvailable)

	return podTemplateHashConverged && pcsGenerationHashConverged && minAvailablePodsUpdatedAndReady &&
		!IsPCLQRollingUpdateInProgress(pclq)
}

// HasPCLQMaterializedCurrentGeneration reports whether the owner has written the PodClique for the current
// PodCliqueSet generation. The owner writes the generation and pod template hash labels together. A PodClique
// without a generation label was written by an older operator and counts as current.
func HasPCLQMaterializedCurrentGeneration(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) bool {
	if pcs.Status.CurrentGenerationHash == nil {
		return false
	}
	materialized := pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash]
	return materialized == "" || materialized == *pcs.Status.CurrentGenerationHash
}

// GetPCLQTargetPodTemplateHash returns the pod template hash of the current PodCliqueSet generation for the PodClique.
// It is the label hash once the owner has written the current generation. A PodClique without a generation label
// gets the hash of its clique in the PodCliqueSet template, since its label can predate the generation.
func GetPCLQTargetPodTemplateHash(pcs *grovecorev1beta1.PodCliqueSet, pclq *grovecorev1beta1.PodClique) (string, error) {
	if pclq.Labels[apicommon.LabelPodCliqueSetGenerationHash] != "" {
		return GetExpectedPCLQPodTemplateHash(pcs, pclq.ObjectMeta)
	}
	return computePCLQPodTemplateHashFromPCS(pcs, pclq.ObjectMeta)
}

// GetExpectedPCLQPodTemplateHash returns the pod template hash that the Pods of the PodClique must run. It is the
// grove.io/pod-template-hash label that the owner writes together with the spec. The owner changes it only when
// the clique's pod template changes, so it is never recomputed here. A PodClique without the label gets the hash of
// its clique in the PodCliqueSet template.
func GetExpectedPCLQPodTemplateHash(pcs *grovecorev1beta1.PodCliqueSet, pclqObjectMeta metav1.ObjectMeta) (string, error) {
	if podTemplateHash := pclqObjectMeta.Labels[apicommon.LabelPodTemplateHash]; podTemplateHash != "" {
		return podTemplateHash, nil
	}
	return computePCLQPodTemplateHashFromPCS(pcs, pclqObjectMeta)
}

// computePCLQPodTemplateHashFromPCS computes the pod template hash of the PodClique's clique in the PodCliqueSet template.
func computePCLQPodTemplateHashFromPCS(pcs *grovecorev1beta1.PodCliqueSet, pclqObjectMeta metav1.ObjectMeta) (string, error) {
	cliqueName, err := GetPodCliqueNameFromPodCliqueFQN(pclqObjectMeta)
	if err != nil {
		return "", err
	}
	matchingPCLQTemplateSpec := FindPodCliqueTemplateSpecByName(&pcs.Spec.Template, cliqueName)
	if matchingPCLQTemplateSpec == nil {
		return "", fmt.Errorf("pod clique template not found for cliqueName: %s", cliqueName)
	}
	return ComputePCLQPodTemplateHash(matchingPCLQTemplateSpec, pcs.Spec.Template.PriorityClassName), nil
}

// PreservedPodCliqueRevision returns the ControllerRevision name recorded on a preserved PodClique,
// reading LabelPodCliqueSetRevision first and falling back to Status.CurrentRevision when the label is absent.
func PreservedPodCliqueRevision(pclq *grovecorev1beta1.PodClique) string {
	if pcsRevision := pclq.Labels[apicommon.LabelPodCliqueSetRevision]; pcsRevision != "" {
		return pcsRevision
	}
	return pclq.Status.CurrentRevision
}

// FindPodCliqueTemplateSpecByName retrieves the PodCliqueTemplateSpec from the PodCliqueSet template by its name.
// If there is no matching PodCliqueTemplateSpec, it returns nil.
func FindPodCliqueTemplateSpecByName(pcsTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec, pclqName string) *grovecorev1beta1.PodCliqueTemplateSpec {
	if pcsTemplate == nil {
		return nil
	}
	matchingPCLQTemplateSpec, ok := lo.Find(pcsTemplate.Cliques, func(pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec) bool {
		return pclqTemplateSpec != nil && pclqName == pclqTemplateSpec.Name
	})
	if !ok {
		return nil
	}
	return matchingPCLQTemplateSpec
}

// GetPodCliqueNameFromPodCliqueFQN extracts the unqualified PodClique name from a fully qualified name.
func GetPodCliqueNameFromPodCliqueFQN(pclqObjectMeta metav1.ObjectMeta) (string, error) {
	pclqObjectKey := client.ObjectKey{Name: pclqObjectMeta.Name, Namespace: pclqObjectMeta.Namespace}
	pcsgName, ok := pclqObjectMeta.Labels[apicommon.LabelPodCliqueScalingGroup]
	if ok {
		// get the pcsg replica index
		pcsgReplicaIndex, replicaIndexLabelFound := pclqObjectMeta.Labels[apicommon.LabelPodCliqueScalingGroupReplicaIndex]
		if !replicaIndexLabelFound {
			return "", fmt.Errorf("missing label %s on PodClique: %v", apicommon.LabelPodCliqueScalingGroupReplicaIndex, pclqObjectKey)
		}
		pcsgReplicaIndexInt, err := strconv.Atoi(pcsgReplicaIndex)
		if err != nil {
			return "", fmt.Errorf("invalid label %s on PodClique: %v: %w", apicommon.LabelPodCliqueScalingGroupReplicaIndex, pclqObjectKey, err)
		}
		return apicommon.ExtractScalingGroupNameFromPCSGFQN(pclqObjectMeta.Name, apicommon.ResourceNameReplica{Name: pcsgName, Replica: pcsgReplicaIndexInt})
	}

	pcsName, ok := pclqObjectMeta.Labels[apicommon.LabelPartOfKey]
	if !ok {
		return "", fmt.Errorf("missing label %s on PodClique: %v", apicommon.LabelPartOfKey, pclqObjectKey)
	}
	// Get the PCS replica index
	pcsReplicaIndex, ok := pclqObjectMeta.Labels[apicommon.LabelPodCliqueSetReplicaIndex]
	if !ok {
		return "", fmt.Errorf("missing label %s on PodClique: %v", apicommon.LabelPodCliqueSetReplicaIndex, pclqObjectKey)
	}
	pcsReplicaIndexInt, err := strconv.Atoi(pcsReplicaIndex)
	if err != nil {
		return "", fmt.Errorf("invalid label %s on PodClique: %v: %w", apicommon.LabelPodCliqueSetReplicaIndex, pclqObjectKey, err)
	}
	return apicommon.ExtractScalingGroupNameFromPCSGFQN(pclqObjectMeta.Name, apicommon.ResourceNameReplica{Name: pcsName, Replica: pcsReplicaIndexInt})
}
