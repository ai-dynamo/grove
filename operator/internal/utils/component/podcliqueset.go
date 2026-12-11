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
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	"github.com/samber/lo"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// GetPodCliqueFQNsForPCSReplicaNotInPCSG computes the FQNs for all PodCliques for a PCS replica which are not part of any PCSG.
func GetPodCliqueFQNsForPCSReplicaNotInPCSG(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) []string {
	pclqNames := make([]string, 0, len(pcs.Spec.Template.Cliques))
	for _, pclqTemplateSpec := range pcs.Spec.Template.Cliques {
		if IsStandalonePCLQTemplate(pcs, pclqTemplateSpec.Name) {
			pclqNames = append(pclqNames, apicommon.GeneratePodCliqueName(apicommon.ResourceNameReplica{Name: pcs.Name, Replica: pcsReplicaIndex}, pclqTemplateSpec.Name))
		}
	}
	return pclqNames
}

// IsStandalonePCLQTemplate reports whether the named PodClique template is not a member of any
// PodCliqueScalingGroup of the PodCliqueSet.
func IsStandalonePCLQTemplate(pcs *grovecorev1beta1.PodCliqueSet, pclqName string) bool {
	return !lo.SomeBy(pcs.Spec.Template.PodCliqueScalingGroupConfigs, func(pcsgConfig grovecorev1beta1.PodCliqueScalingGroupConfig) bool {
		return slices.Contains(pcsgConfig.CliqueNames, pclqName)
	})
}

// pcsCacheKey is a context key for per-reconcile memoization of GetPodCliqueSet results.
type pcsCacheKey struct{}

type pcsCache struct {
	byKey map[string]*grovecorev1beta1.PodCliqueSet
}

// WithPodCliqueSetCache returns a context that memoizes GetPodCliqueSet results for one reconciliation.
func WithPodCliqueSetCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, pcsCacheKey{}, &pcsCache{byKey: make(map[string]*grovecorev1beta1.PodCliqueSet, 1)})
}

// GetPodCliqueSet gets the owner PodCliqueSet object.
func GetPodCliqueSet(ctx context.Context, cl client.Client, objectMeta metav1.ObjectMeta) (*grovecorev1beta1.PodCliqueSet, error) {
	pcsName := GetPodCliqueSetName(objectMeta)
	key := objectMeta.Namespace + "/" + pcsName
	pcsCache, _ := ctx.Value(pcsCacheKey{}).(*pcsCache)
	if pcsCache != nil {
		if pcs, ok := pcsCache.byKey[key]; ok {
			return pcs, nil
		}
	}
	pcs := &grovecorev1beta1.PodCliqueSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pcsName,
			Namespace: objectMeta.Namespace,
		},
	}
	if err := cl.Get(ctx, client.ObjectKeyFromObject(pcs), pcs); err != nil {
		return pcs, err
	}
	if pcsCache != nil {
		pcsCache.byKey[key] = pcs
	}
	return pcs, nil
}

// GetPodCliqueSetName retrieves the PodCliqueSet name from the labels of the given ObjectMeta.
// NOTE: It is assumed that all managed objects like PCSG, PCLQ and Pods will always have PCS name as value for grovecorev1beta1.LabelPartOfKey label.
// It should be ensured that labels that are set by the operator are never removed.
func GetPodCliqueSetName(objectMeta metav1.ObjectMeta) string {
	pcsName := objectMeta.GetLabels()[apicommon.LabelPartOfKey]
	return pcsName
}

// ResolveUpdateStrategyType returns the effective update strategy type for the PodCliqueSet. It
// tolerates a nil UpdateStrategy or an empty Type by resolving to the RollingRecreate default. This
// matches the value the defaulting webhook persists, so an object that predates the UpdateStrategy field
// and reconciles without re-admission resolves to the same strategy as a re-admitted object. Callers
// must pass a non-nil PodCliqueSet.
func ResolveUpdateStrategyType(pcs *grovecorev1beta1.PodCliqueSet) grovecorev1beta1.UpdateStrategyType {
	if pcs.Spec.UpdateStrategy == nil || pcs.Spec.UpdateStrategy.Type == "" {
		return grovecorev1beta1.RollingRecreateStrategy
	}
	return pcs.Spec.UpdateStrategy.Type
}

