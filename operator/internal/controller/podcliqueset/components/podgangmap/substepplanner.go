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
	"fmt"
	"maps"
	"math"
	"strconv"

	grovecorev1beta1 "github.com/ai-dynamo/grove/operator/api/core/v1beta1"
	"github.com/ai-dynamo/grove/operator/internal/controller/common/component"
	groveerr "github.com/ai-dynamo/grove/operator/internal/errors"
	componentutils "github.com/ai-dynamo/grove/operator/internal/utils/component"

	"github.com/samber/lo"
	"k8s.io/utils/clock"
)

// subStep is the work to perform in a single sub-step of a coherent update. A coherent update rolls a
// PCS replica over multiple steps, and rolls each step over one or more sub-steps that each stay within
// maxUnavailable. A subStep captures that sub-step's work as PodGangMap changes under one new epoch:
// the old-hash content to take down and the new-hash content to add. Standalone PodClique quantities
// are pod counts because which pods materialize or die is the PodClique reconciler's concern.
// PodCliqueScalingGroup quantities are replica indices because a PCSG replica is an identity that lives
// in exactly one PodGang.
type subStep struct {
	// epoch is the grove.io/epoch stamped on every new entry this sub-step emits.
	epoch string
	// dependsOn are the epochs this batch's PodGangs are scheduled after. It holds the single most
	// recent epoch across the existing entries at plan time, and is empty only for the first batch of
	// the update.
	dependsOn []string
	// opensAnchor is true when this sub-step opens an anchor-bearing step, so it creates a new anchor
	// entry carrying standalonePCLQCountsToRoll plus anchorPCSGReplicaIndices. It is the
	// discriminator between an anchor sub-step and a tail or leftover sub-step, independent of whether the
	// update includes any PodCliqueScalingGroup.
	opensAnchor bool
	// anchorPCSGReplicaIndices are the PodCliqueScalingGroup replica indices the new anchor entry
	// carries, keyed by PCSG name. It is set only on an anchor sub-step and is empty when the update
	// includes no PodCliqueScalingGroups. The anchor's standalone pod counts come from
	// standalonePCLQCountsToRoll, which excludes components with zero live desired replicas.
	anchorPCSGReplicaIndices map[string][]int32
	// subsumeStandalonePCLQCounts are the standalone PodClique pod counts this sub-step adds to an
	// existing anchor entry, keyed by PodClique name.
	subsumeStandalonePCLQCounts map[string]int32
	// subsumeAnchorEpoch is the epoch of the existing anchor entry that subsumeStandalonePCLQCounts grow.
	subsumeAnchorEpoch string
	// tailPCSGReplicaIndices are the PodCliqueScalingGroup replica indices this sub-step rolls to the
	// new hash outside the anchor, keyed by PCSG name. The indices of one PCSG collapse into a single
	// tail entry that the PodGang materializer later expands into one PodGang per index.
	tailPCSGReplicaIndices map[string][]int32
	// standalonePCLQCountsToRoll holds the per-sub-step standalone pod counts to move
	// from old-hash anchors to current-hash anchors, keyed by PodClique name.
	// The same quantities drive both old-hash draining and new-hash placement:
	//   - An anchor sub-step places them in its new anchor.
	//   - A tail or leftover sub-step adds them to its existing target anchor.
	//
	// These are placement counts, not counts of running pods or final replica totals.
	// Components with zero live desired replicas are omitted, even when MinAvailable
	// in the PCS template is positive.
	standalonePCLQCountsToRoll map[string]int32
	// pcsgReplicaIndicesToRoll holds the PodCliqueScalingGroup replica indices to move
	// from old-hash entries to current-hash entries, keyed by scaling group name.
	// The same indices drive both old-hash draining and new-hash placement:
	//   - An anchor sub-step places them in its new anchor.
	//   - A tail or leftover sub-step places them in a new tail entry.
	//
	// Components with zero live desired replicas are omitted.
	pcsgReplicaIndicesToRoll map[string][]int32
}

