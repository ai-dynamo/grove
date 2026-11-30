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

package podgangmap

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	apicommon "github.com/ai-dynamo/grove/operator/api/common"
	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/constants"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"
)

// coherentReplacementBatch describes only the components changed by the last sub-step.
// Counts are cumulative within the target anchor because standalone Pods joining that anchor
// have no per-sub-step label. The required count includes every newly committed Pod.
type coherentReplacementBatch struct {
	Generation string             `json:"generation"`
	Anchor     string             `json:"anchor,omitempty"`
	Standalone map[string]int32   `json:"standalone,omitempty"`
	PCSG       map[string][]int32 `json:"pcsg,omitempty"`
}

func batchForSubStep(p *subStepPlanner, step *subStep, entries []grovecorev1beta1.PodGangEntry) coherentReplacementBatch {
	batch := coherentReplacementBatch{Generation: *p.pcs.Status.CurrentGenerationHash}
	if step.opensAnchor {
		batch.Anchor = step.epoch
		batch.Standalone = p.mvu.standalonePCLQs
		batch.PCSG = step.anchorPCSGReplicaIndices
		return batch
	}

	batch.PCSG = step.tailPCSGReplicaIndices
	batch.Anchor = step.subsumeAnchorEpoch
	batch.Standalone = make(map[string]int32, len(step.subsumeStandalonePCLQCounts))
	for _, entry := range entries {
		if entry.Epoch == batch.Anchor {
			for name, added := range step.subsumeStandalonePCLQCounts {
				if added > 0 {
					batch.Standalone[name] = entry.PodCliques[name]
				}
			}
			break
		}
	}
	return batch
}

func (r _resource) replacementBatchReadySince(ctx context.Context, pgm *grovecorev1beta1.PodGangMap, p *subStepPlanner, batch coherentReplacementBatch) (time.Time, string, error) {
	var readySince time.Time
	rnr := apicommon.ResourceNameReplica{Name: p.pcs.Name, Replica: p.pcsReplicaIndex}
	gang := apicommon.GenerateAnchorPodGangName(rnr, batch.Anchor)
	for name, count := range batch.Standalone {
		required := min(count, p.desiredReplicas[name])
		if required <= 0 {
			continue
		}
		clique, ok := p.standalonePCLQByComponent[name]
		if !ok || clique.DeletionTimestamp != nil {
			return time.Time{}, name, nil
		}
		pods, err := componentutils.GetPCLQPods(ctx, r.client, p.pcs.Name, &clique)
		if err != nil {
			return time.Time{}, "", fmt.Errorf("list replacement Pods for %s: %w", name, err)
		}
		since := componentutils.ReadyPodThresholdSince(pods, int(required), clique.Labels[apicommon.LabelPodTemplateHash], gang)
		if since.IsZero() {
			return time.Time{}, name, nil
		}
		if since.After(readySince) {
			readySince = since
		}
	}

	for name, indices := range batch.PCSG {
		for _, index := range indices {
			if index >= p.desiredReplicas[name] {
				continue
			}
			unit := fmt.Sprintf("%s replica %d", name, index)
			infos := p.pcsgReplicaInfos[name]
			if index < 0 || int(index) >= len(infos) {
				return time.Time{}, unit, nil
			}
			info := infos[index]
			if info.state != componentutils.PCSGReplicaStateReady {
				return time.Time{}, unit, nil
			}
			gang, err := componentutils.PodGangNameForPCSGReplica(pgm, rnr, name, index)
			if err != nil {
				return time.Time{}, "", err
			}
			since, err := componentutils.PCSGReplacementReadySince(ctx, r.client, info.members, info.expectedMembers, gang)
			if err != nil {
				return time.Time{}, "", fmt.Errorf("observe replacement readiness for %s: %w", unit, err)
			}
			if since.IsZero() {
				return time.Time{}, unit, nil
			}
			if since.After(readySince) {
				readySince = since
			}
		}
	}
	return readySince, "", nil
}

func (r _resource) waitForReplacementBatch(ctx context.Context, pgm *grovecorev1beta1.PodGangMap, p *subStepPlanner, window time.Duration) (time.Duration, string, error) {
	var batch coherentReplacementBatch
	if err := json.Unmarshal([]byte(pgm.Annotations[componentutils.CoherentReplacementBatchAnnotation]), &batch); err != nil {
		return 0, "", fmt.Errorf("decode replacement batch on PodGangMap %s: %w", pgm.Name, err)
	}
	if batch.Generation != *p.pcs.Status.CurrentGenerationHash {
		return 0, "", nil
	}
	since, blocked, err := r.replacementBatchReadySince(ctx, pgm, p, batch)
	switch {
	case err != nil:
		return 0, "", err
	case blocked != "":
		return constants.ComponentSyncRetryInterval, fmt.Sprintf("Waiting for replacement %s to become Ready before stabilization", blocked), nil
	case since.IsZero():
		return 0, "", nil
	}
	remaining := since.Add(window).Sub(r.clk.Now())
	if remaining <= 0 {
		return 0, "", nil
	}
	return remaining, fmt.Sprintf("Waiting %s for the Coherent replacement batch to stabilize", remaining.Round(time.Second)), nil
}