// IsRollingUpdateStrategy returns true when PodCliqueSet update strategy is orchestrated by Grove.
// Only the OnDelete update strategy is not a rolling update strategy.
func IsRollingUpdateStrategy(pcs *grovecorev1beta1.PodCliqueSet) bool {
	if pcs == nil {
		return false
	}
	return ResolveUpdateStrategyType(pcs) != grovecorev1beta1.OnDeleteStrategy
}

// IsRollingUpdateInProgress returns true when the PodCliqueSet uses a rolling update strategy and an
// update has started but has not yet ended.
func IsRollingUpdateInProgress(pcs *grovecorev1beta1.PodCliqueSet) bool {
	return IsRollingUpdateStrategy(pcs) && updateInProgress(pcs)
}

// updateInProgress reports whether the PodCliqueSet has an update that has started but not yet ended.
func updateInProgress(pcs *grovecorev1beta1.PodCliqueSet) bool {
	return pcs.Status.UpdateProgress != nil && pcs.Status.UpdateProgress.UpdateEndedAt == nil
}

// IsPCSReplicaRecreationInProgress returns true when an active update must recreate each selected PCS
// replica's workload and scheduling resources. Replica recreation takes precedence over the configured
// update strategy.
func IsPCSReplicaRecreationInProgress(pcs *grovecorev1beta1.PodCliqueSet) bool {
	return updateInProgress(pcs) && ptr.Deref(pcs.Status.UpdateProgress.RequiresReplicaRecreation, false)
}

// ComputePCSReplicaCleanupIndices returns a new set containing ordinary scale-in
// indices and unfinished replica-recreation cleanup indices. It does not modify
// either input.
//
// A same-index replacement stops being cleanup-only after its source cleanup
// barrier. Canceled replacements and retired sources take precedence over that
// transition.
func ComputePCSReplicaCleanupIndices(
	pcs *grovecorev1beta1.PodCliqueSet,
	scaleInReplicaIndices []int,
) sets.Set[int] {
	cleanupIndices := sets.New(scaleInReplicaIndices...)
	if !IsPCSReplicaRecreationInProgress(pcs) {
		return cleanupIndices
	}

	// Process active replacements first. A same-index replacement whose source
	// cleanup is complete removes its index from the cleanup set so its target
	// can be created. Add canceled and retired cleanup in the second pass so
	// those obligations take precedence and cannot be cleared by an active
	// replacement, regardless of the order of CurrentlyUpdating entries.
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		replacement := replicaProgress.Replacement
		if replicaProgress.UpdateEndedAt != nil || replacement == nil || replacement.CanceledAt != nil {
			continue
		}

		source := int(replicaProgress.ReplicaIndex)
		target := int(replacement.TargetReplicaIndex)
		if source == target && replacement.SourceCleanupCompletedAt != nil {
			cleanupIndices.Delete(source)
			continue
		}
		cleanupIndices.Insert(source)
	}

	// Apply canceled and retired cleanup last to preserve that precedence.
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		replacement := replicaProgress.Replacement
		if replicaProgress.UpdateEndedAt != nil || replacement == nil {
			continue
		}

		if replacement.CanceledAt != nil {
			cleanupIndices.Insert(
				int(replicaProgress.ReplicaIndex),
				int(replacement.TargetReplicaIndex),
			)
		}
		for _, retiredSource := range replacement.RetiredSourceReplicaIndices {
			cleanupIndices.Insert(int(retiredSource))
		}
	}

	return cleanupIndices
}

// ErrPreservedRevisionNotFound reports that an existing child of a PodCliqueSet replica that must retain its running
// revision, see ShouldPreservePCSReplicaRevision, was built from a ControllerRevision that no longer exists. Building
// the child from spec.template instead would mix revisions within the replica, so the child is left unchanged.
var ErrPreservedRevisionNotFound = errors.New("the ControllerRevision that a preserved PodCliqueSet replica runs no longer exists")