// String renders the sub-step in a compact single line form for tracing.
func (s subStep) String() string {
	return fmt.Sprintf("subStep(epoch=%s opensAnchor=%t anchorPCSG=%v subsumePCLQ=%v subsumeAnchorEpoch=%s tailPCSG=%v rollPCLQ=%v rollPCSG=%v dependsOn=%v)",
		s.epoch, s.opensAnchor, s.anchorPCSGReplicaIndices, s.subsumeStandalonePCLQCounts, s.subsumeAnchorEpoch, s.tailPCSGReplicaIndices, s.standalonePCLQCountsToRoll, s.pcsgReplicaIndicesToRoll, s.dependsOn)
}

// drainCountByComponent returns how many replicas of each in-scope component this sub-step takes down.
func (s subStep) drainCountByComponent() map[string]int32 {
	drainByComponent := make(map[string]int32, len(s.standalonePCLQCountsToRoll)+len(s.pcsgReplicaIndicesToRoll))
	maps.Copy(drainByComponent, s.standalonePCLQCountsToRoll)
	for componentName, indices := range s.pcsgReplicaIndicesToRoll {
		drainByComponent[componentName] = int32(len(indices))
	}
	return drainByComponent
}

// drainsNothing reports whether this sub-step takes no replicas down. A non-anchor sub-step lands here when
// headroom capping leaves nothing to roll this reconcile, so the roll waits instead of emitting an empty
// sub-step.
func (s subStep) drainsNothing() bool {
	for _, count := range s.standalonePCLQCountsToRoll {
		if count > 0 {
			return false
		}
	}
	for _, indices := range s.pcsgReplicaIndicesToRoll {
		if len(indices) > 0 {
			return false
		}
	}
	return true
}

// stepPlan is the step-level decomposition of a coherent update, computed once per reconcile from the
// live replica counts and the frozen MinAvailable. A coherent update rolls each component over
// numAnchorBearingSteps anchor-bearing steps plus a single leftover step. The planner reads this to
// identify and size each sub-step.
type stepPlan struct {
	// numAnchorBearingSteps is the number of anchor-bearing steps, the min over components of
	// the integer division desiredReplicas/MinAvailable.
	numAnchorBearingSteps int32
	// anchorBearingStepTarget is how many of each component one anchor-bearing step rolls, MinAvailable
	// plus an even share of the tail, keyed by component name.
	anchorBearingStepTarget map[string]int32
	// leftover is how many of each component remain after all anchor-bearing steps, keyed by component
	// name, drained by the single leftover step.
	leftover map[string]int32
}

// String renders the step plan in a compact single line form for tracing.
func (p stepPlan) String() string {
	return fmt.Sprintf("stepPlan(numAnchorBearingSteps=%d anchorBearingStepTarget=%v leftover=%v)",
		p.numAnchorBearingSteps, p.anchorBearingStepTarget, p.leftover)
}

// subStepPlanner plans the next sub-step of a coherent update for one PCS replica. It is built once per
// reconcile by newSubStepPlanner and never stored. It holds the update inputs and the step plan, and
// its methods decide and build the next sub-step against that plan.
type subStepPlanner struct {
	// clk supplies the epoch for a newly emitted sub-step.
	clk clock.Clock
	// pcs is the PodCliqueSet being updated, read for its name and generation hash.
	pcs *grovecorev1beta1.PodCliqueSet
	// pcsReplicaIndex is the PCS replica this planner works on.
	pcsReplicaIndex int
	// mvu is the Minimum Updateable Unit template frozen at update start, holding the in-scope
	// components and their MinAvailable.
	mvu *mvuTemplate
	// entries is the current PodGangMap entry set, read-only during planning.
	entries []grovecorev1beta1.PodGangEntry
	// desiredReplicas is the child replica count per component (sourced from spec.Replicas), read fresh every
	// reconcile so a scale operation on a non-updating boundary is absorbed.
	desiredReplicas map[string]int32
	// maxUnavailableByComponent bounds how many of a component a single sub-step may take down, from the
	// current template.
	maxUnavailableByComponent map[string]int32
	// standalonePCLQByComponent are the in-scope standalone PodCliques of the replica under update.
	standalonePCLQByComponent map[string]grovecorev1beta1.PodClique
	// pcsgReplicaInfos are the per-replica facts of each in-scope PodCliqueScalingGroup under update, keyed
	// by PCSG component name. The count-anchored budget and the drain ordering both read it.
	pcsgReplicaInfos map[string][]pcsgReplicaInfo
	// pclqPodCounts are the standalone Pod counts gathered once from the live Pod list this reconcile. Its
	// livePodCountsByAnchor drives the Phase-1 reclaim, missing old-version detection, and the
	// not-Ready-first drain, and its nonTerminatingByPCLQ and newNotReadyByPCLQ feed the count-anchored
	// MaxUnavailable budget.
	pclqPodCounts standalonePCLQPodCounts
	// numMissingOldVersionPodsByPCLQ is the count of missing old-version Pods per in-scope standalone
	// PodClique, derived at construction from the committed entries and pclqPodCounts.
	// The gate reads it to keep the reclaim free.
	numMissingOldVersionPodsByPCLQ map[string]int32
	// plan is the step-level decomposition the sub-step methods work against.
	plan stepPlan
}

