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
	"context"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
	revisionutils "github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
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
		return computeFreshIdentities(pcs), nil
	}
	return computeDerivedIdentities(pcs, history, desiredConfig), nil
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
