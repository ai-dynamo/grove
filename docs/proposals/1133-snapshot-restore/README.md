# GREP-1133: Start pods from Snapshot checkpoints

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Modes and their trade-off](#modes-and-their-trade-off)
  - [Sequence in snapshot-first mode](#sequence-in-snapshot-first-mode)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
    - [Limitations](#limitations)
    - [Risks](#risks)
- [Design Details](#design-details)
  - [Part 1: Turning the integration on](#part-1-turning-the-integration-on)
  - [Part 2: Settings on the clique](#part-2-settings-on-the-clique)
  - [Part 3: Which cliques take part](#part-3-which-cliques-take-part)
  - [Part 4: Capturing a snapshot (steps 1 to 3 in the diagram)](#part-4-capturing-a-snapshot-steps-1-to-3-in-the-diagram)
    - [Part 4.1: When a capture starts](#part-41-when-a-capture-starts)
    - [Part 4.2: How a capture runs](#part-42-how-a-capture-runs)
  - [Part 5: Creating pods from a snapshot (steps 4 and 5 in the diagram)](#part-5-creating-pods-from-a-snapshot-steps-4-and-5-in-the-diagram)
  - [Part 6: Restore failures (step 7 in the diagram)](#part-6-restore-failures-step-7-in-the-diagram)
  - [Part 7: Updates and deletion (step 1 in the diagram)](#part-7-updates-and-deletion-step-1-in-the-diagram)
  - [Monitoring](#monitoring)
  - [Dependencies](#dependencies)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
- [Alternatives](#alternatives)
- [Appendix](#appendix)
<!-- /toc -->

## Summary

Once an admin turns the integration on, the user controls how each clique uses snapshots:

- **Whether to use them.** Off by default, turned on per clique.
- **When to take the snapshot.** Before creating the gang (snapshot-first, the default) or while creating it (background).

Grove then decides when to take one snapshot per clique template version and which pods restore from it, and Snapshot takes it and does the restore, so a restored pod starts in seconds instead of the minutes it takes to load the model. A failed capture, or restores that keep failing, fall back to cold starts. A restored pod's app keeps the per-pod values its capture pod read at startup, and Grove's user guide documents how an app handles them. The PodCliqueSet owns its snapshots, a template update replaces them, and a PodClique condition reports their state.

## Motivation

Snapshot's Q1 2027 roadmap commits to automatic checkpoint and restore with Grove ([roadmap](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/roadmap.md#q1-2027-january-to-march)), tracked in [ai-dynamo/grove#1020](https://github.com/ai-dynamo/grove/issues/1020). Snapshot leaves which pods to checkpoint and when to the orchestrator that runs them ([README](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/README.md)), and Grove builds every pod itself, so a Grove workload gets snapshots only if Grove drives them.

Until then, every Grove pod serving a large model pays the full cold start, minutes of loading weights, initializing CUDA and warming up the engine, on each scale-up, replacement and update, the moments a workload is short of capacity.

### Goals

- **Pods start faster.** The average time to Ready drops from minutes to seconds.
- **Grove and Snapshot work as one.** Grove drives Snapshot for the workloads it runs.
- **Little added work for users.** A user turns a clique on, and Grove handles capture, restore, fallback and clean-up.
- **Visible where users already look.** Snapshot state shows in PodClique conditions and events.

### Non-Goals

- **Sharing snapshots across workloads.** Each PodCliqueSet captures and owns its own snapshots.
- **Scaling groups.** The pod group design covers them ([GREP-1134](https://github.com/ai-dynamo/grove/issues/1134)).
- **Building images for Snapshot.** Grove doesn't build or wrap images.
- **Adapting apps that use per-pod values.** Grove documents how these values behave after a restore ([Limitations](#limitations)).
- **Moving or resuming running pods.** Snapshots here only start new inference pods.

## Proposal

The user turns snapshots on per clique and picks its mode. Grove decides when to capture and which pods restore: it will capture one snapshot per clique template version and create the clique's pods from it. Snapshot runs the capture pod, checkpoints it and restores pods, unchanged.

```mermaid
flowchart TB
    subgraph grove [Grove]
        PCSC["PodCliqueSet controller<br/>snapshot component (new)"]:::new
        PCLQC["PodClique controller<br/>snapshot-aware pod creation (changed)"]:::new
    end
    subgraph snap [Snapshot]
        SJ[SnapshotJob]
        PS[PodSnapshot]
        AG[Node agent]
    end
    PCSC -->|"(1) creates from the clique's pod template"| SJ
    PCSC -->|"(3) adds the PodCliqueSet as owner"| PS
    SJ -->|"(2) runs the capture pod and checkpoints it into"| PS
    PCLQC -->|"(4) reads the snapshot state"| SJ
    PCLQC -->|"(5) creates restore pods, holds them or creates them cold"| RP[Pods of the clique]
    AG -->|"(6) restores and sets nvidia.com/Restored"| RP
    RP ---|"(7) failed restores counted by the PodClique controller"| PCLQC
    classDef new fill:#dafbe1,stroke:#1a7f37,stroke-width:2px,color:#0f3d1f
```

- **Snapshot saves the capture pod once the app is ready.** It uses a check the app already has, such as its readiness route ([Part 4](#part-4-capturing-a-snapshot-steps-1-to-3-in-the-diagram)).
- **A restored app keeps the capture pod's startup values.** Values it read at startup, such as its pod index, are the capture pod's, not its own ([Limitations](#limitations)).

### Modes and their trade-off

- **Snapshot-first, the default.** Every pod restores, and the user pays in time: the gang waits for the capture.
- **Background.** Pods start cold at once and later pods restore, and the user pays in GPUs until the capture completes: the capture pod runs beside the serving pods.
- **Turned off.** Pods start cold, as today, so every pod pays the full startup time ([Part 2](#part-2-settings-on-the-clique)).

### Sequence in snapshot-first mode

```mermaid
sequenceDiagram
    actor User
    participant PCS as PodCliqueSet controller
    participant PCLQ as PodClique controller
    participant SO as Snapshot operator
    participant NA as Node agent
    User->>PCS: Create the PodCliqueSet
    PCS->>SO: Create a SnapshotJob for the clique's template version
    PCS->>PCLQ: Create the PodCliques
    Note over PCLQ: Hold the clique's pods
    SO->>NA: Run the capture pod
    NA-->>SO: Checkpoint it once the app is ready
    SO-->>PCS: PodSnapshot Ready
    PCS->>SO: Add the PodCliqueSet as the PodSnapshot's owner
    SO-->>PCLQ: SnapshotJob complete
    PCLQ->>NA: Create restore pods
    NA-->>PCLQ: Restore and set nvidia.com/Restored
    opt A restore fails
        PCLQ->>PCLQ: Count the failure, and replace the pod unless it started cold
    end
```

### Limitations/Risks & Mitigations

#### Limitations

- **A restored app keeps the capture pod's per-pod values.** An app that reads its `GROVE_*` values at startup ([common patterns](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/docs/user-guide/03_environment-variables-for-pod-discovery/04_common-patterns-and-takeaways.md#key-takeaways)) holds the capture pod's after a restore, and the system gives the restored process the capture pod's hostname too, because Snapshot restores the process as it was ([refreshing the environment](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/reference/workload-contract.md#refreshing-the-environment)). The pod's labels and DNS name stay its own. Grove's user guide will document this.
- **Snapshot's own limits apply.** Pods that Snapshot can't save or restore can't use snapshots ([Snapshot's limitations](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/overview/limitations.md#current-limitations)), such as an app that needs io_uring, a pod on MIG or vGPU, or a restore onto a node whose kernel, driver or GPUs differ from the capture's ([checks.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/compat/checks.go)). After a driver or kernel upgrade, restores fail on upgraded nodes until the failure limit turns the snapshot off ([Part 6](#part-6-restore-failures-step-7-in-the-diagram)).
- **Apps that need another clique to start can't be captured in snapshot-first mode.** The capture pod runs before the other cliques' pods, so it never gets ready and the clique starts cold. The pod group design captures such cliques together when they share a scaling group ([GREP-1134](https://github.com/ai-dynamo/grove/issues/1134)).
#### Risks

- **One store holds every namespace's process memory.** Snapshot keeps every snapshot in one store ([storage](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/overview/architecture-overview.md#storage)), and a snapshot holds the capture pod's full process memory, model weights and any credential in its environment included ([refreshing the environment](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/reference/workload-contract.md#refreshing-the-environment)). Only Snapshot's own pods mount the store, so the exposure is whoever can run pods in Snapshot's namespace or read the storage backend.

## Design Details

**API changes:**

- **Operator configuration:** a `snapshot` section with `enabled`, `defaultMode`, `restoreRetryLimit` and `restoreFailureLimit` ([Part 1](#part-1-turning-the-integration-on)).
- **Clique template annotations:** `grove.io/snapshot` and `grove.io/snapshot-mode` ([Part 2](#part-2-settings-on-the-clique)).
- **PodClique status:** a new `SnapshotAvailable` condition, and the reason `SnapshotCaptureInProgress` on `MinAvailableBreached` ([Monitoring](#monitoring), [Part 5](#part-5-creating-pods-from-a-snapshot-steps-4-and-5-in-the-diagram)).

### Part 1: Turning the integration on

An admin turns the integration on in Grove's operator configuration. Without Snapshot, Grove runs as today.

**Where** The section's defaults and validation go next to the configuration's own ([defaults.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/api/config/v1beta1/defaults.go#L63), [validation.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/api/config/validation/validation.go#L34)), and Helm renders it after `config.network` ([_helpers.tpl](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/charts/templates/_helpers.tpl#L76)).

- **A `snapshot` section in the operator configuration.** It sits next to `network` ([types.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/api/config/v1beta1/types.go#L182)), and Helm sets it as `config.snapshot`, like `config.network` ([values.yaml](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/charts/values.yaml#L135)). `enabled` is off by default, so an admin opts each cluster in.
- **Snapshot detection.** Grove looks up Snapshot's `SnapshotJob` and `PodSnapshot` APIs only at startup, so installing Snapshot later takes an operator restart.
- **Permissions.** Grove's ClusterRole gains access to `SnapshotJob`s and `PodSnapshot`s.

```yaml
snapshot:
  enabled: true    # off by default
  defaultMode: snapshot-first
  restoreRetryLimit: 2
  restoreFailureLimit: 3
```

### Part 2: Settings on the clique

Two annotations in the clique's template hold its settings, and Grove's webhook validates them. Grove hashes them into the clique's pod template hash, so changing either rolls the clique's pods, as any template change does ([podclique.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/utils/component/podclique.go#L208)).

- **`grove.io/snapshot`.** `enabled` turns snapshots on for the clique, and `disabled` or no annotation leaves them off. Grove ignores it on a clique in a scaling group, which starts cold, since the pod group design covers scaling groups ([GREP-1134](https://github.com/ai-dynamo/grove/issues/1134)).
- **`grove.io/snapshot-mode`.** `snapshot-first` or `background`. Absent means the operator's `defaultMode`.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: llama
spec:
  template:
    cliques:
      - name: prefill
        annotations:
          grove.io/snapshot: enabled
          grove.io/snapshot-mode: snapshot-first
```

### Part 3: Which cliques take part

A clique turned on ([Part 2](#part-2-settings-on-the-clique)) takes part only when all of these hold. Otherwise its pods start cold, and its condition says why ([Monitoring](#monitoring)).

- **A GPU container.** Grove names the first container that requests `nvidia.com/gpu` as the capture's target, since a `SnapshotJob` takes exactly one ([snapshotjob_types.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/v1alpha1/snapshotjob_types.go#L190)).
- **Snapshot's restore settings accept the clique's pod.** Grove runs Snapshot's restore builder on a copy of the pod before any capture, so a pod that Snapshot would refuse to restore, such as one whose GPU container sets its own seccomp profile, starts cold ([restore_pod.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/podcontract/restore_pod.go#L47)).
- **No resource claims.** The capture pod runs outside every PodCliqueSet replica, so it can't share their claims, MNNVL's included.

```go
func eligibility(pcs *PodCliqueSet, clique *PodCliqueTemplateSpec) (target string, reason Reason) {
    gpu := gpuContainers(clique)
    if len(gpu) == 0 || !snapshotAcceptsRestore(clique, gpu[0]) || hasResourceClaims(pcs, clique) {
        return "", ReasonIneligible
    }
    return gpu[0].Name, ""
}
```

### Part 4: Capturing a snapshot (steps 1 to 3 in the diagram)

A new snapshot component in the PodCliqueSet controller creates a `SnapshotJob` for each clique template version. Snapshot runs the job's capture pod and saves it into a `PodSnapshot`, and the PodCliqueSet owns both.

**Where** The PodCliqueSet controller syncs its components in ordered groups on every reconcile ([reconcilespec.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podcliqueset/reconcilespec.go#L446)). The snapshot component joins group G2 beside ComputeDomain ([reconcilespec.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podcliqueset/reconcilespec.go#L472)) and, like it, is registered only when the integration is on ([registry.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podcliqueset/components/registry.go#L72)).

#### Part 4.1: When a capture starts

- For each clique turned on ([Part 2](#part-2-settings-on-the-clique)), the component checks that it takes part ([Part 3](#part-3-which-cliques-take-part)).
- It computes the clique's pod template hash with existing code ([podclique.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/utils/component/podclique.go#L208)).
- It checks that no `SnapshotJob` exists yet for that hash.
- It checks the mode, which decides when the capture starts:
  - **Snapshot-first:** at once. G2 runs before G4 creates the PodCliques, so a new PodCliqueSet captures before any pod, and the PodClique controller holds the clique's pods meanwhile ([Part 5](#part-5-creating-pods-from-a-snapshot-steps-4-and-5-in-the-diagram)).
  - **Background:** once the clique first has `MinAvailable` ready pods, so the capture pod doesn't compete with the first gang for GPUs. A change in a PodClique's ready count already triggers a reconcile ([register.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podcliqueset/register.go#L244)).

```go
for _, clique := range pcs.Spec.Template.Cliques {
    if !turnedOn(clique) || inScalingGroup(pcs, clique) {
        continue
    }
    target, reason := eligibility(pcs, clique)
    hash := ComputePCLQPodTemplateHash(clique, pcs.Spec.Template.PriorityClassName)
    start := mode(clique) == ModeSnapshotFirst || minAvailableReady(pcs, clique)
    if reason == "" && start && snapshotJobFor(pcs, clique, hash) == nil {
        createSnapshotJob(pcs, clique, hash, target)
    }
}
```

#### Part 4.2: How a capture runs

- The component builds the capture pod with the clique's own pod builder ([pod.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/pod.go#L219)): pod 0 of PodCliqueSet replica 0, without the gang, the startup order or a hostname. A target on more than one GPU gets Snapshot's multi-GPU annotation ([workload-contract.md](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/reference/workload-contract.md#multi-gpu-workloads)).
- It creates the `SnapshotJob` `<pcs>-<clique>-<hash>` with that pod and the GPU container as its target.
- **The snapshot's owner type.** One type decides a snapshot's name, its owner, and how pods and clean-up find it. Its only value, `PodCliqueSet`, gives one snapshot per clique template version, named `<pcs>-<clique>-<hash>` and owned by the PodCliqueSet. A `PodClique` value is future work ([Alternatives](#alternatives)).
- The capture pod is a lone pod in the PodCliqueSet's queue, outside any PodGang, and every scheduler places such a pod by itself: Volcano in a PodGroup of one ([pg_controller.go](https://github.com/volcano-sh/volcano/blob/0289adaabfc22b9e9f5dc0ba1890f02f6ad12f3d/pkg/controllers/podgroup/pg_controller.go#L166-L178)), and Kueue as a workload of one ([pod_webhook.go](https://github.com/kubernetes-sigs/kueue/blob/237d77ecdf4a7551784bb5c07a497bb64c5dff2f/pkg/controller/jobs/pod/pod_webhook.go#L149-L183)), or as Snapshot's job when Kueue's `batch/job` integration is on, since the job takes the pod's queue label ([defaults.go](https://github.com/kubernetes/kubernetes/blob/66452049f3d692768c39c797b21b793dce80314e/pkg/apis/batch/v1/defaults.go#L51-L54)).
- If the container's readiness probe is an HTTP GET, Grove passes it to Snapshot as the checkpoint readiness probe ([lifecycle hooks](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/reference/workload-contract.md#lifecycle-hooks)). Otherwise, Snapshot defaults to the `ready-for-snapshot` file.
- A new watch on the `SnapshotJob`s brings the controller back once Snapshot creates the `PodSnapshot`, and it adds the PodCliqueSet as the `PodSnapshot`'s owner.
- A failed capture leaves the clique cold until its template changes or the user deletes the `SnapshotJob`.

### Part 5: Creating pods from a snapshot (steps 4 and 5 in the diagram)

For each new pod, Grove restores it when the clique's snapshot is ready, holds it in snapshot-first mode while the capture runs, and creates it cold otherwise.

**Where** The PodClique controller's pod creation ([syncflow.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/syncflow.go#L690), [task.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/task.go#L44)), and on Kueue, the PodCliqueSet controller's PodGang component and the Kueue backend ([podgang.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podcliqueset/components/podgang/podgang.go#L193), [backend.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/scheduler/kueue/backend.go#L164)).

- **Restore pods.** A restore pod is the clique's normal pod with Snapshot's restore settings, from Snapshot's own builder ([restore_pod.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/podcontract/restore_pod.go#L47)), and Snapshot carries out the restore.
- **Snapshot-first holds pods.** While the capture runs, Grove creates none of the clique's pods.
  - **Gang termination ignores the wait.** `MinAvailableBreached` shows Unknown with reason `SnapshotCaptureInProgress`, as during a rolling update ([reconcilestatus.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/reconcilestatus.go#L243)).
  - **On Kueue, the gang's Workload waits for the capture too.** Otherwise the held gang would take quota the capture pod may need, and Kueue would evict it for not turning ready ([workload_controller.go](https://github.com/kubernetes-sigs/kueue/blob/237d77ecdf4a7551784bb5c07a497bb64c5dff2f/pkg/controller/core/workload_controller.go#L1761-L1791)).
- **Background creates cold pods at once.** Pods created after the capture, such as scale-ups, replacements and new replicas, restore.

```go
snap := snapshotFor(pclq, expectedHash)
switch {
case snap.State == Available:
    pod = restorePod(pod, snap)
case mode == ModeSnapshotFirst && (snap.State == None || snap.State == Capturing):
    return holdPods
}
```

### Part 6: Restore failures (step 7 in the diagram)

A failed restore turns the pod's `nvidia.com/Restored` condition `False`. Grove counts the failure against the snapshot, and replaces the pod unless Snapshot started it cold.

**Where** The PodClique controller finds failed restores where it deletes terminal pods, and records each one there ([syncflow.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/syncflow.go#L402)). Once the snapshot is unusable, pod creation skips the restore settings right after `buildResource` ([task.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/task.go#L44)), so new pods start cold.

- **Snapshot retries first.** Grove sets each restore pod's retry limit from `restoreRetryLimit`, two by default ([restore_retry.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/podcontract/restore_retry.go#L12-L16)).
- **Then Snapshot starts it cold in the same pod.** Grove asks for Snapshot's cold start on every restore pod ([restore_failure_policy.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/podcontract/restore_failure_policy.go#L11-L14)), so a restore that fails before it touches the container runs the clique's own command. Grove counts that pod and keeps it until its container starts again. Snapshot doesn't restore that container or start it cold again ([controller.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/agent/internal/controller/controller.go#L810-L816)), so Grove then replaces the pod.
- **One failure per pod.** A pod counts once when Snapshot ends its restore, hung ones included, however many attempts it made.
- **Counted in memory.** The operator keeps each snapshot's failed pods in memory.
- **Unusable at the limit.** At `restoreFailureLimit`, three by default, Grove marks the snapshot unusable.
- **Cold after that.** Later pods start cold until the template changes or the operator restarts.

```go
for _, pod := range terminalOrFailedRestorePods(pclq) {
    if isFailedRestore(pod) {
        failures.Add(snapshotOf(pod), pod.UID)
    }
    if !startedCold(pod) || restartedAfterColdStart(pod) {
        deletePod(pod)
    }
}
unusable := failures.Count(snap) >= cfg.RestoreFailureLimit
```

### Part 7: Updates and deletion (step 1 in the diagram)

A template update changes the hash Grove computes from the clique's pod template, so it starts a new capture under the same mode.

**Where** The clean-up runs in the snapshot component's sync, after the captures ([Part 4](#part-4-capturing-a-snapshot-steps-1-to-3-in-the-diagram)), and reads each PodClique's `status.currentPodTemplateHash` ([reconcilestatus.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/reconcilestatus.go#L134), [rollingupdate.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/rollingupdate.go#L261)).

- **Deleting the PodCliqueSet deletes its snapshots.** Snapshot then removes the stored data under its default `Delete` reclaim policy.
- **Each PodClique reports the version it runs.** Its `status.currentPodTemplateHash` moves to the new hash once its rolling update ends.
- **The old snapshot goes with the last old PodClique.** Once no PodClique reports the old hash, Grove deletes the old snapshot.

```go
keep := sets.New(currentHash(pcs, clique))
for _, pclq := range podCliquesOf(pcs, clique) {
    keep.Insert(ptr.Deref(pclq.Status.CurrentPodTemplateHash, ""))
}
for _, sj := range snapshotJobsOf(pcs, clique) {
    if !keep.Has(sj.Labels[LabelPodTemplateHash]) {
        deleteSnapshot(sj)
    }
}
```

### Monitoring

- **A `SnapshotAvailable` condition on the PodClique.** Set only on a clique turned on ([Part 2](#part-2-settings-on-the-clique)), while the integration is on. `True` once the clique's snapshot is ready to restore from. Otherwise `False` with a reason: `None` or `Capturing` before it's ready, `CaptureFailed` or `Unusable` after Grove stops using it, or `Ineligible`, with the rule in the message. The message names the `SnapshotJob`.
- **Events on the PodClique.** One per reason change, and a Warning `RestoreFailed` per failed restore pod with Snapshot's reason.
- **Metrics.** None.

Debug path, from what the user sees down to the node:

1. The PodClique's `SnapshotAvailable` condition shows the state and names the `SnapshotJob`.
2. The `SnapshotJob` shows its conditions, failure reason and `status.podSnapshotName`.
3. The `PodSnapshot` shows `Ready` or `Failed`.
4. A restore pod shows `nvidia.com/Restored` with Snapshot's reason.
5. Snapshot's node agent logs on that pod's node show the restore.

### Dependencies

- **Snapshot v0.4.0 or later**, the first release with restoring again and `refresh-environment` ([v0.4.0](https://github.com/ai-dynamo/snapshot/releases/tag/v0.4.0)).
- **Snapshot's node agent and restore proxy on every GPU node** the clique's pods can use, which need containerd 2.2 or later with NRI ([limitations.md](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/overview/limitations.md#current-limitations)).
- **Snapshot's Go API, at build time.** Grove imports it, which moves Grove's operator module to Go 1.27.5 ([go.mod](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/api/go.mod#L3)).
- **Snapshot documenting how to tell a cold-started pod.** Such a pod still reports `nvidia.com/Restored=False`, and today only Snapshot's code marks it, with a message that ends "Falling back to the container command." ([cold_start.go](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/agent/internal/controller/cold_start.go#L135-L138)). Snapshot's proposal plans to document it ([SNEP-322](https://github.com/ai-dynamo/snapshot/blob/20da86685e0bef7282aec5a9c1eccd862b524270/docs/proposals/322-cold-start-fallback/README.md#gaps-in-how-the-condition-is-read)).
- **Kueue's configuration.** For a clique on another scheduler in a namespace Kueue manages, `manageJobsWithoutQueueName` off, its default, and no LocalQueue named `default` in the namespace, or Kueue suspends Snapshot's job and a snapshot-first clique waits until Kueue admits it ([job_webhook.go](https://github.com/kubernetes-sigs/kueue/blob/237d77ecdf4a7551784bb5c07a497bb64c5dff2f/pkg/controller/jobs/job/job_webhook.go#L112-L120)). For a clique on Kueue, `waitForPodsReady.recoveryTimeout` also covers a capture, since a snapshot-first update's new pods wait for it.

### Test Plan

- **Unit tests** will cover the changed parts.
- **E2E.** Grove's e2e runs on a k3d cluster ([README](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/e2e/README.md#running-locally)), where Snapshot can't checkpoint. The suite installs Snapshot's CRDs and a small fake that completes or fails `SnapshotJob`s, creates `PodSnapshot`s and sets `nvidia.com/Restored` on restore pods. It covers the happy path in both modes, the hold and its release, an update and its cleanup, PodCliqueSet deletion, and on Kueue, a held gang that gets its Workload only once the capture ends. One test covers a failed capture and the failure limit.
- **Real GPUs.** Before GA, Snapshot on a GPU cluster with a vLLM PodCliqueSet: capture in snapshot-first mode on KAI, Kueue and Volcano and in background mode on KAI, restore, a forced restore failure, and an app that re-reads `refresh-environment`, hostname included.

### Graduation Criteria

- **Alpha, while Snapshot's APIs are alpha.** Both modes, covered by the e2e suite.
- **GA, once they leave alpha.** The real-GPU tests pass, and the user guide covers Snapshot, including per-pod values after restore.

## Alternatives

- **Dropping the per-pod values contract, or adding a Grove function that reads a restored pod's values from Snapshot's file.** Dropping the contract breaks apps that follow today's user guide, with or without Snapshot. A function is more work for Grove, every app must still call it, and it builds on Snapshot's unreleased `refresh-environment`. Documenting how restored pods behave keeps the contract and leaves each app its own way to handle them.
- **Putting the capture pod in a replica's PodGang,** so the scheduler places it with the replica's gang. In snapshot-first mode it would deadlock: a pod waits until its PodGang is scheduled ([syncflow.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/controller/podclique/components/pod/syncflow.go#L503)), and Grove holds the clique's pods until the capture ends. The gang also has a fixed size, such as the pod count Grove gives Kueue ([backend.go](https://github.com/ai-dynamo/grove/blob/72a3335bea7ed6dc2681b3fef53a870047aca955/operator/internal/scheduler/kueue/backend.go#L497-L501)), which an extra pod doesn't fit.
- **Copying the clique's labels to the capture pod,** all of them or an allowlist, so that network policies that select the clique's pods cover it. A Service or router that selects by those labels would then send live traffic to the capture pod, which Snapshot freezes and Grove deletes, and Grove can't tell a policy's labels from a Service's.
- **A snapshot per PodClique, owned by it,** instead of one per clique template version shared by the whole set. It would suit replicas on different nodes, with different parameters or storage, which one snapshot may not fit. Each replica would capture its own, though, and lose it whenever its PodClique goes, on gang termination or scale-in. The snapshot's owner type keeps room for it ([Part 4.2](#part-42-how-a-capture-runs)).

## Appendix

Future work:

- Steering restore pods to compatible nodes with Snapshot's planned node labels.
- Counting only snapshot faults toward the failure limit, using the `nvidia.com/Restored` reason.
- Recapturing a failed or unusable snapshot without a template change.
- Letting the user name the container to capture, which also covers a clique without a GPU container, such as a router.
- A `PodClique` owner type, one snapshot per PodClique ([Alternatives](#alternatives)).