// newSubStepPlanner builds the planner for one PCS replica from the in-scope live replica counts and the
// current-template maxUnavailable, and computes the step plan the planner works against.
func newSubStepPlanner(syncSnap *syncSnapshot, pcsReplicaIndex int, entries []grovecorev1beta1.PodGangEntry, clk clock.Clock, desiredReplicas map[string]int32, standalonePCLQByComponent map[string]grovecorev1beta1.PodClique, pcsgReplicaInfos map[string][]pcsgReplicaInfo, pclqPodCounts standalonePCLQPodCounts) *subStepPlanner {
	mvu := syncSnap.mvuTemplate
	minAvailableByComponent := lo.Assign(mvu.standalonePCLQs, mvu.pcsgs)
	return &subStepPlanner{
		clk:                            clk,
		pcs:                            syncSnap.pcs,
		pcsReplicaIndex:                pcsReplicaIndex,
		mvu:                            mvu,
		entries:                        entries,
		desiredReplicas:                desiredReplicas,
		maxUnavailableByComponent:      componentutils.CoherentMaxUnavailableByComponent(syncSnap.pcs, lo.Keys(minAvailableByComponent)),
		standalonePCLQByComponent:      standalonePCLQByComponent,
		pcsgReplicaInfos:               pcsgReplicaInfos,
		pclqPodCounts:                  pclqPodCounts,
		numMissingOldVersionPodsByPCLQ: numMissingOldVersionPodsByStandalonePCLQ(entries, *syncSnap.pcs.Status.CurrentGenerationHash, pclqPodCounts),
		plan:                           computeStepPlan(desiredReplicas, mvu),
	}
}

// computeNumAnchorBearingSteps returns how many anchor-bearing steps the plan rolls. Only components with
// replicas participate, since a component scaled to zero has no pods to place in an anchor. The count is
// one of:
//   - the minimum of desiredReplicas/minAvailable across the components with replicas, when any PodCliqueScalingGroup has replicas.
//   - 1 when no PodCliqueScalingGroup has replicas but a standalone PodClique does, so a single anchor carries the standalone pods.
//   - 0 when no component has replicas, since there is nothing to roll.
func computeNumAnchorBearingSteps(desiredReplicas map[string]int32, mvu *mvuTemplate) int32 {
	numAnchorBearingSteps := int32(math.MaxInt32)
	anyPCSGHasReplicas := false
	for pcsgName, minAvailable := range mvu.pcsgs {
		if desiredReplicas[pcsgName] == 0 {
			continue
		}
		anyPCSGHasReplicas = true
		numAnchorBearingSteps = min(numAnchorBearingSteps, desiredReplicas[pcsgName]/minAvailable)
	}
	if !anyPCSGHasReplicas {
		if anyComponentHasReplicas(desiredReplicas, mvu.standalonePCLQs) {
			return 1
		}
		return 0
	}
	for pclqName, minAvailable := range mvu.standalonePCLQs {
		if desiredReplicas[pclqName] == 0 {
			continue
		}
		numAnchorBearingSteps = min(numAnchorBearingSteps, desiredReplicas[pclqName]/minAvailable)
	}
	return numAnchorBearingSteps
}

// anyComponentHasReplicas reports whether any of the given components has a non-zero desired replica count.
func anyComponentHasReplicas(desiredReplicas map[string]int32, minAvailableByComponent map[string]int32) bool {
	for componentName := range minAvailableByComponent {
		if desiredReplicas[componentName] > 0 {
			return true
		}
	}
	return false
}

