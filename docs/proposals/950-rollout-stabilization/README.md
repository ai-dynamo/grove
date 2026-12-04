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
  - [Readiness and timing](#readiness-and-timing)
  - [Rollout progression](#rollout-progression)
  - [Monitoring](#monitoring)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

Add an optional per-component stabilization window before Grove advances a rolling update. A replacement unit must meet Grove's readiness criteria continuously for its component's configured duration before it permits further replacement of old capacity. The default is zero, preserving existing behavior.

Tracking issue: [#950](https://github.com/ai-dynamo/grove/issues/950).

## Motivation

We encounter transient `404`/`503` responses during Dynamo rolling updates on Grove. A replacement worker can become Kubernetes Ready before the frontend finishes fetching its metadata and initializing its serving pipeline. If the rollout removes the last routable old worker during this interval, requests fail until frontend initialization completes. This gap is documented in [Dynamo #13622](https://github.com/ai-dynamo/dynamo/issues/13622).

Disaggregated prefill/decode deployments also need time for replacement P/D capacity to become routable. Coherent coordinates component replacement, but its progression checks do not establish application-level routability.

A small, generic stabilization window would let applications retain remaining old capacity longer without taking over rollout orchestration through OnDelete. Grove would continue to own scheduling and replacement; application discovery would proceed normally during the wait.

### Goals

- Let each component configure a stabilization window for RollingRecreate and Coherent.
- Preserve existing behavior when the duration is zero.
- Support standalone workers and multi-node logical replicas.

### Non-Goals

Frontend acknowledgements, inference probes, generic pause/resume, cross-version P/D routing, request draining, and surge capacity are outside this proposal.

## Proposal

The stabilization window follows the same idea as Kubernetes Deployment [`minReadySeconds`](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#min-ready-seconds). A Deployment counts a Pod as available only after it has stayed Ready for the configured duration. Grove applies the window to replacement units, which can span multiple Pods, before allowing further disruptive rollout steps.

For RollingRecreate, a stabilized replacement replenishes its component's disruption budget. For Coherent, each replacement unit in the current sub-step must satisfy its component's window before Grove advances to the next disruptive sub-step. Existing scheduling and availability-budget checks continue to apply.

Pod readiness and discovery remain unchanged, allowing frontend initialization to proceed during the wait.

### Limitations/Risks & Mitigations

This is a time-based mitigation, not proof that every frontend can serve through the replacements. Initialization can exceed the chosen window, and larger windows slow rollouts. Applications remain responsible for version-compatible routing and graceful draining.

The policy requires sufficient remaining capacity. A 1P1D deployment without spare capacity can still experience downtime. The window does not restore capacity already removed within the current batch or change the configured disruption budget.

## Design Details

### Component API

Add an optional `stabilizationWindow` field of type `*metav1.Duration` to `RollingUpdateConfiguration`, alongside `maxUnavailable` and `progressDeadline`. Set it on the component's existing `rollingUpdate` block.

| Component | Configuration path | Replacement unit |
| --- | --- | --- |
| Standalone PodClique | `spec.template.cliques[].rollingUpdate.stabilizationWindow` | One Pod |
| PodCliqueScalingGroup (PCSG) | `spec.template.podCliqueScalingGroups[].rollingUpdate.stabilizationWindow` | One PCSG replica |

A PCSG's window applies to the entire replica. Its member PodClique templates continue to use the owning PCSG's rolling-update configuration. Each component defaults independently to zero. An omitted value or `0s` preserves existing behavior. Validation rejects negative durations. The existing OnDelete validation continues to reject per-component `rollingUpdate` blocks.

### Readiness and timing

Use Grove's existing readiness criteria for each replacement unit. A standalone replacement Pod must be Ready. A PodCliqueScalingGroup (PCSG) replica is ready when every expected member PodClique has at least its own `MinAvailable` Pods Ready. Pods above that threshold may be unready while the replica continues to stabilize.

Start the interval when the replacement unit meets its readiness criteria. Reset it if the replacement unit is recreated or stops meeting those criteria. For a PCSG replica, this includes a required member PodClique disappearing or falling below its `MinAvailable` threshold. A change to surplus Pods that leaves those criteria satisfied does not reset the interval.

Keep the timing evidence scoped to the replacement revision and unit identity across controller restarts. Resume from valid evidence. If continuity cannot be established, start a new interval from the current Ready observation. Requeue at expiry and recheck readiness before advancing.

### Rollout progression

**RollingRecreate.** A new-revision replacement that meets the readiness criteria still counts as unavailable for its component's disruption budget until its own window elapses. It then replenishes that component's budget, subject to the existing checks. Other components' windows do not delay this replenishment.

**Coherent.** Before the next disruptive sub-step, check every replacement unit committed by the current sub-step. Each unit's window runs from when that unit meets the readiness criteria. All units must pass their own component's window, and the existing scheduling and availability-budget checks must also pass. Units in components with a zero window satisfy the added check immediately and remain subject to the existing checks. The first replacement batch can start under the existing rules.

For example, a sub-step replaces one Prefill unit and one Decode unit. Prefill meets its readiness criteria at second 20 with a `30s` window, and Decode at second 35 with a `10s` window. If both stay ready and the existing checks pass, Grove can advance at second 50.

### Monitoring

Expose which component and replacement unit are still stabilizing, along with the remaining wait, through rollout status or events. Distinguish this wait from scheduling failures and exhausted availability budgets.

### Test Plan

Cover omitted and zero windows, negative-duration validation, and the existing OnDelete and PCSG-member configuration constraints.

For RollingRecreate, verify that a ready replacement replenishes only its own component's budget and only after its window elapses. For Coherent, exercise a sub-step that updates Prefill and Decode with different windows and Ready times. Verify that the next disruptive sub-step waits for the last qualifying replacement and that readiness loss resets that unit's window. For both strategies, cover replacement and controller restart with and without valid timing evidence.

For PCSG replicas, cover a member PodClique with more desired Pods than `MinAvailable`. Verify that the window can elapse at the threshold and resets if the member disappears or falls below it.

Validate with continuous Dynamo traffic during aggregated and 2P3D Coherent rollouts. Measure errors and rollout duration with the setting disabled and enabled. A 1P1D case should document the unavoidable capacity gap without surge.

### Graduation Criteria

Initially opt-in, with controller tests and end-to-end evidence that the window reduces the reported rollout gap. Broader adoption depends on operational feedback; no nonzero default is proposed.

## Alternatives

Delaying Pod readiness can also delay discovery and frontend initialization. Using OnDelete moves batch orchestration and recovery into the consumer. A full application acknowledgement protocol provides stronger evidence but requires substantially more coordination.

The externally coordinated lifecycle hold discussed in [#858](https://github.com/ai-dynamo/grove/issues/858) covers a broader set of lifecycle actions. This proposal only adds a bounded rollout policy and complements the application-level admission discussion in [Dynamo #17083](https://github.com/ai-dynamo/dynamo/issues/17083).
