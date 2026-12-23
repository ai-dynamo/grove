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

package controllerrevision

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	apiconstants "github.com/ai-dynamo/grove/operator/api/common/constants"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type decodedRevision struct {
	revision *appsv1.ControllerRevision
	data     *revisionutils.RevisionData
}

// decodeRevisionHistory returns owned revisions that decode cleanly, sorted newest-first.
// Undecodable revisions are logged at V(1) and skipped.
func decodeRevisionHistory(logger logr.Logger, controllerRevisions []appsv1.ControllerRevision) []decodedRevision {
	ordered := revisionutils.SortNewestFirst(controllerRevisions)
	history := make([]decodedRevision, 0, len(ordered))
	for _, controllerRevision := range ordered {
		data, err := revisionutils.DecodeRevisionData(controllerRevision.Data.Raw)
		if err != nil {
			logger.V(1).Info("Skipping undecodable ControllerRevision", "revision", controllerRevision.Name, "error", err)
			continue
		}
		history = append(history, decodedRevision{
			revision: controllerRevision,
			data:     data,
		})
	}
	return history
}

// resolveIdentities determines the immutable RevisionIdentities for a newly created ControllerRevision.
func (r *_resource) resolveIdentities(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
	history []decodedRevision,
	desiredConfig *revisionutils.RevisionConfig,
) (*revisionutils.RevisionIdentities, error) {
	if len(history) == 0 {
		if pcs.Status.CurrentGenerationHash != nil && *pcs.Status.CurrentGenerationHash != "" {
			return r.collectLegacyIdentities(ctx, logger, pcs)
		}
		return computeFreshIdentities(pcs), nil
	}
	return computeDerivedIdentities(pcs, history, desiredConfig), nil
}

// collectLegacyIdentities adopts the running PCSGenerationHash and per-clique PodTemplateHashes
// for an existing PodCliqueSet upgraded from a pre-ControllerRevision release.
// Assumes the PodCliqueSet is not rolling during adoption so all owned PodCliques reflect the current generation.
func (r *_resource) collectLegacyIdentities(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
) (*revisionutils.RevisionIdentities, error) {
	podCliquesByCliqueName, err := r.listOwnedPodCliquesByCliqueName(ctx, logger, pcs)
	if err != nil {
		return nil, err
	}
	podTemplateHashes := make(map[string]string, len(pcs.Spec.Template.Cliques))
	for _, clique := range pcs.Spec.Template.Cliques {
		podTemplateHashes[clique.Name] = resolveLegacyCliqueHash(pcs, clique, podCliquesByCliqueName[clique.Name])
	}
	return &revisionutils.RevisionIdentities{
		PCSGenerationHash: *pcs.Status.CurrentGenerationHash,
		PodTemplateHashes: podTemplateHashes,
	}, nil
}