// computeStepPlan derives the step plan for one PCS replica, the number of anchor-bearing steps and each
// component's per-step target and leftover.
func computeStepPlan(desiredReplicas map[string]int32, mvu *mvuTemplate) stepPlan {
	minAvailableByComponent := lo.Assign(mvu.standalonePCLQs, mvu.pcsgs)
	numAnchorBearingSteps := computeNumAnchorBearingSteps(desiredReplicas, mvu)

	anchorBearingStepTarget := make(map[string]int32, len(minAvailableByComponent))
	leftover := make(map[string]int32, len(minAvailableByComponent))
	// Every in-scope component is scaled to zero, so there is nothing to roll. The plan opens no
	// anchor-bearing step and every target and leftover stays zero.
	if numAnchorBearingSteps == 0 {
		return stepPlan{numAnchorBearingSteps: 0, anchorBearingStepTarget: anchorBearingStepTarget, leftover: leftover}
	}
	for componentName, componentMinAvailable := range minAvailableByComponent {
		// A scaled-to-zero component takes no anchor or tail. Its resource still advances and its
		// completion is tracked outside the plan.
		if desiredReplicas[componentName] == 0 {
			continue
		}
		tailPerStep := (desiredReplicas[componentName] - numAnchorBearingSteps*componentMinAvailable) / numAnchorBearingSteps
		anchorBearingStepTarget[componentName] = componentMinAvailable + tailPerStep
		leftover[componentName] = desiredReplicas[componentName] - numAnchorBearingSteps*anchorBearingStepTarget[componentName]
	}

	return stepPlan{
		numAnchorBearingSteps:   numAnchorBearingSteps,
		anchorBearingStepTarget: anchorBearingStepTarget,
		leftover:                leftover,
	}
}

// planPosition marks how far the step plan has been driven for one PCS replica, decoded every reconcile
// from the committed current-hash entries. A sub-step's new-hash entries are targets committed to the
// PGM, so this is the committed position in the plan, not a count of ready or completed replicas. It
// holds exactly what the planner branches on to pick the next sub-step.
type planPosition struct {
	// currentHashCountByComponent is how many replicas of each in-scope component have a committed entry
	// at the current generation hash.
	currentHashCountByComponent map[string]int32
	// anchorBearingStepsDone is how many anchor-bearing steps are fully committed, meaning every component
	// has met that step's target.
	anchorBearingStepsDone int32
	// currentAnchorStepCountByComponent is how much of each component the open anchor-bearing step has
	// committed to the current hash so far, beyond the fully committed steps.
	currentAnchorStepCountByComponent map[string]int32
	// leftoverCountByComponent is how many of each component's leftover replicas are committed to the
	// current hash.
	leftoverCountByComponent map[string]int32
	// mostRecentAnchorEpoch is the epoch of the most recent current-hash anchor entry, which tail and
	// leftover sub-steps subsume their standalone pods into. It is empty when no anchor entry exists yet.
	mostRecentAnchorEpoch string
}

// String renders the plan position in a compact single line form for tracing.
func (p planPosition) String() string {
	return fmt.Sprintf("planPosition(currentHashCount=%v anchorBearingStepsDone=%d currentAnchorStepCount=%v leftoverCount=%v mostRecentAnchorEpoch=%s)",
		p.currentHashCountByComponent, p.anchorBearingStepsDone, p.currentAnchorStepCountByComponent, p.leftoverCountByComponent, p.mostRecentAnchorEpoch)
}

