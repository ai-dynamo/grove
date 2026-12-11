# GREP-1074: `PodCliqueSetRuntimeInfoShard` Resource

<!-- toc -->
- [Summary](#summary)
- [Motivation](#motivation)
  - [Goals](#goals)
  - [Non-Goals](#non-goals)
- [Proposal](#proposal)
  - [User Stories](#user-stories)
    - [Story 1: Bounded per-replica desired metadata for large <code>PodCliqueSet</code>s](#story-1-bounded-per-replica-desired-metadata-for-large-podcliquesets)
    - [Story 2: Extending per-replica controller state in <code>v1beta2</code>](#story-2-extending-per-replica-controller-state-in-v1beta2)
  - [Limitations/Risks &amp; Mitigations](#limitationsrisks--mitigations)
- [Design Details](#design-details)
  - [API Specification (<code>grove.io/v1beta1</code>)](#api-specification-groveiov1beta1)
  - [Controller Configuration](#controller-configuration)
  - [Sharding, Naming, and Sizing](#sharding-naming-and-sizing)
  - [Lifecycle, Labels, Annotations, GC, and RBAC](#lifecycle-labels-annotations-gc-and-rbac)
  - [Startup Shard Size Migration](#startup-shard-size-migration)
  - [Validation and Extension Path](#validation-and-extension-path)
  - [Monitoring](#monitoring)
  - [Test Plan](#test-plan)
  - [Graduation Criteria](#graduation-criteria)
    - [Alpha](#alpha)
    - [Beta](#beta)
    - [GA](#ga)
- [Alternatives](#alternatives)
  - [Storing per-replica entries directly in <code>PodCliqueSet</code>](#storing-per-replica-entries-directly-in-podcliqueset)
  - [Overloading <code>PodGangMap</code>](#overloading-podgangmap)
  - [One runtime-info object per replica](#one-runtime-info-object-per-replica)
  - [Finalizer-pinned child resources](#finalizer-pinned-child-resources)
  - [Immutable per-<code>PodCliqueSet</code> <code>shardSize</code> pinning (without startup migration)](#immutable-per-podcliqueset-shardsize-pinning-without-startup-migration)
- [Appendix](#appendix)
<!-- /toc -->

## Summary

This GREP introduces `PodCliqueSetRuntimeInfoShard` in `grove.io/v1beta1`, a sharded, lazily created Kubernetes Custom Resource for storing per-replica `PodCliqueSet` desired metadata (`Spec`) and controller-maintained runtime state (`Status`). Replica entries are partitioned across shards of configurable capacity (`controllers.podCliqueSet.runtimeInfoShardSize`, defaulting to `1,000` replicas per shard) with deterministic names, `OwnerReference`-based garbage collection, and an automatic leader-elected startup migrator that reshard-aligns existing `PodCliqueSet` shards whenever the configured shard size changes. Together, these provide a bounded, etcd-safe foundation that downstream features — such as per-replica revision pinning, scale-in deletion cost, and `v1beta2` per-replica restart/completion tracking (GREP-0877) — can extend additively without bloating `PodCliqueSet` objects or overloading `PodGangMap`.

## Motivation

Several upcoming Grove features require persisting per-replica data keyed by `PodCliqueSet` replica index:

- **Termination and restart accounting (GREP-0877 / [#877](https://github.com/ai-dynamo/grove/issues/877)):** per-replica restart counts, in-flight restart phases, terminal states, and completion timestamps.
- **Per-replica `ControllerRevision` pinning during rolling updates:** remembering which revision each un-updated replica is pinned to so recovery or scaling operations never mix versions within a replica.
- **Per-replica deletion cost:** associating a scale-in preference with individual replica indices.

Storing this data directly on `PodCliqueSet` scales linearly with `spec.replicas`, risks exceeding etcd's 1.5 MiB per-object size limit at large scale, and causes heavy write amplification across unrelated replicas. Overloading `PodGangMap` conflates gang-scheduling topology with replica lifecycle metadata, and storing per-replica accounting on child objects via finalizers leaves permanently `Terminating` objects behind and blocks garbage collection of owned resources.

Introducing a dedicated, sharded `PodCliqueSetRuntimeInfoShard` resource in `grove.io/v1beta1` solves the storage and lifecycle mechanics once so feature GREPs can extend `Spec` and `Status` additively.

### Goals

- Define the `PodCliqueSetRuntimeInfoShard` CRD in `grove.io/v1beta1` with minimal, extensible keyed sparse lists in both `Spec` (`ReplicaRuntimeInfos`) and `Status` (`ReplicaStates`), each keyed by replica `Index`.
- Establish deterministic sharding with a startup-configurable shard size (`controllers.podCliqueSet.runtimeInfoShardSize`, defaulting to `1,000` replicas per shard) and deterministic naming (`<pcs-name>-runtime-shard-<shard-no>`) for direct `Get` lookups without label-selector list scans.
- Automatically migrate all existing `PodCliqueSet` shards on the cluster at operator startup (under leader election, before controllers begin reconciling) whenever their recorded shard size differs from the configured `runtimeInfoShardSize`.
- Define lazy shard creation, `OwnerReference`-based garbage collection, labels/annotations, RBAC, and validation invariants.
- Provide a clean additive evolution path so future `v1beta1` features and `v1beta2` extensions (such as GREP-0877) can add fields to `PodCliqueSetReplicaRuntimeInfo` and `ReplicaRuntimeState` without breaking existing shard objects.

### Non-Goals

- Defining `ControllerRevision` creation, revision pinning, or rolling-update controller integration (deferred to a follow-up GREP that will extend `PodCliqueSetReplicaRuntimeInfo`).
- Defining per-replica `deletionCost` or scale-in selection logic (deferred to a follow-up GREP).
- Adding restart counts, restart phases, terminal states, or completion timestamps to `ReplicaRuntimeState` (defined in `v1beta2` by GREP-0877).
- Introducing sibling shard kinds for `PodCliqueScalingGroup` (`PodCliqueScalingGroupRuntimeInfoShard`) or `PodClique` (`PodCliqueRuntimeInfoShard`); those follow the same sharded pattern when their consuming features land.

## Proposal

Grove adds a namespaced `PodCliqueSetRuntimeInfoShard` resource to API group `grove.io/v1beta1`, owned by a `PodCliqueSet`.

```mermaid
flowchart LR
  PCS["PodCliqueSet (pcs-a)"] -->|"controller OwnerReference (lazy creation)"| S0["PodCliqueSetRuntimeInfoShard: pcs-a-runtime-shard-0 (indices 0..999)"]
  PCS -->|"controller OwnerReference (lazy creation)"| S1["PodCliqueSetRuntimeInfoShard: pcs-a-runtime-shard-1 (indices 1000..1999)"]
  S0 --> Spec0["Spec.ReplicaRuntimeInfos (keyed by index; extensible)"]
  S0 --> Status0["Status.ReplicaStates (keyed by index; extensible in v1beta2 / GREP-0877)"]
```

Key design properties:

- **Configurable sharding read on startup:** Each shard covers a contiguous range of `shardSize` replica indices (`shard-0` covers `[0, shardSize - 1]`, `shard-1` covers `[shardSize, 2*shardSize - 1]`, and in general `shardNo = index / shardSize`). `shardSize` defaults to `1,000` and is configurable via `OperatorConfiguration` (`controllers.podCliqueSet.runtimeInfoShardSize`) and Helm `operator/charts/values.yaml`.
- **Self-describing shards and automatic startup migration:** Every shard records the shard size it was materialized under in annotation `grove.io/runtime-info-shard-size`. On operator startup, after acquiring leader election and before controllers begin reconciling, Grove scans existing shards and losslessly migrates any `PodCliqueSet` whose shards do not match the configured `runtimeInfoShardSize`.
- **Sparse lists with map semantics:** Both `spec.replicaRuntimeInfos` and `status.replicaStates` are sparse lists keyed by `index` (`+listType=map`, `+listMapKey=index`). Only replicas that actually carry metadata or state have an entry.
- **Lazy creation:** A shard is created only when a controller or consumer has at least one non-empty entry to persist for that shard's index range. Workloads that do not use per-replica features create zero shard objects and incur zero extra API writes.
- **Clean separation of `Spec` and `Status`:** `Spec` holds desired per-replica runtime metadata, while `Status` (served through the `/status` subresource) holds controller-maintained per-replica runtime state, avoiding optimistic-concurrency conflicts between desired metadata writes and controller status updates.
- **Additive extensibility:** In `v1beta1`, `PodCliqueSetReplicaRuntimeInfo` and `ReplicaRuntimeState` contain only the `index` key. Subsequent features add optional fields to either struct (for example, GREP-0877 extends `ReplicaRuntimeState` in `v1beta2` with restart and completion tracking) without changing shard naming, sharding math, or ownership semantics.

### User Stories

#### Story 1: Bounded per-replica desired metadata for large `PodCliqueSet`s

As a Grove contributor implementing per-replica features (such as revision pinning or deletion cost) for a `PodCliqueSet` with thousands of replicas, I want a dedicated sharded `Spec` container keyed by replica index so that per-replica metadata stays bounded well below etcd object limits and does not bloat `PodCliqueSet.spec`.

#### Story 2: Extending per-replica controller state in `v1beta2`

As an author of GREP-0877 (termination and restart policies), I want a shared, sharded `PodCliqueSetRuntimeInfoShard` `Status` schema already established in `v1beta1` so that `v1beta2` can add restart counts, in-flight restart phases, and completion outcomes to `ReplicaRuntimeState` without introducing finalizers on child resources or growing `PodCliqueSet.status`.

### Limitations/Risks & Mitigations

| Risk | Mitigation |
|---|---|
| **Additional API objects in etcd.** Introducing a new CRD adds objects per `PodCliqueSet` when per-replica state is used. | Shards are created lazily only when an entry must be persisted (zero objects for workloads without per-replica metadata/state), hold up to `runtimeInfoShardSize` (`1,000` default) replicas per shard, and carry a controller `OwnerReference` for automatic garbage collection. |
| **Operator rollout split-brain when changing `runtimeInfoShardSize`.** During a rolling upgrade of the Grove operator itself, an old operator pod and a new operator pod could temporarily coexist with different configured shard sizes. | Startup shard migration runs only after acquiring the leader election lease (`<-mgr.Elected()`) and strictly before `RegisterControllers` starts reconcilers, so old and new operator replicas never read or write conflicting shard layouts concurrently. |
| **Operator crash mid-migration.** Overwriting shards in the wrong order during resharding could drop entries if the operator crashes midway. | The migrator writes target shards in a provably lossless order (descending `shardNo` when shrinking, ascending `shardNo` when growing), stamps `grove.io/runtime-info-shard-size` on each shard only after both `Spec` and `Status` are persisted, and fails closed if conflicting multi-hop unmigrated shard sizes are detected. |
| **Startup latency on large clusters.** Migrating every `PodCliqueSet` on startup could delay controller readiness if done naively. | The migrator lists `PodCliqueSetRuntimeInfoShard` objects directly (`O(existing shards)` — an instant no-op when shards are already aligned or when lazy creation created zero shards) and migrates mismatched `PodCliqueSet`s with bounded concurrency. |
| **Concurrent updates to desired metadata and controller state.** Writing desired metadata and runtime status to the same object could cause resource-version conflicts. | `PodCliqueSetRuntimeInfoShard` enables `+kubebuilder:subresource:status` so `Spec` and `Status` are updated independently, and both slices declare `+listType=map` with `+listMapKey=index` for clean Server-Side Apply merging per replica index. |
| **Unbounded shard retention after scale-in.** Scaling a `PodCliqueSet` down across shard boundaries could leave empty trailing shards behind. | Controllers prune entries for removed replica indices and delete any shard whose `spec.replicaRuntimeInfos` and `status.replicaStates` are both empty. |

## Design Details

### API Specification (`grove.io/v1beta1`)

`PodCliqueSetRuntimeInfoShard` is added to `operator/api/core/v1beta1/podcliquesetruntimeinfoshard.go` and registered in `operator/api/core/v1beta1/register.go` alongside `PodGangMap`:

```go
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:resource:shortName={pcsris}

// PodCliqueSetRuntimeInfoShard stores sharded per-replica desired metadata and
// controller-maintained runtime state for a contiguous range of PodCliqueSet replica indices.
type PodCliqueSetRuntimeInfoShard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// Spec holds desired per-replica runtime metadata (extensible for future fields such as
	// revision pinning and deletion cost).
	// +optional
	Spec PodCliqueSetRuntimeInfoShardSpec `json:"spec,omitempty"`
	// Status holds controller-maintained per-replica runtime state (extensible by downstream
	// features such as GREP-0877 in v1beta2).
	// +optional
	Status PodCliqueSetRuntimeInfoShardStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// PodCliqueSetRuntimeInfoShardList is a list of PodCliqueSetRuntimeInfoShard resources.
type PodCliqueSetRuntimeInfoShardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	// Items is the list of PodCliqueSetRuntimeInfoShard resources.
	Items []PodCliqueSetRuntimeInfoShard `json:"items"`
}

// PodCliqueSetRuntimeInfoShardSpec defines desired per-replica runtime metadata within a shard.
type PodCliqueSetRuntimeInfoShardSpec struct {
	// ReplicaRuntimeInfos is a sparse list of per-replica metadata keyed by replica index.
	// +listType=map
	// +listMapKey=index
	// +optional
	ReplicaRuntimeInfos []PodCliqueSetReplicaRuntimeInfo `json:"replicaRuntimeInfos,omitempty"`
}

// PodCliqueSetReplicaRuntimeInfo holds desired runtime metadata for a single PodCliqueSet replica.
type PodCliqueSetReplicaRuntimeInfo struct {
	// Index is the zero-based replica index within the owning PodCliqueSet.
	// +kubebuilder:validation:Minimum=0
	Index int32 `json:"index"`
}

// PodCliqueSetRuntimeInfoShardStatus defines controller-maintained per-replica runtime state within a shard.
type PodCliqueSetRuntimeInfoShardStatus struct {
	// ReplicaStates is a sparse list of per-replica runtime state keyed by replica index.
	// +listType=map
	// +listMapKey=index
	// +optional
	ReplicaStates []ReplicaRuntimeState `json:"replicaStates,omitempty"`
}

// ReplicaRuntimeState holds controller-maintained runtime state for a single replica index.
type ReplicaRuntimeState struct {
	// Index is the zero-based replica index within the owning PodCliqueSet.
	// +kubebuilder:validation:Minimum=0
	Index int32 `json:"index"`
}
```

Example object:

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSetRuntimeInfoShard
metadata:
  name: my-pcs-runtime-shard-0
  namespace: default
  labels:
    app.kubernetes.io/part-of: my-pcs
    app.kubernetes.io/managed-by: grove-operator
    app.kubernetes.io/component: podcliqueset-runtime-info-shard
  annotations:
    grove.io/runtime-info-shard-size: "1000"
  ownerReferences:
    - apiVersion: grove.io/v1beta1
      kind: PodCliqueSet
      name: my-pcs
      uid: 11111111-2222-3333-4444-555555555555
      controller: true
      blockOwnerDeletion: true
spec:
  replicaRuntimeInfos:
    - index: 0
status:
  replicaStates:
    - index: 0
```

### Controller Configuration

`shardSize` is configured as an operator startup option on `PodCliqueSetControllerConfiguration` in `operator/api/config/v1beta1/types.go` (with matching `v1alpha1` config conversion) and exposed via Helm in `operator/charts/values.yaml`:

```go
const (
	// DefaultRuntimeInfoShardSize is the default number of replica indices per shard.
	DefaultRuntimeInfoShardSize int32 = 1000
	// MinRuntimeInfoShardSize is the minimum allowed shard size.
	MinRuntimeInfoShardSize int32 = 1
	// MaxRuntimeInfoShardSize bounds per-shard object size safely below etcd's 1.5 MiB limit.
	MaxRuntimeInfoShardSize int32 = 2000
)

// PodCliqueSetControllerConfiguration defines the configuration for the PodCliqueSet controller.
type PodCliqueSetControllerConfiguration struct {
	// ConcurrentSyncs is the number of workers used for the controller to concurrently work on events.
	// +optional
	ConcurrentSyncs *int `json:"concurrentSyncs,omitempty"`
	// RuntimeInfoShardSize is the number of replica indices stored per PodCliqueSetRuntimeInfoShard.
	// Defaults to 1000. Valid range is [1, 2000]. Read once at operator startup.
	// +optional
	RuntimeInfoShardSize *int32 `json:"runtimeInfoShardSize,omitempty"`
}
```

- **Defaulting (`operator/api/config/v1beta1/defaults.go`):** `SetDefaults_PodCliqueSetControllerConfiguration` sets `RuntimeInfoShardSize` to `1000` when nil.
- **Validation (`operator/api/config/validation/validation.go`):** `validatePodCliqueSetControllerConfiguration` rejects values outside `[1, 2000]`. Failing validation aborts operator startup before any controller or migrator runs.
- **Helm (`operator/charts/values.yaml`):** Exposes `config.controllers.podCliqueSet.runtimeInfoShardSize: 1000`.

### Sharding, Naming, and Sizing

- **Configured shard size:** `shardSize = *operatorConfig.Controllers.PodCliqueSet.RuntimeInfoShardSize` (default `1000`, valid range `[1, 2000]`), read once on operator startup and passed into the `PodCliqueSet` reconciler and shard helpers.
- **Index-to-shard mapping:** For any replica index `index >= 0`:
  - `shardNo = index / shardSize`
  - Valid index range for `shardNo`: `[shardNo * shardSize, (shardNo + 1) * shardSize - 1]`.
- **Deterministic shard name:** `<pcs-name>-runtime-shard-<shard-no>` (for example, `my-pcs-runtime-shard-0`, `my-pcs-runtime-shard-1`), in the same namespace as the owning `PodCliqueSet`. Because the name is deterministic from the owning `PodCliqueSet` name and `shardNo`, controllers perform direct `Get` lookups rather than label-selector `List` calls.
- **Name-length constraint:** `PodCliqueSet` names are already bounded by Grove's admission validation so child resource names stay within DNS subdomain / label limits (`253` / `63` characters); the suffix `-runtime-shard-<shard-no>` fits well within the 253-character Kubernetes object name limit.
- **Object-size headroom:** Even when all `1,000` entries in a shard (or up to the `2,000` upper bound) are populated across both `Spec` and `Status` with future fields (revision name, deletion cost, restart count, restart phase, terminal state, completion timestamp), serialized JSON size remains roughly `200–300 KiB` at `1,000` (`~400–600 KiB` at `2,000`) — leaving generous headroom below etcd's default `1.5 MiB` per-object limit and keeping reconcile patches small.

### Lifecycle, Labels, Annotations, GC, and RBAC

- **Lazy creation:** A `PodCliqueSetRuntimeInfoShard` is created only when a controller needs to persist at least one entry in `spec.replicaRuntimeInfos` or `status.replicaStates` for that shard's range. If a shard does not exist on `Get` (`apierrors.IsNotFound`), readers treat every replica index in that shard's range as having no stored metadata or state.
- **Ownership and garbage collection:** Every shard carries a controller `OwnerReference` pointing to its owning `PodCliqueSet` (`controller: true`, `blockOwnerDeletion: true`), ensuring Kubernetes garbage collection deletes all shards automatically when the `PodCliqueSet` is deleted. No finalizers are required on shards.
- **Labels and annotations:** Each shard carries Grove's standard ownership labels and its effective shard-size annotation:
  - Labels:
    - `app.kubernetes.io/part-of: <pcs-name>`
    - `app.kubernetes.io/managed-by: grove-operator`
    - `app.kubernetes.io/component: podcliqueset-runtime-info-shard`
  - Annotation:
    - `grove.io/runtime-info-shard-size: "<shardSize>"` — records the shard size used to materialize this shard, keeping `PodCliqueSetRuntimeInfoShardSpec` minimal while allowing the startup migrator to detect mismatches without modifying `PodCliqueSet` objects. A missing annotation is interpreted as `DefaultRuntimeInfoShardSize` (`1000`).
- **Pruning on scale-in / reset:** When entries are removed (for example, after a scale-in drops replica indices above `spec.replicas - 1` or when a consumer clears state) and both `spec.replicaRuntimeInfos` and `status.replicaStates` become empty, the controller deletes the shard so unused objects do not accumulate.
- **CRD installation and RBAC:**
  - The generated CRD manifest (`grove.io_podcliquesetruntimeinfoshards.yaml`) is packaged under `operator/api/core/crds/` and installed via the Helm chart / `crdInstaller` alongside existing `grove.io` CRDs.
  - The operator `ClusterRole` is granted `get`, `list`, `watch`, `create`, `update`, `patch`, and `delete` on `podcliquesetruntimeinfoshards` and `get`, `update`, and `patch` on `podcliquesetruntimeinfoshards/status` in API group `grove.io`.

### Startup Shard Size Migration

Whenever the Grove operator starts with a configured `runtimeInfoShardSize` (`newSize`), all existing `PodCliqueSet` shards on the cluster whose `grove.io/runtime-info-shard-size` annotation does not equal `newSize` are migrated to align with `newSize` before any controller reconciles `PodCliqueSet` resources.

```mermaid
flowchart TD
  Start["Operator startup: load and validate OperatorConfiguration (runtimeInfoShardSize)"] --> Elect["Acquire leader election lease (mgr.Elected)"]
  Elect --> List["List all PodCliqueSetRuntimeInfoShard objects (direct API client)"]
  List --> Group["Group shards by owning PodCliqueSet (namespace + OwnerReference/part-of)"]
  Group --> Aligned{"All shards carry grove.io/runtime-info-shard-size == newSize?"}
  Aligned -->|"Yes (or 0 shards)"| Register["Register and start controllers"]
  Aligned -->|"No"| Union["Build deduplicated union of Spec.ReplicaRuntimeInfos and Status.ReplicaStates by Index"]
  Union --> Order{"Compare newSize vs unmigrated oldSize"}
  Order -->|"Shrinking (newSize < oldSize)"| Desc["Write target shards in descending shardNo (maxK..0): Spec -> Status -> stamp annotation; prune empty shards"]
  Order -->|"Growing (newSize > oldSize)"| Asc["Write target shards in ascending shardNo (0..maxK): Spec -> Status -> stamp annotation; delete trailing/empty shards"]
  Desc --> Register
  Asc --> Register
```

- **Execution point and leader election (`operator/cmd/main.go`):** Following the same pre-controller pattern used by `podgangmigrator`, the shard migrator runs using the direct (non-cached) client `cl` after webhooks/certificates are ready and **after acquiring leader election** (`<-mgr.Elected()` when leader election is enabled), strictly before `RegisterControllers` starts the `PodCliqueSet` controller. Waiting for leader election ensures that during a rolling upgrade of the Grove operator itself, the new operator replica never mutates shards while the previous leader is still reconciling with the old shard size. If migration fails after bounded retries, operator startup fails closed so no controller ever runs against mismatched shards.
- **Fast-path mismatch detection:** The migrator lists `PodCliqueSetRuntimeInfoShard` objects across all namespaces rather than scanning every `PodCliqueSet`. `PodCliqueSet`s with zero shards require zero work (future lazy creations will use `newSize` directly). Shards are grouped by owning `PodCliqueSet` (`namespace` + controller `OwnerReference` / `app.kubernetes.io/part-of`). Any `PodCliqueSet` whose shards all carry `grove.io/runtime-info-shard-size == newSize` is skipped immediately.
- **Crash-safe, lossless ordered resharding:** For each `PodCliqueSet` with at least one unmigrated shard (whose `grove.io/runtime-info-shard-size` is `oldSize != newSize`, defaulting to `1000` if absent):
  1. **Multi-hop guard:** Verify that all unmigrated shards for that `PodCliqueSet` share a single `oldSize` (already-migrated shards from a previously interrupted run of the same migration carry `newSize` and are expected). If unmigrated shards carry conflicting `oldSize` values (for example, an operator changed `runtimeInfoShardSize` a second time before finishing an interrupted migration), fail fast with an actionable error naming the owning `PodCliqueSet` and conflicting shard sizes rather than risking data loss.
  2. **Build union and target buckets:** Take the deduplicated union of all `Spec.ReplicaRuntimeInfos` and all `Status.ReplicaStates` across all existing shards of the `PodCliqueSet` (keyed by `Index`; if an `Index` appears in both an already-migrated shard and an unmigrated shard, the entries are identical because no controller is running), and partition entries into target shards `k = index / newSize`.
  3. **Write in provably lossless order:**
     - **Shrinking (`newSize < oldSize`):** Process shard indices `k` in **descending** order from `max(maxTargetShard, maxExistingShard)` down to `0`. Every index `i` originally in old shard `k` satisfies `i >= k * oldSize >= k * newSize`, so any entry moving out of shard `k` belongs to a higher shard `j > k` that has already been completely persisted before shard `k` is overwritten or pruned.
     - **Growing (`newSize > oldSize`):** Process shard indices `k` in **ascending** order from `0` up to `maxTargetShard`, then delete any trailing shards `> maxTargetShard` (and any intermediate shard whose target bucket is empty). Every index `i` originally in old shard `k` satisfies `i < (k + 1) * oldSize <= (k + 1) * newSize`, so any entry moving out of shard `k` belongs to a lower shard `j < k` that has already been completely persisted before shard `k` is overwritten or deleted.
  4. **Per-shard commit order (`Spec` → `Status` → annotation):** For each non-empty target shard `k`:
     - Create (without stamping `newSize` yet if `targetStatus[k]` is non-empty) or update `Spec` with `targetSpec[k]`.
     - Update `/status` with `targetStatus[k]`.
     - Lastly, patch annotation `grove.io/runtime-info-shard-size: "<newSize>"`.
     If target shard `k` is empty (both `targetSpec[k]` and `targetStatus[k]` are empty) and an old shard `k` exists, delete shard `k` at its position in the safe order above.
  5. **Idempotent crash recovery:** Because the union of all shards preserves 100% of `Spec` and `Status` entries after every single API call and `grove.io/runtime-info-shard-size: "<newSize>"` is stamped only after both `Spec` and `Status` for shard `k` succeed, crashing at any point and restarting the operator with the same `newSize` resumes cleanly with zero lost entries.

### Validation and Extension Path

- **Structural validation:**
  - `index` must be `>= 0` (enforced via OpenAPI schema `+kubebuilder:validation:Minimum=0`).
  - Uniqueness of `index` within `spec.replicaRuntimeInfos` and within `status.replicaStates` is enforced by Kubernetes via `+listType=map` and `+listMapKey=index`.
  - Controller helper utilities enforce that any entry written to `<pcs-name>-runtime-shard-<shard-no>` has `index / shardSize == shardNo`.
- **Additive evolution into `v1beta2` (GREP-0877) and future `v1beta1` features:**
  - Because `PodCliqueSetRuntimeInfoShard` is introduced in `grove.io/v1beta1` with optional `Spec` and `Status` slices keyed by `index`, future features can add optional fields to `PodCliqueSetReplicaRuntimeInfo` (for example, `revision`, `deletionCost`) or extend `ReplicaRuntimeState` in `grove.io/v1beta2` (for example, GREP-0877's `restartCount`, `restartPhase`, `terminalState`, `completedAt`) as strictly additive, backwards-compatible schema changes.
  - Existing `v1beta1` shard objects convert cleanly to `v1beta2` without data loss or migration of shard names/indices.

### Monitoring

- **Printer columns:** `PodCliqueSetRuntimeInfoShard` exposes `SHARD-SIZE` (from `.metadata.annotations['grove.io/runtime-info-shard-size']`), `AGE` (and optionally `OWNER` derived from `.metadata.ownerReferences[0].name`) for `kubectl get pcsris`.
- **Startup migration logging:** The startup migrator logs structured summaries (total shards scanned, number of `PodCliqueSet`s migrated, `oldShardSize` → `newShardSize`, and total migration duration), plus detailed error logs on failure.
- **Metrics:** Standard `controller-runtime` client and reconciler metrics track API latency, error rates, and cache counts for `PodCliqueSetRuntimeInfoShard` operations.
- **Events:**
  - `RuntimeInfoShardMigrated` (`Normal`): emitted on the owning `PodCliqueSet` when its shards are migrated to a new `runtimeInfoShardSize` on startup (reporting `oldShardSize` → `newShardSize` and shard count).
  - `RuntimeInfoShardMigrationFailed` (`Warning`): emitted on the owning `PodCliqueSet` if startup shard migration fails.
  - Controllers consuming `PodCliqueSetRuntimeInfoShard` emit `Warning` Kubernetes events on the owning `PodCliqueSet` if shard creation, update, or deletion fails unexpectedly.

### Test Plan

**Unit tests:**

- `OperatorConfiguration` defaulting and validation: `controllers.podCliqueSet.runtimeInfoShardSize` defaults to `1000`, accepts values in `[1, 2000]`, and rejects `< 1` or `> 2000`.
- Shard math and naming helpers: `shardNo = index / shardSize` across arbitrary shard sizes (`1`, `500`, `700`, `1000`, `2000`) and boundary indices, index-range validation, and deterministic shard name generation (`<pcs-name>-runtime-shard-<shard-no>`).
- Sparse list helpers: upsert, lookup, delete-by-index, empty-shard detection, and out-of-range index rejection.
- Startup resharding algorithm:
  - shrinking (`1000 → 500`, and non-divisor `1000 → 700`) verifying descending write order and empty-shard pruning;
  - growing (`500 → 1000`, and non-divisor `700 → 1000`) verifying ascending write order and deletion of trailing/empty shards;
  - sparse shards with empty intermediate ranges, zero-shard `PodCliqueSet`s, missing annotation defaulting to `1000`, and idempotent no-op when already aligned;
  - crash recovery: injecting a failure after every individual `Spec`, `/status`, annotation-patch, or `Delete` call and asserting that re-running migration loses zero `Spec` or `Status` entries;
  - multi-hop guard: asserting fail-fast error when unmigrated shards of the same `PodCliqueSet` carry conflicting `oldSize` annotations.
- Codegen and scheme verification: `deepcopy-gen`, `PodCliqueSetRuntimeInfoShard` registration in `grove.io/v1beta1`, CRD OpenAPI schema validation (`index >= 0`, `+listType=map` / `+listMapKey=index`), and operator RBAC manifest verification.

**Envtest / E2E tests:**

- Lazy creation: creating a `PodCliqueSet` with no per-replica metadata/state creates zero `PodCliqueSetRuntimeInfoShard` objects.
- CRUD and subresource isolation: creating a shard with `grove.io/runtime-info-shard-size`, updating `spec.replicaRuntimeInfos` and `status.replicaStates` independently via the `/status` subresource, and verifying Server-Side Apply map merging by `index` and duplicate-index rejection.
- Startup migration and HA ordering: restarting the operator with a changed `runtimeInfoShardSize` (both shrinking and growing) migrates all existing `PodCliqueSet` shards cleanly under leader election before controllers reconcile, preserves all `Spec` and `Status` entries, deletes obsolete shards, and emits `RuntimeInfoShardMigrated`.
- Garbage collection and pruning: deleting a `PodCliqueSet` garbage-collects all owned shards via `OwnerReference`; removing all entries from a shard deletes the empty shard cleanly.

### Graduation Criteria

#### Alpha

- `PodCliqueSetRuntimeInfoShard` CRD (`grove.io/v1beta1`), Go API types, scheme registration, RBAC, `controllers.podCliqueSet.runtimeInfoShardSize` config option (default `1000`), shared sharding/lookup helpers, and the leader-elected startup shard migrator merged and shipped via Helm / `crdInstaller`.
- Unit and envtest coverage passing for sharding math, config defaulting/validation, crash-safe startup migration (shrinking, growing, crash recovery, leader-election ordering), schema validation, `/status` subresource updates, and `OwnerReference` garbage collection.

#### Beta

- Consumed end-to-end by at least one Grove controller feature (for example, GREP-0877 in `v1beta2` or revision pinning) with e2e coverage, including live operator restart with changed `runtimeInfoShardSize`.
- No breaking changes to shard naming, sharding layout, `grove.io/runtime-info-shard-size` annotation semantics, or `v1beta1` base struct keys since Alpha.

#### GA

- Validated in production deployments at multi-thousand-replica scale across at least two releases after Beta with no open scalability or lifecycle issues.
- Stable API graduated alongside `grove.io/v1`.

## Alternatives

### Storing per-replica entries directly in `PodCliqueSet`

Adding `replicaRuntimeInfos` / `replicaStates` arrays directly to `PodCliqueSetSpec` and `PodCliqueSetStatus`.

- **Pro:** No additional CRD or `Get` calls.
- **Con:** Object size grows linearly with `spec.replicas`, risking etcd's 1.5 MiB limit at large scale, and every per-replica update rewrites the entire `PodCliqueSet` status/spec, causing watch fan-out and write amplification across all controllers.

### Overloading `PodGangMap`

Storing per-replica runtime metadata and restart/completion state inside each replica's `PodGangMap`.

- **Pro:** One `PodGangMap` already exists per `PodCliqueSet` replica.
- **Con:** Conflates gang-scheduling topology with replica lifecycle metadata, prevents independent deletion/reset of `PodGangMap` during replica recreation without losing restart counts, and creates one object per replica instead of amortizing up to `runtimeInfoShardSize` replicas per shard.

### One runtime-info object per replica

Creating a dedicated `<pcs-name>-runtime-<index>` object for every replica index.

- **Pro:** Eliminates shard-range math.
- **Con:** Multiplies etcd object count, informer watch memory, and API server list payload size by `spec.replicas` for large workloads, whereas sharding at `1,000` replicas (default) bounds object count to `ceil(replicas / shardSize)` while keeping individual objects compact.

### Finalizer-pinned child resources

Storing per-replica accounting as annotations on child resources (`PodClique`, `PodCliqueScalingGroup`) kept alive via finalizers after deletion.

- **Pro:** No new CRD.
- **Con:** Deadlocks deterministic-named child objects during delete-and-recreate restarts, leaves zombie `Terminating` objects in etcd for the lifetime of the `PodCliqueSet`, and blocks garbage collection of owned resources such as `ResourceClaim`s.

### Immutable per-`PodCliqueSet` `shardSize` pinning (without startup migration)

Recording `shardSize` immutably on each `PodCliqueSet` at creation time and leaving existing `PodCliqueSet`s on their original shard size when the operator configuration changes.

- **Pro:** Avoids resharding work on operator startup.
- **Con:** Leaves long-lived clusters with heterogeneous shard sizes across `PodCliqueSet`s indefinitely, requires every controller and tooling lookup to read per-`PodCliqueSet` shard-size metadata before computing `shardNo`, and prevents operators from shrinking oversized shards on existing large `PodCliqueSet`s without recreating the workload.

## Appendix

- Tracking issue: [ai-dynamo/grove#1074](https://github.com/ai-dynamo/grove/issues/1074)
- Primary downstream consumer (`v1beta2` extension): GREP-0877 ([ai-dynamo/grove#877](https://github.com/ai-dynamo/grove/issues/877))
