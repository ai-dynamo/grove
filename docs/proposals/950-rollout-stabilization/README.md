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
  - [Scope](#scope)
  - [Readiness and timing](#readiness-and-timing)
  - [Stabilization tracking and recovery](#stabilization-tracking-and-recovery)
  - [Rollout progression](#rollout-progression)
  - [Interaction with progressDeadline](#interaction-with-progressdeadline)
  - [Monitoring](#monitoring)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

Add an optional per-component stabilization window before Grove advances a rolling update. RollingRecreate waits for each replacement unit, while Coherent waits for the current sub-step's replacement batch to remain ready before permitting the next disruptive step. The default is zero, preserving existing behavior.

Tracking issue: [#950](https://github.com/ai-dynamo/grove/issues/950).

## Motivation

We encounter transient `404`/`503` responses during Dynamo rolling updates on Grove. With zero surge, Grove deletes old worker A and creates replacement A', while old worker B keeps serving. A' can become Kubernetes Ready before the running frontends finish fetching its metadata and initializing their serving pipelines. If Grove deletes B at that point, requests fail until the frontends can route to A'. This gap is documented in [Dynamo #13622](https://github.com/ai-dynamo/dynamo/issues/13622).

The proposed wait sits between A' becoming Ready and the next deletion. Each replacement still follows delete-then-create, with no surge.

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

For RollingRecreate, a stabilized replacement replenishes its component's disruption budget. For Coherent, the current sub-step's entire replacement batch must remain ready for the longest window configured on a component represented in that batch. The batch shares one readiness start time. Existing scheduling and availability-budget checks continue to apply.

Pod readiness and discovery remain unchanged, allowing frontend initialization to proceed during the wait. The policy requires sustained Grove readiness. Grove does not observe frontend initialization or assume that a readiness change restarts it.

### Limitations/Risks & Mitigations

This is a time-based mitigation, not proof that every frontend can serve through the replacements. Initialization can exceed the chosen window, and larger windows slow rollouts. No validated nonzero value is proposed. Applications can choose a value from measured Ready-to-routable delays plus a buffer, and remain responsible for version-compatible routing and graceful draining.

Readiness loss resets an active window even if frontend initialization remains intact. Persistent readiness flapping can therefore stall a rollout indefinitely. Grove reports the blocking replacement and does not bypass the window after a timeout.

The policy requires sufficient remaining capacity. A 1P1D deployment without spare capacity can still experience downtime. The window does not restore capacity already removed within the current batch or change the configured disruption budget.

## Design Details

### Component API

Add an optional `stabilizationWindow` field of type `*metav1.Duration` to `RollingUpdateConfiguration`, alongside `maxUnavailable` and `progressDeadline`. Set it on the component's existing `rollingUpdate` block.

| Component | Configuration path | Replacement unit |
| --- | --- | --- |
| Standalone PodClique | `spec.template.cliques[].rollingUpdate.stabilizationWindow` | One Pod |
| PodCliqueScalingGroup (PCSG) | `spec.template.podCliqueScalingGroupConfigs[].rollingUpdate.stabilizationWindow` | One PCSG replica |

A PCSG's window applies to the entire replica. Configure it on the PCSG configuration, not on its member PodClique templates. Each component defaults independently to zero. Coherent adds no stabilization wait when every component in the batch has a zero window.

#### Validation

- Reject negative durations. An omitted value and `0s` both mean a zero window.
- Keep the existing rejection of per-component `rollingUpdate` blocks under OnDelete.
- Keep the existing rejection of `rollingUpdate` blocks on PCSG-member PodClique templates. The owning PCSG supplies their rolling-update configuration.

### Scope

The window applies to ordinary pod-template rolling updates under RollingRecreate and Coherent. It does not apply to the PCS replica recreation introduced by [#1017](https://github.com/ai-dynamo/grove/pull/1017) for scheduling-configuration changes, including that recreation under OnDelete. A PCSG replica used as a replacement unit here is distinct from recreation of an entire PCS replica.

### Readiness and timing

Use Grove's existing readiness criteria for each replacement unit. A standalone replacement Pod must be Ready. A PCSG replica is ready when every expected member PodClique has at least its own `MinAvailable` Pods Ready. Pods above that threshold may be unready while the replica continues to stabilize.

For RollingRecreate, start the interval when a replacement unit meets those criteria. Before the unit passes its window, reset the interval if it is recreated or loses readiness. For Coherent, start one interval when every replacement unit in the current batch meets those criteria. Reset the entire batch's interval if any unit is recreated or loses readiness. A required member PodClique disappearing or falling below its threshold makes a PCSG replica unready. A change to surplus Pods that leaves the criteria satisfied does not reset the interval.

### Stabilization tracking and recovery

Add stabilization records to the existing rollout progress status, with one writer for each record:

| Strategy and unit | Status location | Owner |
| --- | --- | --- |
| RollingRecreate standalone Pod | PodClique `status.updateProgress` | PodClique controller |
| RollingRecreate PCSG replica | PodCliqueScalingGroup `status.updateProgress` | PCSG controller |
| Coherent sub-step batch | PCS `status.updateProgress.currentlyUpdating[]`, on the active replica entry | PCS controller |

Status writes must succeed before a record can authorize the next disruptive operation.

Each record contains the target revision, replacement identities, configured duration, and an optional `readySince` timestamp. A standalone identity includes its Pod UID. A PCSG replica identity includes the PCSG UID, replica index, and expected member PodClique UIDs. A Coherent record also identifies the PCS UID, PCS replica index, and current sub-step through its PodGangMap UID and epoch. A same-name recreation must not inherit a prior identity's elapsed wait. Discard a record when its revision, replacement identities, batch membership, or duration changes, or when the associated update is canceled or superseded.

For a standalone Pod, the current `Ready=True` condition's `LastTransitionTime` provides the start of continuous readiness for that Pod UID. The historical first Ready time is not needed. For a PCSG replica, its owning rollout controller records `readySince` from its clock when it observes all expected members meeting their thresholds. A Coherent batch uses the PCS controller's observation that all units meet their criteria. A later observation starts the wait conservatively; a component's aggregate Ready count alone is not evidence of earlier continuous readiness.

On every reconcile, including after an operator restart, validate the record against the current objects and readiness evidence. Reuse a timestamp only when continuity can be established. For example, each PCSG member having at least `MinAvailable` currently Ready Pods whose Ready transitions predate the stored timestamp establishes continuous readiness from that timestamp. A stored timestamp alone does not establish continuity during operator downtime. If the evidence is missing or does not establish continuity, clear the timestamp and start again from the current all-ready observation. If the criteria are not met, leave the timestamp unset.

For a Coherent batch, every unit must support the shared timestamp before it can be reused. Requeue at expiry and recheck identities, readiness, and the existing rollout checks before advancing. A lost readiness interval must not be hidden by an operator restart or missed intermediate reconciles.

### Rollout progression

**RollingRecreate.** A new-revision replacement that meets the readiness criteria still counts as unavailable for its component's disruption budget until its window elapses. It then replenishes that component's budget, subject to the existing checks. Other components' windows do not delay this replenishment. The last replacement must pass its window before the component is marked updated.

**Coherent.** The first replacement batch can start under the existing rules. If the current batch includes any nonzero window, all its replacement units must meet their readiness criteria before the shared interval starts. Units with a zero window contribute no additional duration but still participate in the batch's readiness check. Grove waits for the maximum component window in that batch, then rechecks the batch and the existing scheduling and availability budgets before the next disruptive sub-step. When every window is zero, the existing progression rules apply without the added check.

For example, a sub-step replaces one Prefill unit and one Decode unit. Prefill meets its readiness criteria at second 20 with a `30s` window, and Decode at second 35 with a `10s` window. The batch interval starts at second 35. If both stay ready and the existing checks pass, Grove can advance at second 65. A readiness loss before advancement resets the shared interval.

The final batch must also pass this check before Grove marks the current PCS replica updated and selects the next PCS replica. Component update completion must not let the PCS controller skip that final wait.

Once a batch has passed the check and Grove has advanced, a later readiness loss in that batch does not reopen its stabilization window. Its current health still participates in the existing scheduling and availability-budget checks. If replacement A from an earlier batch loses readiness while B in the current batch stabilizes, Grove can advance after B's batch passes its window and the existing checks permit it. A does not need another stabilization window. A completed rollout is not reopened by later readiness changes.

### Interaction with progressDeadline

Stabilization waits count toward the existing component `rollingUpdate.progressDeadline`. Waiting does not refresh `LastProgressedAt`; the existing observable-progress rules continue to apply. A deadline breach reports `UpdateInProgress=Unknown` with reason `ProgressDeadlineExceeded`. It does not cancel the rollout or bypass stabilization.

For example, a `10s` progress deadline can be exceeded during an intentional `30s` stabilization wait if no other observable progress occurs. Users should allow for startup, readiness, and stabilization when choosing a deadline. Monitoring must show when stabilization is holding progress so that the deadline condition can be interpreted alongside the active wait. An unset progress deadline continues to disable deadline-breach reporting.

### Monitoring

Expose the active replacement or Coherent batch, its `readySince`, configured wait, and blocking units in rollout status. Report the remaining wait and readiness resets through status or events. Distinguish stabilization from scheduling failures and exhausted availability budgets, including when a progress deadline is exceeded during the wait.

### Test Plan

Cover omitted and zero windows, negative-duration validation, and the existing OnDelete and PCSG-member configuration constraints.

For RollingRecreate, verify that a ready replacement replenishes only its own component's budget after its window elapses, and that the last replacement delays update completion. For Coherent, cover different Ready times and component windows, the shared start time, whole-batch reset, and zero-window units in a mixed batch. Verify that the final batch delays completion of the current PCS replica and selection of the next replica. All-zero windows must preserve existing behavior.

Cover an earlier batch losing and regaining readiness while the current batch stabilizes. The earlier batch must not acquire a new window, while its health still affects the existing availability checks. Verify that scheduling-configuration changes use PCS replica recreation without applying stabilization, including under OnDelete.

For both strategies, cover replacement identity changes, supersession, cancellation, and controller restart with and without valid timing evidence. Include readiness loss and recovery during operator downtime so that a persisted timestamp cannot hide an interrupted interval. For PCSG replicas, cover member recreation, a member with more desired Pods than `MinAvailable`, threshold loss, and surplus-Pod changes that leave the threshold satisfied.

Cover deadlines shorter and longer than the window, an unset deadline, and persistent readiness flapping. Verify that waiting alone does not refresh progress, that the deadline condition remains informational, and that stabilization is never bypassed on a deadline breach.

Validate with continuous Dynamo traffic during aggregated and 2P3D Coherent rollouts. Measure errors and rollout duration with the setting disabled and enabled. A 1P1D case should document the unavoidable capacity gap without surge.

### Graduation Criteria

Initially opt-in, with controller tests and end-to-end evidence that the window reduces the reported rollout gap. Broader adoption depends on operational feedback; no nonzero default is proposed.

## Alternatives

Delaying Pod readiness can also delay discovery and frontend initialization. Using OnDelete moves batch orchestration and recovery into the consumer. A full application acknowledgement protocol provides stronger evidence but requires substantially more coordination.

The externally coordinated lifecycle hold discussed in [#858](https://github.com/ai-dynamo/grove/issues/858) covers a broader set of lifecycle actions. This proposal only adds a bounded rollout policy and complements the application-level admission discussion in [Dynamo #17083](https://github.com/ai-dynamo/dynamo/issues/17083).
