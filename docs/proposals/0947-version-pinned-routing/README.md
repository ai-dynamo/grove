# GREP-0947: All-Component Replacement for Coherent Updates

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [API and Scope Changes](#api-and-scope-changes)
  - [Controller Flow](#controller-flow)
  - [Corrective Edits and Rollout Progress](#corrective-edits-and-rollout-progress)
  - [Monitoring](#monitoring)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
<!-- /toc -->

## Summary

This increment to [GREP-393](../393-coherent-rolling-updates/README.md) adds an optional all-component replacement scope for Coherent updates. A rollout in this scope includes every standalone PodClique and PodCliqueScalingGroup, including components whose own templates are unchanged. Selective replacement remains the default.

## Motivation

Coherent updates currently select components whose PodClique templates changed. In a disaggregated inference workload, a decode-only update can replace decode while leaving prefill on its previous configuration. An operator who needs to roll both roles together can opt into all-component replacement.

### Goals

- Let operators include unchanged standalone PodCliques and PodCliqueScalingGroups in a Coherent rollout.
- Preserve existing MVU ordering, disruption budgets, and the default selective scope.

### Non-Goals

- Changing Pod labels, generation hash inputs, or router behavior. Exposing the existing PCS generation hash on Pods for version-pinned routing is separate work under [#947](https://github.com/ai-dynamo/grove/issues/947).
- Changing which Pods `RollingRecreate` and `OnDelete` replace.
- Adding surge capacity, draining requests, or guaranteeing uninterrupted service.

## Proposal

When a PodCliqueSet (PCS) opts into all-component replacement, the controller includes every component when planning a Coherent rollout. The existing planner still determines when each component can be replaced.

### Limitations/Risks & Mitigations

- Replacing unchanged components adds restart cost and can reduce available capacity. The scope is opt-in. The planner continues to respect existing disruption budgets and replacement ordering.
- A rollout can stall when replacements cannot schedule or become Ready. Operators can use the rollout status and events below to identify the blocked step before making a corrective edit.

## Design Details

### API and Scope Changes

This example shows the proposed v1beta1 API. The field name and its round-trip behavior across served API versions remain open.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: inference
spec:
  updateStrategy:
    type: Coherent
    updateScope: AllComponents
  # replicas and template omitted
```

Omitting `updateScope` keeps Coherent replacement selective. Removing `AllComponents` on a converged PCS leaves existing Pods running. The next Coherent rollout uses selective replacement.

Two planning questions remain open. Should enabling the scope on a converged PCS start a replacement rollout when the template is unchanged? Which scope applies to remaining work when the setting changes during a rollout?

### Controller Flow

| Step | Current behavior | Proposed change |
| --- | --- | --- |
| PCS reconciler ([`computeCoherentUpdateScope`](https://github.com/ai-dynamo/grove/blob/15411d9ccb37cfbae9e7cded612762e1ad41777c/operator/internal/controller/podcliqueset/coherentupdatescope.go#L34-L53)) | Selects components with changed clique templates and carries forward pending work. | Include all standalone PodCliques and PodCliqueScalingGroups in the all-component scope. |
| PodGangMap planner | Orders replacements by MVU, anchor/tail, and disruption budgets. | Apply the same ordering and budgets to the expanded scope. Track which replacement steps the rollout has committed. |
| Child reconciliation and status ([`mutateUpdatedReplica`](https://github.com/ai-dynamo/grove/blob/15411d9ccb37cfbae9e7cded612762e1ad41777c/operator/internal/controller/podclique/reconcilestatus.go#L153-L185)) | Counts updated Pods at the current clique template hash. | Follow the committed replacement plan when reconciling Pods and counting updated and scheduled replicas, including cliques whose template hash is unchanged. |

### Corrective Edits and Rollout Progress

Corrective template edits remain possible during an unsuccessful rollout. A new target R3 must account for pending R1 work and partially completed R2 replacements. The planner continues to apply existing scheduling, readiness, and disruption-budget rules.

If an edit restores R1 while an original R1 entry survives an incomplete R2 rollout, [`countReplicasAtCurrentHash`](https://github.com/ai-dynamo/grove/blob/15411d9ccb37cfbae9e7cded612762e1ad41777c/operator/internal/controller/podcliqueset/components/podgangmap/substepplanner.go#L289-L364) can count the survivor as committed before the planner emits a replacement. If the counts already meet the target, the planner can return no next step.

During all-component replacement, the controller must distinguish surviving entries from replacement work committed by the current rollout, even when their PCS hashes match. The planner uses that distinction to recover its position, select what to drain, and check whether the current batch is scheduled. Pod reconciliation and status use the same assignments after a restart. At the parent PCS replica, [`isUpdateComplete`](../../../operator/internal/controller/podcliqueset/components/podcliquesetreplica/rollingupdate.go#L251-L279) must wait for the current rollout’s required replacements to satisfy the existing child convergence and PodGangMap checks. A surviving scaling group at the restored hash can still have a replacement pending. How to persist the assignments remains an implementation decision.

The [disruption budget](https://github.com/ai-dynamo/grove/blob/15411d9ccb37cfbae9e7cded612762e1ad41777c/operator/internal/controller/podcliqueset/components/podgangmap/coherentupdate.go#L318-L347) subtracts replacements that are in flight and unready. With `MaxUnavailable=1`, treating an unready R1 survivor as a new R1 replacement can exhaust the allowance before any replacement starts. For standalone cliques and scaling groups, a survivor with the target hash remains eligible for replacement under the existing capacity rules. An in-flight, unready replacement continues to count against the budget across corrective edits and restarts.

A scale-only edit leaves the generation hash unchanged and does not force replacement. The existing [GREP-393 scaling rules](../393-coherent-rolling-updates/README.md#handling-scale-outs-and-scale-ins-during-update) continue to apply during a Coherent update.

### Monitoring

Use PCS `status.updateProgress` to report how many cliques and scaling groups have completed their required replacements. Use `UpdateInProgress` to show whether the update is progressing or has exceeded its progress deadline.

Emit a Normal event when the planner is waiting for disruption budget, identifying the blocked component and the available budget. If the controller cannot recover the replacement assignments after restart, emit a Warning event identifying the affected PCS replica and component. Pending work stays visible in rollout status while the controller retries.

### Test Plan

- Run a decode-only update under both scopes with standalone cliques and scaling groups. Verify that selective replacement keeps unchanged prefill Pod UIDs, and that all-component replacement replaces prefill and decode under the existing ordering and budgets. Include zero-replica components and pending work.
- Remove `AllComponents` on a converged PCS. Verify that the edit leaves existing Pod UIDs in place and that a later decode-only update is selective. Exercise served-version round trips and cover scope-only activation and active-rollout scope changes once their behavior is agreed.
- Interrupt an all-component R2 rollout with an original R1 entry still present and retarget to R1. Verify that the planner emits the needed replacement, resumes it after restart without scheduling it twice, and observes a new Pod UID. Check updated and scheduled counts for unchanged templates, terminating Pods, and scheduled-but-unready replacements. Include a surviving scaling group that already reports the R1 hash. Assert that the PCS replica stays incomplete while its required replacement is pending and completes once the replacement and the existing convergence checks pass.
- Repeat the R1 rollback with one unready survivor, another Ready replica, and a budget of one. Run the case for both standalone cliques and scaling groups. Verify the survivor leaves the in-flight allowance available and, once its replacement is committed and still unready, the budget blocks taking down the Ready replica.
- Verify that a disruption-budget wait and a failed attempt to recover replacement assignments produce distinct events. Confirm that the affected replica remains incomplete in both cases.

Extend the [Coherent scheduler E2E suite](../../../operator/e2e/tests/update/coherentupdate_test.go) with standalone and scaling-group roles. Cover both scopes, disablement, scale-out, and corrective edits against unschedulable and scheduled-but-unready targets. Preserve existing replacement behavior under `RollingRecreate` and `OnDelete`.

### Graduation Criteria

- **Alpha** requires an agreed API and scope-change behavior, controller tests, and scheduler E2E coverage for both Coherent scopes.
- **Beta** requires stable API conversion and verified behavior across restarts and corrective edits.
- **GA** requires stable API behavior, upgrade and regression coverage, and at least two releases of beta feedback.

## Alternatives

- **Always replace every component.** Workloads using selective updates would pay the restart cost for unchanged components on every Coherent rollout.
