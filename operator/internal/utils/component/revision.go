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

package component

import (
	"fmt"
	"slices"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/utils/ptr"
)

// PodTemplateHashResolutionReason describes how ResolvePodTemplateHash chose its returned hash.
type PodTemplateHashResolutionReason string

const (
	// PodTemplateHashReasonComputed indicates no revision comparison was needed because the PodClique is new
	// or the freshly computed hash already matches its existing hash.
	PodTemplateHashReasonComputed PodTemplateHashResolutionReason = "Computed"
	// PodTemplateHashReasonPreserved indicates an existing hash was kept because the clique's pod template in
	// the recorded ControllerRevision semantically equals the target template.
	PodTemplateHashReasonPreserved PodTemplateHashResolutionReason = "Preserved"
	// PodTemplateHashReasonTemplateChanged indicates the recorded ControllerRevision(s) were inspected and the
	// clique's pod template semantically differs from the target template, so a freshly computed hash is used.
	PodTemplateHashReasonTemplateChanged PodTemplateHashResolutionReason = "TemplateChanged"
	// PodTemplateHashReasonLegacyFallback indicates the existing PodClique has no recorded ControllerRevision
	// metadata (adopted from an operator without ControllerRevisions), so a freshly computed hash is used.
	PodTemplateHashReasonLegacyFallback PodTemplateHashResolutionReason = "LegacyFallback"
	// PodTemplateHashReasonHistoryUnavailableFallback indicates the existing PodClique recorded revision
	// metadata, but the referenced ControllerRevision could not be resolved from controllerRevisions (for
	// example, deleted or missing its generation-hash annotation on a legacy PodClique without
	// Status.CurrentRevision). Grove falls back to best-effort recomputation instead of returning an error so
	// updates are not deadlocked; if hash computation changed since the Pods were created, this fallback can
	// replace Pods that already run the target template.
	PodTemplateHashReasonHistoryUnavailableFallback PodTemplateHashResolutionReason = "HistoryUnavailableFallback"
)

// PodTemplateHashResolution is the result of ResolvePodTemplateHash.
type PodTemplateHashResolution struct {
	// Hash is the resolved pod-template-hash label value.
	Hash string
	// Reason distinguishes confirmed template changes from legacy adoption and unavailable revision history.
	Reason PodTemplateHashResolutionReason
}

// PCSGPodTemplateHashResolution is the result of ResolvePCSGPodTemplateHashes.
type PCSGPodTemplateHashResolution struct {
	// HashByClique maps each member clique name to the shared pod-template-hash target across all PCSG replicas.
	HashByClique map[string]string
	// HistoryUnavailableCliques lists clique names where recorded revision history could not be resolved and
	// best-effort recomputation was used.
	HistoryUnavailableCliques []string
}

// cliqueRevisionComparison is the outcome of comparing a clique's target template with a recorded revision.
type cliqueRevisionComparison int

const (
	cliqueRevisionUnrecorded cliqueRevisionComparison = iota
	cliqueRevisionUnchanged
	cliqueRevisionChanged
	cliqueRevisionHistoryUnavailable
)