// ascertainPlanPosition decodes how far the step plan has been driven for one PCS replica from the
// committed current-hash entries. Each component moves to the current hash in two phases. The
// anchor-bearing steps move the first numAnchorBearingSteps*anchorBearingStepTarget of it, then the
// single leftover step moves the rest. It splits each component's committed current-hash count across
// those two phases, then reports how many anchor-bearing steps are fully committed, how much the open
// anchor-bearing step has committed, and how much leftover has committed.
func (p *subStepPlanner) ascertainPlanPosition() (planPosition, error) {
	currentHashCountByComponent := p.countReplicasAtCurrentHash()

	// Split each component's current-hash count into what the anchor-bearing steps moved (capped at their
	// combined capacity) and what the leftover step moved (the rest).
	anchorPhaseCount := make(map[string]int32)
	leftoverCountByComponent := make(map[string]int32)
	for componentName := range p.desiredReplicas {
		anchorPhaseCapacity := p.plan.numAnchorBearingSteps * p.plan.anchorBearingStepTarget[componentName]
		anchorPhaseCount[componentName] = min(currentHashCountByComponent[componentName], anchorPhaseCapacity)
		leftoverCountByComponent[componentName] = currentHashCountByComponent[componentName] - anchorPhaseCount[componentName]
	}

	// An anchor-bearing step is fully committed only when every component met its target for that step, so
	// the count of fully committed steps is the min over components of the integer division anchorPhaseCount/target.
	anchorBearingStepsDone := p.plan.numAnchorBearingSteps
	for componentName := range p.desiredReplicas {
		// A scaled-to-zero component takes no anchor-bearing step, so it has a zero target and does not
		// bound how many steps are committed. Skip it to avoid dividing by zero.
		target := p.plan.anchorBearingStepTarget[componentName]
		if target == 0 {
			continue
		}
		anchorBearingStepsDone = min(anchorBearingStepsDone, anchorPhaseCount[componentName]/target)
	}

	// What the open anchor-bearing step has committed per component is whatever is beyond the fully
	// committed steps.
	currentAnchorStepCountByComponent := make(map[string]int32)
	for componentName := range p.desiredReplicas {
		currentAnchorStepCountByComponent[componentName] = anchorPhaseCount[componentName] - anchorBearingStepsDone*p.plan.anchorBearingStepTarget[componentName]
	}

	mostRecent, err := p.mostRecentAnchorEpoch()
	if err != nil {
		return planPosition{}, err
	}
	return planPosition{
		currentHashCountByComponent:       currentHashCountByComponent,
		anchorBearingStepsDone:            anchorBearingStepsDone,
		currentAnchorStepCountByComponent: currentAnchorStepCountByComponent,
		leftoverCountByComponent:          leftoverCountByComponent,
		mostRecentAnchorEpoch:             mostRecent,
	}, nil
}

// countReplicasAtCurrentHash sums, per in-scope component, how many replicas the current-hash entries
// carry. A standalone PodClique contributes its pod count and a PodCliqueScalingGroup its number of
// replica indices. It is a structural count of the current-hash entries and does not check readiness.
func (p *subStepPlanner) countReplicasAtCurrentHash() map[string]int32 {
	currentHash := *p.pcs.Status.CurrentGenerationHash
	countByComponent := make(map[string]int32)
	for i := range p.entries {
		entry := p.entries[i]
		if entry.PodCliqueSetGenerationHash != currentHash {
			continue
		}
		for componentName, podCount := range entry.PodCliques {
			if _, inScope := p.mvu.standalonePCLQs[componentName]; inScope {
				countByComponent[componentName] += podCount
			}
		}
		for componentName, replicaIndices := range entry.PCSGReplicaIndices {
			if _, inScope := p.mvu.pcsgs[componentName]; inScope {
				countByComponent[componentName] += int32(len(replicaIndices))
			}
		}
	}
	return countByComponent
}

// mostRecentAnchorEpoch returns the highest epoch among the current-hash anchor entries, which is the
// most recently created anchor since epoch increases with every new entry. It returns the empty string
// when no current-hash anchor exists yet, and an error when an anchor epoch is not numeric.
func (p *subStepPlanner) mostRecentAnchorEpoch() (string, error) {
	pcsCurrentGenerationHash := *p.pcs.Status.CurrentGenerationHash
	var (
		epoch             string
		found             bool
		highestEpochNanos int64
	)
	for i := range p.entries {
		entry := p.entries[i]
		if entry.PodCliqueSetGenerationHash != pcsCurrentGenerationHash || entry.Role != grovecorev1beta1.PodGangEntryRoleAnchor {
			continue
		}
		epochNanos, err := entryEpochNanos(entry)
		if err != nil {
			return "", err
		}
		if !found || epochNanos > highestEpochNanos {
			found, highestEpochNanos, epoch = true, epochNanos, entry.Epoch
		}
	}
	return epoch, nil
}

