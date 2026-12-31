# GREP-0877: Terminal States, Termination and Restart Policies

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Abbreviations](#abbreviations)
- [Proposal](#proposal)
  - [Resources, replicas and children](#resources-replicas-and-children)
  - [Terminal states and conditions](#terminal-states-and-conditions)
  - [Restarts and completion](#restarts-and-completion)
  - [Disaggregating MinAvailable](#disaggregating-minavailable)
  - [Long-running and completion-aware resources](#long-running-and-completion-aware-resources)
  - [User Stories](#user-stories)
    - [Story 1: Tolerate pod loss without re-gang-scheduling](#story-1-tolerate-pod-loss-without-re-gang-scheduling)
    - [Story 2: Distributed batch inference](#story-2-distributed-batch-inference)
    - [Story 3: Leader-driven completion](#story-3-leader-driven-completion)
    - [Story 4: Keeping a failed replica for inspection](#story-4-keeping-a-failed-replica-for-inspection)
    - [Story 5: Model warm-up before serving](#story-5-model-warm-up-before-serving)
    - [Story 6: External controller condition triggers immediate group recovery](#story-6-external-controller-condition-triggers-immediate-group-recovery)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [Termination and restart rules](#termination-and-restart-rules)
  - [API changes](#api-changes)
  - [Status changes](#status-changes)
  - [Per-replica state](#per-replica-state)
  - [Pod deletion attribution](#pod-deletion-attribution)
  - [Semantics clarified by this GREP](#semantics-clarified-by-this-grep)
  - [Defaults](#defaults)
  - [Validation](#validation)
  - [Replica state machine](#replica-state-machine)
  - [Resource state machine](#resource-state-machine)
  - [Propagation and evaluation](#propagation-and-evaluation)
  - [Long-running lifecycle](#long-running-lifecycle)
  - [Completion-aware lifecycle](#completion-aware-lifecycle)
  - [Mixed-mode resources](#mixed-mode-resources)
  - [Interaction with existing features](#interaction-with-existing-features)
  - [Migration from legacy fields](#migration-from-legacy-fields)
  - [Update policy defaults](#update-policy-defaults)
  - [Open Questions](#open-questions)
  - [Monitoring](#monitoring)
  - [Dependencies](#dependencies)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
  - [Implementation Plan](#implementation-plan)
    - [Phase 1: MinAvailable disaggregation and the <code>v1beta2</code> API (<em>Approved for implementation</em>)](#phase-1-minavailable-disaggregation-and-the-v1beta2-api-approved-for-implementation)
    - [Phase 2: Terminal states and restart policies (<em>Currently under review -- may undergo changes</em>)](#phase-2-terminal-states-and-restart-policies-currently-under-review----may-undergo-changes)
- [Alternatives](#alternatives)
- [Appendix](#appendix)
<!-- /toc -->

## Summary

Grove today treats every workload as long-running: pods are always restarted, a Grove resource never "finishes", and the only failure response is a hard-coded gang termination of a whole PodCliqueSet replica after a breach of `MinAvailable`. This GREP gives every Grove resource (PodCliqueSet, PodCliqueScalingGroup and PodClique) and every replica of those resources two well-defined terminal states, **Succeeded** and **Failed**, together with declarative policies that decide when a resource or replica reaches them and whether Grove restarts it afterwards. It also splits the overloaded `MinAvailable` field into three purpose-specific knobs — one for gang scheduling, one for rolling updates and one for availability — so that each can be tuned independently. The result is a single API that handles both long-running inference services and completion-aware workloads (batch inference, evaluation, data preparation) with explicit, observable lifecycle semantics.

## Motivation

`MinAvailable` currently carries three unrelated responsibilities:

- it sets the gang-scheduling minimum (`PodGroup.minReplicas` and the Anchor/Tail split of the PodGangMap);
- it sets the size of the Minimum Viable Unit in a Coherent update;
- it is the threshold for the `MinAvailableBreached` condition that drives gang termination.

Because a single field is shared across all three roles, users cannot, for example, gang-schedule a full 8-pod tensor-parallel group while tolerating the loss of one pod at runtime, or roll updates in larger units than the availability floor.

Termination and restart behaviour is likewise implicit and fixed:

- **Pods have no completion lifecycle.** Today's defaulting webhook sets an empty `podSpec.restartPolicy` to `Always`, while the validating webhook only emits a warning when a user sets another value; controllers assume every pod is long-running and do not drive completion-aware workflows.
- **Gang termination is hard-wired.** A breached PodClique or PodCliqueScalingGroup (PCSG) recycles a PCSG replica or the whole PodCliqueSet (PCS) replica after a single global `terminationDelay` (default 4h). There is no way to opt out, cap the number of restarts, or choose which component failures matter.
- **No Grove resource reports a terminal state.** The legacy `v1alpha1` `PodGangFailed` and `PodGangSucceeded` phases were never driven and were removed unused in `v1beta1`. Tools built on Grove (for example Dynamo, Kueue or a CI system) cannot tell whether a workload finished, failed permanently, or is still being retried.

Kubernetes defines these semantics for containers (exit code), pods (`restartPolicy`) and Jobs (`successPolicy`, `podFailurePolicy`, `backoffLimit`), but none of them compose across Grove's three-level hierarchy of PCS → PCSG → PodClique → Pod.

### Goals

- Define two logical terminal states, `Succeeded` and `Failed`, for every Grove resource and every replica of a Grove resource, and surface them as status conditions.
- Define a uniform termination policy on PCS, PCSG and PodClique with two scopes:
  - **Resource scope:** an availability policy (`MinAvailableBreached` plus a breach tolerance) for long-running resources, or a completion policy (`MinSucceededAchieved`, evaluated over an `OR`-ed list of `completion.success` rules with optional replica-index `target`, `minSucceeded`, and `requiredIndexes`) for completion-aware resources.
  - **Replica scope:** decoupled `replica.success` and `replica.failure` rule lists (`OR`-ed across rules, with `All`/`Any` `operator` over all children or a declared `target` subset of children), applicable on both long-running and completion-aware PCS and PCSG resources.
  - **Pod condition failure rules (`podFailurePolicy`):** ordered `onPodConditions` rules on both long-running and completion-aware `PodClique`s that let external controllers (such as Snapshot or a Dynamo health watcher) trigger immediate replica-scope or resource-scope failure, completion, or count-exempt restart even while a pod remains `Pending` or `Running`.
- Define resource-scope and replica-scope restart policies (`Always` or `Limit`, separately for success and failure) that apply only once the resource or replica is terminal, and a `Completed` signal that stops all restarts below a resource or replica whose restart limit is exhausted.
- Split `MinAvailable` into `init.minReplicas` (gang scheduling), `rollingUpdate.minReplicas` (minimum update unit) and `termination.resource.availability.minReplicas` (availability floor).
- Support completion-aware workloads and allow all valid Kubernetes `podSpec.restartPolicy` values (`Always`, `Never`, `OnFailure`) on both long-running and completion-aware `PodClique`s, with resource mode determined solely by `termination.resource.completion != nil`.
- Let one PodCliqueSet mix long-running and completion-aware resources, for example a model warm-up PodClique inside a long-running inference service.
- Introduce the new fields in a `grove.io/v1beta2` API (building on the already-shipped `grove.io/v1beta1` API), and preserve today's behaviour for existing `v1alpha1` and `v1beta1` PodCliqueSets through conversion from the legacy fields.
- Keep completed replicas and resources inspectable (indefinitely by default when `ttlAfterFinished` is omitted, or for an explicitly configured `ttlAfterFinished`), and when `ttlAfterFinished` is set free their capacity without leaving permanently `Terminating` objects behind.
- Keep resource status size independent of the number of replicas by storing per-replica runtime state in sharded RuntimeInfoShard resources.

### Non-Goals

- **Startup deadlines.** Detecting workloads that never become ready is out of scope. Breach evaluation starts only after a PodClique has first been scheduled, or a PCSG or PCS has first been available (rule 3a.ii), and a startup timeout can be proposed separately.
- **Container-level restart policies or retry back-off inside a pod.** Kubernetes already handles these through the kubelet.
- **Container-targeted PodClique replica rules.** A PodClique replica's terminal state follows its pod's phase (rule 5b); see [Alternatives](#alternatives).
- **Suspend/resume, queueing and admission semantics.** These belong to the Kueue integration (GREP-704).
- **Scaling of completion-aware resources.** Completion-aware resources reject `autoScalingConfig`/`scaleConfig` and treat `spec.replicas` as immutable (rejecting both template edits and `/scale`) in this GREP.
- **Deleting a completed resource itself.** When set, `ttlAfterFinished` deletes a completed resource's children and managed objects (`PodGang`s, `PodGangMap`s, `HPA`s, `ResourceClaim`s) but keeps the resource object, so its terminal status stays observable. Deleting the PCS after completion (or deleting retained children when `ttlAfterFinished` is omitted) is left to the user or to a higher-level controller.

## Abbreviations

| Abbreviation | Meaning |
|---|---|
| PCS | PodCliqueSet |
| PCSG | PodCliqueScalingGroup |
| PCLQ | PodClique |
| LR | Long-running (no completion policy) |
| CA | Completion-aware (a completion policy is set) |
| MVU | Minimum Viable (update) Unit, as defined in GREP-393 |

## Proposal

The behaviour proposed here is defined by a numbered set of [termination and restart rules](#termination-and-restart-rules) in Design Details. References such as "rule 4c.iii" point to those rules.

### Resources, replicas and children

Every Grove resource is made up of one or more replicas, and every replica is made up of children (rules 2c–2e, 5a, 6a and 7a):

| Resource | A replica is | Children of a replica | Parent resource / parent replica |
|---|---|---|---|
| PCS | One complete copy of the workload | Its standalone PCLQs and its PCSGs | — |
| PCSG | One group of member PCLQs | Those PCLQs | The PCS / the PCS replica |
| PCLQ (standalone) | One pod | The pod's containers | The PCS / the PCS replica |
| PCLQ (PCSG member) | One pod | The pod's containers | The PCSG / the PCSG replica |

The **ancestors** of a resource or replica are every resource and replica on the path from it to the PCS. For example, the ancestors of a pod of a PCSG member PCLQ are that PCLQ, its PCSG replica, the PCSG, its PCS replica and the PCS.

Two kinds of state are tracked at every level:

- **Replica state** is derived from the completed terminal states of the replica's children using decoupled `replica.success` and `replica.failure` rule lists (`OR`-ed across rules, each matching `All` or `Any` of its `target` children, or all children when `target` is nil). By default, a replica is `Succeeded` when all children have completed `Succeeded` (`[{operator: All}]`) and `Failed` when any child has completed `Failed` (`[{operator: Any}]`); if both a failure rule and a success rule are satisfied in the same reconcile, `Failed` takes precedence. Both lists apply to both LR and CA PCS and PCSG resources. A PCLQ replica's state follows its pod's phase, external deletion, and any matching `podFailurePolicy` rule (rule 5b).
- **Resource state** is derived from two conditions over its replicas — `MinAvailableBreached` (availability policy) and `MinSucceededAchieved` (completion policy) — plus, on a `PodClique`, any resource-scope `podFailurePolicy` rule matched by a pod (rule 5e).

A resource's own terminal state is what its parent replica sees as a child `Succeeded` or `Failed`.

### Terminal states and conditions

Grove defines exactly two terminal states, `Succeeded` and `Failed`. A resource reports them through two new conditions:

| Condition | `True` | `False` | `Unknown` |
|---|---|---|---|
| `Succeeded` | Terminal state `Succeeded` | Terminal state `Failed` | Not terminal |
| `Completed` | Terminal, and its restart limit is exhausted | Not terminal, restarting, or held by a completed ancestor | — |

`Succeeded` follows the Knative/Tekton convention for run-to-completion resources, where a single tri-state `Succeeded` condition is the terminal signal. Because a terminal resource may still be restarted, `Succeeded` alone does not say whether the outcome is final. `Completed` does: a client waits on `Completed=True` and then reads `Succeeded`. A long-running resource's `Succeeded` can only ever be `Unknown` or `False`.

A replica has no status field on its parent resource. Instead, per-replica restart counts, in-flight restart phases, and completed outcomes live in dedicated sharded RuntimeInfoShard resources (`PodCliqueSetRuntimeInfoShard`, `PodCliqueScalingGroupRuntimeInfoShard`, `PodCliqueRuntimeInfoShard`; see [Per-replica state](#per-replica-state)). While a completed replica's children remain alive (indefinitely when `ttlAfterFinished` is nil, or until `ttlAfterFinished` expires), Grove also sets the **Completed annotation** `grove.io/completed: "true"` on all its immediate children (rules 4c.ii, 5d.ii, 6d.ii and 7d.ii) so descendant controllers can suppress restarts in O(1) without reading parent shards: on the pod of a PCLQ replica, on the member PCLQs of a PCSG replica, and on the standalone PCLQs and PCSGs of a PCS replica.

Terminal states have two further properties:

- **Sticky.** A resource or replica never moves from one terminal state to the other (rule 2k). Once a replica is `Succeeded`, a later child failure is ignored. Only a restart leaves a terminal state, by starting a new incarnation.
- **Restarting ends the terminal state** (rule 2j). A restarted replica becomes non-terminal once its children have been recreated, and counts as available again once they are ready. A gang-restarted resource becomes non-terminal once all its replicas have been recreated.

### Restarts and completion

A restart policy is consulted only once a resource or replica is terminal (rule 2i). Whatever becomes terminal applies its own restart policy at once:

- **Replica restart.** A terminal replica restarts if its `onSuccess` or `onFailure` policy permits. Restarting immediately recreates its children (rule 4c.i). For a PCLQ replica, the pod is deleted and a new one created (rule 5d.i).
- **Resource restart (gang restart).** A terminal resource restarts if its policy permits. Restarting immediately recreates all its replicas (rule 3f.i).
- **Exhausted limit.** A terminal resource or replica whose restart limit is exhausted is **completed**. A resource gets `Completed=True`; a replica marks its children with the Completed annotation. By default (`ttlAfterFinished: nil`, matching Kubernetes `batch/v1.Job.spec.ttlSecondsAfterFinished`), automatic cleanup is disabled and Grove retains the children without restarting them until deleted externally or by an ancestor; when `ttlAfterFinished` is explicitly configured on the resource, Grove deletes the children once that duration elapses (rules 3f.ii and 4c.ii).
- **Completed ancestors stop restarts.** A terminal resource or replica does not restart if any ancestor has `Completed=True` or carries the Completed annotation (rules 3f.iii and 4c.iii). It is **held**: it stays terminal until an ancestor restart recreates it, an ancestor's `ttlAfterFinished` deletes it, or the workload is deleted.

`Completed` is the only signal that crosses levels. A failure escalates to the parent only once the child has completed, so whether a failure is handled low or high in the hierarchy is decided by the restart limits on the way up.

Restart defaults depend on the mode:

- An **LR** resource defaults both outcomes to `Always` at both scopes. Every failure is therefore handled where it occurs: a failed pod is recreated, and a PodClique that stays breached gang-restarts its own pods.
- A **CA** resource defaults both outcomes to `{policy: Limit, limit: 0}`. Every terminal state completes at once, so by default a failure escalates level by level until it reaches a scope that allows a retry.

Today's controllers instead recycle the PCSG replica when a member PodClique stays breached, and the PCS replica when a PCSG or standalone PodClique does. To keep that behaviour, a resource sets `resource.restart.onFailure: {policy: Limit}`, so that it completes and its parent replica restarts. Objects converted from `v1alpha1` or `v1beta1` get this setting (see [Migration from legacy fields](#migration-from-legacy-fields)). New `v1beta2` objects keep the `Always` defaults, and users configure the restart specs at each level for the escalation they want.

### Disaggregating MinAvailable

| New field | Purpose | Replaces |
|---|---|---|
| `init.minReplicas` | Minimum number of replicas gang-scheduled together on initial deployment and on every restart | `MinAvailable` as `PodGroup.minReplicas` and the Anchor/Tail split |
| `rollingUpdate.minReplicas` | Minimum number of replicas rolled together as one gang during a Coherent update. Added to the existing `RollingUpdateConfiguration`, so it exists only on standalone PodCliques and PCSGs | `MinAvailable` as the Coherent MVU size |
| `termination.resource.availability.minReplicas` | Minimum number of available replicas before `MinAvailableBreached` becomes true | `MinAvailable` as the breach threshold |

Defaults on PCSG and PCLQ:

- `init.minReplicas` defaults to `availability.minReplicas` when `availability` is set, to `spec.replicas` for a CA resource, and to `1` otherwise.
- `rollingUpdate.minReplicas` (standalone PCLQ and PCSG only, `Coherent` strategy only) defaults to `availability.minReplicas` when `availability` is set, and to `1` otherwise.
- `availability.minReplicas` defaults to `1`.

A PCS has no `init` or `rollingUpdate`, because every PCS replica is its own gang-scheduling and update unit; `updateStrategy` stays on `PodCliqueSetSpec` unchanged. On a PCS, `availability.minReplicas` defaults to `1` and may be set to any value in `[1, spec.replicas]`, matching PCSG and PCLQ.

### Long-running and completion-aware resources

The mode is a property of each resource, determined **solely** by whether `termination.resource.completion` is set — independent of Kubernetes `podSpec.restartPolicy`. A resource is **completion-aware (CA)** when `termination.resource.completion` is non-nil, and **long-running (LR)** when it is nil:

- An **LR** resource can only reach `Failed`, through a sustained availability breach or (on a `PodClique`) a resource-scope `podFailurePolicy` match. Its `MinSucceededAchieved` is permanently `Unknown`.
- A **CA** resource may not set an availability policy, so its `MinAvailableBreached` is permanently `False`. Its resource terminal state is driven by `MinSucceededAchieved` (`True` when enough replicas complete `Succeeded`, `False` when too many complete `Failed`) or (on a `PodClique`) a resource-scope `podFailurePolicy` match.
- **Orthogonal `podSpec.restartPolicy` (`Always`, `Never`, `OnFailure`):** Both LR and CA `PodClique`s may set `podSpec.restartPolicy` to any of `Always`, `Never`, or `OnFailure` (defaulting to `Always` on LR and `Never` on CA when omitted).
  - On an **LR `PodClique`**, setting `podSpec.restartPolicy: Never` prevents kubelet from restarting crashed containers in-place beside peers that retained their state (as needed for Dynamo GMS inter-pod failover and multinode checkpoint/restore): when a pod enters phase `Failed` or `Succeeded`, rules `5b.i`/`5b.ii` route it through `replica.restart` (recreating a fresh pod under the LR default `Always`, or holding the failed pod without restarting under `{policy: Limit, limit: 0}` so an external controller or `availability.breachTolerance` can replace the engine group).
  - On a **CA `PodClique`**, setting `podSpec.restartPolicy: Always` is permitted with a non-blocking admission warning: kubelet never transitions such a pod to phase `Succeeded`, so that `PodClique` cannot reach `MinSucceededAchieved=True` on its own (though it can still reach `MinSucceededAchieved=False` via external deletion or `podFailurePolicy`, and works cleanly as a persistent worker/helper clique inside a CA PCSG whose `replica.success` targets a sibling clique such as `leader`).

Modes mix in one direction only:

- **Every descendant of a CA resource is CA** (rule 3b.i). A CA resource only succeeds when its children complete, which an LR child never does.
- **An LR resource may contain both LR and CA children.** For example, a long-running PCS can hold a CA `warmup` PodClique that downloads and compiles a model before the serving cliques start. [Mixed-mode resources](#mixed-mode-resources) defines how a CA child affects its LR parent.

### User Stories

#### Story 1: Tolerate pod loss without re-gang-scheduling

As an operator of a multi-node disaggregated inference service, I want each prefill group to be gang-scheduled with all 8 workers (`init.minReplicas: 8`) but stay in service with 6 (`availability.minReplicas: 6`). Then a single node loss does not tear down a working tensor-parallel group.

#### Story 2: Distributed batch inference

As an ML engineer running offline batch inference, I want 10 model instances, each a group of one leader and four workers (a PCSG with 10 replicas), to:

- succeed once 8 instances complete successfully (`completion.success: [{minSucceeded: 80%}]`);
- retry a failed instance up to 3 times;
- give up as soon as more than 2 instances fail permanently.

Then my pipeline can wait on a single `Completed` condition and read `Succeeded`.

#### Story 3: Leader-driven completion

As a user running an MPI-style job in a PCSG, I want a replica to be `Succeeded` as soon as the leader PodClique succeeds, regardless of whether workers exit cleanly (`replica.success: [{target: [leader]}]`), while keeping the default failure behaviour (`replica.failure` omitted, so any `leader` or `worker` failure fails the replica fast and triggers a retry — or optionally `replica.failure: [{target: [leader]}]` if worker failures should be ignored). For a single multi-replica PodClique where rank 0 coordinates the group, I want the PodClique to complete based on pod index 0 (`completion.success: [{target: ["0"]}]`, or `completion.success: [{requiredIndexes: ["0"], minSucceeded: 1}]`).

#### Story 4: Keeping a failed replica for inspection

As a platform owner running a canary, I want a PCS replica that fails not to be recreated (`replica.restart.onFailure: {policy: Limit, limit: 0}`), and to stay in place for 4 hours (`ttlAfterFinished: 4h`) so I can inspect it, while the other replicas keep serving. Nothing inside the failed replica should restart during that window.

#### Story 5: Model warm-up before serving

As an operator of a long-running inference service, I want each PCS replica to run a `warmup` PodClique once that downloads weights and builds engine caches. Only after it succeeds should the `prefill` and `decode` cliques start (`startsAfter: [warmup]`). If the warm-up fails, the PCS replica should be recreated as it would be for any other failure. A completed warm-up must not count as lost capacity.

#### Story 6: External controller condition triggers immediate group recovery

As an operator running checkpoint/snapshot restore or multi-node tensor-parallel inference in an LR PCSG (`restartPolicy: Always`), a failed restore or a leader-only container restart ([ai-dynamo/dynamo#16216](https://github.com/ai-dynamo/dynamo/issues/16216)) can leave a PCSG replica broken while its pods remain in phase `Running`. Waiting for `breachTolerance` is too slow (a healthy restore itself keeps pods unready for minutes). When an external controller marks a failed pod with a custom Pod condition such as `nvidia.com/GroupRestoreFailed=True`, I want a `PodClique` `podFailurePolicy` rule (`action: FailAndCompleteResource`) to fail and complete that `PodClique` immediately so the parent PCSG replica fails and recreates every member pod, without Grove needing to know about the external controller.

### Limitations/Risks & Mitigations

| Risk | Mitigation |
|---|---|
| **LR defaults no longer escalate.** With `Always` at every level, a breached PodClique gang-restarts its own pods instead of recycling its PCSG replica as today. In a tensor-parallel group, that recreates the workers while the leader keeps running. | Objects converted from `v1alpha1` or `v1beta1`, and `v1beta2` objects created before Phase 2, get `resource.restart.onFailure: {policy: Limit}` on PCLQs and PCSGs, which keeps today's escalation. For new objects this is intended: the user guide shows how to configure restart specs for a typical disaggregated inference workload. |
| **Disruptions fail CA replicas.** An evicted, preempted or node-lost pod is externally deleted and makes its replica `Failed` (rule 5b.iii). With the CA default of no restarts, one eviction can fail a whole batch job. | This is the intended default. Users who expect disruptions set a replica `onFailure` limit, or configure `podFailurePolicy` with `onPodConditions: [{type: DisruptionTarget, status: "True"}]` and `action: FailAndRestartReplicaIgnoreCount` so disruptions restart the pod without consuming the retry limit. |
| **Behaviour change for new LR objects.** A new `v1beta2` LR PodClique without `availability` never breaches, so it is never gang-terminated. Today `minAvailable` defaults to `1`, which also sets a breach threshold of one ready pod. Gang scheduling is unchanged: `init.minReplicas` defaults to `1`, as `minAvailable` does today. | This is intended: users declare the gang-scheduling and availability requirements of new objects. Objects converted from `v1alpha1` or `v1beta1` always have `availability` set (see [Migration from legacy fields](#migration-from-legacy-fields)). |
| **Completed replicas and resources keep holding capacity unless `ttlAfterFinished` is set.** Because `ttlAfterFinished` defaults to `nil` (disabled, with no parent inheritance), a completed replica's or resource's children — including running pods of healthy siblings and managed objects — remain in place until deleted externally or by an ancestor. | Intentional default (matching Kubernetes `batch/v1.Job.spec.ttlSecondsAfterFinished`) so inspection and external-controller workflows (such as coordinated multi-pod checkpointing) never lose pods prematurely. Users who want automatic reclamation set `ttlAfterFinished` explicitly on each resource where cleanup is desired (`0s` for immediate cleanup or a positive duration; mutable even post-completion). TTL cleanup is best effort: a restart of an ancestor, or an ancestor's own shorter `ttlAfterFinished`, deletes descendants early. |
| **Restart storms.** `Always` restarts can loop on a cluster that cannot place the gang. | Breach evaluation starts only after a PodClique's first schedule or a PCSG's or PCS's first availability (rule 3a.ii), so a gang that is never placed is never restarted. A resource-scope restart returns `MinAvailableBreached` to its awaiting state. `GangRestartInProgress` suppresses re-firing until recovery, and `Limit` gives a hard cap. |
| **Mis-attributing Grove's own deletions as failures.** Restarts, TTL deletion, rolling updates and scale-in all delete pods, and an external deletion now fails a replica. | Grove marks the pods it deletes with `grove.io/deletion-reason` and tracks in-flight restarts and completed indices in `PodCliqueRuntimeInfoShard`, excluding them from failure accounting (see [Pod deletion attribution](#pod-deletion-attribution)). |
| **Status size and write amplification.** Per-replica state for resources with thousands of replicas would bloat primary resource status and hit etcd's 1.5 MiB object limit. | Primary resource status holds only O(1) aggregates and conditions, and per-replica transitions are reported as events. Per-replica restart counts, in-flight restart phases and completed outcomes live in lazily created, fixed-range RuntimeInfoShard CRDs (1,000 replicas per shard by default), written sparsely only when state changes (see [Per-replica state](#per-replica-state)). |
| **Additional API objects for RuntimeInfoShards.** Sharded per-replica resources add CRD objects and status writes. | Shards are created lazily only when a resource needs per-replica state (zero shards for default LR `Always` workloads), stay bounded to 1 shard per 1,000 replicas by default, carry controller `OwnerReference`s for automatic garbage collection, and require no finalizers on pods or child resources. |
| **Rollback after the `v1beta2` release.** Storage moves from `v1beta1` to `v1beta2` in the same release that introduces it, so a plain rollback to a `v1beta1`-only release fails. | The release ships a downgrade procedure that moves storage back to `v1beta1` first (Phase 1 step 8). It is tested end to end and documented in the release notes. Rollbacks from later releases to the `v1beta2` release are plain. |
| **API surface and cognitive load.** The termination spec is deep. | Every field is optional and defaulted. The user guide will lead with one example per mode. |

## Design Details

### Termination and restart rules

These rules are normative. The rest of this GREP refers to them by number, and [Semantics clarified by this GREP](#semantics-clarified-by-this-grep) lists the details they leave to the design.

**1. Resources**

- **1a.** Grove has three primary resources: PCS, PCSG and PCLQ. Each is made up of one or more replicas, and all replicas together make up the resource.

**2. Terminal states and restarts**

- **2a.** In Kubernetes, a container terminates with success (exit code 0) or failure (non-zero exit code).
- **2b.** A pod restarts its containers according to its restart policy (`Always`, `Never` or `OnFailure`), which applies after a container terminates.
- **2c.** For a PCLQ, a replica is a pod, and its children are containers.
- **2d.** For a PCSG, a replica is one group of its member PCLQs, and its children are those PCLQs.
- **2e.** For a PCS, a replica is one copy of the whole workload, and its children are its standalone PCLQs and its PCSGs.
- **2f.** A resource's terminal state is defined by its availability and completion policies.
- **2g.** A replica's terminal state is derived from the completed terminal states of its children using its `replica.success` and `replica.failure` rule lists (on PCS and PCSG), or its pod's phase, external deletion, and any matching `podFailurePolicy` rule (on PCLQ).
- **2h.** There are two terminal states: `Succeeded` and `Failed`.
- **2i.** A restart policy at resource or replica scope applies only once the resource or replica is terminal.
- **2j.** A terminal resource or replica that restarts becomes non-terminal.
- **2k.** A resource or replica never moves from one terminal state to the other.
- **2l.** A terminal resource or replica that has exhausted its restart limit is **completed**.
- **2m.** A completed resource has the `Completed` condition set to `True`.
- **2n.** A completed replica records its terminal state and completion time in its resource's RuntimeInfoShard and sets the annotation `grove.io/completed: "true"` on its live immediate children (on the pod, for a PCLQ replica) while they exist (indefinitely when `ttlAfterFinished` is nil, or until `ttlAfterFinished` expires).

**3. Resource terminal states**

A resource's terminal state is derived from the `MinAvailableBreached` and `MinSucceededAchieved` conditions.

- **3a.** When `availability` is set, `MinAvailableBreached` is `True` while fewer than `availability.minReplicas` replicas are available.
  - **3a.i.** If `MinAvailableBreached` stays `True` for longer than `availability.breachTolerance`, the resource becomes `Failed`.
  - **3a.ii.** Breach evaluation starts only after the resource's first schedule (PodClique) or first availability (PCSG and PCS). Until then, `MinAvailableBreached` is `Unknown` with reason `AwaitingInitialSchedule` or `AwaitingInitialAvailability`, and a resource-scope restart returns it to that state.
  - **3a.iii.** When `availability` is nil, `MinAvailableBreached` is permanently `False`.
- **3b.** When `completion` is set, the resource is completion-aware.
  - **3b.i.** Every child resource in every replica of a completion-aware resource is also completion-aware.
  - **3b.ii.** A completion-aware resource must not set `availability`.
  - **3b.iii.** A long-running resource must not set `completion`.
  - **3b.iv.** When `completion` is nil, `MinSucceededAchieved` is permanently `Unknown`.
- **3c.** `completion.success` is evaluated across its rules (or the single default rule covering `[0, spec.replicas-1]` with `minSucceeded = spec.replicas` when `completion.success` is empty/nil). For a rule `i` with target index set `T_i` (defaulting to `[0, spec.replicas-1]`), resolved threshold `M_i` (defaulting to `|T_i|`), and required subset `R_i` (possibly empty), rule `i` is **satisfied** when at least `M_i` replicas in `T_i` have completed `Succeeded` **and** every index in `R_i` has completed `Succeeded`. When **any** rule in `completion.success` is satisfied, `MinSucceededAchieved` is `True`.
  - **3c.i.** The resource then becomes `Succeeded`.
- **3d.** Rule `i` is **permanently impossible** when more than `|T_i| − M_i` replicas in `T_i` have completed `Failed` **or** any index in `R_i` has completed `Failed`. When **every** rule in `completion.success` is permanently impossible, `MinSucceededAchieved` is `False` (when there is a single rule, any `requiredIndexes` failure makes the resource fail immediately). Because each replica has at most one terminal state (rule 2k), a satisfied rule can never be permanently impossible, so 3c and 3d are strictly mutually exclusive.
  - **3d.i.** The resource then becomes `Failed`.
- **3e.** While the resource is not terminal, `MinSucceededAchieved` is `Unknown`.
- **3f.** A terminal resource applies its resource restart policy.
  - **3f.i.** Restarting immediately recreates all its replicas.
  - **3f.ii.** When its restart limit is exhausted, the resource's `Completed` condition is set to `True`. If `ttlAfterFinished` is explicitly set on the resource, Grove deletes all its replicas' children and managed objects (`PodGang`s, `PodGangMap`s, `HPA`s, `ResourceClaim`s) after `ttlAfterFinished`; if `ttlAfterFinished` is nil (the default), automatic cleanup is disabled and they remain in place without restarting until deleted externally or by an ancestor. An ancestor's shorter (or non-nil) `ttlAfterFinished` supersedes a child's longer or nil TTL once the ancestor completes.
  - **3f.iii.** A terminal resource does not restart if any ancestor resource up to the PCS has `Completed=True` or the Completed annotation.
  - **3f.iv.** In every Grove resource, `spec.termination.resource.restart.onSuccess` and `spec.termination.resource.restart.onFailure` define the resource restart policy when the resource is in terminal state `Succeeded` or `Failed`, respectively.

**4. Replica terminal states**

A replica's terminal state is derived from the completed terminal states of its children.

- **4a.** A PCS or PCSG replica evaluates its `replica.failure` rule list (default `[{operator: Any, target: nil}]`) and its `replica.success` rule list (default `[{operator: All, target: nil}]`), on both LR and CA resources. Each rule selects its active child set from `target` (or all children when `target` is nil), skipping scaled-to-zero children; if a rule's active child set is empty, that rule evaluates to `false` (never vacuously `true`). Each rule list is `OR`-ed across its rules.
  - **4a.i.** A rule in `replica.failure` is satisfied when its active child set is non-empty and `Any` (default) or `All` children in that set have completed `Failed`. The replica becomes `Failed` when **any** rule in `replica.failure` is satisfied.
  - **4a.ii.** A rule in `replica.success` is satisfied when its active child set is non-empty and `All` (default) or `Any` children in that set have completed `Succeeded`. If no rule in `replica.failure` is satisfied and **any** rule in `replica.success` is satisfied, the replica becomes `Succeeded`. If both a failure rule and a success rule are satisfied in the same reconcile, `Failed` takes precedence.
- **4b.** A terminal replica does not count as available.
- **4c.** A terminal replica applies its replica restart policy.
  - **4c.i.** Restarting immediately recreates all its children.
  - **4c.ii.** When its restart limit is exhausted, the replica's terminal state and completion time are recorded in its resource's RuntimeInfoShard and the Completed annotation is set on all its live children. When `ttlAfterFinished` is explicitly set on the resource, Grove deletes those children after `ttlAfterFinished` (without leaving `Terminating` markers behind); when `ttlAfterFinished` is nil, those children are retained without restarting until deleted externally or by an ancestor.
  - **4c.iii.** A terminal replica does not restart if any ancestor resource up to the PCS has `Completed=True` or the Completed annotation.
  - **4c.iv.** In every Grove resource, `spec.termination.replica.restart.onSuccess` and `spec.termination.replica.restart.onFailure` define the restart policy of a replica of the resource when the replica is in terminal state `Succeeded` or `Failed`, respectively.

**5. PodCliques**

- **5a.** A PCLQ replica's parent resource is its PCLQ. A standalone PCLQ's parent resource is the PCS, and its parent replica is its PCS replica. A PCSG member PCLQ's parent resource is the PCSG, and its parent replica is its PCSG replica.
- **5b.** A PCLQ replica's terminal state follows its pod:
  - **5b.i.** a pod in phase `Succeeded` makes the replica `Succeeded`;
  - **5b.ii.** a pod in phase `Failed` makes the replica `Failed`;
  - **5b.iii.** a pod deleted outside Grove's control makes the replica `Failed`, and the replica restart policy decides whether the pod is recreated;
  - **5b.iv.** a live, non-completed, non-`Succeeded` pod (in phase `Pending`, `Running`, or `Failed`) that matches a `podFailurePolicy` rule triggers that rule's action: replica-scope actions (`FailReplica`, `FailAndCompleteReplica`, `FailAndRestartReplicaIgnoreCount`) make the replica `Failed` and respectively apply `replica.restart.onFailure`, complete the replica immediately ignoring remaining restarts, or restart the replica without applying `replica.restart.onFailure` or incrementing its restart count (still suppressed if an ancestor is `Completed`).
- **5c.** A terminal PCLQ replica does not count as available.
- **5d.** A terminal PCLQ replica applies the PCLQ replica restart policy (unless overridden by a `FailAndCompleteReplica` or `FailAndRestartReplicaIgnoreCount` `podFailurePolicy` action).
  - **5d.i.** Restarting deletes the pod, if it exists, and creates a new one.
  - **5d.ii.** When the limit is exhausted (or on `FailAndCompleteReplica`), the replica's terminal state and completion time are recorded in `PodCliqueRuntimeInfoShard` and the Completed annotation is set on the pod if it exists. When `ttlAfterFinished` is set on the PCLQ, the pod is deleted cleanly after `ttlAfterFinished`; when nil, the pod is retained without restarting until deleted externally or by an ancestor. A restart of any ancestor deletes the pod earlier.
  - **5d.iii.** A standalone PCLQ replica does not recreate its pod if its PCLQ or the PCS has `Completed=True` or the Completed annotation.
  - **5d.iv.** A PCSG member PCLQ replica does not recreate its pod if its PCLQ, its PCSG or the PCS has `Completed=True` or the Completed annotation.
- **5e.** A PCLQ's terminal state is derived from its `MinAvailableBreached` and `MinSucceededAchieved` conditions, or immediately set to `Failed` when any live, non-completed, non-`Succeeded` pod matches a resource-scope `podFailurePolicy` rule (`FailResource`, `FailAndCompleteResource`, or `FailAndRestartResourceIgnoreCount`), bypassing `breachTolerance` and `completion.success`.
- **5f.** A terminal PCLQ applies the PCLQ resource restart policy (unless overridden by a `FailAndCompleteResource` or `FailAndRestartResourceIgnoreCount` `podFailurePolicy` action, where `FailAndCompleteResource` completes immediately and `FailAndRestartResourceIgnoreCount` gang-restarts without applying `resource.restart.onFailure` or incrementing `restartCount`; both still respect rule 5f.iii/5f.iv when an ancestor is `Completed`).
  - **5f.i.** Restarting immediately recreates all its pods.
  - **5f.ii.** When the limit is exhausted, the PCLQ's `Completed` condition is set to `True`, and when `ttlAfterFinished` is set on the PCLQ its pods are deleted after `ttlAfterFinished` (when nil, they are retained without restarting until deleted externally or by an ancestor). A restart of any ancestor deletes the PCLQ and its pods earlier.
  - **5f.iii.** A standalone PCLQ does not restart if it or the PCS has `Completed=True` or the Completed annotation.
  - **5f.iv.** A PCSG member PCLQ does not restart if it, its PCSG or the PCS has `Completed=True` or the Completed annotation.

**6. PodCliqueScalingGroups**

- **6a.** A PCSG replica's parent resource is its PCSG. A PCSG's parent resource is the PCS, and its parent replica is its PCS replica.
- **6b.** A PCSG replica's terminal state is derived from its member PCLQs using `replica.failure` and `replica.success` (rules 4a.i and 4a.ii):
  - **6b.i.** the replica becomes `Failed` when any rule in `replica.failure` is satisfied over its completed member PCLQs (rule 4a.i);
  - **6b.ii.** otherwise, the replica becomes `Succeeded` when any rule in `replica.success` is satisfied over its completed member PCLQs (rule 4a.ii).
- **6c.** A terminal PCSG replica does not count as available.
- **6d.** A terminal PCSG replica applies the PCSG replica restart policy.
  - **6d.i.** Restarting immediately recreates all its member PCLQs.
  - **6d.ii.** When the limit is exhausted, the replica's terminal state and completion time are recorded in `PodCliqueScalingGroupRuntimeInfoShard` and the Completed annotation is set on its member PCLQs. When `ttlAfterFinished` is set on the PCSG, those member PCLQs are deleted cleanly after `ttlAfterFinished`; when nil, they are retained without restarting until deleted externally or by an ancestor. A restart of the PCSG, the PCS replica or the PCS deletes them earlier.
  - **6d.iii.** A PCSG replica does not restart if its PCSG or the PCS has `Completed=True` or the Completed annotation.
- **6e.** A PCSG's terminal state is derived from its `MinAvailableBreached` and `MinSucceededAchieved` conditions.
- **6f.** A terminal PCSG applies the PCSG resource restart policy.
  - **6f.i.** Restarting immediately recreates all its replicas and their member PCLQs.
  - **6f.ii.** When the limit is exhausted, the PCSG's `Completed` condition is set to `True`, and when `ttlAfterFinished` is set on the PCSG the member PCLQs of all its replicas are deleted after `ttlAfterFinished` (when nil, they are retained without restarting until deleted externally or by an ancestor). A restart of the PCS replica or the PCS deletes them earlier.
  - **6f.iii.** A PCSG does not restart if it or the PCS has `Completed=True` or the Completed annotation.

**7. PodCliqueSets**

- **7a.** A PCS replica's parent resource is the PCS.
- **7b.** A PCS replica's terminal state is derived from its standalone PCLQs and PCSGs using `replica.failure` and `replica.success` (rules 4a.i and 4a.ii):
  - **7b.i.** the replica becomes `Failed` when any rule in `replica.failure` is satisfied over its completed children (rule 4a.i);
  - **7b.ii.** otherwise, the replica becomes `Succeeded` when any rule in `replica.success` is satisfied over its completed children (rule 4a.ii).
- **7c.** A terminal PCS replica does not count as available.
- **7d.** A terminal PCS replica applies the PCS replica restart policy.
  - **7d.i.** Restarting immediately recreates all its standalone PCLQs and PCSGs.
  - **7d.ii.** When the limit is exhausted, the replica's terminal state and completion time are recorded in `PodCliqueSetRuntimeInfoShard` and the Completed annotation is set on its standalone PCLQs and PCSGs. When `ttlAfterFinished` is set on the PCS, those children (along with the replica's `PodGang`s, `PodGangMap`, and replica-scoped `ResourceClaim`s) are deleted cleanly after `ttlAfterFinished`; when nil, they are retained without restarting until deleted externally or by a PCS restart. A restart of the PCS deletes them earlier.
  - **7d.iii.** A PCS replica does not restart if the PCS has `Completed=True`.
- **7e.** A PCS's terminal state is derived from its `MinAvailableBreached` and `MinSucceededAchieved` conditions.
- **7f.** A terminal PCS applies the PCS resource restart policy.
  - **7f.i.** Restarting immediately recreates all its replicas with their standalone PCLQs and PCSGs.
  - **7f.ii.** When the limit is exhausted, the PCS's `Completed` condition is set to `True`, and when `ttlAfterFinished` is set on the PCS the standalone PCLQs, PCSGs, `PodGang`s, `PodGangMap`s, `HPA`s, and `ResourceClaim`s of all its replicas are deleted after `ttlAfterFinished` (when nil, they are retained without restarting until the PCS is deleted or `ttlAfterFinished` is set).

### API changes

A new `termination` section is added at every level, and a new `init` section on PCSGs and PodCliques:

- `PodCliqueSetSpec`: `termination` only. A PCS has no `init`, because every PCS replica is its own gang-scheduling unit, so its value could only ever be `1`.
- `PodCliqueScalingGroupConfig` in the PCS template, copied into `PodCliqueScalingGroupSpec`: `init` and `termination`
- `PodCliqueSpec`, used inside `PodCliqueTemplateSpec` and copied into `PodClique`: `init` and `termination`

Removed in `v1beta2`, and kept in `v1alpha1` and `v1beta1` as deprecated fields (see [Migration from legacy fields](#migration-from-legacy-fields)):

- `minAvailable` on PodCliques and PCSGs, replaced by `init.minReplicas`, `rollingUpdate.minReplicas` and `availability.minReplicas`;
- `template.terminationDelay` on the PCS, replaced by a per-component `availability.breachTolerance`.

(`topologyConstraint.packDomain` and `PodCliqueSetStatus.podGangStatuses` were already removed in `v1beta1`.)

New sharded CRDs added in `v1beta2` (Phase 2) to store per-replica runtime state without growing primary resource status (see [Per-replica state](#per-replica-state)):

- `PodCliqueSetRuntimeInfoShard`
- `PodCliqueScalingGroupRuntimeInfoShard`
- `PodCliqueRuntimeInfoShard`

Update configuration stays where it is today:

- `PodCliqueSetSpec.updateStrategy` is unchanged. It holds the single strategy (`RollingRecreate`, `Coherent` or `OnDelete`) for all components, and its default stays `RollingRecreate`.
- The existing `RollingUpdateConfiguration` gains one field, `minReplicas`, the minimum update unit of a Coherent update, and its `maxUnavailable` becomes an int-or-percentage in `v1beta2`. `RollingUpdateConfiguration` is already carried by `PodCliqueTemplateSpec.rollingUpdate` (standalone PodCliques only) and `PodCliqueScalingGroupConfig.rollingUpdate`, so the change applies only to standalone PCLQs and PCSGs. A PCSG member PodClique is updated as part of its PCSG replica, as today.

```go
// InitSpec configures the initial (and every re-) deployment of a resource's replicas.
// It is carried by PCSGs and PodCliques only.
type InitSpec struct {
	// MinReplicas is the guaranteed minimum number of replicas gang-scheduled together when the
	// resource is first deployed and whenever it, or one of its replicas, is restarted.
	// Defaults to termination.resource.availability.minReplicas when availability is set, to
	// spec.replicas when the resource is completion-aware, and to 1 otherwise.
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`
}

// RollingUpdateConfiguration is the existing per-component update configuration of a standalone
// PodClique (PodCliqueTemplateSpec.RollingUpdate) or a PodCliqueScalingGroup
// (PodCliqueScalingGroupConfig.RollingUpdate). MinReplicas is new, and MaxUnavailable changes type.
type RollingUpdateConfiguration struct {
	// MinReplicas is the minimum number of pods (for a standalone PodClique) or PodCliqueScalingGroup
	// replicas (for a PCSG) that must be rolled together, as one gang, to keep a functional unit on a
	// single revision. It is the component's share of the Minimum Viable Unit, and it is distinct from
	// MaxUnavailable. It is only allowed when updateStrategy.type is Coherent, and is rejected under
	// RollingRecreate and OnDelete.
	// Under Coherent it defaults to termination.resource.availability.minReplicas of the component when
	// availability is set, otherwise to 1.
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`
	// MaxUnavailable is the maximum number of pods (for a standalone PodClique) or PCSG replicas (for a
	// PCSG) that may be unavailable at any time during an update. It is an absolute number or a
	// percentage of the live component's spec.replicas (the PodClique or PCSG object, which can be
	// scaled independently of the template); a percentage is rounded down, with a minimum of 1.
	// Under Coherent it defaults to MinReplicas (today: MinAvailable), and under RollingRecreate to 1.
	// +optional
	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`
	// ProgressDeadline is unchanged.
	// +optional
	ProgressDeadline *metav1.Duration `json:"progressDeadline,omitempty"`
}

// TerminationSpec defines the terminal conditions and restart policies of a resource and its replicas.
type TerminationSpec struct {
	// Resource defines resource-scope terminal conditions and the gang-restart policy.
	// +optional
	Resource *ResourceTerminationSpec `json:"resource,omitempty"`
	// Replica defines replica-scope terminal conditions and the replica restart policy.
	// +optional
	Replica *ReplicaTerminationSpec `json:"replica,omitempty"`
	// PodFailurePolicy defines ordered rules that match Pod conditions on a PodClique's pods
	// (even while a pod is Pending or Running) to trigger immediate replica-scope or
	// resource-scope failure actions. Allowed on both LR and CA PodCliques; rejected on PCS
	// and PCSG. Immutable after creation.
	// +optional
	PodFailurePolicy *PodFailurePolicy `json:"podFailurePolicy,omitempty"`
	// TTLAfterFinished is the maximum duration that a completed resource or replica keeps its children
	// (and, for a completed resource, its managed objects) before Grove deletes them. When nil (the
	// default), automatic TTL cleanup is disabled and children remain in place without restarting
	// until deleted externally or by an ancestor. Not inherited from the parent: any resource that
	// wants automatic cleanup must set TTLAfterFinished explicitly (for example, 0s for immediate
	// cleanup on completion). Best effort: a restart of an ancestor, or an ancestor's own
	// TTLAfterFinished, deletes descendants early.
	// +optional
	TTLAfterFinished *metav1.Duration `json:"ttlAfterFinished,omitempty"`
}

type ResourceTerminationSpec struct {
	// Availability defines the minimum requirement for a long-running resource to be available.
	// Nil means MinAvailableBreached is permanently False. Must be nil on completion-aware resources.
	// +optional
	Availability *AvailabilityPolicy `json:"availability,omitempty"`
	// Completion makes the resource completion-aware; every child resource of every replica must then
	// be completion-aware too. Nil means MinSucceededAchieved is permanently Unknown.
	// +optional
	Completion *CompletionPolicy `json:"completion,omitempty"`
	// Restart is the gang-restart policy, applied once the resource is terminal unless an ancestor is
	// Completed. When the limit is exhausted, the resource's Completed condition is set to True.
	// Outcomes default to Always on a long-running resource and to {policy: Limit, limit: 0} on a
	// completion-aware one.
	// +optional
	Restart *RestartSpec `json:"restart,omitempty"`
}

type AvailabilityPolicy struct {
	// MinReplicas is the minimum number of available replicas. Defaults to 1 on PCS, PCSG and PCLQ,
	// and must be in [1, spec.replicas].
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`
	// BreachTolerance is how long MinAvailableBreached may stay True before the resource is Failed.
	// Defaults to 4h.
	// +optional
	BreachTolerance *metav1.Duration `json:"breachTolerance,omitempty"`
}

type CompletionPolicy struct {
	// Success defines a list of rules, where the resource becomes Succeeded when any listed rule
	// evaluates to true, and becomes Failed once every listed rule is permanently impossible.
	// If empty or nil, defaults to a single rule requiring all replicas [0, spec.replicas-1] to
	// complete Succeeded. Immutable after creation.
	// +optional
	Success []CompletionSuccessPolicy `json:"success,omitempty"`
}

// CompletionSuccessPolicy defines a rule where a resource becomes Succeeded based on the completed
// Succeeded states of a subset of replica indexes defined in Target.
// If Target is nil, all replica indexes [0, spec.replicas-1] are evaluated.
// Within Target, MinSucceeded defines the minimum number of replicas that must complete Succeeded
// for this rule to evaluate to true (defaulting to the number of replicas in Target).
// Within Target, RequiredIndexes names specific replica indexes and ranges that must complete
// Succeeded; if any listed replica completes Failed, this rule becomes impossible immediately
// (failing the resource once no rule in CompletionPolicy.Success can be satisfied).
// If no CompletionSuccessPolicy rule is defined on CompletionPolicy, all replicas must complete
// Succeeded for the resource to succeed.
type CompletionSuccessPolicy struct {
	// Target evaluates specific replica indexes ("0" or inclusive range "0-2" in [0, spec.replicas-1],
	// no duplicates/overlaps). If nil, all replicas in [0, spec.replicas-1] are evaluated.
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	// +optional
	Target []string `json:"target,omitempty"`
	// MinSucceeded is the minimum number (in [max(1, len(required)), len(target)]) or percentage of
	// len(target) (rounded up, in [1%, 100%], resolving to >= len(required)) of replicas within Target
	// that must complete Succeeded for this rule to evaluate to true.
	// Defaults to len(target).
	// +optional
	MinSucceeded *intstr.IntOrString `json:"minSucceeded,omitempty"`
	// RequiredIndexes names specific replica indexes ("0" or inclusive range "0-2" within Target,
	// no duplicates/overlaps) that must complete Succeeded; any listed index completing Failed makes
	// this rule impossible immediately (failing the resource once no rule in Success can be satisfied).
	// If nil, rule evaluation does not require specific indexes.
	// +kubebuilder:validation:MinItems=1
	// +optional
	RequiredIndexes []string `json:"requiredIndexes,omitempty"`
}

type RestartSpec struct {
	// OnSuccess applies when the resource or replica is Succeeded.
	// +optional
	OnSuccess *RestartPolicy `json:"onSuccess,omitempty"`
	// OnFailure applies when the resource or replica is Failed.
	// +optional
	OnFailure *RestartPolicy `json:"onFailure,omitempty"`
}

// +kubebuilder:validation:Enum={Always,Limit}
type RestartPolicyType string

type RestartPolicy struct {
	// Policy defaults to Always on a long-running resource and to Limit on a completion-aware one.
	Policy RestartPolicyType `json:"policy,omitempty"`
	// Limit is the maximum number of restarts. Only allowed when Policy is Limit. Default 0.
	// +optional
	Limit *int32 `json:"limit,omitempty"`
}

type ReplicaTerminationSpec struct {
	// Success defines a list of rules, where a replica becomes Succeeded when any of the listed rules
	// evaluates to true. Each rule evaluates which child resources trigger the replica to become
	// Succeeded once those children have completed Succeeded.
	// Applicable on both LR and CA PCS/PCSG resources; rejected on PodCliques. Immutable.
	// When empty/nil, defaults to a single rule requiring all children to complete Succeeded.
	// +optional
	Success []ReplicaSuccessPolicy `json:"success,omitempty"`
	// Failure defines a list of rules, where a replica becomes Failed when any of the listed rules
	// evaluates to true. Each rule evaluates which child resources trigger the replica to become
	// Failed once those children have completed Failed. If both a Success rule and a Failure rule
	// are satisfied in the same reconcile, Failure takes precedence.
	// Applicable on both LR and CA PCS/PCSG resources; rejected on PodCliques. Immutable.
	// When empty/nil, defaults to a single rule where any child completing Failed fails the replica.
	// +optional
	Failure []ReplicaFailurePolicy `json:"failure,omitempty"`
	// Restart is the replica restart policy, applied once a replica is terminal unless an ancestor is
	// Completed. When the limit is exhausted, the replica's children get the grove.io/completed
	// annotation. Outcomes default to Always on a long-running resource and to
	// {policy: Limit, limit: 0} on a completion-aware one.
	// +optional
	Restart *RestartSpec `json:"restart,omitempty"`
}

// +kubebuilder:validation:Enum={All,Any}
type MatchOperator string

const (
	OperatorAll MatchOperator = "All"
	OperatorAny MatchOperator = "Any"
)

// ReplicaSuccessPolicy defines a rule where a replica becomes Succeeded based on the completed
// Succeeded states of a subset of child resources defined in Target.
// The default operator is All (all Target children must complete Succeeded).
// If Operator is Any, any Target child completing Succeeded satisfies the rule.
// If Target is nil, all children are included in the evaluation.
type ReplicaSuccessPolicy struct {
	// Operator: All (default) or Any over Target (or all children if Target is nil).
	// +kubebuilder:default=All
	// +optional
	Operator MatchOperator `json:"operator,omitempty"`
	// Target names child resources of the replica (standalone cliques and PCSGs for a PCS;
	// member cliques for a PCSG). Nil evaluates all children.
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	// +optional
	Target []string `json:"target,omitempty"`
}

// ReplicaFailurePolicy defines a rule where a replica becomes Failed based on the completed
// Failed states of a subset of child resources defined in Target.
// The default operator is Any (any Target child completing Failed satisfies the rule).
// If Operator is All, all Target children must complete Failed to satisfy the rule.
// If Target is nil, all children are included in the evaluation.
type ReplicaFailurePolicy struct {
	// Operator: Any (default) or All over Target (or all children if Target is nil).
	// +kubebuilder:default=Any
	// +optional
	Operator MatchOperator `json:"operator,omitempty"`
	// Target names child resources of the replica (standalone cliques and PCSGs for a PCS;
	// member cliques for a PCSG). Nil evaluates all children.
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	// +optional
	Target []string `json:"target,omitempty"`
}

// PodFailurePolicy defines ordered rules evaluated against live, non-completed, non-Succeeded pods
// of a PodClique (in phase Pending, Running, or Failed). Allowed on both LR and CA PodCliques;
// rejected on PCS and PCSG. Immutable after creation.
type PodFailurePolicy struct {
	// Rules are evaluated in order for each eligible pod; the first matching rule applies.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=20
	Rules []PodFailurePolicyRule `json:"rules"`
}

// +kubebuilder:validation:Enum={FailResource,FailAndCompleteResource,FailReplica,FailAndCompleteReplica,FailAndRestartResourceIgnoreCount,FailAndRestartReplicaIgnoreCount}
type PodFailurePolicyAction string

const (
	// PodFailureActionFailResource fails the PodClique resource (bypassing breachTolerance /
	// completion.success) and applies resource.restart.onFailure (including restartCount).
	PodFailureActionFailResource PodFailurePolicyAction = "FailResource"
	// PodFailureActionFailAndCompleteResource fails the PodClique resource and marks it
	// Completed=True immediately, ignoring any remaining resource.restart.onFailure budget
	// (still held if an ancestor is Completed). Immediately escalates to parent PCSG/PCS replica failure.
	PodFailureActionFailAndCompleteResource PodFailurePolicyAction = "FailAndCompleteResource"
	// PodFailureActionFailReplica fails the PodClique replica and applies replica.restart.onFailure
	// (including restartCount).
	PodFailureActionFailReplica PodFailurePolicyAction = "FailReplica"
	// PodFailureActionFailAndCompleteReplica fails the PodClique replica and completes it
	// immediately (recording terminalState=Failed in PodCliqueRuntimeInfoShard and stamping
	// grove.io/completed on the pod), ignoring any remaining replica.restart.onFailure budget.
	PodFailureActionFailAndCompleteReplica PodFailurePolicyAction = "FailAndCompleteReplica"
	// PodFailureActionFailAndRestartResourceIgnoreCount fails the PodClique resource and
	// gang-restarts it without applying resource.restart.onFailure and without incrementing
	// status.restartCount (still suppressed if an ancestor is Completed).
	PodFailureActionFailAndRestartResourceIgnoreCount PodFailurePolicyAction = "FailAndRestartResourceIgnoreCount"
	// PodFailureActionFailAndRestartReplicaIgnoreCount fails the PodClique replica and restarts
	// its pod without applying replica.restart.onFailure and without incrementing its shard
	// restartCount (still suppressed if an ancestor is Completed).
	PodFailureActionFailAndRestartReplicaIgnoreCount PodFailurePolicyAction = "FailAndRestartReplicaIgnoreCount"
)

// PodFailurePolicyRule pairs a PodFailurePolicyAction with Pod condition match requirements.
type PodFailurePolicyRule struct {
	// Action specifies what happens when all OnPodConditions match a pod.
	Action PodFailurePolicyAction `json:"action"`
	// OnPodConditions requires every listed Pod condition (AND) to match on the same pod.
	// +kubebuilder:validation:MinItems=1
	OnPodConditions []PodFailurePolicyOnPodCondition `json:"onPodConditions"`
}

// PodFailurePolicyOnPodCondition matches a single Pod status condition by Type and Status.
type PodFailurePolicyOnPodCondition struct {
	// Type is the Pod condition type to match (e.g. "nvidia.com/GroupRestoreFailed", "DisruptionTarget").
	Type corev1.PodConditionType `json:"type"`
	// Status is the required condition status. Defaults to "True".
	// +kubebuilder:default=True
	// +optional
	Status corev1.ConditionStatus `json:"status,omitempty"`
}
```

A completion-aware PCS for batch inference (Stories 2 and 3). The `model` PCSG holds the 10 instances, and `replica.success: [{target: [leader]}]` scopes each `model` replica's success to its `leader` member clique while leaving `replica.failure` at its default (`[{operator: Any}]` over all children). CA resources default to no restarts, so a failed `worker` or `leader` PodClique completes at once and fails its `model` replica, which retries up to 3 times; when `leader` completes `Succeeded`, the `model` replica succeeds regardless of worker exit state:

```yaml
apiVersion: grove.io/v1beta2
kind: PodCliqueSet
metadata:
  name: batch-infer
spec:
  replicas: 1
  termination:
    resource:
      completion: {}
    ttlAfterFinished: 0s # opt into immediate cleanup on completion; omit to retain children
  template:
    podCliqueScalingGroups:
      - name: model
        cliqueNames: [leader, worker]
        replicas: 10
        termination:
          resource:
            completion:
              success:
                - minSucceeded: 80%
          replica:
            success:
              - target: [leader]
            restart:
              onFailure: {policy: Limit, limit: 3}
          ttlAfterFinished: 0s # opt into immediate cleanup of completed replicas and remaining workers
    cliques:
      - name: leader
        spec:
          roleName: leader
          replicas: 1
          podSpec: {restartPolicy: Never, containers: [...]}
      - name: worker
        spec:
          roleName: worker
          replicas: 4
          podSpec: {restartPolicy: Never, containers: [...]}
```

The PCS declares `completion: {}` itself (one replica, default rule `minSucceeded: 1`), because an LR PCS whose replicas have only CA children is rejected (see [Validation](#validation)). Its single replica succeeds when the `model` PCSG completes `Succeeded`, under the default `replica.success` rule (`[{operator: All}]` over all children). The defaulting webhook fills in `completion: {}` on both cliques, because every descendant of a CA resource is CA.

An LR PCSG member `PodClique` using `podFailurePolicy` for immediate group recovery on an external controller's Pod condition (Story 6 — for example Snapshot marking `nvidia.com/GroupRestoreFailed=True` on a failed restore pod while `restartPolicy: Always` keeps the pod `Running`):

```yaml
cliques:
  - name: worker
    spec:
      roleName: worker
      replicas: 4
      termination:
        resource:
          availability: {minReplicas: 4, breachTolerance: 15m}
          restart:
            onFailure: {policy: Always}   # ordinary breach still gang-restarts only worker
        podFailurePolicy:
          rules:
            - action: FailAndCompleteResource
              onPodConditions:
                - type: nvidia.com/GroupRestoreFailed
                  status: "True"
      podSpec: {restartPolicy: Always, containers: [...]}
```

When Snapshot sets `nvidia.com/GroupRestoreFailed=True` on any `worker` pod, `FailAndCompleteResource` immediately fails and completes the `worker` `PodClique` (`Completed=True, Succeeded=False`), bypassing both the 15-minute `breachTolerance` and `worker`'s `Always` restart policy. Under the parent PCSG's default `replica.failure` (`[{operator: Any}]`), the PCSG replica immediately fails and restarts, recreating every member `PodClique` and pod in that replica without the PCSG controller ever watching Pods or Grove knowing about Snapshot.

### Status changes

Added to `PodCliqueSetStatus`, `PodCliqueScalingGroupStatus` and `PodCliqueStatus`:

```go
// SucceededReplicas and FailedReplicas count completed replicas: terminal, with no restart left.
SucceededReplicas int32 `json:"succeededReplicas"`
FailedReplicas    int32 `json:"failedReplicas"`
// HeldReplicas counts terminal replicas that cannot restart because an ancestor is Completed.
HeldReplicas int32 `json:"heldReplicas"`
// ReplicaRestarts is the total number of replica restarts since the resource was last (re)created.
ReplicaRestarts int64 `json:"replicaRestarts"`
// RestartCount is the number of resource-scope gang restarts performed.
RestartCount int32 `json:"restartCount"`
// CompletedAt is when the Completed condition became True; ttlAfterFinished (when set) is measured from it.
CompletedAt *metav1.Time `json:"completedAt,omitempty"`
```

There is no `phase` field, and every status field is O(1) in the number of replicas.

Conditions:

| Condition | True | False | Unknown |
|---|---|---|---|
| `Succeeded` (new) | Terminal state `Succeeded` | Terminal state `Failed` | Not terminal |
| `Completed` (new) | Terminal with the restart limit exhausted | Not terminal, restarting, or held by a completed ancestor | — |
| `MinAvailableBreached` (existing) | Available replicas below `availability.minReplicas` | At or above it, or `availability` is nil (permanently False) | Not yet first scheduled (PodClique) or first available (PCSG, PCS), or update in progress (as today) |
| `MinSucceededAchieved` (new) | Any rule in `completion.success` is satisfied (`|Succeeded ∩ T_i| ≥ M_i` and `R_i ⊆ Succeeded`) | Every rule in `completion.success` is permanently impossible (`|Failed ∩ T_i| > |T_i| − M_i` or `R_i ∩ Failed ≠ ∅`) | Neither yet, or `completion` is nil (permanently Unknown) |
| `GangRestartInProgress` (new; generalizes `GangTerminationInProgress`) | A gang restart is in flight, until all replicas are recreated | Otherwise | — |

Reasons:

| Condition | Status | Reasons |
|---|---|---|
| `Succeeded` | `True` | `MinSucceededAchieved` |
| `Succeeded` | `False` | `BreachToleranceExceeded`, `MinSucceededBreached`, `PodFailurePolicyMatched` |
| `Succeeded` | `Unknown` | `InProgress` |
| `Completed` | `True` | `RestartLimitExhausted`, `PodFailurePolicyMatched` |
| `Completed` | `False` | `InProgress`, `Restarting`, `AncestorCompleted` |
| `MinAvailableBreached` | `Unknown` | `AwaitingInitialSchedule` (PodClique), `AwaitingInitialAvailability` (PCSG, PCS), `UpdateInProgress` |
| `MinSucceededAchieved` | `True` | `MinSucceededAchieved` |
| `MinSucceededAchieved` | `False` | `MinSucceededBreached` |
| `MinSucceededAchieved` | `Unknown` | `InProgress`, `NotConfigured` |
| `GangRestartInProgress` | `True` | `GangRestarting` |
| `GangRestartInProgress` | `False` | `NotInProgress` |

The condition messages carry the matching or failing rule details, counts, failed required indexes, or matched Pod condition, for example `"rule 0 satisfied: 8/10 replicas succeeded (minSucceeded 8)"`, `"all completion.success rules impossible (rule 0: required replica index 0 completed Failed)"`, or `"pod worker-2 matched podFailurePolicy rule 0 (FailAndCompleteResource: nvidia.com/GroupRestoreFailed=True)"`.

### Per-replica state

Each controller already lists a replica's objects through its informer cache in every reconcile. Most per-replica state can therefore be **recomputed** rather than stored:

- A replica's live state (pending, running, `Succeeded`, `Failed`) follows from its children's states and the replica policies.
- The aggregate counts in primary resource status (`succeededReplicas`, `failedReplicas`, `heldReplicas`, `replicaRestarts`) are recomputed on every reconcile.

Only a small set of facts must survive across reconciles and crashes and cannot be recomputed from live children alone:

- **Restart count**, needed when the replica restart policy is `Limit`.
- **In-flight restart phase**, needed to drive delete-and-recreate idempotently across crashes without stamping incarnation annotations on children or losing restart counts.
- **Completion (`terminalState` and `completedAt`)**, which records that a replica has exhausted its restart limit, its outcome, when it completed (from which `ttlAfterFinished` is measured when set), and that its index must not be recreated after its children are deleted.

To store these facts without growing primary resource status, without hitting etcd's 1.5 MiB per-object limit, and without leaving finalizer-pinned `Terminating` Pods or PodCliques behind, Grove introduces three sharded per-level CRDs in `grove.io/v1beta2` (Phase 2):

| Owning resource | Shard CRD | Deterministic shard name |
|---|---|---|
| PodCliqueSet | `PodCliqueSetRuntimeInfoShard` | `<pcs-name>-runtime-shard-<shard-no>` |
| PodCliqueScalingGroup | `PodCliqueScalingGroupRuntimeInfoShard` | `<pcsg-name>-runtime-shard-<shard-no>` |
| PodClique | `PodCliqueRuntimeInfoShard` | `<pclq-name>-runtime-shard-<shard-no>` |

**Sharding and lazy creation.** Each shard covers a fixed, contiguous range of `1000` replica indices by default (`shard-0` covers `[0, 999]`, `shard-1` covers `[1000, 1999]`, and in general `shardNo = index / shardSize` with default `shardSize = 1000`), sized from `maxReplicasPerShard * runtimeInfoEntrySize` to leave ample headroom below etcd's 1.5 MiB object limit even as future per-replica fields are added and to keep reconcile patch payloads small. Because the shard name is deterministic from the owning resource's name and `shardNo`, controllers look up a shard directly with `Get`. Every shard carries a controller `OwnerReference` back to its owning resource for automatic garbage collection. Shards are created **lazily** only when a resource has replica state to persist (for example, when a `Limit` restart policy applies or a replica enters a restart or completes), so default long-running workloads with `Always` policies create zero shards and incur zero extra writes. Making `shardSize` configurable in the future (for example via operator configuration) is straightforward as long as the effective `shardSize` is recorded immutably per owning resource instance on creation (or migrated explicitly), so changing the global default never re-maps existing replicas to different shard numbers.

**Shard API shape.** All three Kinds follow the same structure (illustrated for `PodCliqueSetRuntimeInfoShard`; `PodCliqueScalingGroupRuntimeInfoShard` and `PodCliqueRuntimeInfoShard` use the same `Status` schema and level-appropriate `Spec`):

```go
type PodCliqueSetRuntimeInfoShard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec holds desired per-replica runtime metadata (extensible for future use cases such as
	// ControllerRevision pinning and per-replica deletionCost during scale-in).
	// +optional
	Spec PodCliqueSetRuntimeInfoShardSpec `json:"spec,omitempty"`
	// Status holds controller-maintained per-replica restart and completion state.
	// +optional
	Status PodCliqueSetRuntimeInfoShardStatus `json:"status,omitempty"`
}

type PodCliqueSetRuntimeInfoShardSpec struct {
	// ReplicaRuntimeInfos carries optional desired runtime metadata keyed by replica index.
	// Reserved for companion features (revision pinning, deletion cost); not populated by GREP-0877.
	// +listType=map
	// +listMapKey=index
	// +optional
	ReplicaRuntimeInfos []PodCliqueSetReplicaRuntimeInfo `json:"replicaRuntimeInfos,omitempty"`
}

type PodCliqueSetReplicaRuntimeInfo struct {
	Index        int32  `json:"index"`
	Revision     string `json:"revision,omitempty"`
	DeletionCost *int32 `json:"deletionCost,omitempty"`
}

// RuntimeInfoShardStatus is shared across PodCliqueSetRuntimeInfoShard,
// PodCliqueScalingGroupRuntimeInfoShard and PodCliqueRuntimeInfoShard.
type PodCliqueSetRuntimeInfoShardStatus struct {
	// ReplicaStates is a sparse list keyed by replica index. Only replicas with a non-zero
	// restart count, an in-flight restart, or a completed terminal state have an entry.
	// +listType=map
	// +listMapKey=index
	// +optional
	ReplicaStates []ReplicaRuntimeState `json:"replicaStates,omitempty"`
}

// +kubebuilder:validation:Enum={Deleting,Creating}
type ReplicaRestartPhase string

const (
	ReplicaRestartPhaseDeleting ReplicaRestartPhase = "Deleting"
	ReplicaRestartPhaseCreating ReplicaRestartPhase = "Creating"
)

// +kubebuilder:validation:Enum={Succeeded,Failed}
type ReplicaTerminalState string

type ReplicaRuntimeState struct {
	// Index is the replica index within the owning resource.
	Index int32 `json:"index"`
	// RestartCount is the number of replica restarts performed for this index.
	// +optional
	RestartCount int32 `json:"restartCount,omitempty"`
	// RestartPhase tracks an in-flight replica restart across delete and recreate (Deleting -> Creating -> "").
	// Omitted when no restart is in progress.
	// +optional
	RestartPhase ReplicaRestartPhase `json:"restartPhase,omitempty"`
	// TerminalState records that this replica has exhausted its restart limit (Succeeded or Failed)
	// and must not be recreated.
	// +optional
	TerminalState ReplicaTerminalState `json:"terminalState,omitempty"`
	// CompletedAt is when TerminalState was recorded; per-replica ttlAfterFinished (when set) is measured from it.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}
```

**Crash-safe replica restarts (no finalizers, no child annotations).** Because member PodCliques, standalone PodCliques, and PCSGs have deterministic names, old and new objects at the same index cannot coexist in the API server. Using `restartPhase` in the shard `Status` makes replica restarts uniform and crash-safe at all three levels (Pods, PCSG replicas, and PCS replicas) without adding incarnation annotations to children or finalizers to carriers:

1. **Enter restart:** before deleting any child, Grove increments `restartCount` and sets `restartPhase: Deleting` in the replica's shard `Status`.
2. **`Deleting` phase:** Grove deletes all children of that replica (for Pods, stamping `grove.io/deletion-reason: Restart` first; for a PCS replica, also resetting/recreating its `PodGangMap`). If the controller crashes mid-delete, the next reconcile sees `restartPhase: Deleting`, finishes deleting any remaining children, and does not double-increment `restartCount`. Once zero children exist for that index, Grove transitions `restartPhase` to `Creating`.
3. **`Creating` phase:** Grove creates all expected children for that index. If the controller crashes after creating some or all new children and before clearing `restartPhase`, the next reconcile sees `restartPhase: Creating`, creates only any still-missing children (never deleting the newly created ones), and clears `restartPhase` once all expected children exist.

**Clean completion and TTL cleanup (no zombie `Terminating` objects).** When a replica exhausts its restart limit:

1. Grove records `terminalState` (`Succeeded` or `Failed`) and `completedAt: now` in the replica's shard `Status`, and sets the Completed annotation `grove.io/completed: "true"` on its live immediate children so descendant controllers continue to suppress restarts in O(1) without reading parent shards.
2. When `ttlAfterFinished` is nil (the default), automatic cleanup is disabled: Grove keeps the children in place indefinitely without restarting them and without scheduling a TTL requeue, until deleted externally, recreated by an ancestor restart, cleaned up by an ancestor's own `ttlAfterFinished`, or cleaned up after `ttlAfterFinished` is later set on the resource.
3. When `ttlAfterFinished` is explicitly set on the resource: while `now < completedAt + ttlAfterFinished`, Grove keeps the children inspectable and requeues for the remaining TTL; once `now >= completedAt + ttlAfterFinished`, if any live children remain for that index, Grove deletes them normally — with no `grove.io/replica-accounting` finalizer — so Pods, member PodCliques, standalone PodCliques, PCSGs, and owned resources such as `ResourceClaim`s are garbage-collected cleanly and zero permanently `Terminating` objects remain. Because the shard durably records `terminalState` for that index, the owning controller never recreates it, and once no live children remain the TTL step is a no-op (no separate `childrenDeleted` boolean is needed).

**Ancestor and gang restarts reset the shards.** A resource gang restart or a restart of any ancestor deletes or clears the affected shards alongside the old children. The new incarnation starts with empty shards and zero restart counts. `PodGangMap` is no longer overloaded to store PCS replica restart counts.

### Pod deletion attribution

Rule 5b.iii makes an externally deleted pod a `Failed` PodClique replica, so Grove has to tell its own deletions apart from external ones. Before Grove deletes a pod (replica or gang restart, TTL, scale-in or rolling update), it sets the annotation `grove.io/deletion-reason: <Restart|TTL|ScaleIn|Update>` on the pod. When a pod of a non-terminal replica becomes `Terminating` without that annotation, or an expected non-completed index has no live pod and is not in an active `restartPhase` (`Deleting` or `Creating`) in `PodCliqueRuntimeInfoShard`, the replica becomes `Failed` and its `onFailure` policy decides whether a new pod is created. Grove's own deletions never make a replica terminal.

If a pod vanishes without a trace — for example through force deletion (`--grace-period=0`) or garbage collection while the operator is down — the index is missing while its shard entry has neither `terminalState` nor an active `restartPhase`. Grove treats the index as externally deleted: under the LR default (`onFailure: Always`) the pod is recreated immediately; under `Limit` a restart is consumed (or the replica completes `Failed` if the limit is exhausted). Because `restartPhase` is persisted in `PodCliqueRuntimeInfoShard` *before* Grove deletes a restarting pod, a crash between deleting the old pod and creating its replacement is never mis-attributed as an external deletion.

### Semantics clarified by this GREP

Applying the rules to the current controllers exposes several details the rules leave to the design. This GREP resolves them as follows.

1. **Only completed children and replicas count.** Rules 3c, 3d and 4a count only completed terminal states. A terminal child that restarts becomes non-terminal again almost at once (rule 2j), so counting it would depend on reconcile timing, and two levels could restart for the same failure. Replica `success` and `failure` rules therefore see a child resource as `Succeeded` or `Failed` only once it has `Completed=True`. Within one controller the order is explicit: in each reconcile, Grove first decides every replica restart, then evaluates the resource, so `MinSucceededAchieved` counts only completed replicas. Availability (rule 4b) still counts every terminal replica as unavailable.
2. **Checking the ancestors.** A controller reads at most three objects from its informer cache to check rules 3f.iii and 4c.iii: the resource itself (its `Completed` condition and Completed annotation), its PCSG for a member PCLQ, and its PCS. A completed PCS replica is visible below it through the Completed annotation on its PCSGs and standalone PCLQs, and a completed PCSG replica through the annotation on its member PCLQs. No controller needs to write to objects it does not own, except for the annotation on direct children.
3. **External pod deletion is a replica failure.** Rule 5b.iii makes the PodClique replica `Failed`, and its `onFailure` policy decides whether the pod is recreated and whether a restart is consumed. This covers eviction, preemption and node loss. Grove's own deletions are excluded (see [Pod deletion attribution](#pod-deletion-attribution)). Deleting the pod of a replica that is already terminal or completed does not change its state.
4. **PodClique replicas follow pod phase, external deletion, and `podFailurePolicy`.** Rule 5b maps pod phases and `podFailurePolicy` directly to replica/resource failure states, so `replica.success` and `replica.failure` (which match child Grove resources by name) are rejected on a PodClique. A pod that ends in phase `Failed`, for example after an out-of-memory kill with `restartPolicy: Never`, makes the replica `Failed`. Targeting or requiring specific pod indexes to succeed for a PodClique as a whole is a resource-scope completion policy and uses `completion.success[].target` and `completion.success[].requiredIndexes` instead. Matching custom or built-in Pod conditions uses `podFailurePolicy` (clarification 16).
5. **Unified child availability (LR and CA children).** A child resource's availability to its parent is defined uniformly by its mode:
   - **CA child:** counts as available unless it has completed `Failed`. A running or `Succeeded` CA child — including after `ttlAfterFinished` (when set) deletes its pods — therefore never reduces its LR parent's availability (see [Mixed-mode resources](#mixed-mode-resources)).
   - **LR child with `availability` set:** counts as available for `MinAvailableBreached` unless it is `Failed`, or its `MinAvailableBreached` is `True` or still in an awaiting state (clarification 15); `Unknown (UpdateInProgress)` still counts as available. For parent `availableReplicas` status counts and PCSG replica ready checks, the child must have at least `availability.minReplicas` ready replicas (while a PodClique's own `MinAvailableBreached` continues to count `readyOrStartingPods`, as today).
   - **LR child with `availability: nil`:** its own `MinAvailableBreached` is permanently `False`, while its parent evaluates both availability and `availableReplicas` against a ready threshold of `init.minReplicas`, so a child with zero ready pods does not falsely report as available.
6. **`MinAvailableBreached` during updates.** A non-terminal resource may have `MinAvailableBreached=True` for up to `breachTolerance` (rule 3a.i). As today, the condition is `Unknown` with reason `UpdateInProgress` while an update is in progress, which suspends the tolerance timer. A resource that has not left its awaiting state (clarification 15) keeps its awaiting reason during an update, so the update does not count as its first availability.
7. **Rule evaluation (`OR` across rules, `All`/`Any` within a rule) and precedence.**
   - At **resource scope**, `completion.success` is `OR`-ed across rules: `MinSucceededAchieved=True` once any rule is satisfied, and `False` once every rule is permanently impossible. Because a satisfied rule can never be permanently impossible (rule 2k), `True` and `False` are strictly mutually exclusive.
   - At **replica scope**, `replica.success` and `replica.failure` are decoupled `OR`-ed rule lists applicable to **both LR and CA** PCS and PCSG resources (evaluation depends only on children completing `Succeeded` or `Failed` under their own restart policies). Within a rule, `operator: All` requires every active child in `target` (or all children if `target` is nil) to match, and `operator: Any` requires at least one. Because `success` and `failure` may target different subsets of children, both can be satisfied in the same reconcile (for example, `leader` completes `Succeeded` in the same reconcile that a `worker` completes `Failed`). **Failure takes precedence over Success** in that case; once a replica becomes terminal in an earlier reconcile, terminal states remain sticky (rule 2k), so a subsequent opposite event is ignored. Children not referenced by any rule still get recreated on replica restart and deleted on TTL expiry when `ttlAfterFinished` is set.
8. **Scaled-to-zero children** are skipped per rule when forming each `replica.success` or `replica.failure` rule's active child set (both when `target` is nil and when `target` is non-nil), consistent with today's `MinAvailableBreached` handling. They neither block an `All` rule nor trigger an `Any` rule. If skipping scaled-to-zero children leaves a rule's active child set empty, that rule evaluates to `false` (never vacuously `true`).
9. **Restart limits are per replica index** for replica restarts and per resource for gang restarts. Counters reset when an ancestor restarts.
10. **A gang restart supersedes replica restarts.** If a resource gang-restarts, replica restarts pending in the same reconcile are dropped and no replica restart is counted. Likewise, a child whose parent replica is being recreated is deleted, and its own restart is moot.
11. **A completed resource or replica stops managing what is below it.** Its terminal descendants are held, and its non-terminal descendants keep running, without restarts, until an ancestor restart recreates them, an explicit `ttlAfterFinished` expires, or the workload is deleted. This is what Story 4 and coordinated checkpointing workflows need.
12. **The update strategy stays on the PCS, and the minimum update unit lives in `rollingUpdate`.** A Coherent update coordinates all components of a PCS replica, so `updateStrategy` remains a single PCS-level setting. `rollingUpdate.minReplicas` exists only where `rollingUpdate` does, on standalone PodCliques and PCSGs, and is only allowed when `updateStrategy.type` is `Coherent`. It is rejected under `RollingRecreate` and `OnDelete`. A PCSG member PodClique has no `rollingUpdate`. When a PCSG replica is rolled, the per-member threshold in the replica's updated and ready checks keeps today's behaviour: it is the member's legacy `minAvailable`. `v1beta2` carries that value as the member's `init.minReplicas`, which conversion sets to `minAvailable` and which defaults the same way for new objects.
13. **TTL is disabled by default and never inherited.** `ttlAfterFinished` defaults to `nil` at every level (PCS, PCSG, and PCLQ), matching Kubernetes `batch/v1.Job.spec.ttlSecondsAfterFinished`, and is never inherited from a parent resource. Any resource that wants automatic cleanup of its completed replicas or itself must set `ttlAfterFinished` explicitly on its own `termination` spec (for example, `0s` for immediate cleanup or `4h` for post-mortem inspection). Leaving `ttlAfterFinished` unset ensures that sibling pods or child resources are never deleted prematurely while an external controller is still observing outcomes (for example, coordinated multi-pod checkpointing where one pod may become `Failed` while sibling pods are still checkpointing and an external controller owns workload deletion). Because `ttlAfterFinished` is mutable, it can also be set after completion to trigger cleanup. When an ancestor explicitly sets `ttlAfterFinished` and completes, deleting the ancestor's children cascades to descendants regardless of whether those descendants set `ttlAfterFinished`.
14. **Ready threshold fallback to `init.minReplicas`.** Under the unified child availability rule of clarification 5, an LR PodClique or PCSG's ready threshold is `availability.minReplicas` when `availability` is set (matching legacy `minAvailable` for converted objects) and falls back to `init.minReplicas` when `availability` is nil. This is the same per-member threshold that clarification 12 uses for the PCSG replica updated and ready checks, and does not apply to CA children (which stay available unless `Failed`).
15. **`MinAvailableBreached` records whether breach evaluation has started.** Rule 3a.ii is tracked in the condition itself, with no extra status field. It replaces today's `WasPCLQEverScheduled` check and `WasPCSGEverHealthy` heuristic, and applies only when `availability` is set, since otherwise the condition is permanently `False`.
    - A PodClique leaves `AwaitingInitialSchedule` once at least `init.minReplicas` of its pods are scheduled, which is today's gate. A clique that is scheduled but never becomes ready therefore still breaches and fails after `breachTolerance`. The tolerance is measured from that first schedule, while today it runs from about creation, so such a clique fails later by its scheduling wait, never earlier.
    - A PCSG or PCS leaves `AwaitingInitialAvailability` the first time it has at least `availability.minReplicas` available replicas. Unlike the 5-second grace heuristic in `WasPCSGEverHealthy`, an `Unknown` to `True` transition no longer counts as having been healthy.
    - A resource scaled to zero before it leaves the awaiting state stays in it rather than reporting `False`.
    - A resource-scope restart returns the condition to the awaiting state. Recreated children start in it.
    - On upgrade, the first reconcile carries existing state over: a PodClique with `status.lastScheduled` set, or a PCSG that passes `WasPCSGEverHealthy`, is treated as having left the awaiting state, so running workloads keep their breach evaluation.
16. **`podFailurePolicy` evaluation, precedence, and controller isolation.**
    - **Eligibility:** Evaluated on live pods of a `PodClique` that are not completed in `PodCliqueRuntimeInfoShard`, not in an active `restartPhase` (`Deleting`/`Creating`), not marked with `grove.io/deletion-reason`, and not in phase `Succeeded`. Unlike Kubernetes `Job.spec.podFailurePolicy`, it applies to pods in **any non-`Succeeded` phase (`Pending`, `Running`, or `Failed`)** on **both LR and CA PodCliques** regardless of `podSpec.restartPolicy` (`Always`, `Never`, or `OnFailure`).
    - **Rule order and multi-pod precedence:** Within a rule, all `onPodConditions` entries are `AND`-ed; across `rules`, rules are evaluated in list order and the first matching rule wins for a pod. Across pods in the same reconcile, any resource-scope action (`FailResource`, `FailAndCompleteResource`, `FailAndRestartResourceIgnoreCount`) supersedes replica-scope actions (`FailReplica`, `FailAndCompleteReplica`, `FailAndRestartReplicaIgnoreCount`), consistent with clarification 10. If multiple pods match different resource-scope actions in the same reconcile, the action from the lowest rule index in `podFailurePolicy.rules` wins deterministically.
    - **Ancestor suppression:** Rules 3f.iii and 4c.iii still apply unconditionally — if the PodClique or any ancestor has `Completed=True` or `grove.io/completed: "true"`, no restart executes even for `FailAndRestartResourceIgnoreCount` or `FailAndRestartReplicaIgnoreCount` (the resource or replica is held instead).
    - **Controller isolation and Pod watch predicate:** Placing `podFailurePolicy` on `PodClique` (and using `FailAndCompleteResource` to escalate to a parent PCSG or PCS replica) keeps Grove's strict 1-level-down controller isolation (`podcliquescalinggroup-controller` and `podcliqueset-controller` never watch `corev1.Pod`). In `operator/internal/controller/podclique/register.go`, `hasPodStatusChanged()` is updated to detect any Pod condition addition, removal, or `Status` transition (not only `PodReady` and `PodScheduled`).

### Defaults

Defaulting materializes explicit values into the stored object, so `kubectl get -o yaml` always shows the effective policy.

| Field | LR resource | CA resource |
|---|---|---|
| `podSpec.restartPolicy` (PCLQ) | `Always` when omitted (`Always`, `Never`, or `OnFailure` allowed; explicit values preserved) | `Never` when omitted (`Always`, `Never`, or `OnFailure` allowed; explicit values preserved; `Always` emits an admission warning) |
| `availability` | nil (always set on objects converted from `v1alpha1` or `v1beta1`) | nil (required) |
| `availability.minReplicas`, `breachTolerance` | `1` (on PCS, PCSG and PCLQ), `4h` | — |
| `completion` | nil (it is what makes the resource LR) | When `completion.success` is empty/nil, defaults to `[{minSucceeded: spec.replicas}]` (all replicas `[0, spec.replicas-1]`); within each rule, `target` defaults to `[0, spec.replicas-1]` and `minSucceeded` defaults to `len(target)`. Also filled in on every descendant of a CA resource that omits `completion` |
| `replica.success` (PCS and PCSG only) | `[{operator: All}]` over all children (each rule's `operator` defaults to `All`; `target: nil` spans all children) | Same as LR |
| `replica.failure` (PCS and PCSG only) | `[{operator: Any}]` over all children (each rule's `operator` defaults to `Any`; `target: nil` spans all children) | Same as LR |
| `podFailurePolicy` (PCLQ only) | nil (when set, each `onPodConditions[].status` defaults to `"True"`) | Same as LR |
| `init.minReplicas` (PCSG and PCLQ only) | `availability.minReplicas` if set, else `1` | `spec.replicas` |
| `rollingUpdate.minReplicas` (standalone PCLQ and PCSG only) | Under `Coherent`: `availability.minReplicas` if set, else `1`. Not allowed under other strategies | Under `Coherent`: `1` |
| `rollingUpdate.maxUnavailable` (standalone PCLQ and PCSG only) | Resolved at runtime when nil: `rollingUpdate.minReplicas` under `Coherent`, `1` under `RollingRecreate` (as in PR #1017) | Same as LR |
| `updateStrategy.type` (PCS only) | `RollingRecreate` (unchanged) | `RollingRecreate` (unchanged) |
| `autoScalingConfig.minReplicas` (standalone PCLQ and PCSG, when `autoScalingConfig` is set) | `availability.minReplicas` if set, else `1` (matches `v0.2.0-beta1` defaulting to `minAvailable` in `v1alpha1` and `v1beta1`) | — (CA resources reject `autoScalingConfig`) |
| `resource.restart`, `replica.restart` | `{onSuccess: Always, onFailure: Always}` | `{onSuccess: {Limit, 0}, onFailure: {Limit, 0}}` |
| `RestartPolicy.limit` | `0` | `0` |
| `ttlAfterFinished` | nil (disabled; not inherited from parent) | nil (disabled; not inherited from parent) |

### Validation

- `1 ≤ availability.minReplicas ≤ init.minReplicas ≤ replicas`, and `1 ≤ rollingUpdate.minReplicas ≤ min(init.minReplicas, replicas)` on PCSG and PCLQ. On a PCS, `1 ≤ availability.minReplicas ≤ spec.replicas`. `replicas` is the template's, and these rules hold on every write. A live LR PodClique or PCSG can still be scaled below `init.minReplicas` or `rollingUpdate.minReplicas` through `/scale`, down to the scale guard's floor.
- `autoScalingConfig.minReplicas ≥ availability.minReplicas`, or `≥ 1` when `availability` is nil (today it is `≥ minAvailable`).
- For each rule in `completion.success`:
  - `target`, when non-nil, must be non-empty (`MinItems=1`); each entry must parse as a single non-negative decimal integer (`"i"`) or inclusive range (`"start-end"` with `start ≤ end`), every referenced index must lie in `[0, spec.replicas − 1]`, and no index may be duplicated or covered by overlapping ranges. When nil, the rule's target set is all `[0, spec.replicas − 1]`.
  - `requiredIndexes`, when non-nil, must be non-empty (`MinItems=1`); each entry must parse as `"i"` or `"start-end"` with no duplicates or overlaps, and every referenced index must be contained within the rule's target set.
  - `minSucceeded` (defaulting to `len(target)`) must be an integer in `[max(1, len(required)), len(target)]` or a percentage in `[1%, 100%]` of `len(target)` rounded up whose resolved value is at least `len(required)`.
- The existing `RollingUpdateConfiguration` rules stay, with `minReplicas` taking the place of `minAvailable`:
  - `rollingUpdate` is rejected on a PodClique template that is a member of a PCSG.
  - `rollingUpdate.maxUnavailable` must be an integer `≥ 1` or a percentage in `[1%, 100%]`. There is no upper bound against `replicas` ([#884](https://github.com/ai-dynamo/grove/pull/884)): the live PodClique or PCSG is scaled independently of the template through `/scale`, and the controllers already cap disruption at the replicas that remain.
  - Under `Coherent`, the resolved `rollingUpdate.maxUnavailable` must be at least `rollingUpdate.minReplicas`. Admission resolves a percentage against the template's `spec.replicas`. Because a percentage changes with scaling, the controllers resolve it against the live `spec.replicas` and use `max(resolved maxUnavailable, effectiveMinReplicas)` at run time.
  - `rollingUpdate.minReplicas` is only allowed when `updateStrategy.type` is `Coherent`. It is rejected under `RollingRecreate` and under `OnDelete`, where all of `rollingUpdate` is rejected, as today.
- `RestartPolicy.limit` is only allowed with `policy: Limit`, and must be `≥ 0`. `ttlAfterFinished`, when non-nil, must be `≥ 0`.
- `replica.success` and `replica.failure` are rejected on a PodClique, and allowed on both LR and CA PCS and PCSG resources.
- For each rule in `replica.success` or `replica.failure` on a PCS or PCSG: `operator` must be `All` or `Any` (defaulting to `All` on `success`, `Any` on `failure`); when `target` is non-nil, it must be non-empty (`MinItems=1`), contain no duplicates, and every entry must name an existing direct child of the replica at that level (standalone PodClique or PCSG names on a PCS; member PodClique names on a PCSG).
- `podFailurePolicy` is allowed on both LR and CA `PodClique`s and rejected on `PodCliqueSet` and `PodCliqueScalingGroup`. When non-nil: `rules` must contain between 1 and 20 items (`MinItems=1`, `MaxItems=20`); each rule must specify a valid `action` (`FailResource`, `FailAndCompleteResource`, `FailReplica`, `FailAndCompleteReplica`, `FailAndRestartResourceIgnoreCount`, or `FailAndRestartReplicaIgnoreCount`) and a non-empty `onPodConditions` list (`MinItems=1`) where every entry has a non-empty `type`, a valid `status` (`True`, `False`, or `Unknown`, defaulting to `True`), and no duplicate `type` within the same rule.
- **Mode inheritance:** every descendant of a CA resource must be CA. Because the defaulting webhook fills in `completion` on descendants that omit it, this only rejects descendants that declare LR-only fields (`availability` or `autoScalingConfig`/`scaleConfig`) — not based on `podSpec.restartPolicy`.
- **LR mixed-mode safety:**
  - An LR resource whose replicas have *only* CA children is rejected; it should declare `completion` itself.
  - On a mixed-mode LR resource (having both LR and CA children), if any rule in `replica.success` can be satisfied by CA children alone (an `All` rule whose `target` contains only CA children, or an `Any` rule whose effective `target` includes any CA child) **and** `replica.restart.onSuccess` is `Always`, admission rejects it to prevent an infinite recreate loop once those CA children finish. Setting `replica.restart.onSuccess` to `Limit` is permitted, allowing an LR replica to intentionally complete when its CA children complete.
- **A CA resource:**
  - rejects `availability`;
  - rejects `autoScalingConfig`/`scaleConfig`;
  - makes `spec.replicas` immutable after creation (both PCS template edits and `/scale` subresource writes on CA PCS, PCSG and PCLQ are rejected, so `completion.success` thresholds and shard ranges cannot drift mid-run).
- **`podSpec.restartPolicy` on `PodClique`s:** both LR and CA `PodClique`s accept any valid Kubernetes `podSpec.restartPolicy` (`Always`, `Never`, or `OnFailure`), and admission preserves explicit values verbatim (removing the legacy `v1alpha1`/`v1beta1` validator warning in `v1beta2`). Resource mode is determined solely by `termination.resource.completion != nil`.
- **Warnings:** a CA PCS whose resolved `resource.restart.onSuccess` is `Always` gets an admission warning that it will never complete. A CA child of an LR parent with `onSuccess: Always` at either scope gets a warning that it re-runs for as long as its parent runs. A CA `PodClique` that explicitly sets `podSpec.restartPolicy: Always` gets an admission warning that kubelet never transitions such pods to phase `Succeeded`, so the `PodClique` cannot reach `MinSucceededAchieved=True` on its own.
- **Mutable minimum fields.** `init.minReplicas`, `availability.minReplicas` and `rollingUpdate.minReplicas` can be changed independently in `v1beta2`. Each change is validated again against the rules above. So lowering `init.minReplicas` below `rollingUpdate.minReplicas` must lower the unit in the same edit. When `autoScalingConfig` is set, raising `availability.minReplicas` above its `minReplicas` must raise that too. When `autoScalingConfig` is nil, `availability.minReplicas` can change on its own.
  - **`init.minReplicas`** fixes the gang shape: the PodGang minimums, the PodGangMap layout and the startup dependency counts in the pods. These cannot change in place. A change to a clique template or a PCSG config therefore recreates each PCS replica, one at a time, reusing the structural PCS replica recreation orchestrator introduced for mutable `minAvailable` in PR #1017, and starts the next only once the recreated replica is available again. This applies under every update strategy, including `OnDelete`, and is disruptive by design. Gang termination is suspended while it runs, and a recreated replica comes up at the newest pod templates.
  - **`availability.minReplicas`** is updated in place on every PodClique and PCSG of the template, including replicas that a `Coherent` update has not reached yet. No pod is restarted. `MinAvailableBreached` is evaluated against the new floor: raising it above what is available sets the condition `True`, and gang termination follows after `breachTolerance`. Lowering it can clear a breach.
  - **`rollingUpdate.minReplicas`** takes effect at the next `Coherent` update and is not part of any pod-template or generation hash, so changing it rolls no pods. It cannot be changed while a `Coherent` update is in progress, so that one update always uses one unit. For the same reason, `updateStrategy.type` cannot be changed away from `Coherent` while such an update is in progress.
  - Requests made through `v1alpha1` or `v1beta1` continue to expose only `minAvailable`; changing `minAvailable` updates all three fields together through conversion and triggers PCS replica recreation as in PR #1017.
- **Immutable fields:** `completion` (including `completion.success`), `replica.success`, `replica.failure`, `podFailurePolicy`, and `spec.replicas` on CA resources are immutable. Adding or removing `availability` is rejected, because it switches gang termination on or off for the resource. Because `rollingUpdate.minReplicas` is only allowed under `Coherent`, a request that changes `updateStrategy.type` to `Coherent` may add it (otherwise the defaulting webhook fills it in), and a request that changes it away from `Coherent` must remove it.
- **Mutable fields:** restart specs, `breachTolerance` and `ttlAfterFinished`. `rollingUpdate.maxUnavailable` and `rollingUpdate.progressDeadline` stay mutable, as in `v1beta1`.
- **Scale guard:** on LR resources, `spec.replicas` must be `0` or `≥ availability.minReplicas` (today it is `≥ minAvailable`); when `availability` is nil, the floor is `1`, as for `autoScalingConfig.minReplicas`. On CA resources, `/scale` changes are rejected. When an LR resource is scaled below `init.minReplicas`, the anchor `PodGroup.minReplicas` is clamped to `min(init.minReplicas, replicas)`, base-anchor PCSG replica indices in `PodGangMap` are drained (and re-added on scale-out), and `startsAfter` dependency counts are clamped to live gang pod counts. When an LR component is scaled below `rollingUpdate.minReplicas`, a `Coherent` update clamps its effective MVU unit to `min(rollingUpdate.minReplicas, liveReplicas)` (see [Interaction with existing features](#interaction-with-existing-features)).

### Replica state machine

Applies to a PCLQ replica (pod), a PCSG replica and a PCS replica.

```mermaid
stateDiagram-v2
  [*] --> Pending
  Pending --> Running : ready
  Pending --> Succeeded : success
  Pending --> Failed : failure
  Running --> Succeeded : success
  Running --> Failed : failure
  Succeeded --> Recreating : restart
  Failed --> Recreating : restart
  Recreating --> Pending
  Succeeded --> Completed : limit exhausted
  Failed --> Completed : limit exhausted
  Succeeded --> Held : ancestor completed
  Failed --> Held : ancestor completed
  Completed --> [*] : TTL
  Held --> [*] : ancestor restart or TTL
```

| Transition | When |
|---|---|
| created → `Pending` | The replica's children are created. Pods are schedule-gated until the PodGang exists. |
| `Pending` → `Running` (ready) | The replica's children are available. |
| `Pending` / `Running` → `Succeeded` (success) | No rule in `replica.failure` is satisfied, and at least one rule in `replica.success` is satisfied over completed `Succeeded` children (default: all active children completed `Succeeded`; empty active child set evaluates `false`; includes replicas that were never ready, such as a fast batch pod exiting 0 or a leader succeeding early). For a PCLQ replica: the pod is in phase `Succeeded`. |
| `Pending` / `Running` → `Failed` (failure) | At least one rule in `replica.failure` is satisfied over completed `Failed` children (default: any active child completed `Failed`; takes precedence over `replica.success` if both match in the same reconcile; includes failures before ready, such as an init failure, a startup crash with `restartPolicy: Never`, an external pod deletion while pending, or a `warmup` failure). For a PCLQ replica: the pod is in phase `Failed`, was deleted outside Grove, or matched a replica-scope `podFailurePolicy` rule (`FailReplica`, `FailAndCompleteReplica`, or `FailAndRestartReplicaIgnoreCount`). |
| → `Recreating` (restart) | `onSuccess` or `onFailure` permits a restart (or `FailAndRestartReplicaIgnoreCount` matched, without incrementing `restartCount`) and no ancestor is completed. The shard records `restartPhase: Deleting` (and `restartCount++` unless `*IgnoreCount`), deletes the old children, transitions to `Creating`, and creates the new children. |
| `Recreating` → `Pending` | All new children exist and `restartPhase` is cleared in the shard. |
| → `Completed` (limit exhausted) | No restart is left (or `FailAndCompleteReplica` matched). The shard records `terminalState` and `completedAt`, and the Completed annotation is set on live children. |
| → `Held` (ancestor completed) | An ancestor has `Completed=True` or the Completed annotation, so no restart happens. |
| `Completed` → end (TTL) | When `ttlAfterFinished` is explicitly set, live children are deleted cleanly after `completedAt + ttlAfterFinished` (no `Terminating` markers); when `ttlAfterFinished` is nil, live children remain in place without restarting until deleted externally or by an ancestor. The shard entry prevents recreation. |
| `Held` → end | An ancestor restart recreates the replica, an ancestor's `ttlAfterFinished` deletes it, or the workload is deleted. |

`Succeeded`, `Failed`, `Held`, `Recreating` and `Completed` are all terminal and count as unavailable (rule 4b). `Recreating` lasts only until the new children exist, after which the replica is non-terminal again (rule 2j). There is no transition between `Succeeded` and `Failed` (rule 2k). Only `Completed` replicas count towards `MinSucceededAchieved` (clarification 1).

### Resource state machine

Applies to a PCLQ, a PCSG and a PCS. The states are not stored. Each is a combination of conditions:

```mermaid
stateDiagram-v2
  [*] --> InProgress
  InProgress --> Breached : breach
  Breached --> InProgress : recovered
  Breached --> Failed : tolerance exceeded
  InProgress --> Succeeded : minSucceeded met
  InProgress --> Failed : minSucceeded impossible
  Succeeded --> GangRestarting : restart
  Failed --> GangRestarting : restart
  GangRestarting --> InProgress
  Succeeded --> Completed : limit exhausted
  Failed --> Completed : limit exhausted
  Succeeded --> Held : ancestor completed
  Failed --> Held : ancestor completed
  Completed --> [*] : TTL
  Held --> [*] : ancestor restart or TTL
```

| Transition | When |
|---|---|
| created → `InProgress` | The resource is created, and `init.minReplicas` replicas are gang-scheduled. |
| `InProgress` → `Breached` (breach) | LR only: `MinAvailableBreached=True`, evaluated only after the resource has been available once. |
| `Breached` → `InProgress` (recovered) | Availability recovers within `breachTolerance`. |
| `Breached` → `Failed` (tolerance exceeded) | `MinAvailableBreached` has been `True` for longer than `breachTolerance`. |
| `InProgress` → `Succeeded` (minSucceeded met) | CA only: `MinSucceededAchieved=True` (any rule in `completion.success` is satisfied: `|Succeeded ∩ T_i| ≥ M_i` and `R_i ⊆ Succeeded`). |
| `InProgress` → `Failed` (minSucceeded impossible) | CA only: `MinSucceededAchieved=False` (every rule in `completion.success` is permanently impossible: `|Failed ∩ T_i| > |T_i| − M_i` or `R_i ∩ Failed ≠ ∅`). |
| `InProgress` / `Breached` → `Failed` (pod failure policy) | PCLQ only (LR or CA): any eligible pod matched a resource-scope `podFailurePolicy` rule (`FailResource`, `FailAndCompleteResource`, or `FailAndRestartResourceIgnoreCount`), bypassing `breachTolerance` and `completion.success`. |
| → `GangRestarting` (restart) | `onSuccess` or `onFailure` permits a restart (or `FailAndRestartResourceIgnoreCount` matched, without incrementing `restartCount`) and no ancestor is completed. |
| `GangRestarting` → `InProgress` | All replicas have been recreated. `restartCount` is incremented (unless `*IgnoreCount`) and replica counters are reset. |
| → `Completed` (limit exhausted) | No restart is left (or `FailAndCompleteResource` matched). `Completed=True`. |
| → `Held` (ancestor completed) | An ancestor has `Completed=True` or the Completed annotation. |
| `Completed` → end (TTL) | When `ttlAfterFinished` is explicitly set, the replicas' children and managed objects are deleted after `ttlAfterFinished`; when `ttlAfterFinished` is nil, they remain in place without restarting until deleted externally or by an ancestor. |
| `Held` → end | An ancestor restart recreates the resource, an ancestor's `ttlAfterFinished` deletes it, or the workload is deleted. |

| State | `Succeeded` | `Completed` | `MinAvailableBreached` | `MinSucceededAchieved` | `GangRestartInProgress` |
|---|---|---|---|---|---|
| InProgress | `Unknown` | `False` (`InProgress`) | `Unknown` (`AwaitingInitialSchedule` / `AwaitingInitialAvailability` before first availability, or `UpdateInProgress` during updates), or `False` once available / when `availability` is nil | `Unknown` | `False` |
| Breached (LR) | `Unknown` | `False` (`InProgress`) | `True` | `Unknown` | `False` |
| Held | `True`/`False` | `False` (`AncestorCompleted`) | frozen | frozen | `False` |
| GangRestarting | `True`/`False` | `False` (`Restarting`) | frozen | frozen | `True` |
| Completed Succeeded (CA) | `True` (`MinSucceededAchieved`) | `True` | `False` | `True` | `False` |
| Completed Failed, LR | `False` (`BreachToleranceExceeded` / `PodFailurePolicyMatched`) | `True` | `True` (or frozen on `PodFailurePolicyMatched`) | `Unknown` | `False` |
| Completed Failed, CA | `False` (`MinSucceededBreached` / `PodFailurePolicyMatched`) | `True` | `False` | `False` (or frozen on `PodFailurePolicyMatched`) | `False` |

The breach-tolerance timer is the `lastTransitionTime` of `MinAvailableBreached`. While an update is in progress, `MinAvailableBreached` is `Unknown` and the timer is suspended, as gang termination is today. While a resource is terminal, its conditions are frozen (rule 2k). A gang restart resets them to their initial values.

### Propagation and evaluation

Each controller evaluates its own resource and replicas, and reads its direct children and its ancestors from the informer cache:

- the PCLQ controller evaluates pods;
- the PCSG controller evaluates member PCLQs;
- the PCS controller evaluates standalone PCLQs and PCSGs.

Two signals cross levels, both written by the level that completes:

- **Upwards**, a child's `Completed=True` together with its `Succeeded` condition, which feeds the parent replica's terminal-state evaluation.
- **Downwards**, the `Completed` condition and the Completed annotation, which stop every restart below.

A failure moves up one level each time a level completes, and stops at the first level that restarts:

```mermaid
flowchart BT
  P["Pod: phase, external deletion, or podFailurePolicy"] --> PR["PCLQ replica"]
  P -->|"resource-scope podFailurePolicy"| PC["PCLQ"]
  PR -->|completed| PC
  PC -->|completed| GR["PCSG replica"]
  GR -->|completed| G["PCSG"]
  G -->|completed| SR["PCS replica"]
  PC -->|"completed (standalone)"| SR
  SR -->|completed| S["PCS"]
```

At each level, a restart recreates what is below it instead:

| Level that restarts | Recreates |
|---|---|
| PCLQ replica | Its pod |
| PCLQ | All its pods |
| PCSG replica | Its member PCLQs |
| PCSG | All its replicas' member PCLQs |
| PCS replica | Its PCSGs and standalone PCLQs |
| PCS | All its replicas' PCSGs and standalone PCLQs |

Per reconcile, for each resource:

```text
held = this resource, or any ancestor, has Completed=True or the grove.io/completed annotation

if GangRestartInProgress=True:
    delete all replicas' children and RuntimeInfoShards
    if any old children or shards still exist: return (requeue until gone)
    recreate all replicas; clear GangRestartInProgress=False
    reset Succeeded=Unknown, MinSucceededAchieved=Unknown, and MinAvailableBreached to awaiting (if availability set)
    return

if Completed=True:
    if ttlAfterFinished != nil and now >= CompletedAt + ttlAfterFinished:
        if any replica children or managed objects still exist: delete them cleanly
        return
    # Retained (ttlAfterFinished is nil) or within TTL window: keep HeldReplicas and RestartSuppressed events current for remaining replicas
    for each replica r that is not completed in its shard:
        # On PCS/PCSG: Failure takes precedence over Success (scaled-to-zero skipped; empty active set -> false).
        # On PodClique: evaluateReplica(r) (pod phase, external deletion, or replica-scope podFailurePolicy).
        if replicaIsTerminal(r):
            count r in HeldReplicas; emit RestartSuppressed (if newly held)
    if ttlAfterFinished != nil:
        requeue at CompletedAt + ttlAfterFinished
    return

# On PodClique, check resource-scope podFailurePolicy rules across eligible pods first
# (non-completed, not in restartPhase, no grove.io/deletion-reason, phase != Succeeded).
# Lowest matching rule index across pods wins and supersedes replica-scope actions in this reconcile.
pfpResourceAction = lowestRuleIndexResourceAction(podFailurePolicy, eligiblePods)
if pfpResourceAction != none:
    if held:
        Completed=False(AncestorCompleted)
    elif pfpResourceAction == FailAndCompleteResource:
        Succeeded=False(PodFailurePolicyMatched); Completed=True(PodFailurePolicyMatched); CompletedAt=now
        if ttlAfterFinished != nil:
            if ttlAfterFinished == 0: delete all replicas' children and managed objects cleanly
            else: requeue at CompletedAt + ttlAfterFinished
    elif pfpResourceAction == FailAndRestartResourceIgnoreCount:
        Succeeded=False(PodFailurePolicyMatched); set GangRestartInProgress=True   # restartCount unchanged
        delete all replicas' children and RuntimeInfoShards
    else: # FailResource -> apply resource.restart.onFailure (including RestartCount)
        Succeeded=False(PodFailurePolicyMatched)
        if restartPermitted(resource.restart, Failed, RestartCount):
            set GangRestartInProgress=True; RestartCount++
            delete all replicas' children and RuntimeInfoShards
        else:
            Completed=True(RestartLimitExhausted); CompletedAt=now
            if ttlAfterFinished != nil:
                if ttlAfterFinished == 0: delete all replicas' children and managed objects cleanly
                else: requeue at CompletedAt + ttlAfterFinished
    return

for each replica r:
    if r is completed in its shard (terminalState set):
        if ttlAfterFinished != nil and live children exist:
            if now >= r.completedAt + ttlAfterFinished:
                delete r's children cleanly
            else:
                requeue at r.completedAt + ttlAfterFinished
        continue
    if r.restartPhase == Deleting:
        delete r's children (stamping grove.io/deletion-reason: Restart on Pods)
        if no children remain for r: set r.restartPhase = Creating
        continue
    if r.restartPhase == Creating:
        create any missing children for r
        if all expected children exist: clear r.restartPhase
        continue
    # On PCS/PCSG: evaluate replica.failure before replica.success (Failure takes precedence over Success).
    # On PodClique: evaluate pod phase / external deletion / replica-scope podFailurePolicy (first matching rule).
    r.terminal, pfpReplicaAction = evaluateReplica(r)
    if r.terminal:
        if held:
            count r in HeldReplicas; emit RestartSuppressed (no restart)
        elif pfpReplicaAction == FailAndCompleteReplica:
            persist r.terminalState = Failed and r.completedAt = now in shard Status
            set grove.io/completed: "true" on r's live children
            if ttlAfterFinished != nil:
                if ttlAfterFinished == 0: delete r's children cleanly
                else: requeue at r.completedAt + ttlAfterFinished
        elif pfpReplicaAction == FailAndRestartReplicaIgnoreCount:
            persist r.restartPhase = Deleting in shard Status   # r.restartCount unchanged
            delete r's children
        elif restartPermitted(replica.restart, r.terminal, r.restartCount):
            persist r.restartCount++ and r.restartPhase = Deleting in shard Status
            delete r's children
        else:
            persist r.terminalState = r.terminal and r.completedAt = now in shard Status
            set grove.io/completed: "true" on r's live children
            if ttlAfterFinished != nil:
                if ttlAfterFinished == 0: delete r's children cleanly
                else: requeue at r.completedAt + ttlAfterFinished

availability: MinAvailableBreached from available (non-terminal, ready) replicas
completion:   MinSucceededAchieved across completion.success rules from completed replicas in shards
              (True if any rule satisfied; False if every rule permanently impossible; else Unknown)
resource.terminal = Failed    if MinAvailableBreached > breachTolerance or MinSucceededAchieved=False
                    Succeeded if MinSucceededAchieved=True
if resource.terminal:
    if held:
        Completed=False(AncestorCompleted)
    elif restartPermitted(resource.restart, resource.terminal, RestartCount):
        set GangRestartInProgress=True; RestartCount++   # incremented once on entry
        delete all replicas' children and RuntimeInfoShards
    else:
        Completed=True; CompletedAt=now
        if ttlAfterFinished != nil:
            if ttlAfterFinished == 0: delete all replicas' children and managed objects cleanly
            else: requeue at CompletedAt + ttlAfterFinished
```

Because deleting deterministic-named children (member PCLQs, standalone PCLQs and PCSGs) spans multiple reconciles, `GangRestartInProgress=True` acts as the multi-reconcile barrier: `RestartCount` is incremented once on entry, deletion runs until all old children and shards are gone, all replicas are recreated, and only then is `GangRestartInProgress` cleared and `MinAvailableBreached` returned to its awaiting state.

### Long-running lifecycle

A disaggregated inference PCS with a standalone `frontend` and a `prefill` PCSG of `{pleader, pworker}`, all with `availability` set. Below the PCS, each resource sets `resource.restart.onFailure: {policy: Limit}`, which keeps today's escalation and is what objects converted from `v1alpha1` or `v1beta1` get:

```yaml
cliques:
  - name: pworker
    spec:
      replicas: 8
      init: {minReplicas: 8}
      termination:
        resource:
          availability: {minReplicas: 6}
          restart: {onFailure: {policy: Limit}}
```

```mermaid
flowchart TD
  A["pworker pod fails or is evicted"] --> B["PCLQ replica Failed"]
  B -->|"replica onFailure: Always"| C["Pod recreated"]
  D["pworker breached longer than breachTolerance"] --> E["pworker completes Failed"]
  E --> F["prefill PCSG replica Failed"]
  F -->|"replica onFailure: Always"| G["PCSG replica recreated"]
  H["prefill PCSG breached longer than breachTolerance"] --> I["prefill completes Failed"]
  I --> J["PCS replica Failed"]
  J -->|"replica onFailure: Always"| K["PCS replica recreated"]
```

1. A `pworker` pod that fails or is deleted externally fails its PodClique replica, and the default `onFailure: Always` recreates the pod at once, as the PodClique does today.
2. If replacements cannot become ready within `breachTolerance` (4h by default), `pworker` turns `Succeeded=False` and, with no restart left, `Completed=True`. Its PCSG replica fails under the default `replica.failure` rule (`[{operator: Any}]` over all children) and restarts, recycling the whole group, as today's PCSG-replica gang termination does. The new member PCLQs start without the Completed condition.
3. If the PCSG as a whole stays breached for longer than its tolerance, the PCSG completes `Failed`, and the PCS replica fails and is recreated, as today's PCS-replica gang termination does.
4. The PCS has no availability policy, so its `Succeeded` condition stays `Unknown` for the life of the service.

With the LR default `Always` on `pworker` instead, step 2 would gang-restart only the `pworker` pods, and the PCSG replica, including `pleader`, would never be recycled.

### Completion-aware lifecycle

The `batch-infer` example from [API changes](#api-changes): a `model` PCSG of 10 replicas with `completion.success: [{minSucceeded: 80%}]`, `replica.success: [{target: [leader]}]`, default `replica.failure` (`[{operator: Any}]` over all children), PCSG replica `onFailure: Limit 3`, and the CA default of no restarts everywhere else. The flow for one `model` replica `i`:

```mermaid
flowchart TD
  WF["leader or worker pod exits non-zero or is evicted"] --> WQF["leader or worker PCLQ completes Failed"]
  WQF -->|"default replica.failure: Any"| MF["model replica i Failed"]
  MF -->|"restarts left"| MR["model replica i recreated"]
  MF -->|"limit 3 exhausted"| MC["model replica i completes Failed"]
  LS["leader pod exits 0"] --> LQS["leader PCLQ completes Succeeded"]
  LQS -->|"replica.success: All [leader]"| MS["model replica i completes Succeeded"]
  MS --> G{"model PCSG"}
  MC --> G
  G -->|"8 completed Succeeded"| GS["model completes Succeeded"]
  G -->|"3 completed Failed"| GF["model completes Failed"]
  GS --> P["PCS replica and PCS complete with the same outcome"]
  GF --> P
```

1. When either a `worker` pod or the `leader` pod exits non-zero or is evicted, its PodClique replica completes `Failed`. With no restart left at either scope, that PodClique completes `Failed` (`1 > 4 − 4` for `worker`, or `1 > 1 − 1` for `leader`), which fails `model` replica `i` immediately under the default `replica.failure` rule (`[{operator: Any}]` over all children) — avoiding any deadlock if a worker fails before or during a `startsAfter` handshake.
2. The `model` replica is retried up to 3 times, each time recreating both its `leader` and `worker` PodCliques from scratch. Only after the fourth failure does it complete `Failed`.
3. When the `leader` pod exits 0, the `leader` PodClique completes `Succeeded`. Because `replica.success` is `[{target: [leader]}]` (with default `operator: All`), `model` replica `i` completes `Succeeded` regardless of whether its workers have finished (provided no failure rule fired in the same reconcile). Because `model` explicitly sets `ttlAfterFinished: 0s`, its remaining workers are deleted immediately (omitting `ttlAfterFinished` would instead keep them in place without restarting until external cleanup).
4. Once 8 `model` replicas have completed `Succeeded`, the single rule in `completion.success` (`minSucceeded: 80%`) is satisfied, so the PCSG succeeds and becomes `Completed`. The 2 replicas still running are held, and `model`'s explicit `ttlAfterFinished: 0s` deletes their PodCliques. The PCS replica then completes `Succeeded` under its default `replica.success` rule (`[{operator: All}]`), and so does the PCS (cleaning up its managed objects via its explicit `ttlAfterFinished: 0s`), so `kubectl wait --for=condition=Completed` on the PCS returns.
5. Three completed `Failed` replicas make 8 successes impossible (`3 > 10 − 8`), so every rule in `completion.success` is permanently impossible, `MinSucceededAchieved` turns `False`, and the PCSG fails immediately rather than waiting for the remaining replicas. The PCS replica and the PCS then complete `Failed`.

### Mixed-mode resources

An LR PCS for Story 5, with a CA `warmup` PodClique beside two LR serving cliques:

```yaml
apiVersion: grove.io/v1beta2
kind: PodCliqueSet
metadata:
  name: serve
spec:
  replicas: 2
  template:
    cliqueStartupType: CliqueStartupTypeExplicit
    cliques:
      - name: warmup
        spec:
          roleName: warmup
          replicas: 1
          termination:
            resource:
              completion: {}
            replica:
              restart:
                onFailure: {policy: Limit, limit: 2}
            ttlAfterFinished: 0s # opt into immediate cleanup of finished warm-up pod; omit to retain for log inspection
          podSpec: {restartPolicy: Never, containers: [...]}
      - name: prefill
        spec:
          roleName: prefill
          replicas: 4
          startsAfter: [warmup]
          termination: {resource: {availability: {minReplicas: 3}}}
          podSpec: {containers: [...]}
      - name: decode
        spec:
          roleName: decode
          replicas: 4
          startsAfter: [warmup]
          termination: {resource: {availability: {minReplicas: 3}}}
          podSpec: {containers: [...]}
```

A CA child inside an LR parent follows these rules:

- **Availability.** A CA child counts as available unless it has completed `Failed`, so a completed warm-up does not trip the parent's `MinAvailableBreached`.
- **Terminal states.** A CA child that completes `Failed` fails the parent replica when matched by any rule in `replica.failure` (the default `[{operator: Any}]` over all children includes it), and the parent replica's restart takes over. Under the default `replica.success` (`[{operator: All}]`), a CA child that completes `Succeeded` never completes the parent replica because the LR children never complete `Succeeded` (and validation rejects any `replica.success` rule satisfiable by CA children alone when `replica.restart.onSuccess` is `Always`).
- **No re-runs while the parent runs.** The CA default `onSuccess: {policy: Limit, limit: 0}` completes a succeeded warm-up at once. If a user sets `onSuccess: Always` on a CA child of an LR parent, the child re-runs in a loop, because its parent replica never becomes terminal. Validation warns about this.
- **Lifetime.** A completed CA child stays completed for the life of its parent replica, and runs again when the parent replica restarts, because the new PodClique starts without the Completed condition.
- **Startup dependencies.** A `startsAfter` dependency (`CliqueStartupTypeExplicit`) or preceding clique under `CliqueStartupTypeInOrder` on a CA PodClique is met when that PodClique's `Succeeded` condition is `True`, not when its pods are ready. Its pods end as `Succeeded`, which is never ready. If the CA PodClique ends `Failed`, its dependents never start, and the parent replica fails and restarts.
- **TTL.** When the CA child explicitly sets `ttlAfterFinished` (for example, `0s` on `warmup` above), its pods are deleted cleanly after that duration while the parent keeps running; when omitted (`nil`), its terminated pods remain inspectable until the parent replica restarts or the workload is deleted. In either case, the PodClique object stays, so its `Succeeded` and `Completed` conditions remain visible.

For `serve`:

1. In each PCS replica, `warmup` runs first, while `prefill` and `decode` wait in their init containers.
2. If the warm-up pod fails, the PodClique replica is retried up to twice. After that, `warmup` completes `Failed`, so the PCS replica fails and is recreated (`onFailure: Always` by default), which runs the warm-up again.
3. Once `warmup` turns `Succeeded=True`, `prefill` and `decode` start. Because `warmup` explicitly sets `ttlAfterFinished: 0s`, the finished warm-up pod is deleted immediately (omitting `ttlAfterFinished` would retain it for log inspection), and the replica's availability depends only on `prefill` and `decode` from then on.
4. If `decode` later stays breached, it gang-restarts its own pods under the LR default. With `resource.restart.onFailure: {policy: Limit}`, it would instead complete, and the PCS replica would be recreated, running the warm-up again.

### Interaction with existing features

- **Gang scheduling:** `init.minReplicas` replaces `MinAvailable` in PodGang construction (`podgang/syncflow.go`), the bootstrap Anchor/Tail split (`podgangmap/steadystate.go`) and startup-dependency thresholds (`initcontainer.go`, `GenerateDependencyNamesForBasePodGang`). It also replaces `MinAvailable` in the Kueue scheduler backend ([#707](https://github.com/ai-dynamo/grove/pull/707)): the partial-gang rejection and the base PodGang PodGroup count (`scheduler/kueue/backend.go`). Every restart rebuilds the affected PodGangMap entries, as gang termination does today.
  - **Scaling below `init.minReplicas`:** because the scale guard floor is `availability.minReplicas` (which may be below `init.minReplicas`), `podgangmap/steadystate.go` must support draining base-anchor PCSG replica indices when a PCSG scales below `init.minReplicas` and re-adding them on scale-out. Anchor `PodGroup.minReplicas` is clamped to `min(init.minReplicas, replicas)`, and `startsAfter` init-container thresholds are clamped to the live gang pod counts so downstream pods do not deadlock when an upstream standalone clique scales below `init.minReplicas`.
  - **Completed CA child removal from `PodGang`:** when a CA child of an LR replica completes `Succeeded`, Grove **removes that CA child's `PodGroup` from the owning `PodGang`** (and removes its name from any `TopologyConstraintGroupConfig.PodGroupNames`, dropping empty groups) rather than setting `minReplicas: 0` (which Kueue rejects as outside `[1, count]` and Volcano clamps back to `1`). Once removed, `arePodGangMinReplicasScheduled` and `arePodGangMinReplicasReady` in `podgang/syncflow.go` automatically stop waiting on the completed CA child, and each scheduler backend updates its representation accordingly:
    - **KAI (`scheduler/kai/backend.go`):** update the KAI `PodGroup` in place to drop the removed `SubGroup`, recompute `MinMember`, and adjust `MinSubGroup` on any parent topology subgroup.
    - **Volcano (`scheduler/volcano/backend.go`):** update `MinMember` and remove the completed subgroup from `SubGroupPolicy`.
    - **Kueue (`scheduler/kueue/backend.go`):** because Kueue prebuilt `Workload` `PodSet`s are immutable once admitted and dropping a `PodSet` would mark the Workload `OutOfSync`, mixed-mode workloads using the Kueue backend either schedule CA children in a separate `PodGang`/Workload from their LR siblings or rebuild the Workload when `PodGroup` membership changes (rejecting in-place `PodSet` removal on an admitted LR Workload).
- **Startup dependencies:** the init container (`operator/initc`) counts ready pods of each parent PodClique. For a CA parent — under either `startsAfter` (`CliqueStartupTypeExplicit`) or `CliqueStartupTypeInOrder` — it instead watches the PodClique's `Succeeded` condition. `operator/internal/controller/podcliqueset/components/role/role.go` must reconcile updates to existing `Role` objects (not return early when the Role already exists) and grant `get`, `list`, and `watch` on `podcliques` in API group `grove.io`.
- **Updates:** `rollingUpdate.minReplicas` replaces `MinAvailable` in `computeMVUTemplate`, `CoherentMinAvailableByComponent` and `EffectiveMaxUnavailable`, and a member's `init.minReplicas` (its legacy `minAvailable`) replaces its `MinAvailable` in the PCSG replica updated and ready checks. When a live component is scaled below `rollingUpdate.minReplicas` via `/scale`, `substepplanner.go` clamps its effective MVU unit to `min(rollingUpdate.minReplicas, liveReplicas)` so `numAnchorBearingSteps` does not collapse to `0`. `EffectiveMaxUnavailable` resolves a percentage `maxUnavailable` against the live PodClique's or PCSG's `spec.replicas` on every reconcile (not frozen for the duration of an update, so scaling during an update changes the budget, as with Deployments), floored at `effectiveMinReplicas` under `Coherent`. Rolling updates skip completed replicas, which pick up the new revision only if they are restarted. The exception is a completed CA child of an LR replica: when an update replaces that replica and the CA child's template changed, Grove recreates the CA child at the new revision, so a warm-up runs again for a new model. This does not count as a restart.
- **Availability status:** `MinAvailableBreached` computation in the PCLQ and PCSG status reconcilers switches from `MinAvailable` to `availability.minReplicas`, and gains the PCS level. The PCSG and PCS `availableReplicas` counts follow the unified child availability rule of clarifications 5 and 14.
- **Gang termination:** `gangterminate.go` and the PCSG-replica recycle in `podcliquescalinggroup/components/podclique/sync.go` become the replica-restart executors at PCS and PCSG level. They are driven by a child's `Completed` condition and the restart policies instead of firing unconditionally on a breach.
- **External pod deletion:** the PCLQ controller already recreates missing pods. This GREP routes that through the replica's `onFailure` policy (clarification 3), so the LR default keeps today's behaviour. Grove's own deletions are excluded by the deletion-reason annotation and `restartPhase` in `PodCliqueRuntimeInfoShard`, and `terminalState` entries in `PodCliqueRuntimeInfoShard` stop recreation for completed replicas without leaving `Terminating` pods behind.
- **TTL:** when `ttlAfterFinished` is explicitly set (non-nil) on a resource, a requeue at `CompletedAt + ttlAfterFinished` for resources, and at each completed replica's `completedAt + ttlAfterFinished` (recorded in its RuntimeInfoShard) for replicas, deletes the children cleanly. For completed resources with `ttlAfterFinished` set, TTL cleanup also deletes managed objects (`PodGang`s, `PodGangMap`s, `HPA`s, and `ResourceClaim`s) so scheduler objects (KAI `PodGroup`s, Kueue `Workload`s, Volcano `PodGroup`s) are not leaked, while keeping the completed resource object itself so its terminal status stays observable. When `ttlAfterFinished` is nil (the default; never inherited from a parent), Grove skips automatic deletion and retains children and managed objects indefinitely without restarting them until deleted externally, recreated by an ancestor restart, cleaned up by an ancestor's explicit `ttlAfterFinished`, or cleaned up after `ttlAfterFinished` is later patched onto the resource. A shorter (or non-nil) `ttlAfterFinished` on an ancestor supersedes a child's longer or nil TTL once the ancestor completes.

### Migration from legacy fields

`grove.io/v1beta1` already shipped in `v0.2.0-beta1` (PR #946) as the storage version with `minAvailable`, `terminationDelay`, and integer `rollingUpdate.maxUnavailable` intact (having already removed `topologyConstraint.packDomain` and `PodCliqueSetStatus.podGangStatuses`). To avoid breaking the shipped `v1beta1` API, all new fields and breaking schema changes in this GREP are introduced in **`grove.io/v1beta2`**, while the legacy fields remain in `v1alpha1` and `v1beta1`, both of which stay served and marked deprecated (see [Implementation Plan](#implementation-plan)). There is no object in which both sets coexist. A conversion webhook translates between `v1alpha1`, `v1beta1`, and the `v1beta2` hub, so existing `v1alpha1` and `v1beta1` objects, manifests and Go clients keep working, and the operator only ever reads `v1beta2`.

Converting `v1alpha1` or `v1beta1` to `v1beta2` reproduces what the API server stores today. In particular, an omitted `minAvailable` is `1`, its schema default, and a converted object always has `availability` set, so gang termination keeps firing:

| `v1alpha1` / `v1beta1` field | `v1beta2` fields |
|---|---|
| Standalone PCLQ `minAvailable: N` (default `1`) | `init.minReplicas: N`, `availability: {minReplicas: N}`, and `rollingUpdate.minReplicas: N` when `updateStrategy.type` is `Coherent` |
| PCSG member PCLQ `minAvailable: N` (default `1`) | `init.minReplicas: N`, `availability: {minReplicas: N}` (members have no `rollingUpdate`) |
| PCSG `minAvailable: N` (default `1`) | Same as a standalone PCLQ, on the PCSG |
| `template.terminationDelay: D` (default 4h) | `availability.breachTolerance: D` on every PCLQ and PCSG in the PCS template. A `v1alpha1` or `v1beta1` PodClique or PCSG object has no `terminationDelay` of its own, so its `breachTolerance` also comes from its owning PCS's `terminationDelay`. Conversion is pure and cannot read the owning PCS, so converting the child leaves `breachTolerance` unset (unless the round-trip annotation holds it). The operator resolves the unset value from the owning PCS template, and the PCS controller writes it into the child's spec. |
| `rollingUpdate.maxUnavailable: N` (`int32`) | `rollingUpdate.maxUnavailable: N` (integer form of int-or-percentage) |
| `updateStrategy`, `rollingUpdate.progressDeadline` | Unchanged |
| (implicit gang termination) | `resource.restart.onFailure: {policy: Limit, limit: 0}` on every PCLQ and PCSG (Phase 2) |

(`v1alpha1` `topologyConstraint.packDomain` continues to convert to `topologyConstraint.pack.required`, as implemented in `v0.2.0-beta1`.)

The last row makes a breached PodClique or PCSG complete and hand the failure to its parent replica, whose default `Always` restart recycles it, which reproduces today's gang termination (see [Long-running lifecycle](#long-running-lifecycle)). Converted objects are always LR, and `v1alpha1`/`v1beta1` ↔ `v1beta2` conversion preserves `podSpec.restartPolicy` verbatim (including explicit `Never` or `OnFailure`). Because `v1beta2` LR PodCliques allow all three `podSpec.restartPolicy` values and default `replica.restart` to `Always`, existing `v1alpha1`/`v1beta1` objects with `restartPolicy: Never` keep their exact behaviour: kubelet never restarts crashed containers in-place while Grove replaces terminated pods (matching today's `deleteTerminalPods` behaviour), and new `v1beta2` LR objects can additionally set `replica.restart.onFailure: {policy: Limit, limit: 0}` so an external controller or PCSG restart handles failover.

Converting `v1beta2` to `v1beta1` or `v1alpha1` is lossy, because neither older version can express, for example, distinct init and availability values, `availability: nil`, percentage `maxUnavailable`, or per-component tolerances. Grove writes the closest `v1beta1`/`v1alpha1` form, with `minAvailable` set to `init.minReplicas` and a percentage `maxUnavailable` resolved to an integer against the current `spec.replicas`, and keeps the original `v1beta2` values in the annotation `grove.io/v1beta2-conversion-data`. Converting back restores them wherever the older-version client did not change the corresponding field.

**Objects created at `v1beta2` before Phase 2.** Phase 1 serves `v1beta2` without restart specs, and its controllers still gang-terminate a breached PodClique or PCSG as today. Phase 2 must not change that for objects that already exist, so it gives them the same `resource.restart.onFailure: {policy: Limit, limit: 0}` that conversion gives `v1alpha1` and `v1beta1` objects. Phase 2 defaulting materializes restart specs into every object it admits, so an LR PodClique or PCSG whose `resource.restart` is unset can only predate Phase 2:

- **Controllers** treat an unset `resource.restart` on an LR PodClique or PCSG as `{onFailure: {policy: Limit, limit: 0}}`. Today's escalation is therefore kept from the first reconcile after the upgrade.
- **The defaulting webhook** fills in the LR default `Always` only on create. On update, if the stored object has no `resource.restart` at that level, it fills in `onFailure: {policy: Limit, limit: 0}`, so that a later edit by the user does not change the behaviour.
- **A one-time migrator** in the Phase 2 operator writes `onFailure: {policy: Limit, limit: 0}` into every existing PCS template and PCSG and PodClique object that lacks it. This makes the effective policy visible. It is idempotent, so a rerun changes nothing, and the controller rule above covers objects it has not reached yet.

Replica-scope restarts keep their LR default `Always` for these objects, which matches today's pod recreation and replica recycling.

`v1beta2` becomes the storage version in the same release that introduces it. `v1alpha1` remains served and deprecated on its existing retirement schedule, and `v1beta1` is marked deprecated, served for two more releases after the `v1beta2` storage migration, and removed in the third through the GREP-436 CRD upgrader (see [Implementation Plan](#implementation-plan)).

### Update policy defaults

- **Default policy.** `PodCliqueSetSpec.updateStrategy` is not changed by this GREP. `updateStrategy.type` keeps its `RollingRecreate` default (GREP-393) and its `Coherent` and `OnDelete` (GREP-291) values, in `v1alpha1`, `v1beta1`, and `v1beta2`.
- **Minimum update unit.** `rollingUpdate.minReplicas` is only allowed when `updateStrategy.type` is `Coherent`, where it sizes each component's share of the Minimum Viable Unit. It is rejected under `RollingRecreate` and `OnDelete` (see [Validation](#validation)).
- **Disruption budget.** `rollingUpdate.maxUnavailable` accepts an integer or a percentage of the live component's `spec.replicas` in `v1beta2`. Its runtime defaults (nil resolved to `rollingUpdate.minReplicas` under `Coherent` and `1` under `RollingRecreate`, as in PR #1017) are unchanged.

### Open Questions

1. **Updating a completed resource:** should a template change on a completed resource trigger a fresh run, or be stored and applied only on the next restart (as proposed)?
2. **Re-running CA children on update:** when an update replaces an LR replica, should its completed CA children run again only when their own template changed (as proposed), or always?

### Monitoring

**Status:**

- `succeededReplicas`, `failedReplicas`, `heldReplicas`, `replicaRestarts`, `restartCount` and `completedAt` on all three resources.
- The `Succeeded`, `Completed`, `MinAvailableBreached`, `MinSucceededAchieved` and `GangRestartInProgress` conditions.
- Printer columns `Succeeded`, `Completed` and `Restarts`, added to `pcs`, `pcsg` and `pclq`.

A client waits for the outcome with `kubectl wait pcs/batch-infer --for=condition=Completed`, then reads `Succeeded`.

**Per-replica inspection:** completed replicas, their `completedAt` timestamps, in-flight `restartPhase`, and restart counts are inspected directly on the resource's RuntimeInfoShard objects (`PodCliqueSetRuntimeInfoShard`, `PodCliqueScalingGroupRuntimeInfoShard`, `PodCliqueRuntimeInfoShard`). For example, `kubectl get podcliquescalinggroupruntimeinfoshards batch-infer-0-model-runtime-shard-0 -o yaml` shows the sparse `status.replicaStates` entries for replicas of `batch-infer-0-model` that have restarted or completed.

**Events** on the owning resource:

| Event | Type | When |
|---|---|---|
| `ReplicaSucceeded` / `ReplicaFailed` | Normal / Warning | A replica becomes terminal. The message names the replica index, its restart count and the reason (e.g., `SuccessRule[i]` / `FailureRule[i]` and the matched child name(s), `PodFailurePolicyRule[i]` and the matched Pod condition(s), the pod phase, or an external deletion), plus the exit codes and reasons of failed containers |
| `ReplicaRestarted` | Normal | A replica restart is executed |
| `ReplicaCompleted` | Warning / Normal | A replica's restart limit is exhausted (or `FailAndCompleteReplica` matched) |
| `RestartSuppressed` | Normal | A terminal resource or replica is held because an ancestor is Completed |
| `BreachToleranceExceeded` | Warning | A resource fails on availability |
| `ResourceSucceeded` / `ResourceFailed` | Normal / Warning | The `Succeeded` condition turns `True` / `False` (naming the matched `PodFailurePolicyRule[i]`, pod name, and condition when triggered by `podFailurePolicy`) |
| `GangRestarted` | Normal | A resource gang restart completes |
| `ResourceCompleted` | Normal | The `Completed` condition turns `True` |
| `CompletedChildrenDeleted` | Normal | `ttlAfterFinished` expired and the children were deleted |

**Metrics:**

- `grove_resource_terminal_total{kind,terminal_state}` (counter)
- `grove_replica_restarts_total{kind,terminal_state}` (counter)
- `grove_gang_restarts_total{kind}` (counter)
- `grove_restarts_suppressed_total{kind}` (counter)
- `grove_min_available_breached{kind,namespace,name}` (gauge; emitted only for LR resources with `availability` configured, and its label series is deleted when the resource is deleted to bound Prometheus cardinality)
- `grove_time_to_completed_seconds{kind,terminal_state}` (histogram, measured from creation or last restart)

### Dependencies

- GREP-393 (Coherent rolling updates) for the MVU and PodGangMap machinery that `rollingUpdate.minReplicas` and `init.minReplicas` plug into.
- GREP-436 (CRD upgrader) for removing deprecated versions (`v1alpha1`, and later `v1beta1`) after their deprecation windows.

### Test Plan

**Unit tests:**

- Defaults, including `podSpec.restartPolicy` per-mode empty-value defaulting (`Always` on LR, `Never` on CA) with explicit `Always`/`Never`/`OnFailure` preserved, `ttlAfterFinished` remaining `nil` (disabled, never inherited from a parent), and the PCS-level values.
- `v1alpha1` ↔ `v1beta2` and `v1beta1` ↔ `v1beta2` conversion: one case per row of the conversion table, including omitted fields (`minAvailable` → `1`, `terminationDelay` → `4h`), verbatim preservation of explicit `podSpec.restartPolicy` (`Never`, `OnFailure`, `Always`), and round-trip fuzzing with `grove.io/v1beta2-conversion-data`.
- Every validation rule listed above, including:
  - mode inheritance (rejecting LR-only fields `availability` / `autoScalingConfig` on CA descendants, while accepting all `podSpec.restartPolicy` values on both LR and CA PodCliques and emitting an admission warning for `podSpec.restartPolicy: Always` on a CA PodClique), the CA ban on `availability`, and the LR mixed-mode safety checks (rejecting an LR resource with only CA children; rejecting a `replica.success` rule satisfiable by CA children alone when `replica.restart.onSuccess` is `Always`, while allowing it with `Limit`);
  - `completion.success` rule validation: `target` parsing (single indexes and inclusive ranges, bounds `[0, spec.replicas − 1]`, non-empty when non-nil, duplicate/overlap rejection), `requiredIndexes` parsing (non-empty when non-nil, no duplicates/overlaps, containment within `target`), `minSucceeded` bounds (`[max(1, len(required)), len(target)]` and `[1%, 100%]` of `len(target)` rounded up resolving to at least `len(required)`), default `minSucceeded = len(target)`, and `spec.replicas` immutability on CA resources;
  - `replica.success` and `replica.failure` validation: rejected on a PodClique; allowed on both LR and CA PCS/PCSG; valid `operator` (`All` | `Any`) with per-policy defaults (`All` on `success`, `Any` on `failure`); non-empty (`MinItems=1`), unique valid direct child names in `target`; immutable;
  - `podFailurePolicy` validation: allowed on both LR and CA PodCliques and rejected on PCS and PCSG; `1..20` rules; valid 6-action enum; non-empty `onPodConditions` with non-empty unique `type` per rule and valid `status` (defaulting to `True`); immutable;
  - PCS-level `availability.minReplicas` in `[1, spec.replicas]`;
  - immutability;
  - scale-guard changes (including CA `/scale` rejection and LR scaling below `init.minReplicas` / `rollingUpdate.minReplicas`).
- Replica terminal-state evaluation: `replica.success` and `replica.failure` rule lists (`OR` across rules, `All`/`Any` within a rule, `target: nil` vs explicit subset), Failure precedence over Success when both match in the same reconcile, non-targeted children ignored by that rule, scaled-to-zero children skipped per rule (with empty active set evaluating `false`), LR and CA PCS/PCSG applicability, and only completed children counted.
- `podFailurePolicy` evaluation: `AND` within `onPodConditions`, ordered first-match across `rules`, eligibility (matches `Pending`/`Running`/`Failed` pods; skips `Succeeded`, completed, `restartPhase`, and `grove.io/deletion-reason`-marked pods), all 6 actions (`FailResource`, `FailAndCompleteResource`, `FailReplica`, `FailAndCompleteReplica`, `FailAndRestartResourceIgnoreCount`, `FailAndRestartReplicaIgnoreCount`), multi-pod precedence (resource-scope supersedes replica-scope; lowest rule index wins across pods), ancestor `Completed` suppression even on `*IgnoreCount` actions, and `hasPodStatusChanged()` predicate detection of custom Pod condition transitions.
- `MinSucceededAchieved` arithmetic across single and multiple `completion.success` rules (`OR` across rules): integer and percentage `minSucceeded` values over `target`, `requiredIndexes` containment and immediate rule impossibility, `True` when any rule is satisfied, `False` only when every rule is permanently impossible, counting only completed replicas.
- Restart suppression: a terminal resource or replica is held when any ancestor has `Completed=True` or the Completed annotation, at every depth, including `HeldReplicas` updates while a completed resource retains children (`ttlAfterFinished` is `nil` or within its TTL window).
- `Succeeded`, `Completed`, and `GangRestartInProgress` transitions (including multi-reconcile gang restarts and `Pending` → `Failed`/`Succeeded` replica transitions), sticky terminal states, and frozen conditions while terminal.
- RuntimeInfoShard accounting and TTL behaviour: shard index calculation (`index / 1000`), lazy shard creation, 2-phase `restartPhase` (`Deleting` → `Creating` → idle) crash recovery across Pods and deterministic-named member PCLQs / standalone PCLQs / PCSGs, counter reset on gang/ancestor restart, indefinite retention without restarts when `ttlAfterFinished` is `nil` (including coordinated multi-pod failure where sibling pods keep running and never restart), post-completion mutation of `ttlAfterFinished` from `nil` to `0s`/non-zero, and clean TTL deletion with zero `Terminating` objects when `ttlAfterFinished` is set.
- External pod deletion fails the replica and consumes a restart under `Limit`; Grove's own deletions (restart, TTL, scale-in, update) and pods in an active `restartPhase` do not.
- Removal of completed CA child `PodGroup`s from `PodGang` (and `TopologyConstraintGroupConfig`), plus KAI, Volcano and Kueue backend handling.

**Envtest:** propagation of `Completed` upwards and of restart suppression downwards across the PCLQ → PCSG → PCS reconcilers, without a scheduler.

**E2E** (extending `operator/e2e/tests`):

- **Equivalence:** `gang_termination_test.go` and `scaleguard_test.go` pass unchanged with `v1alpha1` and `v1beta1` manifests, and again with the equivalent `v1beta2` manifests.
- **Long-running:**
  - pod eviction fails the PodClique replica and is replaced through the default `onFailure: Always`;
  - a sustained PCLQ breach with `resource.restart.onFailure: {policy: Limit}` leads to a PCSG replica restart;
  - a sustained PCLQ breach with the default `Always` gang-restarts only that PCLQ;
  - a sustained PCSG breach with `Limit` leads to a PCS replica restart;
  - a multi-replica PCS with `availability.minReplicas > 1` breaches and completes `Failed` when too many PCS replicas fail;
  - `replica.restart.onFailure: {policy: Limit, limit: 0}` with `ttlAfterFinished: 4h` keeps a failed PCS replica in place, with no restarts inside it, then deletes it cleanly (no `Terminating` leftovers), without recreating it;
  - `podFailurePolicy` (`FailAndCompleteResource`) on an LR PCSG member PodClique (Story 6): setting `nvidia.com/GroupRestoreFailed=True` on a `Running` member pod immediately completes that PodClique `Failed` (bypassing `breachTolerance` and `Always` restarts) and triggers PCSG replica recreation of all member pods;
  - `podSpec.restartPolicy: Never` (and `OnFailure`) on an LR PodClique: with default `replica.restart.onFailure: Always`, a failed pod is replaced with a fresh pod without kubelet in-place container restarts; with `replica.restart.onFailure: {policy: Limit, limit: 0}` and `ttlAfterFinished: nil`, the failed pod stays in place without restarting so an external controller or `availability.breachTolerance` can trigger group recovery;
  - startup gating is respected;
  - the PCS `Succeeded` condition stays `Unknown`.
- **Completion-aware:**
  - success with `completion.success` `minSucceeded` below 100% and multi-rule `OR` evaluation;
  - early failure once every rule in `completion.success` becomes permanently impossible;
  - decoupled `replica.success` / `replica.failure` (`replica.success: [{target: [leader]}]` with default `replica.failure`: leader success completes the replica regardless of workers — including persistent workers using `podSpec.restartPolicy: Always` — while either worker or leader failure fails and retries the replica; plus Failure-over-Success precedence when both match in the same reconcile and explicit `replica.failure: [{target: [leader]}]` ignoring worker failures);
  - `completion.success` index targeting (`target: ["0"]` / `requiredIndexes: ["0"]`) on a multi-replica PodClique (completing when pod 0 succeeds, and failing early when pod 0 fails);
  - `podFailurePolicy` on a CA PodClique: `FailAndRestartReplicaIgnoreCount` on `DisruptionTarget=True` restarts the pod without consuming `replica.restart.onFailure.limit`, and `FailAndCompleteReplica` / `FailAndCompleteResource` short-circuit remaining retries;
  - the default of no restarts, and `Limit` exhaustion (verifying restart counts and terminal states in the RuntimeInfoShards and clean deletion after TTL with zero `Terminating` Pods/PCLQs);
  - an evicted pod fails its replica under the default;
  - resource `onSuccess: Always` re-runs the workload;
  - `ttlAfterFinished` omitted (`nil` — verifying children and managed objects remain in place without restarting, including sibling pods still running after one pod fails, and no TTL inheritance from a parent), `0s`, and a non-zero value (verifying `PodGang`s, `PodGangMap`s, `HPA`s and `ResourceClaim`s are cleaned up), post-completion mutation from `nil` to `0s`, and early deletion when an ancestor restarts within the window;
  - `kubectl wait --for=condition=Completed`.
- **Mixed mode:**
  - LR cliques start only after a CA warm-up clique succeeds (tested with both `CliqueStartupTypeExplicit` / `startsAfter` and `CliqueStartupTypeInOrder`);
  - a completed warm-up does not change the replica's availability;
  - a failed warm-up fails and recreates the PCS replica;
  - a PCS replica restart re-runs the warm-up;
  - after the warm-up completes and its `PodGroup` is removed from the `PodGang`, LR pod replacements schedule cleanly across supported scheduler backends.
- **Updates and scaling:** Coherent updates use `rollingUpdate.minReplicas` while availability uses a lower `availability.minReplicas`; scaling an LR PCSG or standalone PCLQ below `init.minReplicas` or `rollingUpdate.minReplicas` drains base-anchor indices and clamps MVU/dependency counts cleanly; percentage `maxUnavailable` is resolved and rounded correctly, including after scaling and after scaling during an update; `rollingUpdate.minReplicas` is rejected under `RollingRecreate` and `OnDelete`, is filled in when switching to `Coherent`, and must be removed when switching away from it; completed replicas are skipped.
- **Mutable minimum fields:** changing `init.minReplicas` recreates PCS replicas one at a time under every strategy, and the new PodGangs and startup dependency counts use the new value; changing `availability.minReplicas` restarts no pod, and raising it above the ready pods gang-terminates after `breachTolerance`; changing `rollingUpdate.minReplicas` rolls no pods, applies to the next `Coherent` update, and is rejected while one is in progress; `v1alpha1` and `v1beta1` `minAvailable` updates continue to map cleanly through conversion; the upgrade recreates no replica.

A dedicated sub-issue of [#877](https://github.com/ai-dynamo/grove/issues/877) will track the detailed e2e scenario matrix.

### Graduation Criteria

- **Alpha (Phase 1 `v1beta2` release + initial Phase 2 behind feature implementation):**
  - `grove.io/v1beta2` API (Phase 1 `MinAvailable` disaggregation) served and stored alongside deprecated `v1alpha1` and `v1beta1`, with full conversion, upgrade, and downgrade-to-`v1beta1` e2e coverage.
  - Phase 2 termination policies, restart policies, and the three sharded RuntimeInfoShard CRDs implemented with unit, envtest, and e2e coverage for LR, CA, and mixed-mode lifecycles.
- **Beta (`grove.io/v1beta2` feature-complete):**
  - Phase 1 and Phase 2 API schemas stable with no breaking field changes across at least two releases.
  - Mixed-mode `PodGroup` removal verified across supported scheduler backends (default, KAI, Volcano, Kueue).
  - User guides, API reference, monitoring dashboards/alerts, and migration guides published; `v1alpha1` retired on schedule and `v1beta1` deprecation warning active.
- **GA (`grove.io/v1`):**
  - Validated in production deployments for both long-running disaggregated inference and completion-aware batch workloads, including large-scale clusters exercising sharded RuntimeInfoShards.
  - At least two releases between Beta feature-completeness and GA with no unresolved critical lifecycle or scalability issues.
  - `v1beta1` retired via GREP-436 CRD upgrader after its deprecation window.

### Implementation Plan

The GREP is delivered in two phases. Phase 1 changes no behaviour for existing workloads. Phase 2 adds optional fields and the RuntimeInfoShard CRDs to the `v1beta2` API that Phase 1 introduces, without breaking it.

#### Phase 1: MinAvailable disaggregation and the `v1beta2` API (_Approved for implementation_)

Phase 1 ships in a single release, building on `grove.io/v1beta1` (PR #946 / `v0.2.0-beta1`) and structural PCS replica recreation for mutable `minAvailable` (PR #1017). Steps 1–8 and 10 may land as one PR whose commits follow the step order below, provided that each commit builds and passes the unit tests on its own. Keeping the steps as separate commits keeps the mechanical import switch (step 3) apart from the semantic changes, so the PR can be reviewed and bisected step by step. The release is cut once the PR merges.

1. **Accessor layer.** Route every read of `MinAvailable` and `terminationDelay` in the operator through purpose-named helpers for gang scheduling, update unit, availability threshold and breach tolerance. On `v1beta1` they return today's values, so behaviour is unchanged, and every call site is classified by purpose.
2. **`grove.io/v1beta2` plumbing.**
   - Add a `v1beta2` package for all `grove.io` kinds (PodCliqueSet, PodClique, PodCliqueScalingGroup, PodGangMap and ClusterTopologyBinding), initially identical to `v1beta1`, with `v1beta2` as the conversion hub.
   - Serve `v1alpha1`, `v1beta1`, and `v1beta2` from multi-version CRDs, with storage still at `v1beta1` in the shipped manifests (keeping `v1alpha1` deprecated and marking `v1beta1` deprecated).
   - Serve `/convert` from the operator's webhook server, with `caBundle` injection in both certificate modes and the RBAC that needs.
   - Only the PodCliqueSet, PodClique and PodCliqueScalingGroup CRDs use webhook conversion, because their schemas differ between `v1beta1`/`v1alpha1` and `v1beta2` (expanding webhook conversion beyond `PodCliqueSet`-only in `v0.2.0-beta1`). All CRDs stay in the chart's `crds/` directory, as in GREP-436, which cannot be templated with the release namespace. So the three CRDs ship with a fail-closed `spec.conversion`: the `Webhook` strategy, addressed at the operator Service of the default install, without a `caBundle`. Until it is corrected, conversion requests fail instead of silently pruning fields, as `strategy: None` would.
   - The `crdInstaller`, when enabled, points the address at the operator's namespace as it applies the CRDs. The operator does the same on startup, before its manager starts, and re-applies it periodically, so that re-applying the CRD manifests does not leave conversion broken. It refuses to start if a CRD does not serve `v1beta2`. cert-controller injects the `caBundle` in `auto` mode, and the operator copies the provided CA into the CRDs in `manual` mode.
   - Helm never upgrades `crds/`. Without the `crdInstaller`, users apply the release's CRDs before upgrading the chart, as GREP-436 already requires.
   - PodGangMap and ClusterTopologyBinding have identical schemas across `v1alpha1`, `v1beta1` and `v1beta2` and use `conversion.strategy: None`, so they never call the webhook.
   - Switch every Grove admission and authorizer webhook rule to `v1beta2` with `matchPolicy: Equivalent`. This lands in the same change that first serves `v1beta2`, so that `v1beta2` writes never bypass validation or the authorizer.
3. **Import switch.** Move the operator's Go code from `v1beta1` to the `v1beta2` types as one mechanical rename, kept separate from semantic changes.
4. **`v1beta2` schema.**
   - Add `init.minReplicas` and `termination.resource.availability.{minReplicas, breachTolerance}`, and add `minReplicas` to the existing `RollingUpdateConfiguration`.
   - Change `rollingUpdate.maxUnavailable` from `*int32` to `*intstr.IntOrString`.
   - Remove `minAvailable` and `terminationDelay` from `v1beta2`. They stay in `v1alpha1` and `v1beta1`, marked deprecated. (`topologyConstraint.packDomain` and `PodCliqueSetStatus.podGangStatuses` were already removed in `v1beta1`.)
   - Keep `PodCliqueSetSpec.updateStrategy` and `rollingUpdate.progressDeadline` unchanged.
5. **Conversion.** Hand-written `v1alpha1` ↔ `v1beta2` and `v1beta1` ↔ `v1beta2` conversion that follows [Migration from legacy fields](#migration-from-legacy-fields). Values that `v1alpha1` and `v1beta1` cannot express are kept in `grove.io/v1beta2-conversion-data`, so older clients do not drop them.
6. **Operator semantics.**
   - Re-implement the accessors on the new fields.
   - Port defaulting and validation, including the scale guard and immutability rules, to the new fields.
   - Support independent mutability of the minimum fields (see [Validation](#validation)): reuse PR #1017's structural PCS replica recreation orchestrator when `init.minReplicas` changes, push `availability.minReplicas` to every child in place, and freeze `rollingUpdate.minReplicas` during a `Coherent` update. Existing objects must not be recreated by the upgrade.
   - Support scaling below `init.minReplicas` and `rollingUpdate.minReplicas` (base-anchor PCSG draining in `PodGangMap`, `startsAfter` dependency clamping, and Coherent effective MVU clamping).
   - Use each component's own `breachTolerance` in gang termination.
   - Track the start of breach evaluation in `MinAvailableBreached` with the awaiting reasons, including the upgrade carry-over (clarification 15).
   - Replace the `MinAvail` printer columns.
7. **Docs and release.** API reference, user guide and samples on `v1beta2`, a migration guide and release notes, including the downgrade-to-`v1beta1` procedure of step 8. The `v1beta2` schema of Phase 1 must be final before this release is cut.
8. **Storage migration (same release).** `v1beta2` becomes the storage version in the release that introduces it, so there is no extra release before it is the stored form.
   - **Staged switch.** The release's CRD manifests keep storage at `v1beta1`, so applying them is harmless to the previous `v1beta1` operator, which still reads and writes `v1beta1` during the rollout. Once the new operator serves `/convert` and the CRD `caBundle` is injected, it switches the CRDs to `v1beta2` storage itself. A storage migrator then rewrites every stored object and updates `status.storedVersions` to `["v1beta2"]`. This way no write needs conversion before something serves it.
   - **Sticky storage.** Nothing reverts the storage version within the release. The `crdInstaller` keeps the live value, Helm never upgrades `crds/`, and the operator switches it back if a manual apply reverts it.
   - **Downgrade procedure.** Once `storedVersions` contains `v1beta2`, the API server rejects the previous release's `v1beta1` CRDs, and that operator does not serve `v1beta2` conversion, so a plain rollback fails. The release therefore ships a downgrade command, run while it is still installed. The command moves storage back to `v1beta1`, rewrites every object (values `v1beta1` cannot express stay in `grove.io/v1beta2-conversion-data`) and sets `storedVersions` to `["v1beta1"]`. After that, the previous `v1beta1` release can be installed. Rolling back from any later release to this one is a plain rollback.
9. **Retiring `v1alpha1` and `v1beta1` (later releases).** `v1alpha1` continues on its existing deprecation schedule and is removed through the GREP-436 CRD upgrader once its window closes. `v1beta1` stays served, and deprecated, for the two releases that follow the `v1beta2` storage migration, and is removed in the third release through the GREP-436 CRD upgrader. The `deprecationWarning` and release notes name the removal release from the first `v1beta2` release onward, so consumers such as Dynamo can plan for it. Upgrades into any later release must pass through the `v1beta2` release, because only that release switches storage, migrates stored objects, and carries over the `MinAvailableBreached` state of existing PCSGs (clarification 15).
10. **Tests.**
    - Round-trip fuzz tests for every kind across `v1alpha1`, `v1beta1`, and `v1beta2`.
    - Conversion table tests.
    - Envtest coverage of reads, writes and `/scale` at all three versions.
    - Upgrade e2e tests from the `v1beta1` release that assert no pod is recreated, run while clients keep writing `v1alpha1` and `v1beta1` objects, and check that storage switches only after `/convert` is serving.
    - Downgrade e2e tests that run the downgrade procedure back to `v1beta1`, install the previous release, and upgrade again without losing `v1beta2`-only values.
    - The equivalence suites run with `v1alpha1`, `v1beta1`, and `v1beta2` manifests.
    - Story 1 (`init.minReplicas: 8`, `availability.minReplicas: 6`).

**Exit criteria:** every existing `v1alpha1` and `v1beta1` workload behaves exactly as before: gang scheduling, gang termination, rolling updates and the scale guard, with no pod recreated by the upgrade. The one intended difference is that breach tolerance is measured from a PodClique's first schedule (clarification 15). New behaviour appears only through fields that `v1alpha1` and `v1beta1` cannot express.

#### Phase 2: Terminal states and restart policies (_Currently under review -- may undergo changes_)

1. **API.** Add to `v1beta2`:
   - `termination.resource.completion` (`Success []CompletionSuccessPolicy` with `Target`, `MinSucceeded`, `RequiredIndexes`);
   - `termination.resource.restart` and `termination.replica.restart`;
   - `termination.replica.success` (`[]ReplicaSuccessPolicy`) and `termination.replica.failure` (`[]ReplicaFailurePolicy`) with `MatchOperator` (`All` | `Any`) and `Target`;
   - `termination.podFailurePolicy` (`PodFailurePolicy` with ordered `onPodConditions` rules and the 6 `PodFailurePolicyAction` values on `PodClique`);
   - `termination.ttlAfterFinished`;
   - the PCS-level `termination` section;
   - the three sharded runtime-info CRDs: `PodCliqueSetRuntimeInfoShard`, `PodCliqueScalingGroupRuntimeInfoShard`, and `PodCliqueRuntimeInfoShard`.

   Allow all valid Kubernetes `podSpec.restartPolicy` values (`Always`, `Never`, `OnFailure`) on both LR and CA PodCliques (with mode determined solely by `termination.resource.completion != nil`). All additions are optional, so `v1beta2` objects from Phase 1 are unaffected.
2. **Defaulting and validation.** Implement [Defaults](#defaults) and [Validation](#validation):
   - per-mode restart defaults, per-mode empty `podSpec.restartPolicy` defaulting (`Always` on LR, `Never` on CA) preserving any explicit `Always`/`Never`/`OnFailure` value verbatim (and removing the legacy validator warning in `v1beta2`), plus default `replica.success` (`[{operator: All}]`) and `replica.failure` (`[{operator: Any}]`) on PCS and PCSG;
   - `completion` filled in on descendants of a CA resource (with `completion.success` defaulting to `[{minSucceeded: spec.replicas}]`, and each rule's `minSucceeded` defaulting to `len(target)`), while `ttlAfterFinished` remains `nil` (disabled, never inherited from a parent) unless explicitly set;
   - mode inheritance (rejecting LR-only fields on CA descendants, independent of `podSpec.restartPolicy`), the CA ban on `availability`, `completion.success` rule validation (`target` syntax/bounds/uniqueness, `requiredIndexes` containment within `target`, `minSucceeded` bounds against `len(target)` and `len(required)`), and `spec.replicas` immutability on CA resources (including `/scale` rejection);
   - `replica.success` and `replica.failure` validation (rejected on PodClique; allowed on both LR and CA PCS/PCSG; valid `MatchOperator` and non-empty unique direct child names in `target`; immutable; LR mixed-mode safety checks);
   - `podFailurePolicy` defaulting (`onPodConditions[].status` -> `"True"`) and validation (PodClique-only on LR and CA; rejected on PCS/PCSG; `1..20` rules; valid 6-action enum; unique non-empty condition `type` per rule; immutable);
   - PCS-level `availability.minReplicas` in `[1, spec.replicas]`;
   - the admission warnings (including `podSpec.restartPolicy: Always` on a CA PodClique).
3. **Status.** Add the `Succeeded`, `Completed`, `MinSucceededAchieved` and `GangRestartInProgress` conditions with their reasons, the O(1) counters and `completedAt`, and the printer columns.
4. **Per-replica state.**
   - Implement lazy creation, lookup (`shardNo = index / 1000`), status persistence, and reset/deletion for `PodCliqueSetRuntimeInfoShard`, `PodCliqueScalingGroupRuntimeInfoShard`, and `PodCliqueRuntimeInfoShard`.
   - Implement the 2-phase `restartPhase` (`Deleting` → `Creating` → idle) replica restart protocol with no incarnation annotations on children and no finalizers.
   - Record `terminalState` and `completedAt` in shard `Status`, stamp `grove.io/completed: "true"` on live direct children while they exist, retain children without restarting when `ttlAfterFinished` is `nil`, and delete children cleanly on TTL expiry (when `ttlAfterFinished` is set) with zero `Terminating` leftovers.
   - Implement pod deletion attribution through `grove.io/deletion-reason` and `PodCliqueRuntimeInfoShard`.
5. **Terminal-state evaluation.**
   - PodClique replicas follow the pod phase (including `Pending` → `Failed`/`Succeeded`), external deletion, and `podFailurePolicy` (`onPodConditions` across `Pending`/`Running`/`Failed` pods with all 6 actions and multi-pod precedence); update `hasPodStatusChanged()` in `operator/internal/controller/podclique/register.go` to detect any Pod condition addition, removal, or `Status` transition.
   - Replica terminal-state evaluation over completed children using `replica.failure` before `replica.success` (`OR` across rules, `All`/`Any` within a rule, scaled-to-zero children skipped per rule with empty-set guard, Failure precedence over Success, on both LR and CA PCS/PCSG resources).
   - `MinAvailableBreached` and breach tolerance at every level, including the PCS, using the unified child availability rule (clarifications 5 and 14).
   - `MinSucceededAchieved` evaluates `completion.success` rules (`OR` across rules: `True` when any rule is satisfied, `False` when every rule is permanently impossible) over completed replicas in RuntimeInfoShards; `HeldReplicas` stays current while a completed resource retains children (`ttlAfterFinished` is `nil` or within its TTL window).
6. **Long-running restarts.**
   - Replica and resource restart executors (with multi-reconcile `GangRestartInProgress`) that replace today's hard-wired gang termination (`gangterminate.go`) and the PCSG-replica recycle.
   - The executors are driven by restart policies and a child's `Completed` condition, with restart suppression by completed ancestors.
   - Objects converted from `v1alpha1` or `v1beta1`, and `v1beta2` objects created before Phase 2, get `resource.restart.onFailure: {policy: Limit, limit: 0}` below the PCS, so today's escalation is preserved. For the latter, this uses the controller fallback, the update-time defaulting and the one-time migrator described in [Migration from legacy fields](#migration-from-legacy-fields).
7. **Completion-aware workloads.** End-to-end completion for CA PodCliques, PCSGs and PodCliqueSets (including `completion.success` rules with `target`/`minSucceeded`/`requiredIndexes` and decoupled `replica.success`/`replica.failure` rules): `Limit` restarts, `Completed`, and `ttlAfterFinished` clean deletion of children and managed objects (`PodGang`s, `PodGangMap`s, `HPA`s, `ResourceClaim`s) while the completed resource object is kept.
8. **Mixed mode.**
   - CA children inside LR parents.
   - `startsAfter` (`CliqueStartupTypeExplicit`) and `CliqueStartupTypeInOrder` on a CA PodClique wait for its `Succeeded` condition; update `operator/internal/controller/podcliqueset/components/role/role.go` to reconcile existing `Role` objects and grant `get`/`list`/`watch` on `grove.io` `podcliques`.
   - Remove a completed CA child's `PodGroup` (and `TopologyConstraintGroupConfig` membership) from the owning `PodGang`, updating the KAI, Volcano, and Kueue scheduler backends accordingly.
   - Rolling updates skip completed replicas and re-run a CA child whose template changed.
9. **Monitoring.** The events and metrics in [Monitoring](#monitoring), including label-series cleanup for `grove_min_available_breached`.
10. **Tests and docs.** The unit, envtest and e2e scenarios in [Test Plan](#test-plan). User guide pages for LR, CA and mixed-mode workloads, including how to configure restart specs for a typical disaggregated inference service.

**Exit criteria:** the long-running, completion-aware and mixed-mode lifecycles described in this GREP work end to end. The Phase 1 equivalence suites still pass, for `v1alpha1`, `v1beta1`, and `v1beta2` objects created under Phase 1 and upgraded to Phase 2.

## Alternatives

- **Keep `MinAvailable` and add separate update and termination overrides.** This keeps one field with implicit fallbacks, which is the root of today's coupling, and it makes defaulting order-dependent. It was rejected in favour of three explicit fields in `v1beta2`.
- **Store per-replica restart counts and completion markers on carrier objects (Pods, member PCLQs, PodGangMaps) with a `grove.io/replica-accounting` finalizer.** An earlier draft kept deleted carriers `Terminating` via a finalizer to carry restart counts across restarts and prevent recreating TTL-deleted replicas. That protocol deadlocks for PCSG member PodCliques (which have deterministic names and cannot be recreated while the old object is still `Terminating`), leaves zombie `Terminating` Pods and PodCliques in etcd for the parent's lifetime, and blocks Kubernetes garbage collection of owned resources such as `ResourceClaim`s. It was replaced by the three sharded RuntimeInfoShard CRDs (`PodCliqueSetRuntimeInfoShard`, `PodCliqueScalingGroupRuntimeInfoShard`, `PodCliqueRuntimeInfoShard`).
- **Lower a completed CA child's `PodGroup.minReplicas` to `0` instead of removing the `PodGroup` from `PodGang`.** Kueue rejects `minReplicas <= 0` and Volcano clamps `0` back to `1`, which would block LR sibling replacement pods. Removing the completed `PodGroup` from the `PodGang` avoids zero-sized groups entirely.
- **A `phase` status field instead of conditions.** Kubernetes API conventions discourage new phase fields, because adding a phase value later breaks clients that switch on the set of known values. It was rejected in favour of the `Succeeded` and `Completed` conditions.
- **A single `Succeeded` condition that turns `True`/`False` only when the outcome is final.** This would hide a restarting resource's terminal state from users and events. It was rejected in favour of a separate `Completed` condition.
- **Parent precedence** (an earlier draft): a terminal child waits for its parent replica to decide whether the parent restarts instead. With uniform `Always` defaults this reproduces today's escalation, but it needs a restart-approval handshake between controllers and adds a parent reconcile to every restart. It was replaced by restart suppression through `Completed`, where escalation is chosen through restart limits.
- **Single coupled `replica.target` vs. nested two-level `And`/`Or` DSL on `ReplicaTerminationSpec`.** Coupling both success and failure to a single `replica.target` subset creates worker failure blindness and `startsAfter` deadlocks in MPI/leader-worker topologies (setting `target: [leader]` lets the leader complete the replica, but prevents a failed worker from failing fast and retrying the replica). Conversely, an earlier draft's two-level nested `And`/`Or` DSL added unnecessary nesting complexity. Flat `OR`-ed lists of `ReplicaSuccessPolicy` and `ReplicaFailurePolicy` (each with `MatchOperator` `All` | `Any` and optional `Target`, with Failure taking precedence over Success) express leader-driven completion with fail-fast worker retries — and multi-group DNF rules — with minimal API surface.
- **Overloading `replica.success`/`replica.failure` on a PodClique with pod replica indexes.** On a PodClique, replica indexes (`0..spec.replicas-1`) identify Pods evaluated at resource scope, whereas `termination.replica` governs a single Pod and its restart policy. Mixing resource-scope indexes into `termination.replica` would break scope symmetry with PCS/PCSG and conflict with `completion.success` and `availability`. Putting index targeting on `CompletionPolicy.Success` (`target` and `requiredIndexes`) keeps resource scope and replica scope cleanly separated and works uniformly across PodClique, PCSG, and PCS.
- **Matching Pod conditions directly on `PCSG` (or `PCS`) replica failure rules instead of on `PodClique`.** Having `PodCliqueScalingGroup` evaluate `Pod.Status.Conditions` directly would require `podcliquescalinggroup-controller` (and for symmetry, `podcliqueset-controller`) to watch `corev1.Pod` two levels down, breaking Grove's strict 1-level-down controller isolation, bypassing `PodClique` status/event accounting, and omitting standalone `PodClique`s. Placing `podFailurePolicy` on `PodClique` with `FailAndCompleteResource` gives the exact same immediate PCSG/PCS replica recovery via the existing `PodClique` → `PCSG`/`PCS` `Completed` propagation while also supporting single-pod and single-clique actions (`FailReplica`, `FailAndCompleteReplica`, `FailResource`, and `*IgnoreCount`).
- **Container-targeted PodClique replica rules.** Targeting containers directly (such as exit codes or container restart counts) was deferred; external controllers can surface container-level conditions (like a leader restart) via a custom Pod condition matched by `podFailurePolicy`, and `onExitCodes` can be added to `PodFailurePolicyRule` as a non-breaking future extension.
- **Wrap Kubernetes Jobs/JobSets for completion-aware workloads.** Jobs cannot express Grove's hierarchical gang scheduling, PodGangMap-based updates or topology constraints, and would split Grove into two APIs. It was rejected in line with Grove's "one API" goal.
- **A single restart policy per resource, without a replica scope.** This cannot express "recycle one PCSG replica but give up on the PCS after N failures", which today's controllers already do implicitly. It was rejected.

## Appendix

- Kubernetes Job [success policy](https://kubernetes.io/docs/concepts/workloads/controllers/job/#success-policy) (`rules[]` with `succeededIndexes` and `succeededCount`), [pod failure policy](https://kubernetes.io/docs/concepts/workloads/controllers/job/#pod-failure-policy) (`rules[]` with `onPodConditions`), and [`ttlSecondsAfterFinished`](https://kubernetes.io/docs/concepts/workloads/controllers/ttlafterfinished/), which inspired `CompletionPolicy.Success` (`target`, `minSucceeded`, `requiredIndexes`), `PodFailurePolicy`, and TTL.
- [Knative condition conventions](https://github.com/knative/specs/blob/main/specs/serving/knative-api-specification-1.0.md#error-signalling) and [Tekton `TaskRun` status](https://tekton.dev/docs/pipelines/taskruns/#monitoring-execution-status), the precedent for a tri-state `Succeeded` condition.
- [JobSet](https://jobset.sigs.k8s.io/) `successPolicy` (`operator: All|Any`, `targetReplicatedJobs`) and `failurePolicy`, which inspired `ReplicaSuccessPolicy` and `ReplicaFailurePolicy` (`MatchOperator` `All`/`Any` + `Target`).
- GREP-393 Coherent Rolling Updates, for the MVU and PodGangMap model reused here.