// ResolvePodTemplateHash returns the pod-template-hash label of a PodClique of cliqueName built from
// targetPCSTemplate, along with the reason that hash was chosen. controllerRevisions is the PCS's revision
// history loaded once by the caller; this function performs no API calls. existingPCLQ is the existing
// PodClique of the same clique, or nil for a new PodClique.
//
// An existing hash is kept when the clique has the same pod template in the revision of that hash and in
// targetPCSTemplate. Two hashes are tried, in order:
//   - The converged hash (Status.CurrentPodTemplateHash), checked against Status.CurrentRevision (falling back
//     to matching Status.CurrentPodCliqueSetGenerationHash against controllerRevisions for legacy PodCliques
//     without Status.CurrentRevision). Checking the converged hash first keeps running Pods when an update is
//     rolled back before replacing them, and prefers the hash the Pods actually run over a
//     differently-computed label hash for an equivalent template.
//   - The label hash (Labels[LabelPodTemplateHash]), checked against Labels[LabelPodCliqueSetRevision]. This
//     preserves Pods that already moved to an in-progress update when a subsequent edit leaves this clique's
//     template unchanged.
//
// Missing revision history is explicitly distinguished from a confirmed template change and from legacy
// adoption via PodTemplateHashResolution.Reason. When recorded revision history is unavailable, best-effort
// recomputation is used so updates are not deadlocked; if hash computation changed since the Pods were
// created, those Pods may be replaced.
func ResolvePodTemplateHash(
	controllerRevisions []appsv1.ControllerRevision,
	targetPCSTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec,
	cliqueName string,
	existingPCLQ *grovecorev1beta1.PodClique,
) (PodTemplateHashResolution, error) {
	cliqueTemplate := FindPodCliqueTemplateSpecByName(targetPCSTemplate, cliqueName)
	if cliqueTemplate == nil {
		return PodTemplateHashResolution{}, fmt.Errorf("pod clique template not found for cliqueName: %s", cliqueName)
	}
	computedPodTemplateHash := ComputePCLQPodTemplateHash(cliqueTemplate, targetPCSTemplate.PriorityClassName)
	if existingPCLQ == nil {
		return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonComputed}, nil
	}
	convergedPodTemplateHash := ptr.Deref(existingPCLQ.Status.CurrentPodTemplateHash, "")
	if convergedPodTemplateHash == computedPodTemplateHash {
		return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonComputed}, nil
	}
	historyUnavailable := false
	confirmedChanged := false
	if convergedPodTemplateHash != "" {
		comparison, err := compareCliqueWithConvergedRevision(controllerRevisions, targetPCSTemplate, cliqueName, existingPCLQ)
		if err != nil {
			return PodTemplateHashResolution{}, err
		}
		switch comparison {
		case cliqueRevisionUnchanged:
			return PodTemplateHashResolution{Hash: convergedPodTemplateHash, Reason: PodTemplateHashReasonPreserved}, nil
		case cliqueRevisionChanged:
			confirmedChanged = true
		case cliqueRevisionHistoryUnavailable:
			historyUnavailable = true
		}
	}
	labelPodTemplateHash := existingPCLQ.Labels[apicommon.LabelPodTemplateHash]
	if labelPodTemplateHash != "" && labelPodTemplateHash != computedPodTemplateHash {
		labelRevision := existingPCLQ.Labels[apicommon.LabelPodCliqueSetRevision]
		if labelRevision != "" {
			comparison, err := compareCliqueWithNamedRevision(controllerRevisions, targetPCSTemplate, cliqueName, labelRevision)
			if err != nil {
				return PodTemplateHashResolution{}, err
			}
			switch comparison {
			case cliqueRevisionUnchanged:
				return PodTemplateHashResolution{Hash: labelPodTemplateHash, Reason: PodTemplateHashReasonPreserved}, nil
			case cliqueRevisionChanged:
				confirmedChanged = true
			case cliqueRevisionHistoryUnavailable:
				historyUnavailable = true
			}
		}
	}
	if historyUnavailable {
		return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonHistoryUnavailableFallback}, nil
	}
	if confirmedChanged {
		return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonTemplateChanged}, nil
	}
	if (convergedPodTemplateHash != "" && convergedPodTemplateHash != computedPodTemplateHash) ||
		(labelPodTemplateHash != "" && labelPodTemplateHash != computedPodTemplateHash) {
		return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonLegacyFallback}, nil
	}
	return PodTemplateHashResolution{Hash: computedPodTemplateHash, Reason: PodTemplateHashReasonComputed}, nil
}