// next returns the next sub-step to commit for one PCS replica, or nil when no sub-step remains because
// every in-scope component is already committed to the current hash. An anchor-bearing step is committed
// as an anchor sub-step for its MinAvailable, then tail sub-steps for the rest of its target, so next
// finishes an open step's tail, else opens the next anchor-bearing step, else commits a leftover sub-step.
//
// next reasons only about what the PGM has committed, so a nil return means fully committed, not that the
// replicas are ready. Whether the committed replicas are ready, and so whether the update is complete, is
// the orchestrator's determination. The caller invokes next only after the most recently committed
// sub-step is ready. The boolean reports that the live inventory requires replanning.
func (p *subStepPlanner) next(planPos planPosition, headroomByComponent map[string]int32) (*subStep, bool, error) {
	if p.openAnchorStepHasTailRemaining(planPos) {
		ss, err := p.buildTailSubStep(planPos, headroomByComponent)
		return ss, false, err
	}
	if planPos.anchorBearingStepsDone < p.plan.numAnchorBearingSteps {
		ss, err := p.buildAnchorBearingSubStep()
		return ss, ss == nil && err == nil, err
	}
	if p.anyLeftoverRemaining(planPos.currentHashCountByComponent) {
		ss, err := p.buildLeftoverSubStep(planPos, headroomByComponent)
		return ss, false, err
	}
	return nil, false, nil
}

// openAnchorStepHasTailRemaining reports whether an anchor-bearing step is open with tail still to
// commit. Every step rolls a per-component target delivered over one or more sub-steps. An anchor
// sub-step commits MinAvailable, then tail sub-steps commit the rest of the target, each bounded by
// MaxUnavailable. A step is open once its MinAvailable is committed but its target is not yet reached,
// so tail sub-steps remain. For example, a step realized as one anchor sub-step followed by five tail
// sub-steps, with the anchor and two tail sub-steps committed, still has three tail sub-steps to
// commit, so this returns true.
func (p *subStepPlanner) openAnchorStepHasTailRemaining(planPos planPosition) bool {
	for componentName := range p.desiredReplicas {
		// Opening a step commits MinAvailable to every component, so a committed count above zero means
		// the step is open, while zero is a step boundary where the step is not yet opened. A committed
		// count below the step's target means this component still has tail to commit, while a count equal
		// to the target means it has finished the open step.
		committed := planPos.currentAnchorStepCountByComponent[componentName]
		if committed > 0 && committed < p.plan.anchorBearingStepTarget[componentName] {
			return true
		}
	}
	return false
}

// buildTailSubStep commits the next slice of the open anchor-bearing step's tail. The step's target is
// MinAvailable, committed by the anchor sub-step, plus a tail. When the tail exceeds MaxUnavailable it is
// committed over several tail sub-steps, so this one commits what the anchor sub-step and any earlier tail
// sub-steps of the step have not yet committed, at most MaxUnavailable of each component. It subsumes
// standalone PodClique pods into the step's anchor and rolls the PodCliqueScalingGroup tail indices.
//
// Worked example. Take one PCSG D of a multi-component update whose step count another component caps low,
// with MinAvailable 2, MaxUnavailable 3, and StepTarget 6. Step k=0 rolls 6 of D. The anchor sub-step
// already committed MinAvailable 2, leaving a tail of 4. The tail exceeds MaxUnavailable 3, so it drains
// over two tail sub-steps, the first committing min(3, 4) = 3 and the next min(3, 1) = 1, each choosing the
// worst-off still-unrolled indices.
func (p *subStepPlanner) buildTailSubStep(planPos planPosition, headroomByComponent map[string]int32) (*subStep, error) {
	remainingByComponent := make(map[string]int32)
	for componentName := range p.desiredReplicas {
		if gap := p.plan.anchorBearingStepTarget[componentName] - planPos.currentAnchorStepCountByComponent[componentName]; gap > 0 {
			remainingByComponent[componentName] = gap
		}
	}
	return p.buildNonAnchorSubStep(newEpoch(p.clk), planPos.mostRecentAnchorEpoch, remainingByComponent, headroomByComponent)
}

