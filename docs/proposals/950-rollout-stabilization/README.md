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
    - [Rollout tracking API](#rollout-tracking-api)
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

Add an optional per-component `minReadyDuration` before Grove advances a rolling update. RollingRecreate waits for each replacement unit, while Coherent waits for the current sub-step's replacement batch to remain ready before permitting the next disruptive step. The default is zero, preserving existing behavior.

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

Readiness loss resets an active interval even if frontend initialization remains intact. Persistent readiness flapping can therefore stall a rollout indefinitely. Use `minReadyDuration` to control when Grove may advance and `progressDeadline` to report a lack of observable progress. Kubernetes Deployment pairs `minReadySeconds` with [`progressDeadlineSeconds`](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#progress-deadline-seconds) for similar purposes. Grove reports the blocking replacement and keeps enforcing the readiness interval after a deadline breach.

The policy requires sufficient remaining capacity. A 1P1D deployment without spare capacity can still experience downtime. The window does not restore capacity already removed within the current batch or change the configured disruption budget.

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

	// MinReadyDuration is how long replacement readiness must remain continuously
	// satisfied before the rollout may advance or complete. Nil and zero disable the wait.
	// +optional
	MinReadyDuration *metav1.Duration `json:"minReadyDuration,omitempty"`
}
```

Set `spec.template.cliques[].rollingUpdate.minReadyDuration` for a standalone PodClique. Each replacement Pod has its own interval. Set `spec.template.podCliqueScalingGroupConfigs[].rollingUpdate.minReadyDuration` for a PodCliqueScalingGroup (PCSG). Each replacement PCSG replica has its own interval in RollingRecreate.

Each component defaults independently to zero. A Coherent batch uses one interval that starts once all its replacement units meet their readiness criteria. Its duration is the maximum `minReadyDuration` among the participating components. Coherent adds no wait for an all-zero batch. Previously completed batches do not repeat the interval.

#### Validation

- Reject negative durations. An omitted value and `0s` both disable the wait for that component.
- Reject per-component `rollingUpdate` blocks under OnDelete, as today.
- If a PCSG configuration references a PodClique template in `cliqueNames`, reject any `rollingUpdate` block on that template, as today. Configure `rollingUpdate`, including `minReadyDuration`, on the corresponding `spec.template.podCliqueScalingGroupConfigs[]` entry. Its duration applies to the PCSG replica as a whole.

#### Rollout tracking API

The declarations show the fields relevant to this proposal. Unrelated existing fields are omitted. The controller owns all new tracking fields.

**RollingRecreate**

Standalone RollingRecreate reuses the existing Pod UID, target template hash, and Pod `Ready` condition. It adds no PodClique status field. The PCSG controller writes one entry for each tracked PCSG replica and reuses the enclosing PCSG UID and the existing `podCliqueSetGenerationHash`.

```go
type PodCliqueScalingGroupStatus struct {
	// Other existing fields omitted.

	// UpdateProgress describes the ongoing update.
	// +optional
	UpdateProgress *PodCliqueScalingGroupUpdateProgress `json:"updateProgress,omitempty"`
}

type PodCliqueScalingGroupUpdateProgress struct {
	// Other existing fields omitted.

	// PodCliqueSetGenerationHash identifies the target revision for the update.
	// +required
	PodCliqueSetGenerationHash string `json:"podCliqueSetGenerationHash"`

	// ReplicaStabilization tracks the readiness interval for each replacement replica.
	// +optional
	// +listType=map
	// +listMapKey=replicaIndex
	ReplicaStabilization []PCSGReplicaStabilization `json:"replicaStabilization,omitempty"`
}

// PCSGReplicaStabilization tracks the readiness interval for one PCSG replica.
type PCSGReplicaStabilization struct {
	// ReplicaIndex identifies the replica within the enclosing PCSG.
	// +required
	ReplicaIndex int32 `json:"replicaIndex"`

	// Members identifies the expected member PodCliques by name and observed UID.
	// +required
	// +listType=map
	// +listMapKey=name
	Members []PodCliqueMemberIdentity `json:"members"`

	// MinReadyDuration is the effective readiness duration for this replica.
	// +required
	MinReadyDuration metav1.Duration `json:"minReadyDuration"`

	// ReadySince is when the PCSG controller first observed all member readiness
	// thresholds satisfied for the current interval. It is unset while continuity is unverified.
	// +optional
	ReadySince *metav1.Time `json:"readySince,omitempty"`
}

// PodCliqueMemberIdentity identifies an expected member PodClique.
type PodCliqueMemberIdentity struct {
	// Name is the name of the expected member PodClique.
	// +required
	Name string `json:"name"`

	// UID is the UID of the observed member PodClique.
	// +required
	UID types.UID `json:"uid"`
}
```

**Coherent committed batch**

The PCS controller commits the batch on the PodGangMap for the active PCS replica.

```go
type PodGangMapSpec struct {
	// PodCliqueSetReplicaIndex identifies the PCS replica that owns this map.
	// +required
	PodCliqueSetReplicaIndex int32 `json:"podCliqueSetReplicaIndex"`

	// Entries is the ordered list of desired PodGang entries for this PCS replica.
	// +required
	// +listType=map
	// +listMapKey=epoch
	Entries []PodGangEntry `json:"entries"`

	// CoherentReplacementBatch identifies the committed sub-step and its replacement slots.
	// +optional
	CoherentReplacementBatch *CoherentReplacementBatch `json:"coherentReplacementBatch,omitempty"`
}

// CoherentReplacementBatch describes the replacement capacity committed in one sub-step.
type CoherentReplacementBatch struct {
	// ID identifies the committed sub-step within the PodGangMap. Each sub-step
	// gets a new ID, including when it reuses an anchor epoch.
	// +required
	ID string `json:"id"`

	// PodCliqueSetGenerationHash is the target PCS generation hash.
	// +required
	PodCliqueSetGenerationHash string `json:"podCliqueSetGenerationHash"`

	// StandalonePods lists the standalone Pod slots moved to the target revision by this sub-step.
	// +optional
	// +listType=atomic
	StandalonePods []CoherentStandalonePodSlot `json:"standalonePods,omitempty"`

	// PCSGReplicas lists the PCSG replica slots moved to the target revision by this sub-step.
	// +optional
	// +listType=atomic
	PCSGReplicas []CoherentPCSGReplicaSlot `json:"pcsgReplicas,omitempty"`
}

// CoherentStandalonePodSlot identifies a standalone replacement Pod slot.
type CoherentStandalonePodSlot struct {
	// PodCliqueName is the name of the standalone PodClique.
	// +required
	PodCliqueName string `json:"podCliqueName"`

	// Epoch identifies the PodGangMap entry for the target PodGang.
	// +required
	Epoch string `json:"epoch"`

	// PodIndex is the index reserved across all PodGangs for this PodClique.
	// +required
	PodIndex int32 `json:"podIndex"`
}

// CoherentPCSGReplicaSlot identifies a replacement PCSG replica slot.
type CoherentPCSGReplicaSlot struct {
	// ScalingGroupName is the name of the PCSG configuration.
	// +required
	ScalingGroupName string `json:"scalingGroupName"`

	// Epoch identifies the PodGangMap entry for the target PodGang.
	// +required
	Epoch string `json:"epoch"`

	// ReplicaIndex identifies the replica within the PCSG.
	// +required
	ReplicaIndex int32 `json:"replicaIndex"`
}
```

**Coherent batch status**

The PCS controller writes the observed identities and the shared interval on the active PCS replica's progress entry. The entry reuses the enclosing PCS UID and the existing replica index.

```go
type PodCliqueSetStatus struct {
	// Other existing fields omitted.

	// UpdateProgress describes the ongoing update.
	// +optional
	UpdateProgress *PodCliqueSetUpdateProgress `json:"updateProgress,omitempty"`
}

type PodCliqueSetUpdateProgress struct {
	// Other existing fields omitted.

	// CurrentlyUpdating lists the PCS replicas currently being updated.
	// +optional
	CurrentlyUpdating []PodCliqueSetReplicaUpdateProgress `json:"currentlyUpdating,omitempty"`
}

type PodCliqueSetReplicaUpdateProgress struct {
	// Other existing fields omitted.

	// ReplicaIndex identifies the PCS replica being updated.
	// +required
	ReplicaIndex int32 `json:"replicaIndex"`

	// BatchStabilization tracks the active Coherent batch for this replica.
	// +optional
	BatchStabilization *CoherentBatchStabilization `json:"batchStabilization,omitempty"`
}

// CoherentBatchStabilization tracks the shared readiness interval for one committed batch.
type CoherentBatchStabilization struct {
	// ID matches the committed sub-step ID in PodGangMap.spec.coherentReplacementBatch.
	// +required
	ID string `json:"id"`

	// PodGangMapUID is the UID of the PodGangMap that holds the committed sub-step.
	// +required
	PodGangMapUID types.UID `json:"podGangMapUID"`

	// PodCliqueSetGenerationHash is the target revision of the committed sub-step.
	// +required
	PodCliqueSetGenerationHash string `json:"podCliqueSetGenerationHash"`

	// StandalonePods lists the observed Pod identities for committed standalone slots.
	// +optional
	// +listType=atomic
	StandalonePods []CoherentStandalonePodIdentity `json:"standalonePods,omitempty"`

	// PCSGReplicas lists the observed PCSG and member PodClique identities for committed PCSG slots.
	// +optional
	// +listType=atomic
	PCSGReplicas []CoherentPCSGReplicaIdentity `json:"pcsgReplicas,omitempty"`

	// MinReadyDuration is the longest effective duration among the components in this batch.
	// +required
	MinReadyDuration metav1.Duration `json:"minReadyDuration"`

	// ReadySince is when the PCS controller first observed every replacement in
	// the current batch meeting its readiness criteria for this interval.
	// It is unset while continuity is unverified.
	// +optional
	ReadySince *metav1.Time `json:"readySince,omitempty"`
}

// CoherentStandalonePodIdentity binds a committed slot to its observed Pod.
type CoherentStandalonePodIdentity struct {
	// Slot is the committed standalone Pod slot.
	// +required
	Slot CoherentStandalonePodSlot `json:"slot"`

	// PodUID is the UID of the Pod currently occupying the slot.
	// +required
	PodUID types.UID `json:"podUID"`
}

// CoherentPCSGReplicaIdentity binds a committed replica slot to its observed objects.
type CoherentPCSGReplicaIdentity struct {
	// Slot is the committed PCSG replica slot.
	// +required
	Slot CoherentPCSGReplicaSlot `json:"slot"`

	// PCSGUID is the UID of the observed PodCliqueScalingGroup.
	// +required
	PCSGUID types.UID `json:"pcsgUID"`

	// Members identifies the expected member PodCliques by name and observed UID.
	// +required
	// +listType=map
	// +listMapKey=name
	Members []PodCliqueMemberIdentity `json:"members"`
}
```

The PCS controller replaces each Coherent slot or identity list as a whole. An omitted list represents an empty set. Within a list, each standalone slot is unique by `(podCliqueName, epoch, podIndex)` and each PCSG replica slot by `(scalingGroupName, epoch, replicaIndex)`. Compare membership by these keys, independently of order. The `members` lists are keyed by PodClique name. A new UID for an expected name is an identity change. Missing identities for committed slots cannot establish readiness.

### Scope

The interval applies only to Pod-template rolling updates under RollingRecreate and Coherent. It does not apply to PCS replica recreation for scheduling-configuration changes ([#1017](https://github.com/ai-dynamo/grove/pull/1017)).

### Readiness and timing

A standalone replacement Pod must be at the target revision, non-terminating, and `Ready=True`. A PCSG replica is ready when every expected member PodClique has at least its own `MinAvailable` qualifying Pods. Pods in a Coherent batch must also belong to the committed slot's PodGang. A change to a surplus Pod leaves the interval intact if the remaining Pods still establish continuous readiness for the threshold.

For RollingRecreate, a standalone Pod uses its current `Ready=True` condition's `LastTransitionTime` for that Pod UID. A recreated Pod uses its own condition. A PCSG replica starts at the first controller observation that all expected members meet their thresholds. Coherent starts at the first PCS controller observation that all committed replacement units meet their criteria. It applies this one start time to the entire batch.

### Stabilization tracking and recovery

**Commit the Coherent batch.** Write `spec.coherentReplacementBatch` together with the corresponding PodGangMap entries in one write. On reconcile, match the marker to the active PCS replica and target generation before using it. A status entry from a prior sub-step cannot authorize advancement of a newly committed one. Keep the last marker until the rollout records the PCS replica as updated, so retries must still check the last batch.

**Reserve and reuse standalone Pod indices.** When planning a sub-step, assign a distinct index within each PodClique to each standalone slot that the sub-step moves to the target revision. Select indices that are free across all PodGangs for that PodClique. Commit the reservations in `spec.coherentReplacementBatch` with the PodGangMap entries. The PodClique controller allocates indices across all PodGangs for that PodClique. It uses the existing Pod index label and assigns reserved indices to the matching slots first. Other create tasks skip reserved indices even while their slots are empty. Check reservations against the current committed batch before issuing creates. An occupied index or an in-flight create blocks another create for that slot. On retry or restart, reconcile occupied indices and outstanding creates against the committed reservations before creating a missing Pod.

If a Pod in an active slot is deleted, recreate it in the same target PodGang with the same reserved index once the existing deletion checks permit replacement. The new Pod UID replaces the old UID in batch status and resets the shared `readySince`. If a slot cannot be filled, keep the batch waiting and report the blocked slot. Release the reservation when the batch is superseded, the PCS replica finishes updating, or that update is abandoned. A Pod that still exists continues to occupy its index under normal allocation rules.

**Reset or remove the state.** If the same replacements lose readiness, clear only `readySince`. If readiness later returns, start a new interval. Replace an entry with an unset `readySince` when its effective duration or tracked identity changes. For RollingRecreate PCSGs, this means a changed member PodClique UID at the same replica index. Recreating the PCSG itself creates a new status object. For Coherent, a changed active batch ID, PodGangMap UID, slot set, standalone Pod UID, PCSG UID, or expected member PodClique UID invalidates the entire batch interval. Pods inside a PCSG supply threshold evidence and are not themselves batch slots. Remove the stored state when the corresponding replica leaves the active rollout, the strategy no longer uses the interval, the resource enters deletion, or a newer target generation replaces that update. A duration of zero removes the wait state for that unit or, in Coherent, for an all-zero batch.

**Check continuity on every reconcile, including restart.** The writing controller must verify the target hashes, the active identities, and current Pod conditions before reusing a stored `readySince`. For a standalone Pod in a Coherent batch, require the recorded UID and an uninterrupted `Ready=True` transition at or before that timestamp. For each expected member PodClique of a PCSG replica, require at least its current `MinAvailable` live, target-revision Pods that are Ready and whose current Ready transitions occurred at or before the saved timestamp. This proves that the threshold held throughout the interval even if surplus Pods changed. If the threshold is currently satisfied but the current Pods cannot establish continuity, start again at the fresh observation. Leave the timestamp unset while the criteria are unsatisfied. A Coherent batch reuses its shared timestamp only if every unit supports that same timestamp.

For example, a PCSG member has `MinAvailable: 2`. A and B are Ready at second 0, and the controller records `readySince` then. While the controller is down, C becomes Ready at second 5 and A becomes NotReady at second 6. The member had at least two Ready Pods throughout, but after restart only B and C are Ready, and C's current Ready interval does not extend back to second 0. The controller starts a new interval when it next observes all member thresholds satisfied. The same evidence gap resets the shared interval if the replica belongs to an active Coherent batch.

Persist a new aggregate `readySince` before it can authorize a disruptive operation or update completion. Requeue for expiry and recheck the committed batch, replacement identities, readiness, and the existing progression checks before proceeding.

### Rollout progression

**RollingRecreate.** A new-revision replacement that meets the readiness criteria still counts as unavailable for its component's disruption budget until its window elapses. It then replenishes that component's budget, subject to the existing checks. Other components' windows do not delay this replenishment. The last replacement must pass its window before the component is marked updated.

**Coherent.** The first replacement batch can start under the existing rules. If the current batch includes any nonzero window, all its replacement units must meet their readiness criteria before the shared interval starts. Units with a zero window contribute no additional duration but still participate in the batch's readiness check. Grove waits for the maximum component window in that batch, then rechecks the batch and the existing scheduling and availability budgets before the next disruptive sub-step. When every window is zero, the existing progression rules apply without the added check.

For example, a sub-step replaces one Prefill unit and one Decode unit. Prefill meets its readiness criteria at second 20 with a `30s` window, and Decode at second 35 with a `10s` window. The batch interval starts at second 35. If both stay ready and the existing checks pass, Grove can advance at second 65. A readiness loss before advancement resets the shared interval.

The final batch must also pass this check before Grove marks the current PCS replica updated and selects the next PCS replica. Component update completion must not let the PCS controller skip that final wait.

Once a batch has passed the check and Grove has advanced, a later readiness loss in that batch does not reopen its stabilization window. Its current health still participates in the existing scheduling and availability-budget checks. If replacement A from an earlier batch loses readiness while B in the current batch stabilizes, Grove can advance after B's batch passes its window and the existing checks permit it. A does not need another stabilization window. A completed rollout is not reopened by later readiness changes.

### Interaction with progressDeadline

Stabilization waits count toward the existing component `rollingUpdate.progressDeadline`. Waiting does not refresh `LastProgressedAt`. The existing observable-progress rules continue to apply. A deadline breach reports `UpdateInProgress=Unknown` with reason `ProgressDeadlineExceeded`. It does not cancel the rollout or bypass stabilization.

For example, a `10s` progress deadline can be exceeded during an intentional `30s` stabilization wait if no other observable progress occurs. Users should allow for startup, readiness, and stabilization when choosing a deadline. Monitoring must show when stabilization is holding progress so that the deadline condition can be interpreted alongside the active wait. An unset progress deadline continues to disable deadline-breach reporting.

### Monitoring

Use the PCSG and PCS status fields above to expose each tracked interval. Use rollout events to report the blocking units, remaining wait, and readiness resets, including for standalone RollingRecreate. Distinguish stabilization from scheduling failures and exhausted availability budgets, including when a progress deadline is exceeded during the wait.

### Test Plan

Cover omitted and zero windows, negative-duration validation, and the existing OnDelete and PCSG-member configuration constraints.

For RollingRecreate, verify that a ready replacement replenishes only its own component's budget after its window elapses, and that the last replacement delays update completion. For Coherent, cover different Ready times and component windows, the shared start time, whole-batch reset, and zero-window units in a mixed batch. Verify that the final batch delays completion of the current PCS replica and selection of the next replica. All-zero windows must preserve existing behavior.

Cover an earlier batch losing and regaining readiness while the current batch stabilizes. The earlier batch must not acquire a new window, while its health still affects the existing availability checks. Verify that scheduling-configuration changes use PCS replica recreation without applying stabilization, including under OnDelete.

For both strategies, cover replacement identity changes, supersession, leaving the active update, and controller restart with and without valid timing evidence. For Coherent, also cover successive sub-steps sharing an anchor epoch, reserved indices when multiple PodGangs need Pods in the same PodClique, and a restart after committing the new PodGangMap marker but before updating PCS status. Verify that recreating a Pod in an active slot keeps the reserved index and resets the interval on the new UID. Include readiness loss and recovery during operator downtime so that a persisted timestamp cannot hide an interrupted interval. For PCSG replicas, cover member recreation, a member with more desired Pods than `MinAvailable`, threshold loss, and surplus-Pod changes that leave enough continuously Ready Pods to preserve the interval. Separately, verify that Ready Pod turnover during downtime can leave the threshold satisfied while making the previous interval unverifiable.

Cover deadlines shorter and longer than the window, an unset deadline, and persistent readiness flapping. Verify that waiting alone does not refresh progress, that the deadline condition remains informational, and that stabilization is never bypassed on a deadline breach.

Validate with continuous Dynamo traffic during aggregated and 2P3D Coherent rollouts. Measure errors and rollout duration with the setting disabled and enabled. A 1P1D case should document the unavoidable capacity gap without surge.

### Graduation Criteria

Initially opt-in, with controller tests and end-to-end evidence that the window reduces the reported rollout gap. Broader adoption depends on operational feedback; no nonzero default is proposed.

## Alternatives

Delaying Pod readiness can also delay discovery and frontend initialization. Using OnDelete moves batch orchestration and recovery into the consumer. A full application acknowledgement protocol provides stronger evidence but requires substantially more coordination.

The externally coordinated lifecycle hold discussed in [#858](https://github.com/ai-dynamo/grove/issues/858) covers a broader set of lifecycle actions. This proposal only adds a bounded rollout policy and complements the application-level admission discussion in [Dynamo #17083](https://github.com/ai-dynamo/dynamo/issues/17083).