// compareCliqueWithConvergedRevision compares cliqueName in targetPCSTemplate against the ControllerRevision
// that existingPCLQ converged to. It looks up Status.CurrentRevision directly in controllerRevisions when
// populated, and falls back to matching Status.CurrentPodCliqueSetGenerationHash for legacy PodCliques.
func compareCliqueWithConvergedRevision(
	controllerRevisions []appsv1.ControllerRevision,
	targetPCSTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec,
	cliqueName string,
	existingPCLQ *grovecorev1beta1.PodClique,
) (cliqueRevisionComparison, error) {
	if existingPCLQ.Status.CurrentRevision != "" {
		return compareCliqueWithNamedRevision(controllerRevisions, targetPCSTemplate, cliqueName, existingPCLQ.Status.CurrentRevision)
	}
	convergedPCSGenerationHash := ptr.Deref(existingPCLQ.Status.CurrentPodCliqueSetGenerationHash, "")
	if convergedPCSGenerationHash == "" || len(controllerRevisions) == 0 {
		return cliqueRevisionUnrecorded, nil
	}
	matchedRevision := controllerrevision.FindByGenerationHash(controllerRevisions, convergedPCSGenerationHash)
	if matchedRevision == nil {
		// A PodClique with neither Status.CurrentRevision nor LabelPodCliqueSetRevision has never been adopted
		// into revisions (legacy object created by a pre-revision operator).
		if existingPCLQ.Labels[apicommon.LabelPodCliqueSetRevision] == "" {
			return cliqueRevisionUnrecorded, nil
		}
		return cliqueRevisionHistoryUnavailable, nil
	}
	return compareCliqueWithRevision(matchedRevision, targetPCSTemplate, cliqueName)
}

// compareCliqueWithNamedRevision compares cliqueName in targetPCSTemplate against the named ControllerRevision
// in controllerRevisions.
func compareCliqueWithNamedRevision(
	controllerRevisions []appsv1.ControllerRevision,
	targetPCSTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec,
	cliqueName string,
	revisionName string,
) (cliqueRevisionComparison, error) {
	if revisionName == "" {
		return cliqueRevisionUnrecorded, nil
	}
	matchedRevision := controllerrevision.FindByName(controllerRevisions, revisionName)
	if matchedRevision == nil {
		return cliqueRevisionHistoryUnavailable, nil
	}
	return compareCliqueWithRevision(matchedRevision, targetPCSTemplate, cliqueName)
}

// compareCliqueWithRevision decodes matchedRevision and compares cliqueName against targetPCSTemplate.
func compareCliqueWithRevision(
	matchedRevision *appsv1.ControllerRevision,
	targetPCSTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec,
	cliqueName string,
) (cliqueRevisionComparison, error) {
	revisionTemplate, err := controllerrevision.Template(matchedRevision)
	if err != nil {
		return cliqueRevisionUnrecorded, err
	}
	if CliqueTemplatesEqual(revisionTemplate, targetPCSTemplate, cliqueName) {
		return cliqueRevisionUnchanged, nil
	}
	return cliqueRevisionChanged, nil
}

// CliqueTemplatesEqual reports whether the named clique has the same pod template in both templates.
// It compares the inputs of the pod template hash: the clique's labels, annotations and pod spec, and the
// template's priority class name, which overrides the one in the clique's pod spec. A clique missing from either
// template counts as different.
func CliqueTemplatesEqual(a, b *grovecorev1beta1.PodCliqueSetTemplateSpec, cliqueName string) bool {
	if a == nil || b == nil || a.PriorityClassName != b.PriorityClassName {
		return false
	}
	cliqueA, cliqueB := FindPodCliqueTemplateSpecByName(a, cliqueName), FindPodCliqueTemplateSpecByName(b, cliqueName)
	if cliqueA == nil || cliqueB == nil {
		return false
	}
	podSpecA, podSpecB := cliqueA.Spec.PodSpec, cliqueB.Spec.PodSpec
	podSpecA.PriorityClassName, podSpecB.PriorityClassName = "", ""
	return apiequality.Semantic.DeepEqual(cliqueA.Labels, cliqueB.Labels) &&
		apiequality.Semantic.DeepEqual(cliqueA.Annotations, cliqueB.Annotations) &&
		apiequality.Semantic.DeepEqual(podSpecA, podSpecB)
}

