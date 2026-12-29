# GREP-1143: Pod lifecycle hooks

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [User Stories](#user-stories)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [API and defaults](#api-and-defaults)
  - [State transitions](#state-transitions)
  - [Scale-in cancellation](#scale-in-cancellation)
  - [Concurrency and recovery](#concurrency-and-recovery)
  - [Grove and Dynamo integration](#grove-and-dynamo-integration)
  - [Monitoring](#monitoring)
  - [Dependencies](#dependencies)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

Add three optional hooks to coordinate Pod startup, deletion, and in-place updates. An external controller uses Pod labels or finalizers to indicate when an application can serve traffic and when requests have drained. If a scale-in is canceled, the Pod returns to `PreparingNormal` and reuses the startup check, even when `markPodNotReady` is enabled.

Tracking issue [#1143](https://github.com/ai-dynamo/grove/issues/1143). Companion proposal [GREP-1106: In-place Pod image updates](https://github.com/ai-dynamo/grove/issues/1106).

## Motivation

A new inference worker can be Ready before frontends know how to route requests to it. An old worker may still be streaming responses after it becomes NotReady. Grove needs to know when a replacement can count toward available capacity and when the old Pod can safely be removed. If demand picks up while a worker is draining, keeping that Pod also preserves its GPU allocation and loaded weights.

### Goals

- Let applications participate in traffic draining and recovery.
- Allow ordinary scale-in to be canceled and serialize lifecycle operations on each Pod.

### Non-Goals

The initial scope covers standalone PodCliques. Direct Pod deletion, eviction, node failure, and cascading cleanup can bypass these hooks.

## Proposal

### User Stories

For example, the Dynamo Operator could maintain two labels on each worker.

| Label | Meaning while present | When to remove it |
| --- | --- | --- |
| `ready=true` | The instance can accept new requests. | Before starting to withdraw it from routing. |
| `drain-protection=true` | The instance must be protected from deletion or update. | Once admission has stopped and all queued requests, active requests, and response streams have finished. |

On startup and recovery, Dynamo establishes drain protection before admitting traffic. It sets `ready=true` only after warm-up, registration, and frontend routing checks pass. The label names are application-specific.

### Limitations/Risks & Mitigations

If one marker represents both readiness and drain protection, it may still be present when a scale-in is canceled during a long request. A controller could then count the worker as available before routing recovers. Use separate markers and establish protection before the first request.

## Design Details

### API and defaults

Following the [OpenKruise lifecycle API](https://github.com/openkruise/kruise/blob/012141555132bbdac423a48b84a18e127836204d/apis/apps/pub/lifecycle.go#L44-L63), add an optional `lifecycle` field alongside `rollingUpdate` in each `spec.template.cliques[]` entry. This example shows part of a PodCliqueSet.

```yaml
spec:
  template:
    cliques:
      - name: decode
        lifecycle:
          preNormal:
            labelsHandler:
              dynamo.nvidia.com/ready: "true"
          preDelete:
            labelsHandler:
              dynamo.nvidia.com/drain-protection: "true"
            markPodNotReady: true
          inPlaceUpdate:
            labelsHandler:
              dynamo.nvidia.com/ready: "true"
              dynamo.nvidia.com/drain-protection: "true"
            markPodNotReady: true
        rollingUpdate:
          maxUnavailable: 1
        spec:
          replicas: 2
          minAvailable: 1
```

Each configured hook must specify at least one marker. Hooks can be enabled independently. Omitting `lifecycle` preserves current behavior. Configuring the `inPlaceUpdate` hook does not enable image updates or change OnDelete semantics.

`labelsHandler` matches exact key-value pairs. `finalizersHandler` matches finalizer names. A hook can use either or both. For example, a controller that already manages a finalizer could protect deletion with this configuration.

```yaml
lifecycle:
  preDelete:
    finalizersHandler:
      - example.com/drain-protection
```

`markPodNotReady` defaults to false and applies only to `preDelete` and `inPlaceUpdate`. When enabled, Grove closes its readiness gate during draining.

### State transitions

Grove maintains a `grove.io/lifecycle-state` label. Application markers follow the [OpenKruise matching rules](https://github.com/openkruise/kruise/blob/012141555132bbdac423a48b84a18e127836204d/pkg/util/lifecycle/lifecycle_utils.go#L213-L245). All configured markers must match to enter service. Before deletion or an update, Grove waits until none match. An omitted hook adds no wait.

| Operation | State path | Condition for proceeding |
| --- | --- | --- |
| Create, scale out, or replace | `PreparingNormal → Normal` | The Pod satisfies `preNormal`. |
| Cancel an ordinary scale-in | `PreparingDelete → PreparingNormal → Normal` | Reuse `preNormal`. |
| Scale in or replace during a rollout | `Normal → PreparingDelete → deletion` | All `preDelete` markers have cleared and deletion is still required. |
| Update in place | `Normal → PreparingUpdate → Updating → Updated → Normal` | Wait for all `inPlaceUpdate` markers to clear before patching the image. Verify the new containers and wait for all markers to return. |

### Scale-in cancellation

Suppose a PodClique scales from eight to six replicas. While two Pods are draining, the desired count rises to seven. Grove cancels one pending deletion. If demand returns to eight, it cancels both. Recovering Pods still count toward the number of existing replicas, preventing duplicate replacements.

1. Recheck the selection. Only ordinary scale-in is reversible. The Pod must still belong to the expected PodClique and PodGang, match the desired revision, and have no `deletionTimestamp`. Scaling out does not cancel explicit deletions, rolling replacements, or Coherent migrations.
2. Withdraw the deletion intent and move the Pod to `PreparingNormal`. If Grove closed `grove.io/LifecycleReady`, reopen it without changing other readiness conditions.
3. The external controller cancels outstanding drain work and restores protection, registration, and routing in startup order. Grove returns the Pod to `Normal` once `preNormal` is satisfied. Without `preNormal`, Grove skips the application check. In both cases the Pod must be Ready before it counts as available.

### Concurrency and recovery

[CloneSet skips cancellation](https://github.com/openkruise/kruise/blob/012141555132bbdac423a48b84a18e127836204d/pkg/controller/cloneset/sync/cloneset_scale.go#L157-L186) when [either relevant hook marks Pods NotReady](https://github.com/openkruise/kruise/blob/012141555132bbdac423a48b84a18e127836204d/pkg/util/lifecycle/lifecycle_utils.go#L92-L97) to avoid losing post-update checks. Grove would address this race by serializing operations.

- Only a Pod in `Normal` can start a new operation. Finish an active update and its recovery before considering scale-in. If demand falls during recovery, reevaluate the latest desired count when recovery completes.
- Use Pod UID and resource version preconditions for deletion and cancellation. Reread intent and state on conflict. Once deletion takes effect, replace the Pod if the latest desired count requires it.
- External controllers serialize work by Pod UID. In the Dynamo example, the controller verifies the phase and clears `ready` with a conditional write before withdrawing traffic. If cancellation wins, the stale write fails and the controller abandons the drain. If the label was cleared first, `preNormal` waits for it to return. Stop any previous drain task before restoring routing.

### Grove and Dynamo integration

Keep the selected Pod reserved during [rolling replacement](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podclique/components/pod/rollingupdate.go#L61-L119) and [scale-in](https://github.com/ai-dynamo/grove/blob/6ce7da7a90af03b36354cd770fa8d2e5a5ed2362/operator/internal/controller/podclique/components/pod/standalonepclqdistribution.go#L294-L327). A transition to NotReady while draining must not trigger a separate deletion path. Keep Kubernetes semantics for `readyReplicas`. Add `availableReplicas` to PodClique status to count Ready Pods in `Normal` that are neither selected for disruption nor terminating.

Dynamo's [container-level discovery](https://github.com/ai-dynamo/dynamo/blob/06a718fb4878492485c2a4c246f974b68919352f/lib/runtime/src/discovery/kube/utils.rs#L175-L208) reads container readiness. Changing Pod readiness alone cannot guarantee traffic has drained. The application must stop routing new work and wait for long requests to finish. Grove reopens its gate in `Updated` or `PreparingNormal` so registration that depends on Pod readiness can proceed.

For Coherent, Grove waits for the entire selected batch to drain and restores its budget only after all members recover. The application controls version isolation and coordinated routing. [GREP-1106](https://github.com/ai-dynamo/grove/issues/1106) defines the image update itself. Scaling and rolling replacement can use these hooks independently.

### Monitoring

Report the phase, blocking markers, cancellation count, and recovery time. A timeout raises an alert and never clears markers automatically. Rollouts retain their existing `progressDeadline`.

### Dependencies

Inject the readiness gate at Pod creation when needed. Existing Pods require a controlled migration to gain the gate. Restrict writes to lifecycle state and application markers. A finalizer cannot prevent container termination once Kubernetes has accepted a deletion request.

### Test Plan

Track the proposal in [#1143](https://github.com/ai-dynamo/grove/issues/1143). Separate integration and end-to-end test issues are pending.

- Unit tests cover marker combinations, partial cancellation, omitted `preNormal`, explicit deletion, and serialization.
- Integration tests exercise cancellation before and during draining with `markPodNotReady` on and off, concurrent deletion, repeated scale-in during recovery, controller restarts, and partial Coherent recovery.
- In Dynamo, cancel a scale-in during a streaming request. Check Pod UID, engine identity, GPU allocation, uninterrupted output, and successful new requests after routing recovers.

### Graduation Criteria

- **Alpha** validates all three hooks, ordinary scale-in cancellation, and serialization per Pod.
- **Beta** validates Dynamo integration, Coherent coordination, and upgrades and downgrades across versions.
- **GA** follows at least two Beta releases with no known unintended deletions, skipped drains, or premature activation.

## Alternatives

Returning directly to `Normal` can release budget too early. Deleting and replacing the Pod discards the running instance. Reusing `preNormal` preserves the Pod and applies the application's existing readiness checks.