// ShouldPreservePCSReplicaRevision reports whether an existing resource must retain its running
// template during the active PCS update. Callers handle fresh creation independently.
func ShouldPreservePCSReplicaRevision(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) bool {
	isUnselectedDuringCoherentUpdate := IsCoherentUpdateInProgress(pcs) &&
		!IsPCSReplicaUnderCoherentUpdate(pcs, pcsReplicaIndex)
	isUnselectedDuringReplicaRecreation := IsPCSReplicaRecreationInProgress(pcs) &&
		!IsPCSReplicaActiveReplacementTarget(pcs, pcsReplicaIndex)
	return isUnselectedDuringCoherentUpdate || isUnselectedDuringReplicaRecreation
}

// IsPCSReplicaInReplacement reports whether the given PCS replica index participates as the source or
// target of an active or canceled PCS replica replacement. Gang termination is disarmed for such a replica
// because the replacement already deletes and recreates it.
func IsPCSReplicaInReplacement(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) bool {
	if !IsPCSReplicaRecreationInProgress(pcs) {
		return false
	}
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		if replicaProgress.UpdateEndedAt != nil || replicaProgress.Replacement == nil {
			continue
		}
		if int(replicaProgress.ReplicaIndex) == pcsReplicaIndex ||
			int(replicaProgress.Replacement.TargetReplicaIndex) == pcsReplicaIndex {
			return true
		}
	}
	return false
}

// IsPCSReplicaActiveReplacementTarget reports whether the given PCS replica index is the target of an active
// (not canceled and not ended) PCS replica replacement. The target is the replica being recreated, so it adopts
// the new template, while every other replica preserves its running revision until it is itself recreated.
func IsPCSReplicaActiveReplacementTarget(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) bool {
	if !IsPCSReplicaRecreationInProgress(pcs) {
		return false
	}
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		replacement := replicaProgress.Replacement
		if replacement == nil || int(replacement.TargetReplicaIndex) != pcsReplicaIndex {
			continue
		}
		return replacement.CanceledAt == nil && replicaProgress.UpdateEndedAt == nil
	}
	return false
}

// IsCoherentUpdateInProgress returns true when an active update is executing Coherent semantics. A PCS
// replica recreation rollout does not execute the configured Coherent strategy.
func IsCoherentUpdateInProgress(pcs *grovecorev1beta1.PodCliqueSet) bool {
	return IsCoherentStrategy(pcs) && updateInProgress(pcs) && !IsPCSReplicaRecreationInProgress(pcs)
}

// IsRollingRecreateUpdateInProgress returns true when an active update is executing RollingRecreate
// semantics. A PCS replica recreation rollout does not execute the configured RollingRecreate strategy.
func IsRollingRecreateUpdateInProgress(pcs *grovecorev1beta1.PodCliqueSet) bool {
	return IsRollingUpdateInProgress(pcs) && !IsCoherentStrategy(pcs) && !IsPCSReplicaRecreationInProgress(pcs)
}

// IsCoherentStrategy returns true when the PodCliqueSet uses the Coherent update strategy (the
// UpdateStrategyType value "Coherent"). A nil or unset strategy resolves to the RollingRecreate
// default, so it is not Coherent.
func IsCoherentStrategy(pcs *grovecorev1beta1.PodCliqueSet) bool {
	if pcs == nil {
		return false
	}
	return ResolveUpdateStrategyType(pcs) == grovecorev1beta1.CoherentStrategy
}

// PCSReplicaIndicesSelectedForUpdate returns the unique PCS replica indices selected for the active
// update, sorted in ascending order.
func PCSReplicaIndicesSelectedForUpdate(pcs *grovecorev1beta1.PodCliqueSet) []int32 {
	if pcs == nil || pcs.Status.UpdateProgress == nil || pcs.Status.UpdateProgress.UpdateEndedAt != nil {
		return nil
	}

	replicaIndices := sets.New[int32]()
	for _, replicaProgress := range pcs.Status.UpdateProgress.CurrentlyUpdating {
		if replicaProgress.UpdateEndedAt == nil {
			replicaIndices.Insert(replicaProgress.ReplicaIndex)
		}
	}
	if replicaIndices.Len() == 0 {
		return nil
	}
	return sets.List(replicaIndices)
}