// ResolvePCSGPodTemplateHashes selects one target pod-template-hash per clique in pcsg for targetPCSTemplate,
// using revision history loaded once by the caller (performing no API calls). Cliques missing from
// targetPCSTemplate are skipped.
//
// Single-shared-hash policy:
//   - All PCSG replicas of a clique share one template and must converge to a single expected pod-template-hash
//     so replica update tracking (GetPCLQTemplateHashes, GetPCLQsInPCSGPendingUpdate, isPCSGChildPCLQUpdated)
//     evaluates every replica against one consistent target.
//   - Unlike standalone PodCliques, PCSG member PodCliques are replaced as whole resources during an update
//     rather than having their pod-template-hash label mutated in place. Therefore, a carried-forward hash can
//     be adopted as the shared target only when an existing non-terminating member already carries that hash on
//     its LabelPodTemplateHash label.
//   - Members of each clique are inspected in ascending name order for determinism. The first member whose
//     ResolvePodTemplateHash outcome equals its own LabelPodTemplateHash label sets the shared target hash for
//     that clique (early exit). During a partial update or rollback, members whose template differs from
//     targetPCSTemplate do not match their own label and are skipped, while an already-matching member (if any)
//     is preserved and adopted as the shared target.
//   - If no existing member matches, the freshly computed hash for targetPCSTemplate is used for all replicas.
func ResolvePCSGPodTemplateHashes(
	controllerRevisions []appsv1.ControllerRevision,
	targetPCSTemplate *grovecorev1beta1.PodCliqueSetTemplateSpec,
	pcsg *grovecorev1beta1.PodCliqueScalingGroup,
	existingPCLQs []grovecorev1beta1.PodClique,
) (PCSGPodTemplateHashResolution, error) {
	membersByClique := make(map[string][]*grovecorev1beta1.PodClique, len(pcsg.Spec.CliqueNames))
	for i := range existingPCLQs {
		pclq := &existingPCLQs[i]
		if k8sutils.IsResourceTerminating(pclq.ObjectMeta) {
			continue
		}
		cliqueName, err := GetPodCliqueNameFromPodCliqueFQN(pclq.ObjectMeta)
		if err != nil {
			continue
		}
		membersByClique[cliqueName] = append(membersByClique[cliqueName], pclq)
	}
	result := PCSGPodTemplateHashResolution{
		HashByClique: make(map[string]string, len(pcsg.Spec.CliqueNames)),
	}
	for _, cliqueName := range pcsg.Spec.CliqueNames {
		if FindPodCliqueTemplateSpecByName(targetPCSTemplate, cliqueName) == nil {
			continue
		}
		members := membersByClique[cliqueName]
		slices.SortFunc(members, func(a, b *grovecorev1beta1.PodClique) int { return strings.Compare(a.Name, b.Name) })
		resolved := ""
		historyUnavailable := false
		for _, member := range members {
			resolution, err := ResolvePodTemplateHash(controllerRevisions, targetPCSTemplate, cliqueName, member)
			if err != nil {
				return PCSGPodTemplateHashResolution{}, err
			}
			if resolution.Reason == PodTemplateHashReasonHistoryUnavailableFallback {
				historyUnavailable = true
			}
			// Members are replaced rather than relabelled in place, so only a hash a member already carries on
			// its label can be adopted as the shared target without replacing that member.
			if resolution.Hash == member.Labels[apicommon.LabelPodTemplateHash] {
				resolved = resolution.Hash
				break
			}
		}
		if resolved == "" {
			resolution, err := ResolvePodTemplateHash(controllerRevisions, targetPCSTemplate, cliqueName, nil)
			if err != nil {
				return PCSGPodTemplateHashResolution{}, err
			}
			resolved = resolution.Hash
			if historyUnavailable {
				result.HistoryUnavailableCliques = append(result.HistoryUnavailableCliques, cliqueName)
			}
		}
		result.HashByClique[cliqueName] = resolved
	}
	return result, nil
}
