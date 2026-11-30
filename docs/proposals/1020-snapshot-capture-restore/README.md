# GREP-1020: Snapshot capture and restore

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [Configuration](#configuration)
    - [PCSG](#pcsg)
    - [Standalone PodClique](#standalone-podclique)
    - [Shared rules](#shared-rules)
  - [Pod preparation](#pod-preparation)
  - [Capture](#capture)
    - [Normal flow](#normal-flow)
    - [Failure and retries](#failure-and-retries)
  - [Restore](#restore)
    - [Normal flow](#normal-flow-1)
    - [Startup dependencies](#startup-dependencies)
    - [Failure](#failure)
  - [Member mapping and reuse](#member-mapping-and-reuse)
    - [Existing group snapshots](#existing-group-snapshots)
  - [Monitoring](#monitoring)
  - [Open Questions](#open-questions)
    - [Capture retries](#capture-retries)
    - [Restore retries](#restore-retries)
    - [Passing Snapshot settings through](#passing-snapshot-settings-through)
    - [Recording the captured snapshot](#recording-the-captured-snapshot)
    - [Choosing how each replica starts](#choosing-how-each-replica-starts)
    - [Checking whether a snapshot still matches](#checking-whether-a-snapshot-still-matches)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
<!-- /toc -->

## Summary

Grove can save a prepared replica as a snapshot and use it to start later
replicas. Users can also supply an existing snapshot. They choose which cliques
and containers to capture. Grove manages the Pods and capture requests; Snapshot
saves their state and starts restore attempts from the prepared Pods.

## Motivation

Loading and preparing a workload can take a long time. Restoring a prepared
replica can shorten startup. Grove already manages replica creation and
replacement, so it can manage this flow too.

### Goals

- Capture once for a workload configuration and reuse that capture across replicas.
- Support a single-Pod workload and a group that spans several Pods.
- Let users select the captured containers and the helpers needed during capture.
- Preserve each member's role when restoring into new Pods.

### Non-Goals

- Implement checkpointing, artifact storage, or distributed coordination in Grove.
- Infer which application processes are safe to capture together.
- Move a workload without stopping it, or restore with a different set of members.

## Proposal

Users enable snapshot support on a PodCliqueScalingGroup (PCSG) or a standalone
PodClique. A PCSG replica contains the Pods of its member cliques. Each standalone
PodClique replica is one Pod. Workloads without snapshot support keep their
current behavior.

Both cases share the same replica lifecycle in Grove and use Snapshot's existing
APIs, following [SNEP-324](https://github.com/ai-dynamo/snapshot/pull/325):

| Grove workload | Capture request, created by Grove | Restore trigger |
| --- | --- | --- |
| Standalone PodClique | `PodSnapshot` | Pods prepared for standalone restore. |
| PCSG | `PodGroupSnapshot` | Pods prepared for group restore; Snapshot creates `PodGroupRestore`. |

Without an explicit snapshot reference, Grove manages capture automatically.
When no matching snapshot exists, replica index 0 runs the capture workload.
Grove waits until capture succeeds, fails, or times out. On success, it recreates
replica 0 with new Pods that restore from the snapshot. Later replicas reuse it.

The startup policy defaults to `Immediate`:

| Snapshot state | Policy | Action |
| --- | --- | --- |
| Ready | Either | Restore new replicas. |
| Capture pending | `WaitForCheckpoint` | Replica 0 captures; other replicas wait. |
| Capture pending | `Immediate` | Replica 0 captures; other replicas may start cold. |
| Cannot be checked | Either | Report the error and retry the check. |

With `snapshotRef`, Grove uses the named snapshot and never captures. While that
snapshot is pending, every replica, including index 0, may start cold under
`Immediate` or wait under `WaitForCheckpoint`. A missing, failed, or incompatible
snapshot produces an error.

Grove chooses capture, cold start, or restore once for each new replica before
creating any member Pod. A restore never switches to cold start. Existing cold
replicas keep running when the snapshot becomes Ready.

### Limitations/Risks & Mitigations

Capture occupies replica index 0. With `Immediate` and one requested replica,
serving starts only after capture and restore. Request at least two replicas to
allow serving during capture.

## Design Details

### Configuration

These are partial PodCliqueSet (PCS) template entries; ordinary Pod templates
are omitted. New field names and placement are proposed. Deadline values are
examples, not defaults. Readiness and resume settings use Snapshot's API; how
Grove exposes those types is still open.

#### PCSG

Entry under `spec.template.podCliqueScalingGroups`:

```yaml
- name: model
  cliqueNames: [leader, worker, metrics]
  replicas: 2
  minAvailable: 1
  snapshot:
    startupPolicy: Immediate
    # snapshotRef: prepared-model  # Use an existing PodGroupSnapshot instead.
    captureDeadlineSeconds: 600
    cliques:
      - name: leader
        containers: [engine]
        additionalContainers: [helper]
        podSnapshotTemplate:
          containers:
            - name: engine
              checkpointReadinessProbe:
                file: {path: /tmp/ready-for-snapshot}
              lifecycle:
                postRestore:
                  file: {path: /tmp/restore-complete}
      - name: worker
        containers: [engine]
        additionalContainers: [helper]
        podSnapshotTemplate:
          containers:
            - name: engine
              checkpointReadinessProbe:
                file: {path: /tmp/ready-for-snapshot}
              lifecycle:
                postRestore:
                  file: {path: /tmp/restore-complete}
```

Each selected clique supplies the Snapshot settings for its members. The metrics
clique starts normally and is not captured.

#### Standalone PodClique

Entry under `spec.template.cliques`, not named by any PCSG:

```yaml
- name: worker
  spec:
    roleName: worker
    replicas: 1
    snapshot:
      startupPolicy: WaitForCheckpoint
      # snapshotRef: prepared-worker  # Use an existing PodSnapshot instead.
      captureDeadlineSeconds: 600
      containers: [engine]
      additionalContainers: [helper]
      podSnapshotTemplate:
        containers:
          - name: engine
            checkpointReadinessProbe:
              file: {path: /tmp/ready-for-snapshot}
            lifecycle:
              postRestore:
                file: {path: /tmp/restore-complete}
    # podSpec: the ordinary engine and helper container specifications.
```

This uses the same settings without a clique selection list. Storage settings and
capture-only startup overrides are not shown; their API shape remains open.

#### Shared rules

`snapshotRef` is an optional name-only string in the same namespace: a
`PodGroupSnapshot` for a PCSG, or a `PodSnapshot` for the standalone flow shown
above. Snapshot resolves and pins the snapshot and target identities for a group
restore attempt. Grove does not own or delete externally supplied snapshots.

Each `snapshot.cliques` entry selects all Pods of that clique within one PCSG
replica. Omitted cliques stay in the replica but do not join capture or restore.

Grove builds capture Pods from the normal Pod templates:

| Container selection | Capture behavior |
| --- | --- |
| `containers` | Run and capture. Exactly one entry is supported today. |
| `additionalContainers` | Run without capturing. Omitted means none. |
| Other regular containers | Omit from capture Pods. |
| `initContainers` | Keep unchanged, including native sidecars. |

The lists must name existing regular containers, without duplicates or overlap.
Serving Pods keep all normal containers: selected containers restore; others
start fresh. Grove does not stop helpers while they are still doing capture work.
Startup commands, readiness and resume actions, storage options, and the capture
deadline come from the API. Grove forwards Snapshot settings without defining a
second version of each setting. Snapshot's operator configuration sets the group
formation timeout and restore deadline. Grove exposes neither setting.

### Pod preparation

Before creating a Pod, Grove uses Snapshot's shared library to prepare its normal
template for capture or restore. The library adds the required volumes, probes,
and other settings. Grove supplies the container selection and workload settings.
Group restore Pods name the `PodGroupSnapshot`, the labels that identify their
replica, and the label that carries their member ID. Snapshot's `BuildGroupTarget`
writes these annotations and shapes the destination container.

### Capture

#### Normal flow

```mermaid
sequenceDiagram
    participant G as Grove
    participant K as Kubernetes
    participant S as Snapshot
    participant W as Capture workload
    Note over G: Morph replica 0 Pods with Snapshot's library
    G->>K: Create capture Pods
    K-->>G: Source Pod names and UIDs
    Note over W: Pods start and prepare their state
    G->>K: Create PodGroupSnapshot
    S->>K: Observe capture request
    S->>K: Create group content and member capture work
    S->>W: Check capture readiness
    W-->>S: Ready for capture
    S->>W: Capture selected containers
    Note over S: Write snapshot data
    S->>K: Mark snapshot Ready
    K-->>G: Snapshot status update
    G->>K: Delete any remaining capture replica Pods
    K-->>G: All source Pods terminated
    Note over G: Recreate replica 0 using the restore flow
```

The diagrams show the multi-Pod flow. Kubernetes covers the API, scheduler, and
kubelet; Snapshot covers its operator, coordinator, and agents. Excluded cliques
and helpers run alongside capture. Snapshot creates `PodGroupSnapshotContent` to
record the captured members and binds each member's content to it. Grove
observes the namespaced snapshot's status.

While replica 0 is capturing, Grove waits for the snapshot result before starting
replacement Pods and lets the other capture members finish. Capture preparation
must allow every member to start and reach capture readiness.

After Snapshot reports success, Grove deletes any remaining source Pods and waits
for them all to terminate. It then recreates replica 0 in restore mode with new
Pod UIDs.

#### Failure and retries

On failure, Grove records the reason and deletes the whole capture replica.
After all its Pods terminate and a retry delay passes, Grove creates new capture
Pods at index 0 and a new snapshot request. The failed request stays failed.
Retries stop at a limit, after which a user must request another attempt. A
controller restart does not reset the count. Existing cold replicas keep running.

### Restore

#### Normal flow

```mermaid
sequenceDiagram
    participant G as Grove
    participant K as Kubernetes
    participant S as Snapshot
    participant W as Restore workload
    G->>K: Read snapshot and check it is Ready and matches
    Note over G: Morph target Pods with Snapshot's library
    G->>K: Create Pods with restore annotations and labels
    S->>K: Create PodGroupRestore at the group's first Pod
    S->>K: Record and claim each Pod
    Note over K,W: Schedule Pods and start waiting destination containers
    S->>K: Form group once every member runs
    S->>K: Pin identities
    S->>W: Restore selected containers and signal resume
    S->>K: Report restore result
    K-->>G: PodGroupRestore status and failures
    K->>W: Check normal workload readiness
    W-->>K: Ready
    K-->>G: Pod readiness updates
```

Grove prepares and creates the selected Pods only for a Ready snapshot. Their
destination command waits without starting the workload cold, and their startup
probe holds readiness until restore completes. Grove's normal gang scheduling
applies; Snapshot adds no scheduling gate. Other containers and excluded cliques
start normally.

Each group target carries the three annotations. Grove writes them through
Snapshot's `BuildGroupTarget`. With the default member IDs, Grove supplies:

```yaml
annotations:
  nvidia.com/restore-from-group: prepared-model
  nvidia.com/restore-group-labels: >-
    grove.io/podcliquescalinggroup,grove.io/podcliquescalinggroup-replica-index
  nvidia.com/restore-member-label: grove.io/podcliquescalinggroup-pod-index
```

The PCSG name and its replica index identify one workload replica, and together
they form its group key. A PodGang can contain several such replicas, so its name
alone is not the group key. The key is reused: a replica index scaled in and out
again, or a workload recreated under the same name, gets the same key. Grove
therefore keeps generations apart.

When Grove retires a restore replica, it creates no Pod under that replica's
group key until every Pod of the retired replica has been deleted from the API.
This applies to scale-in, failed restores, replica replacement, and workload
deletion. Grove checks this per replica before creating any of its PodCliques:
deleting each PodClique in the foreground would not cover the Pods of the
replica's other cliques.

Replacing an individual lost Pod before the group forms does not retire the
replica: the replacement joins the same generation. Once the group has formed,
losing a Pod requires retiring the whole replica.

Snapshot creates `PodGroupRestore` when the group's first Pod appears. The
attempt carries the PCSG name and replica-index labels as copies of the group
key. Its `Formed` condition says why the group is waiting. Grove finds the
attempt by those labels and `spec.snapshotRef.uid`, and watches it. Grove needs
`get`, `list` and `watch` on `podgrouprestores`. Normal workload probes determine
serving readiness.

#### Startup dependencies

For a replica created in restore form, Grove skips its generated `StartsAfter`
waits between captured cliques of that same PCSG replica. Every destination
container must exist before the group can restore, so waiting for a peer to
become Ready would deadlock. Snapshot's release barrier lets members resume only
after every member is reconstructed.

Dependencies on services outside the restore group remain, including excluded
cliques that start cold. An excluded clique may also wait for a restored member
to become Ready. Capture and cold replicas keep every existing dependency.

Grove checks the actual startup waits, including waits across replicas sharing a
PodGang, with each restore group treated as one unit. It rejects detectable
cycles at admission and checks runtime-dependent waits during reconciliation.
For example, if captured A waits for excluded X, and X waits for captured B, cold
startup can run B, then X, then A. Restore would deadlock: B waits for A's
container to exist while A waits for X to see B Ready.

User-provided init containers and native-sidecar startup checks must also finish
without waiting for restored peers. The captured engine's startup script does
not run again; the restored process resumes from its saved state.

#### Failure

Grove watches the attempt's `Failed=True`, including `FormationTimeout` before
formation. Before retiring the whole failed replica, including any running
members, it checks the recorded Pod UIDs against the replica's current Pods so
an old failure cannot delete a newer replica. Snapshot deletes a finished
attempt once none of its recorded Pods exists, so the next generation gets a
new attempt. The restore retry policy remains open.

For a restore replica, whole-replica retirement takes precedence over replacing
individual terminal Pods. Under `restartPolicy: Never`, replacing only ended
Pods leaves released members claimed by the old attempt, so replacements cannot
form a group. Under `Always`, ended destinations keep restarting and never
trigger terminal-Pod replacement.

After the group forms, its Pod membership is fixed. While the attempt is
unfinished, losing a Pod fails it, and Grove retires the whole replica. After a
successful restore, losing a Pod still requires retiring the whole replica, but
leaves the attempt's outcome successful.

Snapshot bounds formation from its first observation of a recorded Pod on a
node. Partial placement uses this budget while peers wait. If the group does
not form in time, the attempt fails with `FormationTimeout`. The restore
deadline starts at formation. Grove acts on the attempt's `Failed` condition,
whatever the reason, and needs no formation timer of its own.

### Member mapping and reuse

For automatic PCSG capture, Grove takes each member ID from the existing
`grove.io/podcliquescalinggroup-pod-index` label. With one leader followed by two
workers in the PCSG's clique order:

| Member ID | Capture source | Restore target |
| --- | --- | --- |
| `"0"` | Original leader | New leader |
| `"1"` | Original worker 0 | New worker 0 |
| `"2"` | Original worker 1 | New worker 1 |

Grove lists capture members in `snapshot.cliques` order, then Pod index order.
Snapshot records that order, but restore matches by member ID. New Pod names,
UIDs, and nodes do not change the mapping. The first member need not be the
workload leader. Selecting only some cliques may leave gaps in the IDs; Grove
preserves their index-label values. IDs must be unique and fit Snapshot's name
limits.

A member ID must name the same workload role at capture and at restore.
Snapshot checks IDs and ranks, not roles. Grove records `cliqueNames` in order
and each clique's size, including excluded cliques, in the compatibility data
on its captures. Excluded cliques shift the index offsets. Grove compares this
data before any reuse. A mismatch triggers a new capture in automatic mode, or
a refusal with a status reason when the user supplies `snapshotRef`.

#### Existing group snapshots

By default, Grove expects the same member IDs when using an existing snapshot.
If that snapshot uses different IDs, users can set `memberIDs` on each selected
clique. For example, with one leader Pod and two worker Pods:

```yaml
snapshot:
  snapshotRef: existing-capture
  cliques:
    - name: leader
      containers: [engine]
      memberIDs: [saved-head]
    - name: worker
      containers: [engine]
      memberIDs: [saved-worker-a, saved-worker-b]
```

Each `memberIDs` entry names a captured member for the corresponding Pod index
within that clique: `saved-head` goes to leader Pod 0; `saved-worker-a` and
`saved-worker-b` go to worker Pods 0 and 1. When any clique uses this override,
Grove puts `grove.io/snapshot-member-id` on every selected Pod in that group and
names it in `restore-member-label`. Cliques without an override put their
default IDs in that label. The label key is the same across the group, and
Grove's native index labels stay unchanged. The override label is never one of
the group labels: Snapshot refuses a declaration whose member label is also a
group label. Snapshot reports an ID absent from the capture as `Formed=False`
with reason `MemberNotCaptured`.

Before creating restore Pods, Grove checks that each selected clique has one
ID per Pod, that IDs are unique across cliques, and that every captured member
is mapped exactly once. It never guesses the mapping from the snapshot's list
order.

For captures without Grove's compatibility data, the caller supplies the role
mapping, using `memberIDs` if needed. Grove checks only that the IDs exist and
the counts match. This covers captures made by hand, by another integration,
or imported. Other compatibility inputs remain open below.

### Monitoring

Grove status shows capture progress, the selected snapshot, and Snapshot's failure
reason. Exact status fields and events remain open.

### Open Questions

#### Capture retries

How many times should Grove retry capture, and how long should it wait between
attempts? How does a user request another attempt after reaching the limit?

#### Restore retries

Should Grove retry a failed restore automatically? If so, how many times and with
what delay?

#### Passing Snapshot settings through

Should Grove reuse Snapshot's API types or accept a block of settings that it
forwards unchanged? Reusing types gives typed validation, but exposing new fields
requires updating Grove's Snapshot dependency and CRDs. Forwarding settings can
avoid that update only when Grove does not need to act on the new fields itself.

#### Recording the captured snapshot

Where should Grove record the snapshot produced by automatic capture? Proposed:
PCS status, with an entry per PCSG or standalone clique and workload revision.
Choose one controller to own that record.

#### Choosing how each replica starts

How does Grove keep one decision for all Pods of a replica: capture, cold start,
or restore? Proposed: choose before creating any member, then pass the decision
down to Pod creation. Confirm how later reconciles and controller restarts keep
that same decision.

#### Checking whether a snapshot still matches

The ordered clique names and their sizes, including excluded cliques, are part
of the compatibility check described in [Member mapping and reuse](#member-mapping-and-reuse).
Which other workload settings require a new snapshot? Proposed: reuse Dynamo's
versioned configuration hash, sharing generic code where possible. The hash is
a fingerprint of the settings used for capture. Its remaining inputs and where
it is stored remain open.

### Test Plan

Extend the PodClique and PCSG controller tests and add end-to-end coverage for:

- Container selection, helpers, and member mapping into new Pod identities.
- Native index labels and explicit member mappings, including excluded cliques,
  separate PCSG replicas, and missing, extra, duplicate, or incorrectly sized IDs.
- Snapshot creating an attempt from the group's first Pod, with no request from
  Grove. A replacement before formation joins it; a loss after formation fails
  an unfinished attempt, while a loss after success leaves it successful.
- Formation timing out with `FormationTimeout` when the last member never
  schedules, and Grove retiring the replica.
- Finding and watching attempts by their PCSG name and replica-index labels.
- With `memberIDs`, every selected Pod carrying `grove.io/snapshot-member-id`
  and `restore-member-label` naming that label.
- Reordering `cliqueNames`, or resizing an excluded clique, causing automatic
  recapture or refusal with a status reason for an explicit `snapshotRef`.
- Skipping internal restore-group waits, keeping outside dependencies, refusing
  cycles across cliques and replicas, and preserving capture and cold startup
  order.
- Both startup policies, with automatic capture and existing snapshots.
- One startup decision per replica across reconciles and controller restarts.
- Waiting for the capture result before replacing replica 0 in restore mode.
- Capture retries that wait for cleanup and stop at the limit across restarts.
- Deleting the whole failed restore replica before any retry; an old attempt's
  failure must not delete newer Pods.
- Whole-replica retirement taking precedence over individual terminal-Pod
  replacement under both `restartPolicy: Never` and `Always`.
- A member released before a peer fails continuing to run until Grove retires
  the replica.
- Generations under one group key: scaling a restore replica that is still
  waiting for its group in and quickly out again, and deleting and recreating the
  workload under the same name. No Pod of the new generation is created until
  every Pod of the old one is deleted, including a Pod whose termination is
  delayed by a long grace period. Old and new Pods are never grouped. A Pod
  lost after formation retires the whole replica, rather than being replaced
  alone.
- API errors causing no cold start, and external snapshots never being deleted.
- Workloads without snapshot support keeping their existing behavior.

### Graduation Criteria

Open: which features and tests are required for alpha, beta, and stable releases?