// listOwnedPodCliquesByCliqueName lists all standalone and scaling-group-member PodCliques belonging
// to pcs, grouped by unqualified clique name (each entry holds all instances of a clique such as
// "frontend" across all PCS and PCSG replicas) with active (non-terminating) PodCliques ordered first.
func (r *_resource) listOwnedPodCliquesByCliqueName(
	ctx context.Context,
	logger logr.Logger,
	pcs *grovecorev1beta1.PodCliqueSet,
) (map[string][]grovecorev1beta1.PodClique, error) {
	ownedScalingGroupUIDs, err := r.listOwnedScalingGroupUIDs(ctx, pcs)
	if err != nil {
		return nil, err
	}

	candidatePodCliques, err := componentutils.ListPCLQsMatchingLabels(
		ctx,
		r.client,
		pcs.Namespace,
		apicommon.GetDefaultLabelsForPodCliqueSetManagedResources(pcs.Name),
	)
	if err != nil {
		return nil, groveerr.WrapError(err, errCodeListLegacyChildResources, component.OperationSync,
			fmt.Sprintf("could not list PodCliques for legacy hash adoption of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}

	podCliquesByCliqueName := make(map[string][]grovecorev1beta1.PodClique)
	for i := range candidatePodCliques {
		podClique := &candidatePodCliques[i]
		if !isPodCliqueOwnedByPCS(podClique, pcs, ownedScalingGroupUIDs) {
			continue
		}
		cliqueName, err := componentutils.GetPodCliqueNameFromPodCliqueFQN(podClique.ObjectMeta)
		if err != nil {
			logger.V(1).Info("Skipping PodClique with unparseable clique name during legacy hash adoption", "podClique", podClique.Name, "error", err)
			continue
		}
		podCliquesByCliqueName[cliqueName] = append(podCliquesByCliqueName[cliqueName], *podClique)
	}

	for _, podCliques := range podCliquesByCliqueName {
		sortPodCliquesActiveFirst(podCliques)
	}
	return podCliquesByCliqueName, nil
}

// listOwnedScalingGroupUIDs returns the UIDs of PodCliqueScalingGroups controlled by pcs so
// scaling-group-member PodCliques (which are owned by their PCSG, not directly by pcs) can be verified.
func (r *_resource) listOwnedScalingGroupUIDs(ctx context.Context, pcs *grovecorev1beta1.PodCliqueSet) (sets.Set[types.UID], error) {
	scalingGroups, err := componentutils.GetPCSGsForPCS(ctx, r.client, pcs.ObjectMeta)
	if err != nil {
		return nil, groveerr.WrapError(err, errCodeListLegacyChildResources, component.OperationSync,
			fmt.Sprintf("could not list PodCliqueScalingGroups for legacy hash adoption of PodCliqueSet: %v", client.ObjectKeyFromObject(pcs)))
	}
	uids := sets.New[types.UID]()
	for i := range scalingGroups {
		uids.Insert(scalingGroups[i].UID)
	}
	return uids, nil
}

// isPodCliqueOwnedByPCS reports whether podClique is controlled directly by pcs (standalone) or by
// one of pcs's owned PodCliqueScalingGroups, excluding leftovers from a deleted same-name PCS.
func isPodCliqueOwnedByPCS(
	podClique *grovecorev1beta1.PodClique,
	pcs *grovecorev1beta1.PodCliqueSet,
	ownedScalingGroupUIDs sets.Set[types.UID],
) bool {
	if metav1.IsControlledBy(podClique, pcs) {
		return true
	}
	controllerRef := metav1.GetControllerOfNoCopy(podClique)
	return controllerRef != nil &&
		controllerRef.Kind == apiconstants.KindPodCliqueScalingGroup &&
		ownedScalingGroupUIDs.Has(controllerRef.UID)
}

// sortPodCliquesActiveFirst orders non-terminating PodCliques before terminating ones, breaking ties by name.
func sortPodCliquesActiveFirst(podCliques []grovecorev1beta1.PodClique) {
	slices.SortFunc(podCliques, func(a, b grovecorev1beta1.PodClique) int {
		aActive := a.DeletionTimestamp.IsZero()
		bActive := b.DeletionTimestamp.IsZero()
		if aActive != bActive {
			if aActive {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

// resolveLegacyCliqueHash returns the running PodTemplateHash from an owned PodClique for cliqueTemplate,
// falling back to computing from the live spec when no PodClique exists (for example at 0 replicas).
// Assumes the PodCliqueSet is not rolling so owned PodCliques already reflect the current generation.
func resolveLegacyCliqueHash(
	pcs *grovecorev1beta1.PodCliqueSet,
	cliqueTemplate *grovecorev1beta1.PodCliqueTemplateSpec,
	podCliques []grovecorev1beta1.PodClique,
) string {
	for i := range podCliques {
		podClique := &podCliques[i]
		if hash := podClique.Labels[apicommon.LabelPodTemplateHash]; hash != "" {
			return hash
		}
		if podClique.Status.CurrentPodTemplateHash != nil && *podClique.Status.CurrentPodTemplateHash != "" {
			return *podClique.Status.CurrentPodTemplateHash
		}
	}
	return componentutils.ComputePCLQPodTemplateHash(cliqueTemplate, pcs.Spec.Template.PriorityClassName)
}

// computeFreshIdentities computes initial hash identities for a freshly created PodCliqueSet.
func computeFreshIdentities(pcs *grovecorev1beta1.PodCliqueSet) *revisionutils.RevisionIdentities {
	podTemplateHashes := make(map[string]string, len(pcs.Spec.Template.Cliques))
	for _, clique := range pcs.Spec.Template.Cliques {
		podTemplateHashes[clique.Name] = componentutils.ComputePCLQPodTemplateHash(clique, pcs.Spec.Template.PriorityClassName)
	}
	return &revisionutils.RevisionIdentities{
		PCSGenerationHash: componentutils.ComputePCSGenerationHash(pcs),
		PodTemplateHashes: podTemplateHashes,
	}
}

// computeDerivedIdentities derives hash identities for a subsequent roll-relevant edit by carrying
// forward unchanged cliques' PodTemplateHashes semantically across history and computing fresh hashes
// for changed cliques and the new PCSGenerationHash.
func computeDerivedIdentities(
	pcs *grovecorev1beta1.PodCliqueSet,
	history []decodedRevision,
	desiredConfig *revisionutils.RevisionConfig,
) *revisionutils.RevisionIdentities {
	podTemplateHashes := make(map[string]string, len(desiredConfig.Cliques))
	for i := range desiredConfig.Cliques {
		clique := &desiredConfig.Cliques[i]
		if carriedHash, ok := findCarriedForwardPodTemplateHash(history, clique, desiredConfig.PriorityClassName); ok {
			podTemplateHashes[clique.Name] = carriedHash
			continue
		}
		cliqueTemplate := componentutils.FindPodCliqueTemplateSpecByName(pcs, clique.Name)
		podTemplateHashes[clique.Name] = componentutils.ComputePCLQPodTemplateHash(cliqueTemplate, pcs.Spec.Template.PriorityClassName)
	}
	return &revisionutils.RevisionIdentities{
		PCSGenerationHash: componentutils.ComputePCSGenerationHash(pcs),
		PodTemplateHashes: podTemplateHashes,
	}
}

// findCarriedForwardPodTemplateHash searches history newest-first for a revision whose effective
// PodTemplateSpec for clique.Name is semantically equal to clique, returning its stored hash verbatim.
func findCarriedForwardPodTemplateHash(
	history []decodedRevision,
	clique *revisionutils.PodCliqueRevisionConfig,
	priorityClassName string,
) (string, bool) {
	desiredTemplate := revisionutils.BuildEffectivePodTemplateSpec(clique, priorityClassName)
	for i := range history {
		histClique := history[i].data.Config.FindClique(clique.Name)
		if histClique == nil {
			continue
		}
		histTemplate := revisionutils.BuildEffectivePodTemplateSpec(histClique, history[i].data.Config.PriorityClassName)
		if apiequality.Semantic.DeepEqual(histTemplate, desiredTemplate) {
			return history[i].data.Identities.PodTemplateHashes[clique.Name], true
		}
	}
	return "", false
}
