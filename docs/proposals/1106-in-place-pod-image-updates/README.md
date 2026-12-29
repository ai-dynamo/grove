# GREP-1106: In-place Pod image updates

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [User Stories](#user-stories)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [API and compatibility](#api-and-compatibility)
  - [Image diff and eligibility](#image-diff-and-eligibility)
  - [Preflight and budget](#preflight-and-budget)
  - [Coherent execution](#coherent-execution)
  - [Execution and verification](#execution-and-verification)
  - [Failure handling and rollback](#failure-handling-and-rollback)
  - [Monitoring](#monitoring)
  - [Dependencies](#dependencies)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
- [Appendix](#appendix)
<!-- /toc -->

## Summary

Let Grove update container images on existing Pods while preserving Pod identity, node placement, and GPU allocations. Grove would infer which containers to update from the rendered template diff. The initial scope covers RollingRecreate and a subset of Coherent rollouts. The feature is opt-in and leaves OnDelete unchanged.

Tracking issue [#1106](https://github.com/ai-dynamo/grove/issues/1106). Companion proposal [GREP-1143: Pod lifecycle hooks](https://github.com/ai-dynamo/grove/issues/1143).

## Motivation

We typically upgrade each inference service every one to two weeks. Most releases change only the image because the image entrypoint already supplies common defaults. Recreating a Pod can send it back through scheduling, cost it its GPU allocation, and force the engine to reload weights and warm up again, even with a local model cache.

### Goals

- Configure the policy once and let Grove select Pods and enforce disruption budgets on subsequent image changes.
- Let users decide whether recreation is acceptable.
- Preserve Coherent's coordination across the components that change together.

### Non-Goals

The initial scope excludes changes to resources, commands, environment variables, mounts, scheduling constraints, and run-to-completion init containers. It also excludes PodCliqueScalingGroups (PCSGs) and multiple anchors. This proposal offers no guarantee of zero downtime or atomic writes across Pods.

## Proposal

Grove owns image patches, Pod replacement, and revision tracking. Applications determine version compatibility, drain requests, and verify that traffic can resume. The parent controller updates the desired template and leaves live Pod image writes to Grove.

### User Stories

| Use case | Expected benefit |
| --- | --- |
| Upgrade a runtime sidecar | The engine keeps running and can retain its weights, CUDA graphs, and GPU KV cache. The new sidecar must reconnect and restore registration and routing. |
| Upgrade an engine or another regular container | The Pod keeps its placement and GPU allocation. The engine may still need to load weights and warm up. |
| Upgrade an engine while GPU Memory Service (GMS) stays up | A compatible engine can map committed weights on the same GPU, avoiding another storage read and GPU copy. |

Dynamo's IntraPod mode currently [uses the main container image for GMS](https://github.com/ai-dynamo/dynamo/blob/06a718fb4878492485c2a4c246f974b68919352f/deploy/operator/internal/gms/gms.go#L87-L103). If both images change, Grove updates both. To reuse weights, Dynamo must pin the GMS image independently and verify the model revision, weight layout, parallelism, protocol compatibility, and imports on every rank. Engine initialization and warm-up still apply, and KV cache survival is not guaranteed. [Native sidecar backends require separate GMS integration](https://github.com/ai-dynamo/dynamo/blob/06a718fb4878492485c2a4c246f974b68919352f/docs/fern/pages/developer-guide/knowledge-base/concepts/system-architecture/sidecar-backends.mdx#L70-L76).

### Limitations/Risks & Mitigations

A NotReady Pod may still have active streams. Workloads that require draining must confirm completion. Coherent also requires version-aware routing and coordinated traffic restoration. A budget that permits taking down every replica can still cause downtime.

## Design Details

### API and compatibility

This builds on [#599](https://github.com/ai-dynamo/grove/pull/599) and uses Grove's [per-component rolling update configuration](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/api/core/v1beta1/podcliqueset.go#L306-L340). The following fragment omits the Pod templates and other required fields.

```yaml
spec:
  updateStrategy:
    type: Coherent
  template:
    cliques:
      - name: prefill
        rollingUpdate:
          maxUnavailable: 1
          progressDeadline: 15m
          inPlaceUpdate:
            policy: InPlaceOnly
        spec:
          replicas: 2
          minAvailable: 1
      - name: decode
        rollingUpdate:
          maxUnavailable: 2
          progressDeadline: 15m
          inPlaceUpdate:
            policy: InPlaceOnly
        spec:
          replicas: 4
          minAvailable: 2
```

The optional `rollingUpdate.inPlaceUpdate` block requires a `policy`.

- `InPlaceOnly` blocks ineligible changes without recreating Pods for that rollout.
- `InPlaceIfPossible` allows the entire update scope to fall back to the configured recreation path only when preflight establishes ineligibility before draining starts.

Omitting the block preserves existing behavior. OnDelete continues to reject `rollingUpdate`. Reject the new block on PCSGs and their children. Under the strict policy, reject structural changes that require replacing a whole PodCliqueSet (PCS) replica.

### Image diff and eligibility

Match regular containers and native sidecars (init containers with `restartPolicy: Always`) by kind and name in the rendered source and target templates. Only image references may change.

| Change | Action |
| --- | --- |
| Runtime image only | Patch the runtime image and leave the engine running. |
| Runtime and engine images | Patch both fields in one Pod request. Restart order is unspecified. |
| Image plus other template changes, including reordered containers | Block or fall back for the whole scope. Never apply a partial diff. |
| Same image reference pointing to a new registry artifact | No rollout. Prefer immutable tags or digests. |

### Preflight and budget

1. Check live ownership and container identity. Substitute the source images into the target template and verify the [source template hash](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/utils/component/podclique.go#L207-L219). Pause on unexplained drift or uncertain ownership.
2. Choose the execution path per standalone PodClique for RollingRecreate and across all changed components of the selected PCS replica for Coherent. Fallback requires every affected component to permit recreation. Preserve application safeguards on either path.
3. Reuse the integer `maxUnavailable` budget. RollingRecreate defaults to one. Coherent defaults to the component's `minAvailable` and rejects lower values. Count each reserved, deleting, or unavailable Pod once. Wait if the first minimal viable unit (MVU) cannot fit.
4. Before draining, persist the Pod UID, internal operation identity, source and target revisions, phase, and container IDs. Exclude active Pods from [ordinary rollout deletion](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podclique/components/pod/rollingupdate.go#L61-L119) so draining cannot trigger replacement.

### Coherent execution

Initially support PCS replicas with one stable anchor PodGang, no PCSGs, and standalone PodCliques that share an in-place policy and require no new gang scheduling. Only changed roles participate.

In the example, changing both roles selects P0, D0, and D1 for the first MVU. P1, D2, and D3 keep serving. Once the first batch recovers, roll the remaining Pods within each component's budget. A decode-only change leaves prefill untouched.

The [current planner](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podcliqueset/components/podgangmap/substepplanner.go#L201-L255) moves counts between PodGangs. Choose in-place execution [before emitting a PodGangMap migration](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podcliqueset/components/podgangmap/syncflow.go#L195-L229). Record the execution path, source and target generations, original anchor epoch, batch identity, role counts, and phase in `status.updateProgress.currentlyUpdating[]`. Preserve membership, counts, epochs, and `dependsOn`. Use the original epoch to identify the base anchor. Do not schedule a simultaneous migration for these members.

Keep only active members in each PodClique's `status.updateProgress.inPlaceUpdates[]`. Scheduled Pods may still fail startup, so `updatedScheduledReplicas` alone cannot establish recovery. Once all batches converge, advance the retained entries to the target generation and reuse the [existing replica completion checks](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podcliqueset/components/podcliquesetreplica/replicainfo.go#L101-L136).

### Execution and verification

1. Once draining completes, reread the target and verify Pod UID, resource version, container names, and source images. Recheck eligibility on conflict.
2. Patch only changed image fields. Verify new container IDs, image references, running state, and readiness in `containerStatuses` or `initContainerStatuses`. Check that other containers did not unexpectedly restart.
3. RollingRecreate verifies recovery per Pod. Coherent waits for the entire batch to drain before patching and for all members to recover before resuming traffic. Advance template hashes and release budget only after recovery.

### Failure handling and rollback

- Pause on drain, image pull, or health check failures. Retain reservations. Never recreate on timeout. Verify actual routing state if traffic restoration is uncertain.
- The user or parent controller reverts the template. Grove reconciles actual images and active records even if a failed update left the old hash in place. Reuse existing reservations for rollback and revalidate the batch.
- After a restart or superseding change, reconcile from live state. Discard stale results and finish active operations before changing strategy.
- New and replacement Pods use the target template already applied to their replica. Preserve Coherent scaling restrictions and validate replacement UIDs before admission to a batch. The strict policy cannot prevent eviction or explicit deletion.

### Monitoring

Reuse `updatedReplicas`, `updateProgress`, and `UpdateInProgress`. Report `Unknown / ProgressDeadlineExceeded` when the configured deadline expires. Record blocked updates, preflight fallbacks, failures, completions, and drain and rollout durations.

### Dependencies

[GREP-1143](https://github.com/ai-dynamo/grove/issues/1143) proposes reusable application checks for creation, scaling, replacement, and in-place updates, drawing on [OpenKruise CloneSet](https://openkruise.io/docs/user-manuals/cloneset#lifecycle-hook). Operation and batch identities remain internal to Grove.

RollingRecreate can run independently when application draining is unnecessary. Workloads requiring draining and all Coherent in-place rollouts must pause if the required application signals are missing.

### Test Plan

Track the proposal in [#1106](https://github.com/ai-dynamo/grove/issues/1106). Dedicated integration and end-to-end test issues are pending.

- Test single and multiple image changes, unchanged references, unsupported init containers, mixed diffs, budget accounting, restart recovery, stale results, rollback, and defaults.
- On a real cluster, verify Pod UID, node, PodGang, and unaffected container IDs. Exercise decode-only and joint updates, partial failures, replacement, and lost routing signals. Check for premature traffic, budget overruns, and duplicate replacements.
- Exercise long requests, sidecar reconnection, engine continuity, and inference correctness. Compare storage reads, per-rank GMS imports, and time to first successful request across cold starts, node cache hits, and GPU weight reuse.

### Graduation Criteria

- **Alpha** validates both strategies within the stated scope, including failures and rollback for regular containers and native sidecars.
- **Beta** validates permissions, scale, upgrades, downgrades, and coordinated traffic restoration with at least one application controller.
- **GA** follows at least two Beta releases with a stable API and no known unintended deletions, budget violations, or premature completion.

## Alternatives

[#1107](https://github.com/ai-dynamo/grove/pull/1107) explored per-Pod authorization under OnDelete, changing the expectations of a manual policy. A new top-level strategy would duplicate orchestration. Per-component configuration lets both existing automatic strategies share the same execution mechanism.

## Appendix

Future work may cover multiple anchors and whole PCSG replicas. CPU and memory changes need separate treatment of the [Kubernetes resize API](https://kubernetes.io/docs/tasks/configure-pod-container/resize-container-resources/), node capacity, restart policies, and PodGang accounting.