// buildAnchorBearingSubStep opens the next anchor-bearing step by committing a new anchor entry that
// carries MinAvailable of every component, allocating each PodCliqueScalingGroup's MinAvailable worst-off
// old replica indices and draining the old-hash equivalent. The step's tail, if any, is committed later by
// buildTailSubStep. A nil sub-step indicates that the live inventory cannot supply the planned anchor.
func (p *subStepPlanner) buildAnchorBearingSubStep() (*subStep, error) {
	dependsOn, err := p.dependsOnLatestEpoch()
	if err != nil {
		return nil, err
	}
	// This anchor opens the k-th anchor-bearing step and claims the MinAvailable worst-off old indices for
	// each PCSG, so an already-unavailable replica rolls before a healthy one. Rolled indices become
	// current-hash and are excluded next reconcile, so anchors of different steps never collide.
	anchorPCSGIndices := make(map[string][]int32, len(p.mvu.pcsgs))
	for pcsgName, minAvailable := range p.mvu.pcsgs {
		if p.desiredReplicas[pcsgName] == 0 {
			continue // a scaled-to-zero PodCliqueScalingGroup has no replicas to place in the anchor
		}
		indices := p.nextOldPCSGIndicesToRoll(pcsgName, minAvailable)
		// The step plan said an anchor-bearing step remains, which assumes MinAvailable old replicas are
		// available to roll. If the live inventory can no longer supply it then requeue, so the next reconcile
		// recomputes the plan rather than opening an anchor that violates the MinAvailable anchor contract.
		if len(indices) < int(minAvailable) {
			return nil, nil
		}
		anchorPCSGIndices[pcsgName] = indices
	}
	anchorStandalonePCLQCounts := make(map[string]int32, len(p.mvu.standalonePCLQs))
	for pclqName, minAvailable := range p.mvu.standalonePCLQs {
		if p.desiredReplicas[pclqName] == 0 {
			continue // a scaled-to-zero standalone PodClique has no pods to place in the anchor
		}
		anchorStandalonePCLQCounts[pclqName] = minAvailable
	}
	return &subStep{
		epoch:                      newEpoch(p.clk),
		dependsOn:                  dependsOn,
		opensAnchor:                true,
		anchorPCSGReplicaIndices:   anchorPCSGIndices,
		standalonePCLQCountsToRoll: anchorStandalonePCLQCounts,
		pcsgReplicaIndicesToRoll:   anchorPCSGIndices,
	}, nil
}

// anyLeftoverRemaining reports whether any component still has leftover replicas to roll. It is called
// only once every anchor-bearing step is committed, so any gap between the current-hash count and the
// live replica count is leftover the leftover step must still roll.
func (p *subStepPlanner) anyLeftoverRemaining(currentHashCountByComponent map[string]int32) bool {
	for componentName := range p.plan.leftover {
		if currentHashCountByComponent[componentName] < p.desiredReplicas[componentName] {
			return true
		}
	}
	return false
}

// buildLeftoverSubStep builds one sub-step of the single leftover step, which rolls whatever remains
// after all anchor-bearing steps. It chooses the worst-off still-unrolled indices of each PodCliqueScalingGroup
// and subsumes standalone PodClique leftover pods into the most recent anchor.
func (p *subStepPlanner) buildLeftoverSubStep(planPos planPosition, headroomByComponent map[string]int32) (*subStep, error) {
	remainingByComponent := make(map[string]int32)
	for componentName := range p.plan.leftover {
		if gap := p.plan.leftover[componentName] - planPos.leftoverCountByComponent[componentName]; gap > 0 {
			remainingByComponent[componentName] = gap
		}
	}
	return p.buildNonAnchorSubStep(newEpoch(p.clk), planPos.mostRecentAnchorEpoch, remainingByComponent, headroomByComponent)
}

