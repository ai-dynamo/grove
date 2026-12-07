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
	"context"
	"fmt"
	"slices"
	"strings"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/utils/controllerrevision"
	k8sutils "github.com/ai-dynamo/grove/operator/internal/utils/kubernetes"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ResolvePodTemplateHash returns the pod-template-hash label of a PodClique of cliqueName built from template.
// existing is the existing PodClique of the same clique, or nil. A hash of existing is kept when the clique has the
// same pod template in the revision of that hash and in template. Two hashes are tried, in order:
//   - The hash every Pod converged to, in a revision of the generation they converged to. It replaces no Pod.
//   - The label hash, in the revision on the revision label.
//
// Pods are then kept when the hash function changes, as a dependency upgrade can cause, and when an update is
// rolled back before it replaced them. Otherwise the hash is computed.
func ResolvePodTemplateHash(ctx context.Context, reader client.Reader, pcs *grovecorev1beta1.PodCliqueSet, template *grovecorev1beta1.PodCliqueSetTemplateSpec, cliqueName string, existing *grovecorev1beta1.PodClique) (string, error) {
	cliqueTemplate := findCliqueTemplate(template, cliqueName)
	if cliqueTemplate == nil {
		return "", fmt.Errorf("pod clique template not found for cliqueName: %s", cliqueName)
	}
	computedHash := ComputePCLQPodTemplateHash(cliqueTemplate, template.PriorityClassName)
	if existing == nil {
		return computedHash, nil
	}
	convergedHash := ptr.Deref(existing.Status.CurrentPodTemplateHash, "")
	convergedGeneration := ptr.Deref(existing.Status.CurrentPodCliqueSetGenerationHash, "")
	if convergedHash == computedHash {
		return computedHash, nil
	}
	if convergedHash != "" && convergedGeneration != "" {
		revisions, err := controllerrevision.ListOwned(ctx, reader, pcs)
		if err != nil {
			return "", fmt.Errorf("could not list ControllerRevisions of PodCliqueSet %v: %w", client.ObjectKeyFromObject(pcs), err)
		}
		if revision := controllerrevision.FindByGenerationHash(revisions, convergedGeneration); revision != nil {
			keep, err := isCliqueUnchangedInRevision(ctx, reader, pcs, template, cliqueName, revision.Name)
			if err != nil || keep {
				return convergedHash, err
			}
		}
	}
	labelHash := existing.Labels[apicommon.LabelPodTemplateHash]
	if labelHash == "" || labelHash == computedHash {
		return computedHash, nil
	}
	keep, err := isCliqueUnchangedInRevision(ctx, reader, pcs, template, cliqueName, existing.Labels[apicommon.LabelPodCliqueSetRevision])
	if err != nil || keep {
		return labelHash, err
	}
	return computedHash, nil
}

// isCliqueUnchangedInRevision reports whether the named clique has the same pod template in the named revision and
// in template. An empty or missing revision counts as changed.
func isCliqueUnchangedInRevision(ctx context.Context, reader client.Reader, pcs *grovecorev1beta1.PodCliqueSet, template *grovecorev1beta1.PodCliqueSetTemplateSpec, cliqueName, revisionName string) (bool, error) {
	if revisionName == "" {
		return false, nil
	}
	revisionTemplate, err := controllerrevision.GetTemplate(ctx, reader, pcs, revisionName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("could not get ControllerRevision %s of PodCliqueSet %v: %w", revisionName, client.ObjectKeyFromObject(pcs), err)
	}
	return controllerrevision.CliqueTemplatesEqual(revisionTemplate, template, cliqueName), nil
}

// ResolvePCSGPodTemplateHashes returns the pod-template-hash of the members of each clique of the
// PodCliqueScalingGroup built from template, keyed by clique name. All members of a clique share one hash. It is
// carried forward from an existing member when ResolvePodTemplateHash keeps that member's hash. Cliques missing
// from template are skipped.
func ResolvePCSGPodTemplateHashes(ctx context.Context, reader client.Reader, pcs *grovecorev1beta1.PodCliqueSet, template *grovecorev1beta1.PodCliqueSetTemplateSpec, pcsg *grovecorev1beta1.PodCliqueScalingGroup, existingPCLQs []grovecorev1beta1.PodClique) (map[string]string, error) {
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
	hashes := make(map[string]string, len(pcsg.Spec.CliqueNames))
	for _, cliqueName := range pcsg.Spec.CliqueNames {
		if findCliqueTemplate(template, cliqueName) == nil {
			continue
		}
		members := membersByClique[cliqueName]
		slices.SortFunc(members, func(a, b *grovecorev1beta1.PodClique) int { return strings.Compare(a.Name, b.Name) })
		resolved := ""
		for _, member := range members {
			hash, err := ResolvePodTemplateHash(ctx, reader, pcs, template, cliqueName, member)
			if err != nil {
				return nil, err
			}
			// Members are not relabelled in place, so only a hash a member is labelled with can be shared.
			if hash == member.Labels[apicommon.LabelPodTemplateHash] {
				resolved = hash
				break
			}
		}
		if resolved == "" {
			var err error
			if resolved, err = ResolvePodTemplateHash(ctx, reader, pcs, template, cliqueName, nil); err != nil {
				return nil, err
			}
		}
		hashes[cliqueName] = resolved
	}
	return hashes, nil
}

// findCliqueTemplate returns the named clique of template, or nil.
func findCliqueTemplate(template *grovecorev1beta1.PodCliqueSetTemplateSpec, cliqueName string) *grovecorev1beta1.PodCliqueTemplateSpec {
	for _, clique := range template.Cliques {
		if clique != nil && clique.Name == cliqueName {
			return clique
		}
	}
	return nil
}