// IsPCSReplicaSelectedForUpdate reports whether the given PCS replica is selected for the active update.
func IsPCSReplicaSelectedForUpdate(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) bool {
	return slices.Contains(PCSReplicaIndicesSelectedForUpdate(pcs), int32(pcsReplicaIndex))
}

// HasNewPCSReplicaIndicesSelectedForUpdate reports whether newPCS selects one or more PCS replica
// indices for update that oldPCS did not select.
func HasNewPCSReplicaIndicesSelectedForUpdate(oldPCS, newPCS *grovecorev1beta1.PodCliqueSet) bool {
	oldReplicaIndices := sets.New(PCSReplicaIndicesSelectedForUpdate(oldPCS)...)
	for _, replicaIndex := range PCSReplicaIndicesSelectedForUpdate(newPCS) {
		if !oldReplicaIndices.Has(replicaIndex) {
			return true
		}
	}
	return false
}

// IsPCSReplicaUnderCoherentUpdate reports whether the given PodCliqueSet replica is selected for an
// active coherent update.
func IsPCSReplicaUnderCoherentUpdate(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) bool {
	return IsCoherentUpdateInProgress(pcs) && IsPCSReplicaSelectedForUpdate(pcs, pcsReplicaIndex)
}

// GetExpectedPCLQNamesGroupByOwner returns the expected unqualified PodClique names which are either owned by PodCliqueSet or PodCliqueScalingGroup.
func GetExpectedPCLQNamesGroupByOwner(pcs *grovecorev1beta1.PodCliqueSet) (expectedPCLQNamesForPCS sets.Set[string], expectedPCLQNamesForPCSG sets.Set[string]) {
	expectedPCLQNamesForPCS = sets.New[string]()
	expectedPCLQNamesForPCSG = sets.New[string]()
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		expectedPCLQNamesForPCSG.Insert(pcsgConfig.CliqueNames...)
	}
	for _, pclqTemplateSpec := range pcs.Spec.Template.Cliques {
		if !expectedPCLQNamesForPCSG.Has(pclqTemplateSpec.Name) {
			expectedPCLQNamesForPCS.Insert(pclqTemplateSpec.Name)
		}
	}
	return
}

// GetPCSGFQNsForPCSReplica returns the names of all PodCliqueScalingGroups defined by the PCS template for the given PCS replica index.
func GetPCSGFQNsForPCSReplica(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndex int) []string {
	pcsgNames := make([]string, 0, len(pcs.Spec.Template.PodCliqueScalingGroupConfigs))
	pcsNameReplica := apicommon.ResourceNameReplica{
		Name:    pcs.Name,
		Replica: pcsReplicaIndex,
	}
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		pcsgNames = append(pcsgNames, apicommon.GeneratePodCliqueScalingGroupName(pcsNameReplica, pcsgConfig.Name))
	}
	return pcsgNames
}

// GetPCSGFQNsForPCSReplicaIndices returns the expected PodCliqueScalingGroup names grouped by the given PCS replica indices.
func GetPCSGFQNsForPCSReplicaIndices(pcs *grovecorev1beta1.PodCliqueSet, replicaIndices []int) map[int][]string {
	pcsgFQNsByPCSReplica := make(map[int][]string, len(replicaIndices))
	for _, replicaIndex := range replicaIndices {
		pcsgFQNsByPCSReplica[replicaIndex] = GetPCSGFQNsForPCSReplica(pcs, replicaIndex)
	}
	return pcsgFQNsByPCSReplica
}

