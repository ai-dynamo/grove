# GREP-1020: Snapshot capture and restore

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [Prerequisites](#prerequisites)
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
    - [Snapshot availability](#snapshot-availability)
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
- Capture a replica that is already serving.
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

Without an explicit snapshot reference, Grove uses the next replica it needs to
create for capture when no matching snapshot exists. Each PCSG or standalone
PodClique has at most one capture in progress per workload revision. After
capture succeeds, Grove recreates that replica in restore mode. If a snapshot
is lost later, the next new replica can capture while existing replicas keep
serving.

The startup policy defaults to `Immediate`. It applies to new replicas that
Grove has not selected for capture.

| Snapshot state | Policy | Action |
| --- | --- | --- |
| Ready | Either | Create restore Pods. |
| Capture assigned or snapshot pending | `WaitForCheckpoint` | Wait before creating Pods. |
| Capture assigned or snapshot pending | `Immediate` | Create cold Pods from the normal template. |
| Cannot be checked | Either | Report the error and retry the check. |

With `snapshotRef`, Grove uses the named snapshot and never captures. The same
startup policies apply while that snapshot is pending. A missing, failed, or
incompatible reference produces an error.

Grove chooses capture, cold start, or restore once for each new replica before
creating any member Pod. Existing cold replicas keep running when the snapshot
becomes Ready.

### Limitations/Risks & Mitigations

- Capture uses one requested replica. With only one replica, the initial capture
  delays serving. With `Immediate`, request at least two replicas to allow
  serving during capture.
- Artifacts can disappear, and full or unavailable storage can prevent capture
  or restore. For automatically managed snapshots, `Immediate` starts a fresh
  cold replica after an unrecoverable Snapshot failure or after retries run out.
  Grove cleans up the whole failed replica before recreating it from the normal
  Pod templates. `WaitForCheckpoint` reports the failure and waits for a usable
  snapshot.

## Design Details

### Prerequisites

- The cluster admin installs Snapshot and configures artifact storage. PCSG
  capture and restore require an operator and node agents that support groups.
- The workload author supplies an image that supports Snapshot. The application
  prepares for capture, signals when capture is safe, and resumes after restore.
  On mixed GPU clusters, use Grove's placement settings to run capture and
  restore Pods on compatible nodes.

### Configuration

These are partial PodCliqueSet (PCS) template entries; ordinary Pod templates
are omitted. New field names and placement are proposed. Deadline values are
examples, not defaults. Readiness and resume settings use Snapshot's API; how
Grove exposes those types is still open.

#### PCSG

Entries under `spec.template`:

```yaml
podCliqueScalingGroups:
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
    spec:
      snapshot:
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
    spec:
      snapshot:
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
  - name: metrics
    # spec: the ordinary metrics Pod template.
```

The PCSG sets the startup policy, snapshot reference, and capture deadline.
Each member clique with `spec.snapshot` supplies container selection and other
settings for its Pods. The metrics clique has no snapshot settings and starts
normally.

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

A standalone clique sets both startup and container settings.

#### Shared rules

`snapshotRef` is an optional name-only string in the same namespace: a
`PodGroupSnapshot` for a PCSG, or a `PodSnapshot` for the standalone flow shown
above. Snapshot resolves and pins the snapshot and target identities for a group
restore attempt. Grove does not own or delete externally supplied snapshots.

In a PCSG with snapshot support enabled, setting `spec.snapshot` on a member
clique selects all its Pods in a replica for capture and restore. The group
settings apply to the entire replica.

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

A cold start uses the normal Pod template. For capture, the workload author
supplies any capture-specific startup settings. Grove uses Snapshot's shared
library to prepare the Pods for capture or restore, including adding volumes,
probes, and annotations.

Group restore Pods name the `PodGroupSnapshot`, the labels that identify their
replica, and the label that carries their member ID. Snapshot's `BuildGroupTarget`
writes these annotations and shapes the destination container.

### Capture

#### Normal flow

Grove records the capture replica in PCS status before creating its Pods.
Other replicas follow the startup policy as soon as capture is assigned.
The assignment survives controller restarts.

```mermaid
sequenceDiagram
    participant G as Grove
    participant K as Kubernetes
    participant S as Snapshot
    participant W as Capture workload
    G->>K: Record the selected capture replica
    Note over G: Prepare its Pods with Snapshot's library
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
    K-->>G: All source Pods deleted
    Note over G: Recreate the replica using the restore flow
```

The diagrams show the multi-Pod flow. Kubernetes covers the API, scheduler, and
kubelet; Snapshot covers its operator, coordinator, and agents. Excluded cliques
and helpers run alongside capture. Snapshot creates `PodGroupSnapshotContent` to
record the captured members and binds each member's content to it. Grove
observes the namespaced snapshot's status.

Grove lets peers finish when a captured container exits as expected. Per-Pod
replacement and gang cleanup for those exits wait for the capture result.
Capture preparation must allow every member to start and reach capture readiness.

After Snapshot reports success, Grove deletes the source Pods and waits for
them to be gone before recreating the replica in restore mode.

#### Failure and retries

On failure, Grove records the reason and deletes the whole capture replica.
Each retry creates fresh Pods and a new snapshot request after cleanup and a
delay. Grove stops automatic capture for the revision when it reaches the
retry limit. A new replica or controller restart does not reset the count.
If the capture replica is scaled in, Grove cleans up its attempt and Pods
before assigning another replica.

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
formation. It also watches the selected snapshot while waiting for an attempt.
If the snapshot disappears before Snapshot creates an attempt, Grove retires
the waiting replica. Before retiring a replica, Grove checks the failure
against the current Pod UIDs. Snapshot deletes a finished attempt once none
of its recorded Pods exists.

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
whatever the reason.

### Member mapping and reuse

For automatic PCSG capture, Grove takes each member ID from the existing
`grove.io/podcliquescalinggroup-pod-index` label. With one leader followed by two
workers in the PCSG's clique order:

| Member ID | Capture source | Restore target |
| --- | --- | --- |
| `"0"` | Original leader | New leader |
| `"1"` | Original worker 0 | New worker 0 |
| `"2"` | Original worker 1 | New worker 1 |

Grove lists capture members in `cliqueNames` order, then Pod index order.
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
If that snapshot uses different IDs, users can set `spec.snapshot.memberIDs`
on each selected clique. For example, with one leader Pod and two worker Pods:

```yaml
podCliqueScalingGroups:
  - name: model
    cliqueNames: [leader, worker]
    snapshot:
      snapshotRef: existing-capture
cliques:
  - name: leader
    spec:
      snapshot:
        containers: [engine]
        memberIDs: [saved-head]
  - name: worker
    spec:
      snapshot:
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

PCS status shows capture progress, the selected snapshot, and failures such as
missing Snapshot APIs or unavailable artifacts. It records the reason for a
cold fallback. Exact status fields and events remain open.

### Open Questions

#### Snapshot availability

How long should Grove wait if the Snapshot APIs exist but the operator never
processes a capture request or creates a restore attempt? Before the operator
acts, there may be no Snapshot deadline.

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

How should a workload supply a different command or arguments for capture?

#### Recording the captured snapshot

Which Grove controller owns the PCS status entry that records the capture
replica and its resulting snapshot?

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
- Both startup policies with automatic and explicit snapshots. A pending
  snapshot triggers no new capture.
- At most one capture in flight per revision, including during scale-up and
  after snapshot loss while existing replicas serve.
- One startup decision per replica across controller restarts. Expected
  container exits leave capture peers running until the result is known.
- Capture retries that wait for cleanup and stop at the limit across restarts.
- Snapshot loss before a restore attempt appears. Automatic snapshots fall
  back under `Immediate` on terminal capture or restore failures after applicable
  retries, and `WaitForCheckpoint` reports the failure and waits.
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
- Missing Snapshot APIs reported in PCS status, API read errors causing no
  cold start, and external snapshots never being deleted.
- Workloads without snapshot support keeping their existing behavior.

### Graduation Criteria

Open: which features and tests are required for alpha, beta, and stable releases?
