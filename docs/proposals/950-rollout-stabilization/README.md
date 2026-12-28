# GREP-950: Optional stabilization window for rolling updates

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [Component API](#component-api)
    - [Validation](#validation)
  - [Replacement readiness](#replacement-readiness)
  - [PCSG readiness status and recovery](#pcsg-readiness-status-and-recovery)
  - [Rollout progression](#rollout-progression)
  - [Scope](#scope)
  - [Interaction with progressDeadline](#interaction-with-progressdeadline)
  - [Monitoring](#monitoring)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

Add optional per-component `rollingUpdate.minReadyDuration` for RollingRecreate and Coherent. Replacement capacity replenishes its component's `maxUnavailable` budget after meeting its readiness criteria continuously for that duration. The default is zero, preserving today's budget behavior.

Tracking issue [#950](https://github.com/ai-dynamo/grove/issues/950).

## Motivation

Consider two Pod replicas of the same standalone worker PodClique, `replica-0` and `replica-1`, with `maxUnavailable: 1` and zero surge. The Dynamo frontend Pods stay up throughout the rollout.

1. Grove deletes the old `replica-0` Pod and creates its replacement. The old `replica-1` Pod keeps serving.
2. The replacement for `replica-0` reports Kubernetes Ready while the frontends are still registering it and preparing to route requests to it.
3. Today that Ready transition can restore one unit of disruption budget. If Grove then deletes old `replica-1` before the frontends finish, requests can return `404` or `503` until the frontends can route to the replacement.

Keeping the replacement charged against the budget for a configurable readiness interval gives the frontends more time. Grove still replaces Pods in delete-then-create order. The original reproduction is in [Dynamo #13622](https://github.com/ai-dynamo/dynamo/issues/13622). Disaggregated deployments can have a similar delay for each worker role, such as prefill or decode, even when Coherent coordinates their replacement.

### Goals

- Let each component set how long replacement capacity must remain Ready before it replenishes its rollout budget.
- Use the same readiness criteria for a replacement unit in RollingRecreate and Coherent.
- Preserve current behavior when the duration is zero.

### Non-Goals

Frontend acknowledgements, inference probes, generic pause/resume, cross-version routing, request draining, and surge capacity are outside this proposal.

## Proposal

Kubernetes Deployment [`minReadySeconds`](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#min-ready-seconds) delays when a Ready Pod counts as available. Grove uses a similar interval for each rollout replacement. A unit is one Pod for a standalone PodClique or one PCSG replica for a PodCliqueScalingGroup.

A Ready replacement that has not met `minReadyDuration` still counts as unavailable in its component's disruption budget. Grove leaves Pod readiness, scheduling, and application discovery alone. Coherent can emit another sub-step as soon as its existing scheduling and budget checks pass for the candidate sub-step, even if a replacement is still in its readiness interval. Each component uses its own duration.

### Limitations/Risks & Mitigations

Frontend initialization can take longer than the configured duration. Applications can choose a duration from measured Ready-to-routable delays plus a buffer. Persistent readiness loss can exhaust a component's budget and stall further disruption. A rollout can still remove all routable capacity if its configured disruption budget permits it. A 1P1D deployment without spare capacity can still experience downtime.

## Design Details

### Component API

```go
type RollingUpdateConfiguration struct {
	// MaxUnavailable limits how many Pods or PCSG replicas may be unavailable
	// during the component update.
	// +optional
	MaxUnavailable *int32 `json:"maxUnavailable,omitempty"`

	// ProgressDeadline is how long the component can go without observable
	// progress before Grove reports ProgressDeadlineExceeded.
	// +optional
	ProgressDeadline *metav1.Duration `json:"progressDeadline,omitempty"`

	// MinReadyDuration is the minimum continuous readiness duration required
	// before a replacement contributes to its component's rollout availability
	// budget. For a standalone PodClique, readiness is evaluated per Pod. For a
	// PodCliqueScalingGroup, readiness is evaluated per replica across all
	// expected member PodCliques. An omitted value or zero disables the
	// additional wait. Negative durations are invalid.
	// +optional
	MinReadyDuration *metav1.Duration `json:"minReadyDuration,omitempty"`
}
```

Use `spec.template.cliques[].rollingUpdate.minReadyDuration` for a standalone PodClique and `spec.template.podCliqueScalingGroupConfigs[].rollingUpdate.minReadyDuration` for a PCSG. Each component defaults independently to zero.

#### Validation

- Reject negative durations. An omitted value and `0s` both disable the wait for that component.
- Reject per-component `rollingUpdate` blocks under OnDelete, as today.
- If a PCSG configuration references a PodClique template in `cliqueNames`, reject any `rollingUpdate` block on that template. Configure it on the owning PCSG instead.

### Replacement readiness

A standalone replacement Pod must be at the target revision, non-terminating, and `Ready=True`. Use the current Pod's existing Ready condition and its LastTransitionTime to start the interval. A recreated Pod has a new UID and uses its own Ready transition.

A PCSG replica is Ready when every expected member PodClique has at least its own `MinAvailable` live, non-terminating, target-revision Ready Pods. The PCSG controller owns this aggregate signal for both update strategies.

- When the aggregate condition changes from false to true, start a new interval.
- While the condition remains true and the controller can account for the relevant transitions, keep the start time even if the set of Ready Pods changes.
- When the condition becomes false, the replacement loses its budget eligibility. If an expected member PodClique is recreated or the update target changes, evaluate a new interval for the new identity.

Coherent uses the existing PodGangMap entries to identify replacements in the target PodGangs. The planner consumes the same PCSG aggregate signal as RollingRecreate. The PodGangMap continues to represent placement through Pod counts and PCSG replica indices.

### PCSG readiness status and recovery

The PCSG controller records aggregate readiness once per replacement replica. RollingRecreate and Coherent both read these entries. The existing `status.updateProgress.podCliqueSetGenerationHash` identifies the target for all entries. Unrelated existing fields are omitted.

```go
type PodCliqueScalingGroupStatus struct {
	// Other existing fields omitted.

	// UpdateProgress describes the ongoing update.
	// +optional
	UpdateProgress *PodCliqueScalingGroupUpdateProgress `json:"updateProgress,omitempty"`
}

type PodCliqueScalingGroupUpdateProgress struct {
	// Other existing fields omitted.

	// PodCliqueSetGenerationHash identifies the target revision of this update.
	// +required
	PodCliqueSetGenerationHash string `json:"podCliqueSetGenerationHash"`

	// ReplicaReadiness records aggregate readiness for replacement replicas
	// participating in this update. Entries belong to the enclosing target.
	// An absent entry provides no readiness-duration evidence.
	// +optional
	// +listType=map
	// +listMapKey=replicaIndex
	ReplicaReadiness []PodCliqueScalingGroupReplicaReadiness `json:"replicaReadiness,omitempty"`
}

// PodCliqueScalingGroupReplicaReadiness records aggregate readiness for one replica.
type PodCliqueScalingGroupReplicaReadiness struct {
	// ReplicaIndex identifies the replica within the enclosing PodCliqueScalingGroup.
	// +required
	// +kubebuilder:validation:Minimum=0
	ReplicaIndex int32 `json:"replicaIndex"`

	// Conditions contains the replica's aggregate readiness observations.
	// Ready is the only condition type currently defined.
	//
	// Ready is True when every expected member PodClique meets its threshold
	// with qualifying Pods in the target revision and placement. It is False when
	// a required criterion fails and Unknown when readiness cannot be established.
	// The Ready condition's LastTransitionTime marks the start of the current
	// observed readiness interval.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}
```

For a nonzero duration, the budget consumer requires a validated `Ready=True` condition for the current target and replica. An absent entry, a missing Ready condition, or a False or Unknown condition earns no budget. The consumer checks current readiness and elapsed duration before counting the replacement. A steady True observation keeps its `LastTransitionTime` even when different Pods satisfy the thresholds.

An operator restart does not reset a replacement's readiness interval by itself. After a restart or a gap in observation, Grove uses current Pod conditions to recover as much of the interval as it can establish for the same rollout target, placement, and member identities.

1. For each expected member PodClique, select the `MinAvailable` qualifying Pods with the longest supported continuous Ready intervals. For each Pod, use its Ready condition's `LastTransitionTime` and account for when it began meeting the other eligibility criteria, including target revision and placement. The latest start among the selected Pods is the start supported for that member.
2. Take the latest supported start across the expected members. Keep the persisted aggregate start if the current evidence covers it. If the evidence supports only a shorter interval, use the later start. Never use a start that predates a known readiness loss or a change to the replacement's identity.
3. If the aggregate is currently Ready and no prior interval can be established, start at the current observation. Report Unknown when current readiness cannot be established. A fresh observation can have a later `LastTransitionTime` than a stored True condition. Ready counts alone cannot recover the interval.

PCS and PCSG reconciliation remain asynchronous. If Coherent reconciles before the PCSG controller has revalidated the persisted observation, it can use the same current Pod evidence to calculate budget eligibility. It can also use an observation the PCSG controller has already revalidated. If neither establishes an elapsed interval, the replacement continues to consume budget and Grove requeues. PCSG remains the writer of its aggregate condition.

This policy uses observed readiness. During downtime or a gap in observation, Grove may be unable to reconstruct every aggregate transition. An observed loss of readiness or a replacement identity change ends the old interval. While observed aggregate readiness stays True, Pod turnover that leaves every member above or at its threshold preserves the interval.

For example, with `minReadyDuration: 30s`, the PCSG controller records Ready at second 0 and the operator stops at second 10. A member falls below its threshold at second 15 and recovers at second 20. If Coherent reconciles first when the operator restarts at second 40, and the current Pods support readiness from second 20, the replacement can replenish the budget at second 50 as long as it stays Ready. If the current Pods instead support uninterrupted readiness from second 0, the replacement qualifies immediately at second 40.

Keep each entry while an active rollout can still use it to calculate the component's budget. Passing the readiness duration or marking the component update complete is insufficient to remove it if the active PCS replica can still use it in a later sub-step. Remove the entries when the PCS replica's rollout ends, the target is replaced, or the policy is disabled. A scaled-in replica's entry can be removed once the replica is out of the plan and the budget no longer counts it. A later replica reusing that index starts with a fresh observation.

### Rollout progression

RollingRecreate and Coherent both count target-revision replacements with an unmet readiness duration against their component's existing `maxUnavailable` budget. Requeue when a replacement can become eligible and check readiness again. A Ready replacement that later loses readiness stops contributing available capacity until it qualifies again. Update completion that has already been recorded is unaffected.

In Coherent, the next sub-step still goes through the existing scheduling checks and the budget checks for the components it would disrupt. For example, with a budget of one and one replacement still stabilizing, that component has no budget for taking down another running old unit. With a budget of two and only one unavailable unit, one unit of capacity remains for another disruption, provided the other checks pass. Existing rules for reclaiming an already missing old Pod slot still apply.

### Scope

The setting applies to Pod-template rolling updates under RollingRecreate and Coherent. Scheduling-configuration changes that recreate a PCS replica ([#1017](https://github.com/ai-dynamo/grove/pull/1017)) are outside this scope.

The duration applies to the disruption budget within a component. Grove still marks the current PCS replica complete and selects the next one using the existing rules. A replacement still within its component's readiness interval does not add a PCS-level wait at that handoff.

If Grove adds a PCS-level disruption budget and readiness duration, the same budget semantics can apply at that level. A replacement PCS replica could replenish that budget after satisfying its own duration. Grove could start another PCS replica while there is spare PCS-level budget and the other progression checks pass. This proposal leaves the PCS-level API and readiness criteria to that follow-up.

### Interaction with progressDeadline

The readiness interval counts toward the existing component `rollingUpdate.progressDeadline`. Waiting does not refresh `LastProgressedAt`. A deadline breach reports `UpdateInProgress=Unknown` with reason `ProgressDeadlineExceeded`. It does not cancel the rollout or bypass the readiness interval. Allow for startup, readiness, and the configured duration when setting the deadline. An unset deadline continues to disable breach reporting.

### Monitoring

Report which replacements are still charged against a component's budget and their remaining duration through rollout status or events. Distinguish waiting for the duration from waiting for readiness or scheduling.

### Test Plan

- Verify that omitted and zero durations preserve existing behavior, and that negative durations and the existing OnDelete and PCSG-member constraints are enforced.
- Verify that a Ready replacement with unfinished timing consumes its component's budget. With no remaining budget, taking down another running old unit waits. With spare budget and scheduling checks satisfied, Coherent can advance while a previous replacement still stabilizes.
- Verify that PCSG Ready Pod turnover preserves the interval while the aggregate threshold remains satisfied. Verify that threshold loss and member recreation reset it. Verify that a recreated standalone Pod uses its own Ready transition.
- With a 30-second duration, stop the operator at second 10 after recording Ready at second 0. Let the replica lose readiness at second 15 and recover at second 20. Restart the operator at second 40 and reconcile Coherent before PCSG. Verify that the old timestamp does not replenish the budget at second 40, and that Pod evidence from second 20 allows it at second 50.
- In the same restart order, keep the replica Ready from second 0 and verify that it can replenish the budget immediately at second 40 when current Pod evidence supports the full interval. Also cover a restart where the aggregate is currently Ready but no earlier interval can be established.
- Verify that a replacement still contributes to later budget checks after its duration elapses. Verify safe entry cleanup at PCS replica completion, on target supersession, and on scale-in followed by reuse of the replica index.
- Verify that a deadline breach reports stalled progress while budget eligibility still follows the readiness rules.
- Verify that a component readiness interval still running at PCS replica completion does not delay selection of the next PCS replica once the existing completion criteria are met.
- Validate with continuous Dynamo traffic in aggregated and disaggregated rollouts. Measure request errors and rollout duration with the setting disabled and enabled.

### Graduation Criteria

Initially opt-in. Validate the budget and readiness behavior in controller tests and measure the Dynamo rollout gap in an end-to-end test. Broader adoption depends on operational feedback.

## Alternatives

Delaying Pod readiness can also delay discovery and frontend initialization. Using OnDelete moves batch orchestration and recovery into the consumer. A full application acknowledgement protocol provides stronger evidence but requires substantially more coordination.

The externally coordinated lifecycle hold discussed in [#858](https://github.com/ai-dynamo/grove/issues/858) covers a broader set of lifecycle actions. This proposal only adds a bounded rollout policy and complements the application-level admission discussion in [Dynamo #17083](https://github.com/ai-dynamo/dynamo/issues/17083).