// GetStandalonePCLQFQNsForPCSReplicaIndices returns the expected standalone PodClique names grouped by the given PCS replica indices.
func GetStandalonePCLQFQNsForPCSReplicaIndices(pcs *grovecorev1beta1.PodCliqueSet, pcsReplicaIndices []int) map[int][]string {
	pclqFQNsByPCSReplicaIndex := make(map[int][]string, len(pcsReplicaIndices))
	for _, pcsReplicaIndex := range pcsReplicaIndices {
		pclqFQNsByPCSReplicaIndex[pcsReplicaIndex] = GetPodCliqueFQNsForPCSReplicaNotInPCSG(pcs, pcsReplicaIndex)
	}
	return pclqFQNsByPCSReplicaIndex
}

// IsPCSReplicaAvailable reports whether all expected standalone PodCliques and PodCliqueScalingGroups for one PCS replica exist and satisfy their availability requirements.
// Resources with a deletion timestamp do not count toward availability.
func IsPCSReplicaAvailable(expectedStandalonePCLQCount int, expectedPCSGCount int, standalonePCLQs []grovecorev1beta1.PodClique, pcsgs []grovecorev1beta1.PodCliqueScalingGroup) bool {
	nonTerminatingPCLQCount := 0
	for _, pclq := range standalonePCLQs {
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			continue
		}
		nonTerminatingPCLQCount++
		if pclq.Spec.Replicas != 0 && pclq.Status.ReadyReplicas < *pclq.Spec.MinAvailable {
			return false
		}
	}
	if nonTerminatingPCLQCount != expectedStandalonePCLQCount {
		return false
	}

	nonTerminatingPCSGCount := 0
	for _, pcsg := range pcsgs {
		if k8sutils.IsResourceTerminating(pcsg.ObjectMeta) {
			continue
		}
		nonTerminatingPCSGCount++
		if pcsg.Spec.Replicas != 0 && pcsg.Status.AvailableReplicas < *pcsg.Spec.MinAvailable {
			return false
		}
	}
	return nonTerminatingPCSGCount == expectedPCSGCount
}

// HasSufficientScheduledReplicasForPCSReplica reports whether all expected standalone PodCliques and
// PodCliqueScalingGroups for one PCS replica exist and have at least MinAvailable scheduled replicas.
// Resources with a deletion timestamp do not count.
func HasSufficientScheduledReplicasForPCSReplica(expectedStandalonePCLQCount int, expectedPCSGCount int, standalonePCLQs []grovecorev1beta1.PodClique, pcsgs []grovecorev1beta1.PodCliqueScalingGroup) bool {
	nonTerminatingPCLQCount := 0
	for _, pclq := range standalonePCLQs {
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			continue
		}
		nonTerminatingPCLQCount++
		if pclq.Spec.Replicas != 0 && pclq.Status.ScheduledReplicas < *pclq.Spec.MinAvailable {
			return false
		}
	}
	if nonTerminatingPCLQCount != expectedStandalonePCLQCount {
		return false
	}

	nonTerminatingPCSGCount := 0
	for _, pcsg := range pcsgs {
		if k8sutils.IsResourceTerminating(pcsg.ObjectMeta) {
			continue
		}
		nonTerminatingPCSGCount++
		if pcsg.Spec.Replicas != 0 && pcsg.Status.ScheduledReplicas < *pcsg.Spec.MinAvailable {
			return false
		}
	}
	return nonTerminatingPCSGCount == expectedPCSGCount
}

// CountStandalonePCLQs returns the number of standalone PodCliques declared in the PCS template.
func CountStandalonePCLQs(pcs *grovecorev1beta1.PodCliqueSet) int {
	return lo.CountBy(pcs.Spec.Template.Cliques, func(pclqTemplateSpec *grovecorev1beta1.PodCliqueTemplateSpec) bool {
		return IsStandalonePCLQTemplate(pcs, pclqTemplateSpec.Name)
	})
}