// buildNonAnchorSubStep assembles a sub-step that adds no anchor, shared by the tail sub-steps of an
// anchor-bearing step and the sub-steps of the leftover step. remainingByComponent is the work this
// sub-step must roll. For each component it rolls a budget of min(MaxUnavailable, remaining), further
// capped by headroomByComponent so it never takes down more than the component's remaining MaxUnavailable
// headroom when replicas are already unavailable for unrelated reasons. A nil headroomByComponent disables
// the headroom cap. A PodCliqueScalingGroup gets tail entries for its worst-off still-unrolled indices, and
// a standalone PodClique subsumes that many pods into the anchor at anchorEpoch. The old-hash equivalent is
// drained in both cases. It returns nil when there is nothing left to roll.
func (p *subStepPlanner) buildNonAnchorSubStep(epoch, anchorEpoch string, remainingByComponent map[string]int32, headroomByComponent map[string]int32) (*subStep, error) {
	if len(remainingByComponent) == 0 {
		return nil, nil
	}
	dependsOn, err := p.dependsOnLatestEpoch()
	if err != nil {
		return nil, err
	}
	ss := &subStep{
		epoch:                       epoch,
		dependsOn:                   dependsOn,
		subsumeAnchorEpoch:          anchorEpoch,
		subsumeStandalonePCLQCounts: map[string]int32{},
		standalonePCLQCountsToRoll:  map[string]int32{},
		tailPCSGReplicaIndices:      map[string][]int32{},
		pcsgReplicaIndicesToRoll:    map[string][]int32{},
	}
	for componentName, remaining := range remainingByComponent {
		// rollBudget is how many old-version slots this sub-step drains for the component. It is the
		// smallest of three bounds.
		//   maxUnavailable : never drain more than the component MaxUnavailable in one sub-step.
		//   remaining      : never drain more than the step still has left to roll.
		//   headroom       : running-Pod takedown headroom plus free missing old-version reclaims (see headroomByComponent).
		// The maxUnavailable bound also caps the reclaim. When more Pods have died than MaxUnavailable, the
		// extra missing old-version Pods are reclaimed over later reconciles rather than all at once.
		// This is safe and self-correcting. It only slows recovery from many simultaneous unrelated deaths.
		rollBudget := min(p.maxUnavailableByComponent[componentName], remaining)
		if headroomByComponent != nil {
			rollBudget = min(rollBudget, headroomByComponent[componentName])
		}
		if _, isPCSG := p.mvu.pcsgs[componentName]; isPCSG {
			indices := p.nextOldPCSGIndicesToRoll(componentName, rollBudget)
			ss.tailPCSGReplicaIndices[componentName] = indices
			ss.pcsgReplicaIndicesToRoll[componentName] = indices
		} else {
			ss.subsumeStandalonePCLQCounts[componentName] = rollBudget
			ss.standalonePCLQCountsToRoll[componentName] = rollBudget
		}
	}
	return ss, nil
}

// nextOldPCSGIndicesToRoll returns up to count old (not-yet-rolled) replica indices of a PodCliqueScalingGroup,
// ordered worst-off first (pending, then unavailable, then ready, ascending by index within each state).
// These are the indices the next sub-step rolls, so an already-unavailable replica is replaced before a
// healthy one.
func (p *subStepPlanner) nextOldPCSGIndicesToRoll(pcsgName string, count int32) []int32 {
	var infos []componentutils.PCSGReplicaDisruptionInfo
	for _, info := range p.pcsgReplicaInfos[pcsgName] {
		if info.atCurrentHash {
			continue // already rolled to the current generation
		}
		infos = append(infos, componentutils.PCSGReplicaDisruptionInfo{Index: info.index, State: info.state})
	}
	ordered := componentutils.OrderPCSGReplicaIndicesForDisruption(infos)
	ordered = ordered[:min(int(count), len(ordered))]
	return lo.Map(ordered, func(replicaIndex int, _ int) int32 { return int32(replicaIndex) })
}

// dependsOnLatestEpoch returns the DependsOn slice for a newly emitted sub-step, which is the single
// latest current-hash epoch, or nil for the first sub-step of the update when no current-hash entry exists yet.
// An empty ScaleOut entry has no PodGang to schedule, so it is skipped. A rolled back update returns to a generation
// whose empty ScaleOut entry can still exist, and depending on it would gate the sub-step's Pods forever.
func (p *subStepPlanner) dependsOnLatestEpoch() ([]string, error) {
	nonEmptyEntries := lo.Filter(p.entries, func(entry grovecorev1beta1.PodGangEntry, _ int) bool {
		return entry.Role != grovecorev1beta1.PodGangEntryRoleScaleOut || !isPodGangEntryEmpty(entry)
	})
	latestEpoch, err := componentutils.LatestEpochForGenerationHash(nonEmptyEntries, *p.pcs.Status.CurrentGenerationHash)
	if err != nil {
		return nil, groveerr.WrapError(err, errCodeInvalidEpoch, component.OperationSync,
			fmt.Sprintf("failed to derive the DependsOn epoch for PodCliqueSet %s", p.pcs.Name))
	}
	if latestEpoch == nil {
		return nil, nil
	}
	return []string{*latestEpoch}, nil
}

// newEpoch returns a fresh epoch for a sub-step, the current time in Unix nanoseconds.
func newEpoch(clk clock.Clock) string {
	return strconv.FormatInt(clk.Now().UnixNano(), 10)
}