// GetStandalonePCLQReplicasFromPCSTemplateSpec returns the total replica count per standalone PodClique from the PCS template spec.
func GetStandalonePCLQReplicasFromPCSTemplateSpec(pcs *grovecorev1beta1.PodCliqueSet) map[string]int32 {
	result := make(map[string]int32)
	for _, cliqueTemplate := range pcs.Spec.Template.Cliques {
		if IsStandalonePCLQTemplate(pcs, cliqueTemplate.Name) {
			result[cliqueTemplate.Name] = cliqueTemplate.Spec.Replicas
		}
	}
	return result
}

// CollectPCSReplicaIndicesWithRemainingResources returns the sorted, unique
// requested PCS replica indices associated with the supplied resources.
//
// pcsReplicaIndexForResource resolves an index and returns an inScope flag:
//   - With a nil error, inScope=true means the resource belongs to this component's
//     PCS-replica observation scope under its ownership and sharing-scope rules.
//     The returned index is valid, including index 0.
//   - With a nil error, inScope=false excludes the resource from this observation.
//     It does not mean the resource is absent or that cleanup is complete.
//   - inScope does not indicate membership in pcsReplicaIndices. The callback
//     must return true for an in-scope resource even if its index was not requested;
//     this helper performs the requested-index filtering separately.
//   - A non-nil error fails the entire observation regardless of inScope. The
//     error is returned unchanged and all previously collected indices are discarded.
//
// The callback must not mutate the resource. Nil or empty PCS replica indices
// skip the callback entirely. Listing remains the caller's responsibility.
func CollectPCSReplicaIndicesWithRemainingResources[T any](
	pcsReplicaIndices []int,
	resources []T,
	pcsReplicaIndexForResource func(*T) (pcsReplicaIndex int, inScope bool, err error),
) ([]int, error) {
	if len(pcsReplicaIndices) == 0 {
		return nil, nil
	}

	requestedPCSReplicaIndices := sets.New(pcsReplicaIndices...)
	pcsReplicaIndicesWithRemainingResources := sets.New[int]()

	for i := range resources {
		pcsReplicaIndex, inScope, err := pcsReplicaIndexForResource(&resources[i])
		if err != nil {
			return nil, err
		}
		if inScope && requestedPCSReplicaIndices.Has(pcsReplicaIndex) {
			pcsReplicaIndicesWithRemainingResources.Insert(pcsReplicaIndex)
		}
	}

	return sets.List(pcsReplicaIndicesWithRemainingResources), nil
}

// GetPCSGMinAvailableFromPCSTemplateSpec returns the MinAvailable replica count per PodCliqueScalingGroup from the PCS template spec.
func GetPCSGMinAvailableFromPCSTemplateSpec(pcs *grovecorev1beta1.PodCliqueSet) map[string]int32 {
	result := make(map[string]int32)
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		result[pcsgConfig.Name] = *pcsgConfig.MinAvailable
	}
	return result
}

// GetPCSGReplicasFromPCSTemplateSpec returns the total replica count per PodCliqueScalingGroup from the PCS template spec.
func GetPCSGReplicasFromPCSTemplateSpec(pcs *grovecorev1beta1.PodCliqueSet) map[string]int32 {
	result := make(map[string]int32)
	for _, pcsgConfig := range pcs.Spec.Template.PodCliqueScalingGroupConfigs {
		result[pcsgConfig.Name] = *pcsgConfig.Replicas
	}
	return result
}

// GetPodCliqueSetReplicaIndexFromPodCliqueFQN extracts the PodCliqueSet replica index from a Pod Clique FQN name.
func GetPodCliqueSetReplicaIndexFromPodCliqueFQN(pcsName, pclqFQNName string) (int, error) {
	replicaStartIndex := len(pcsName) + 1 // +1 for the hyphen
	hyphenIndex := strings.Index(pclqFQNName[replicaStartIndex:], "-")
	if hyphenIndex == -1 {
		return -1, fmt.Errorf("PodClique FQN is not in the expected format of <pcs-name>-<pcs-replica-index>-<pclq-template-name>: %s", pclqFQNName)
	}
	replicaEndIndex := replicaStartIndex + hyphenIndex
	return strconv.Atoi(pclqFQNName[replicaStartIndex:replicaEndIndex])
}
