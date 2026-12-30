# Kueue Integration

Grove can run a PodCliqueSet (PCS) under [Kueue](https://kueue.sigs.k8s.io/) quota. Kueue is a Kubernetes job queueing system that decides when a job is admitted to start. With the Kueue scheduler backend, a PCS waits in a Kueue queue until quota is available. Kueue can also choose a topology-aware placement for its Pods. Grove still creates and manages the Pods. This guide explains how to enable the backend, submit a PCS to a Kueue queue, and request topology-aware placement.

## Overview

Grove and Kueue have separate responsibilities. Grove manages the PCS and creates its Pods. Kueue holds the Pods back until their queue has enough quota. Once Kueue releases them, the Kubernetes default scheduler binds the Pods to nodes.

A PCS is submitted to a namespaced Kueue [LocalQueue](https://kueue.sigs.k8s.io/docs/concepts/local_queue/). The LocalQueue points to a [ClusterQueue](https://kueue.sigs.k8s.io/docs/concepts/cluster_queue/), which defines the quota.

Grove groups the Pods that must be scheduled together into a *PodGang*. A PodGang has one *PodGroup* for each PodClique (PCLQ) in it. Grove creates one PodGang for each PCS replica. Scaling out a PodCliqueScalingGroup (PCSG) adds one PodGang for each new replica. Grove submits each PodGang to Kueue as a [Workload](https://kueue.sigs.k8s.io/docs/concepts/workload/), the unit that Kueue admits. Each Workload is admitted independently, so one PCS replica can run while another waits for quota.

The following table shows how Grove resources map to Kueue resources:

| Grove resource | Kueue resource |
|---|---|
| `kueue.x-k8s.io/queue-name` label on the PCS | LocalQueue that the PCS is submitted to |
| PodGang | Workload with the same name and namespace |
| PodGroup in a PodGang | PodSet in that Workload |
| ClusterTopologyBinding | Kueue [Topology](https://kueue.sigs.k8s.io/docs/concepts/topology_aware_scheduling/) with the same name |
| `topologyConstraint` on a PCS, PCSG, or PCLQ | Topology request on each PodSet it applies to |

## Prerequisites and Constraints

Before using the Kueue backend, ensure your cluster meets the following requirements:

1. **Grove operator** deployed via Helm with the Kueue backend enabled. This guide was tested with chart version `v0.0.0-gc189b42`, a build of `main`. Release `v0.2.1-beta1` and earlier do not support [Workload Priority](#workload-priority) or [leader and worker grouping](#placing-a-leader-and-its-workers-together). See [Enabling the Feature](#enabling-the-feature).
2. **Kueue v0.20.1** installed. See the [Kueue installation guide](https://kueue.sigs.k8s.io/docs/installation/).
3. **The Kueue `pod` integration** enabled. Grove submits its Pods through Kueue's [plain Pod integration](https://kueue.sigs.k8s.io/docs/tasks/run/plain_pods/). Kueue enables this integration by default.
4. **The PCS namespace managed by Kueue.** Kueue holds Pods back only in namespaces that match its `managedJobsNamespaceSelector`. By default, the selector matches every namespace except `kube-system` and the namespace that Kueue runs in. Pods in a namespace that the selector does not match start without waiting for quota.
5. **A Kueue queue in the PCS namespace.** Create a LocalQueue in the namespace where you deploy the PCS. See [Setting Up Kueue Queues](#setting-up-kueue-queues).

Topology-aware placement has the following additional requirements:

1. **Grove topology-aware scheduling** enabled, with a ClusterTopologyBinding that describes your topology. See the [topology-aware scheduling guide](topology-aware-scheduling.md).
2. **A ResourceFlavor bound to the Kueue Topology.** Set the flavor's `spec.topologyName` to the name of the ClusterTopologyBinding. Kueue does not admit a PodSet with a topology request on a flavor without a `topologyName`.
3. **Kueue topology-aware scheduling** enabled. The `TopologyAwareScheduling` feature gate is beta in Kueue and enabled by default.

### Setting Up Kueue Queues

A ClusterQueue draws its quota from one or more *ResourceFlavors*. A ResourceFlavor represents a class of nodes. A ResourceFlavor without node labels or taints suits a cluster with homogeneous resources.

The following manifest creates a ResourceFlavor, a ClusterQueue with CPU and memory quota, and a LocalQueue in the `default` namespace. Save it as `kueue-queues.yaml`:

```yaml
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata:
  name: default-flavor
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ClusterQueue
metadata:
  name: cluster-queue
spec:
  namespaceSelector: {}
  resourceGroups:
    - coveredResources: ["cpu", "memory"]
      flavors:
        - name: default-flavor
          resources:
            - name: cpu
              nominalQuota: 32
            - name: memory
              nominalQuota: 128Gi
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata:
  name: user-queue
  namespace: default
spec:
  clusterQueue: cluster-queue
```

Apply it:

```bash
kubectl apply -f kueue-queues.yaml
```

The manifest uses the following ClusterQueue settings:

- `namespaceSelector: {}` lets a LocalQueue in any namespace use the ClusterQueue. If you omit the field, no namespace can use it.
- `nominalQuota` is the amount of each resource that admitted Workloads can use at a point in time. Set it to the share of the cluster that this queue may use.
- `coveredResources` must list every resource that the Pods request. Otherwise, Kueue does not admit the Workload. If your Pods request other resources, such as `nvidia.com/gpu`, add them to `coveredResources` and give the flavor a quota for each.

Verify that both queues are active:

```bash
kubectl wait clusterqueue cluster-queue --for=condition=Active --timeout=60s
kubectl wait localqueue user-queue -n default --for=condition=Active --timeout=60s
```

If a queue does not become active, `kubectl get clusterqueue cluster-queue -o wide` and `kubectl get localqueue user-queue -n default -o wide` show the reason. For example, a ClusterQueue that references a missing ResourceFlavor reports `FlavorNotFound`.

For more options, such as cohorts and borrowing, see [Administer cluster quotas](https://kueue.sigs.k8s.io/docs/tasks/manage/administer_cluster_quotas/) in the Kueue documentation.

## Enabling the Feature

The Kueue backend is disabled by default. To enable it, add a `kueue` profile to the `config.scheduler.profiles` Helm value:

```yaml
config:
  scheduler:
    profiles:
      - name: default-scheduler
      - name: kueue
```

This list replaces the chart's default profiles. Keep any other profile that you use, such as `kai-scheduler`.

Deploy or upgrade Grove with this configuration:

```bash
helm upgrade -i grove oci://ghcr.io/ai-dynamo/grove/grove-charts --version v0.0.0-gc189b42 \
  --set 'config.scheduler.profiles[0].name=default-scheduler' \
  --set 'config.scheduler.profiles[1].name=kueue'
```

The chart registry publishes a build for each commit on `main`, with the version `v0.0.0-g<short commit>`. The command installs the build that this guide was tested with. For other installation details, see the [installation guide](../installation.md).

When the `kueue` profile is listed, the chart also grants the Grove operator access to Kueue Workloads, Topologies, and WorkloadPriorityClasses.

### Selecting the Backend

A PCS uses the Kueue backend when its PodCliques set `podSpec.schedulerName: kueue`. All PodCliques in a PCS must use the same scheduler.

To make Kueue the default backend, also set `config.scheduler.defaultProfileName` to `kueue`. A PodClique that does not set `schedulerName` then uses Kueue. The new default also applies to every existing PCS that omits `schedulerName`. Such a PCS has no `kueue.x-k8s.io/queue-name` label, so Grove rejects every update to it, including one that adds the label. Grove also cannot create new Pods for it, so a failed Pod is not replaced. Change the default only when no PCS omits `schedulerName`. Otherwise, first recreate each such PCS with `schedulerName: kueue` set in every PodClique and with the queue label.

### Choosing the Scheduler for Admitted Pods

Grove sets the `schedulerName` of each Pod to the `underlyingSchedulerName` option of the `kueue` profile. That scheduler binds the Pods after Kueue admits them. The default is `default-scheduler`.

To use a different scheduler, set the option in the profile's `config`:

```yaml
config:
  scheduler:
    profiles:
      - name: default-scheduler
      - name: kueue
        config:
          underlyingSchedulerName: <scheduler-name>
```

If set, `underlyingSchedulerName` must be a valid [DNS-1123 subdomain](https://kubernetes.io/docs/concepts/overview/working-with-objects/names/#dns-subdomain-names) (lowercase alphanumeric characters, `-`, or `.`, starting and ending with an alphanumeric character, up to 253 characters), or the Grove operator exits at startup.

Use a scheduler that honors [Pod scheduling gates](https://kubernetes.io/docs/concepts/scheduling-eviction/pod-scheduling-readiness/). Kueue uses a scheduling gate to hold Pods back until admission.

### Allowing Kueue Through the Grove Authorizer

If the Grove authorizer is enabled (`config.authorizer.enabled`), it rejects updates to Grove-managed Pods from users that are not in `config.authorizer.exemptServiceAccountUserNames`. Kueue updates the Pods to remove its scheduling gates and set node selectors, so add the Kueue controller's service account to the list. For a Kueue Helm release in `kueue-system`, it is `system:serviceaccount:kueue-system:kueue-controller-manager`. Your list replaces the chart's default list, so keep the default entries:

```yaml
config:
  authorizer:
    enabled: true
    exemptServiceAccountUserNames:
      # Chart defaults
      - system:serviceaccount:kube-system:generic-garbage-collector
      - system:serviceaccount:kube-system:horizontal-pod-autoscaler
      - system:kube-controller-manager
      - system:serviceaccount:kai-scheduler:pod-grouper
      - system:serviceaccount:kai-scheduler:binder
      # Kueue controller
      - system:serviceaccount:kueue-system:kueue-controller-manager
```

Without the Kueue entry, the Pods stay `SchedulingGated` after Kueue admits their Workload, and the Kueue controller logs `admission webhook "authorizer.webhooks.grove.io" denied the request`. Kueue backs off between retries, so Pods that were denied before you add the entry can stay gated for several minutes afterwards.

### Validation Behavior

If the `kueue` profile is not enabled, a PCS that sets `schedulerName: kueue` is rejected at admission time.

A PCS that uses the Kueue backend without the `kueue.x-k8s.io/queue-name` label is also rejected at admission time. See [Queue Selection](#queue-selection).

If a ClusterTopologyBinding exists but Kueue is not installed, the Grove operator exits at startup. The operator logs `failed to synchronize cluster topology`. Install Kueue before you enable the backend.

## How It Works

### Queue Selection

A PCS selects its LocalQueue with the `kueue.x-k8s.io/queue-name` label. Every PCS that uses the Kueue backend must set this label. Grove submits every Workload of the PCS to that LocalQueue.

Grove rejects a PCS that does not set the label. It also rejects an update that adds, changes, or removes the label. Neither Grove nor Kueue moves an existing Workload to another queue, so a changed label would split the PCS across two queues. To move a PCS to another queue, delete and recreate it.

### Workload Priority

A PCS sets the priority of its Workloads with the `kueue.x-k8s.io/priority-class` label, which names a Kueue [WorkloadPriorityClass](https://kueue.sigs.k8s.io/docs/concepts/workload_priority_class/). Kueue orders and preempts Workloads by this priority, according to the ClusterQueue's `preemption` settings.

A WorkloadPriorityClass is not a Kubernetes [PriorityClass](https://kubernetes.io/docs/concepts/scheduling-eviction/pod-priority-preemption/). The two act at different stages:

| | WorkloadPriorityClass | Kubernetes PriorityClass |
|---|---|---|
| Set with | `kueue.x-k8s.io/priority-class` label on the PCS | `priorityClassName` in the PodClique's `podSpec` |
| Sets | Workload `spec.priority` | Pod `spec.priority` |
| Used by | Kueue, for queue order and for preempting Workloads to free quota | The scheduler, for preempting Pods to free nodes, and the kubelet, for node-pressure eviction |

Grove does not derive the Workload priority from the Pods' PriorityClass. A PCS without the label has Workloads with no priority, which Kueue treats as 0, even if its Pods have a high PriorityClass. The label does not change the priority of the Pods. Set both if you need both.

For example, the following classes let a production PCS preempt a batch PCS:

```yaml
apiVersion: kueue.x-k8s.io/v1beta2
kind: WorkloadPriorityClass
metadata:
  name: batch
value: 100
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: WorkloadPriorityClass
metadata:
  name: production
value: 1000
```

Kueue preempts within a ClusterQueue only if the ClusterQueue allows it. Add a `preemption` policy to the `cluster-queue` from [Setting Up Kueue Queues](#setting-up-kueue-queues):

```yaml
spec:
  preemption:
    withinClusterQueue: LowerPriority
```

Label each PCS with its class:

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: my-batch-job
  namespace: default
  labels:
    kueue.x-k8s.io/queue-name: user-queue
    kueue.x-k8s.io/priority-class: batch
```

If a `batch` PCS uses the quota when a `production` PCS arrives, Kueue evicts the `batch` Workload and deletes its Pods. The `production` Workload is then admitted. The `batch` Workload waits in the queue, with new gated Pods, until quota is free again. A PCS without the label cannot preempt the `batch` PCS, even if its Pods have a higher Kubernetes PriorityClass.

Create the [WorkloadPriorityClass](https://kueue.sigs.k8s.io/docs/concepts/workload_priority_class/) before the PCS. Until it exists, Grove creates neither the Workloads nor the Pods of the PCS, and the operator logs `Failed to SyncPodGang`.

Changing the label to another class updates the priority of the existing Workloads in place, without restarting their Pods. Adding or removing the label also updates Workloads that have not reserved quota. Kueue does not allow adding or removing the class of a Workload that has reserved quota, so Grove leaves such a Workload unchanged. Workloads that Grove creates later follow the label.

### Workloads and PodSets

For each PodGang, Grove creates one Workload with the same name in the PCS namespace. The Workload has one PodSet for each PodGroup of the PodGang. The PodSet has the PodGroup's name, which is the PodClique name. Its count is the PodClique's `replicas`, and its Pod template is the PodClique's Pod template. Kueue computes the quota that the Workload needs from the Pod templates. Grove does not change the PodSets of a Workload after it creates it.

For example, a PCS named `my-inference` with `replicas: 2` has two PodCliques, `prefill` with `replicas: 2` and `decode` with `replicas: 1`. Grove creates the following Workloads:

| Workload | PodSet | Count |
|---|---|---|
| `my-inference-0-<epoch>` | `my-inference-0-decode` | 1 |
| | `my-inference-0-prefill` | 2 |
| `my-inference-1-<epoch>` | `my-inference-1-decode` | 1 |
| | `my-inference-1-prefill` | 2 |

The `<epoch>` suffix is a number that Grove adds to each PodGang name.

### Admission

Kueue admits each Workload as follows:

1. Grove creates the Pods. Kueue adds the `kueue.x-k8s.io/admission` scheduling gate to each Pod, so the Pods stay `Pending`.
2. Kueue admits the Workload once its ClusterQueue has enough free quota. For a topology request, Kueue must also find a topology domain where each PodSet fits.
3. Kueue removes the scheduling gate. The scheduler then binds the Pods to nodes.

Grove adds the following Kueue metadata to each Pod:

| Key | Type | Value |
|---|---|---|
| `kueue.x-k8s.io/queue-name` | Label | Queue name from the PCS label |
| `kueue.x-k8s.io/pod-group-name` | Label | PodGang name |
| `kueue.x-k8s.io/prebuilt-workload-name` | Label | Workload name, which equals the PodGang name |
| `kueue.x-k8s.io/role-hash` | Annotation | PodSet name, which equals the PodClique name |
| `kueue.x-k8s.io/pod-group-total-count` | Annotation | Sum of the PodSet counts in the Workload |
| `kueue.x-k8s.io/pod-group-serving` | Annotation | `"true"`. See [Readiness and Eviction](#readiness-and-eviction). |

### Partial Admission

A standalone PodClique, which is not part of a PCSG, can set `minAvailable` lower than `replicas`. Grove then sets the PodSet's `minCount` to `minAvailable`. If the full count does not fit, Kueue can admit the Workload with a lower count for that PodSet, down to `minAvailable`. Kueue still releases every Pod of the PodClique. The ClusterQueue then reports less usage than the Pods consume.

This holds only for a ResourceFlavor without a Topology. With topology-aware placement, Kueue assigns a topology only to the admitted Pods. The other Pods stay gated on `kueue.x-k8s.io/topology` and do not start.

### Readiness and Eviction

Kueue v0.20.1 enables [`waitForPodsReady`](https://kueue.sigs.k8s.io/docs/tasks/manage/setup_wait_for_pods_ready/) by default. Kueue considers a Workload ready only when all of its Pods are ready. Kueue evicts an admitted Workload in the following cases:

- Its Pods are not all ready within `waitForPodsReady.timeout`, which defaults to 30 minutes.
- A Pod of a running Workload stops being ready, and the Workload does not recover within `waitForPodsReady.recoveryTimeout`, which defaults to the timeout.

Set both timeouts to fit how long your Pods take to become ready. For example, Pods that load large model weights can need more than 30 minutes. Configure the timeouts in the Kueue [manager configuration](https://kueue.sigs.k8s.io/docs/installation/#install-a-custom-configured-released-version). Add the fields to your existing configuration. A configuration without `integrations.frameworks` enables only the `batch/job` integration, and Grove Pods then start without waiting for quota. The following example keeps the `pod` integration:

```yaml
apiVersion: config.kueue.x-k8s.io/v1beta2
kind: Configuration
integrations:
  frameworks:
    - pod
waitForPodsReady:
  timeout: 60m
  recoveryTimeout: 15m
```

Kueue evicts a whole Workload, not a single Pod. When one Pod stays unready past `recoveryTimeout`, Kueue deletes every Pod of the PodGang, including the healthy ones. The whole PCS replica restarts. Set `recoveryTimeout` high enough that a slow recovery of one Pod does not restart the replica. A rolling update also makes the Workload not ready while Pods are replaced, so set `recoveryTimeout` above the time an update takes.

Grove marks the Pods of each PodGang as a Kueue serving group. Kueue does not finish a serving group's Workload when its Pods complete. When Kueue evicts or preempts the Workload, it deletes the Pods. Grove then creates new Pods, and the same Workload waits in the queue for readmission. The new Pods stay `SchedulingGated` for Kueue's requeue backoff, which starts at 60 seconds by default.

Grove replaces a Workload that Kueue finishes, for example after an error, or that is deactivated (`spec.active: false`). It deletes the Workload and creates a new one with the same name, which is queued again. The new Workload starts with no requeue history. Hence deactivating a Workload, or reaching Kueue's `requeuingStrategy.backoffLimitCount`, does not stop a PCS replica. To release its quota, reduce the PCS `replicas` or delete the PCS.

### Pod Replacement and Cleanup

When a Pod is deleted, Grove creates its replacement only after Kueue stops counting the old Pod. Kueue stops counting a deleted Pod once it has failed or is gone, or if it never got a node. A replacement for a running Pod therefore appears after the old Pod terminates.

Each Workload is owned by its PodGang. When you delete a PCS, Kubernetes garbage collection deletes the Workloads after the PodGangs and their Pods are gone. Kueue adds the `kueue.x-k8s.io/managed` finalizer to each Pod. Grove removes it from any Pod that is being deleted, so the finalizer does not block deletion.

### Topology-Aware Placement

Grove creates a Kueue Topology for each ClusterTopologyBinding and recreates it when the binding's levels change. To use a Kueue Topology that is managed outside Grove instead, reference it in `schedulerTopologyBindings` with `schedulerName: kueue`. See the [topology-aware scheduling guide](topology-aware-scheduling.md#scheduler-backend-topology-binding).

While a ResourceFlavor references the Kueue Topology, Kueue blocks its deletion, and a flavor's `topologyName` cannot be changed. Before you change the binding's levels, remove the flavor from every ClusterQueue and delete it. Recreate it after Grove has recreated the Topology.

Grove resolves the topology request of each PodClique separately for `required` and `preferred`. For each, it uses the PodClique's own `topologyConstraint`, else its PCSG's, else the PCS's. Grove translates the domain to the node label key from the ClusterTopologyBinding. The key becomes the PodSet's `topologyRequest.required` or `topologyRequest.preferred`. Grove also adds it to the Pods as the `kueue.x-k8s.io/podset-required-topology` or `kueue.x-k8s.io/podset-preferred-topology` annotation.

By default, Kueue chooses a topology domain for each PodSet independently. A PCS-level or PCSG-level constraint therefore packs each PodClique into one domain of the requested level. Different PodCliques of the same PodGang can land in different domains. To place a leader and its workers in one domain, see [Placing a Leader and Its Workers Together](#placing-a-leader-and-its-workers-together).

A PodClique that resolves no topology domain can still ask Kueue for topology-aware placement without a domain constraint. This matters in a ClusterQueue that has flavors both with and without a Topology. In a ClusterQueue whose flavors all have a Topology, Kueue already places every PodSet this way. Set the `kueue.x-k8s.io/podset-unconstrained-topology: "true"` annotation on the PodClique template, in `cliques[].annotations`. Grove sets `topologyRequest.unconstrained: true` on the PodSet and adds the annotation to the Pods. Kueue reads this annotation from Pods only for Workloads that it builds itself, so Grove must copy it to the prebuilt Workload. Grove ignores the annotation on a PodClique that resolves a `required` or `preferred` domain.

### Placing a Leader and Its Workers Together

A PCSG replica such as a tensor-parallel model instance has a leader PodClique and a worker PodClique that must share a domain, such as a rack. Kueue can place two PodSets as one group when they share a `podSetGroupName`. Grove sets it when the `enablePodSetGroupTopology` option of the `kueue` profile is enabled. The option is off by default:

```yaml
config:
  scheduler:
    profiles:
      - name: default-scheduler
      - name: kueue
        config:
          enablePodSetGroupTopology: true
```

With the option enabled, Grove gives the PodSets of each replica of a PCSG that has a `pack` constraint the same `podSetGroupName`. Kueue then places each replica in one domain of the requested level. Different replicas can land in different domains.

Kueue can place a group only in the following shape:

- The PCSG has at most two PodCliques.
- If it has two, one of them, the leader, has `replicas: 1`.
- No PodClique of the PCSG sets a constraint of its own that differs from the PCSG's.

Grove rejects a PCS whose PCSG requires a domain (`pack.required`) but does not have this shape, so a required constraint is never weakened. A PCSG that only prefers a domain (`pack.preferred`) is admitted with a warning, and Kueue places its PodCliques independently. A PCS created while the option was disabled can still be updated, with a warning, if the update does not add the problem. The option does not group PodCliques under a PCS-level constraint only. Each of them is still placed independently.

## Usage Examples

The examples follow the shapes of the Grove [core concepts](01_core-concepts/01_overview.md) samples. Their Pods request only CPU and memory.

> **Note:** Set `minAvailable` explicitly on every PodClique. It defaults to `1`, which makes any PodClique with more than one replica a partial gang. The Kueue backend limits partial gangs, as described in [Limitations](#limitations).

### Single-Node Disaggregated Serving

The following PCS runs `prefill` and `decode` as standalone PodCliques in the `user-queue` LocalQueue from [Setting Up Kueue Queues](#setting-up-kueue-queues). Each PodClique sets `minAvailable` equal to `replicas`. Kueue therefore admits each PCS replica only when quota for all five Pods is free.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: my-inference
  namespace: default
  labels:
    kueue.x-k8s.io/queue-name: user-queue
spec:
  replicas: 1
  template:
    cliques:
      - name: prefill
        spec:
          roleName: prefill
          replicas: 3
          minAvailable: 3
          podSpec:
            schedulerName: kueue
            containers:
              - name: prefill
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: decode
        spec:
          roleName: decode
          replicas: 2
          minAvailable: 2
          podSpec:
            schedulerName: kueue
            containers:
              - name: decode
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
```

Apply it:

```bash
kubectl apply -f my-inference.yaml
```

### Multi-Node Disaggregated Serving

The following PCS runs a standalone `frontend` with multi-node `prefill` and `decode` PCSGs. Each PCSG runs a leader and workers. The PodCliques of the PCSGs set `minAvailable` equal to `replicas`, as the Kueue backend requires.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: my-multinode-inference
  namespace: default
  labels:
    kueue.x-k8s.io/queue-name: user-queue
spec:
  replicas: 1
  template:
    cliques:
      - name: frontend
        spec:
          roleName: frontend
          replicas: 2
          minAvailable: 2
          podSpec:
            schedulerName: kueue
            containers:
              - name: frontend
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: pleader
        spec:
          roleName: pleader
          replicas: 1
          minAvailable: 1
          podSpec:
            schedulerName: kueue
            containers:
              - name: prefill-leader
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: pworker
        spec:
          roleName: pworker
          replicas: 3
          minAvailable: 3
          podSpec:
            schedulerName: kueue
            containers:
              - name: prefill-worker
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: dleader
        spec:
          roleName: dleader
          replicas: 1
          minAvailable: 1
          podSpec:
            schedulerName: kueue
            containers:
              - name: decode-leader
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: dworker
        spec:
          roleName: dworker
          replicas: 2
          minAvailable: 2
          podSpec:
            schedulerName: kueue
            containers:
              - name: decode-worker
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
    podCliqueScalingGroups:
      - name: prefill
        cliqueNames: [pleader, pworker]
        replicas: 2
        minAvailable: 2
      - name: decode
        cliqueNames: [dleader, dworker]
        replicas: 1
        minAvailable: 1
```

Grove creates one Workload with seven PodSets for the PCS replica. The `frontend` PodClique adds one PodSet. Each of the two `prefill` replicas adds two, and the `decode` replica adds two.

### Partial Admission for the Frontend

To let Kueue admit the PCS replica with quota for only one `frontend` Pod, set `minAvailable: 1` on the `frontend` PodClique in the previous manifest:

```yaml
spec:
  template:
    cliques:
      - name: frontend
        spec:
          roleName: frontend
          replicas: 2
          minAvailable: 1
```

See [Partial Admission](#partial-admission) for how Kueue counts the quota.

### Packing a Model Instance into a Rack

The following example packs the leader and the workers of each model instance into one rack. It uses the `gpu-fabric` ClusterTopologyBinding from [Define a Cluster Topology](topology-aware-scheduling.md#define-a-cluster-topology). It also needs the topology-aware placement items in [Prerequisites and Constraints](#prerequisites-and-constraints).

Create a ResourceFlavor that is bound to the `gpu-fabric` Kueue Topology, with a ClusterQueue and a LocalQueue that use it. Save the manifest as `tas-queues.yaml`:

```yaml
apiVersion: kueue.x-k8s.io/v1beta2
kind: ResourceFlavor
metadata:
  name: tas-flavor
spec:
  nodeLabels:
    cloud.provider.com/node-group: tas-group
  topologyName: gpu-fabric
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: ClusterQueue
metadata:
  name: tas-cluster-queue
spec:
  namespaceSelector: {}
  resourceGroups:
    - coveredResources: ["cpu", "memory"]
      flavors:
        - name: tas-flavor
          resources:
            - name: cpu
              nominalQuota: 32
            - name: memory
              nominalQuota: 128Gi
---
apiVersion: kueue.x-k8s.io/v1beta2
kind: LocalQueue
metadata:
  name: tas-user-queue
  namespace: default
spec:
  clusterQueue: tas-cluster-queue
```

Kueue requires at least one entry in `nodeLabels` when `topologyName` is set. Set it to a label that selects the nodes in the topology.

The following PCS runs two model instances, each with a leader and three workers. The `model-instance` PCSG requires each instance to share a rack. With [`enablePodSetGroupTopology`](#placing-a-leader-and-its-workers-together) enabled, Kueue places the leader and the workers of each instance in one rack. Without it, Kueue packs the leader and the workers each into a rack of their own, which can differ.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: my-packed-inference
  namespace: default
  labels:
    kueue.x-k8s.io/queue-name: tas-user-queue
spec:
  replicas: 1
  template:
    cliques:
      - name: leader
        spec:
          roleName: leader
          replicas: 1
          minAvailable: 1
          podSpec:
            schedulerName: kueue
            containers:
              - name: model-leader
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
      - name: worker
        spec:
          roleName: worker
          replicas: 3
          minAvailable: 3
          podSpec:
            schedulerName: kueue
            containers:
              - name: model-worker
                image: nginx:latest
                resources:
                  requests:
                    cpu: 10m
                    memory: 32Mi
    podCliqueScalingGroups:
      - name: model-instance
        cliqueNames: [leader, worker]
        replicas: 2
        minAvailable: 2
        topologyConstraint:
          topologyName: gpu-fabric
          pack:
            required: rack
```

Apply both manifests:

```bash
kubectl apply -f tas-queues.yaml
kubectl apply -f my-packed-inference.yaml
```

## Observability

### Finding the Workloads of a PCS

Each Workload has the same name as its PodGang. A PodGang of a PCSG replica above `minAvailable` has no Workload until the anchor PodGang is scheduled. List the PodGangs of a PCS to find its Workloads:

```bash
kubectl get podgangs -n default -l app.kubernetes.io/part-of=my-inference
```

To see which Workload each Pod belongs to, show the `kueue.x-k8s.io/prebuilt-workload-name` label:

```bash
kubectl get pods -n default -l app.kubernetes.io/part-of=my-inference \
  -L kueue.x-k8s.io/prebuilt-workload-name
```

Pods that wait for admission show the status `SchedulingGated`.

### Checking Admission

List the Workloads in a namespace. The output shows the queue of each Workload, the ClusterQueue that reserves its quota, and whether it is admitted:

```bash
kubectl get workloads.kueue.x-k8s.io -n default
```

The full resource name avoids a clash with other APIs that define a `workloads` resource.

Wait for a Workload to be admitted:

```bash
kubectl wait workloads.kueue.x-k8s.io/<workload-name> -n default --for=condition=Admitted --timeout=5m
```

Describe a Workload to see its conditions and events:

```bash
kubectl describe workloads.kueue.x-k8s.io/<workload-name> -n default
```

The following Workload conditions are the most useful:

| Condition | Meaning |
|---|---|
| `QuotaReserved` | Kueue reserved quota for the Workload. While the condition is `False`, its message explains why the Workload is pending. |
| `Admitted` | Kueue admitted the Workload and released its Pods. |
| `PodsReady` | All Pods of the Workload are ready. |
| `Evicted` | Kueue evicted the Workload. The reason says why, for example `Preempted` or `PodsReadyTimeout`. Both `waitForPodsReady.timeout` and `waitForPodsReady.recoveryTimeout` report `PodsReadyTimeout`. |

The following messages explain the most common reasons for a pending Workload:

| Message | Cause |
|---|---|
| `insufficient unused quota for <resource> in flavor <flavor>, <amount> more needed` | The ClusterQueue has no free quota. The Workload stays queued until quota frees up. |
| `resource <resource> unavailable in ClusterQueue` | The Pods request a resource that the ClusterQueue does not cover. See [Setting Up Kueue Queues](#setting-up-kueue-queues). |
| `Flavor "<flavor>" does not support TopologyAwareScheduling` | A PodSet has a topology request, but the flavor has no `topologyName`. |

### Checking Queue Usage

Check the pending and admitted Workloads of a LocalQueue, and the quota usage of its ClusterQueue:

```bash
kubectl get localqueue user-queue -n default
kubectl describe clusterqueue cluster-queue
```

The ClusterQueue description lists the reserved and used quota of each flavor under `Flavors Reservation` and `Flavors Usage`.

### Checking Topology Placement

Grove reports whether the Kueue Topology is in sync in the ClusterTopologyBinding status. See [Checking ClusterTopologyBinding Status](topology-aware-scheduling.md#checking-clustertopologybinding-status). List the Kueue Topologies:

```bash
kubectl get topologies.kueue.x-k8s.io
```

Kueue records the topology domain assigned to each PodSet in the Workload status:

```bash
kubectl get workloads.kueue.x-k8s.io/<workload-name> -n default \
  -o jsonpath='{.status.admission.podSetAssignments[*].topologyAssignment}'
```

### Checking Grove Errors

If Grove cannot create a Workload or a Pod, it records the error in the `status.lastErrors` field of the PodClique:

```bash
kubectl get pclq -n default -l app.kubernetes.io/part-of=my-inference
kubectl get pclq <pclq-name> -n default -o jsonpath='{.status.lastErrors}'
```

## Scaling Behavior

Grove does not change the PodSets of a Workload after it creates it. The Kueue backend therefore supports only scaling that adds or removes whole PodGangs.

### Scaling a PCS

Each PCS replica has its own PodGang and Workload. Scaling out adds replicas that Kueue admits independently. Scaling in deletes the PodGangs of the removed replicas, and Kubernetes garbage collection deletes their Workloads.

```bash
kubectl scale pcs my-multinode-inference -n default --replicas=2
```

### Scaling a PCSG

The first `minAvailable` replicas of a PCSG share the PodGang of their PCS replica. This PodGang is the anchor. Each replica above `minAvailable` gets its own PodGang and Workload. Scaling back down to `minAvailable` deletes those PodGangs and their Workloads.

Grove holds the Pods of an additional PodGang until the anchor is scheduled. It creates the Workload of an additional PodGang only then. Kueue therefore cannot admit these Workloads and reserve quota for Pods that cannot start. A PodGang can exist without a Workload while the anchor waits for admission.

```bash
kubectl scale pcsg my-multinode-inference-0-prefill -n default --replicas=4
```

A PCSG can also autoscale with `scaleConfig`. Grove requires `scaleConfig.minReplicas` to be at least `minAvailable`, so the autoscaler only adds and removes the PodGangs above it.

Do not scale a PCSG to 0. Grove rejects a count between 1 and `minAvailable`, but it accepts 0. Scaling to 0 removes Pods from the shared PodGang, and its Workload keeps reserving quota for them.

### Scaling a PodClique

The Kueue backend rejects any change to a PodClique's `replicas`, through `kubectl scale` or through an update of the PodClique. Such a change would resize a PodGang that already has a Workload. For the same reason, the backend rejects a PCS that sets `autoScalingConfig` on a PodClique.

```bash
kubectl scale pclq my-inference-0-prefill -n default --replicas=4
```

The request fails with an error that starts with `kueue backend does not support scaling a PodClique`.

To scale a role, define it as a PCSG instead. For example, a PCSG whose only PodClique has `replicas: 1` adds one Pod of the role for each PCSG replica.

## Limitations

### PodCliqueSet Rules

The Kueue backend rejects a PCS that breaks any of the following rules when you create or update it:

- **The PCS must set the `kueue.x-k8s.io/queue-name` label.** See [Queue Selection](#queue-selection).
- **The `kueue.x-k8s.io/queue-name` label cannot change or be removed.** Recreate the PCS to use another queue.
- **With `RollingRecreate` (the default) or `OnDelete`, keep the Pod scheduling fields unchanged.** Replacement Pods use the same Workload. For example, increasing a worker's GPU request would leave Kueue reserving quota for the original request. You can update images, commands, and environment variables. Recreate the PCS to change any of the following fields.
  - Effective resource requests for the Pod and for each container, including init containers. If you omit a request, Kueue uses the limit for that resource. You can raise a memory limit from 4 GiB to 8 GiB if the memory request stays at 4 GiB.
  - The number and ports of containers and init containers. You also cannot switch an init container to or from `restartPolicy: Always` because a sidecar runs alongside the application containers.
  - `nodeSelector`, `affinity`, `tolerations`, `topologySpreadConstraints`, `runtimeClassName`, `overhead`, and `resourceClaims` in a PodClique's `podSpec`.
  - `priority` and `priorityClassName` in `podSpec`, and `spec.template.priorityClassName` on the PCS. You can still change the `kueue.x-k8s.io/priority-class` label to set Workload priority.
- **Before you switch from `Coherent` to `RollingRecreate` or `OnDelete`, wait for Grove to observe the current PCS generation and finish any Coherent update.** Switching sooner could make replacement Pods use the previous Workload. If the Coherent update cannot finish, recreate the PCS with the new strategy.
- **A PodClique in a PCSG must set `minAvailable` equal to `replicas`.** Kueue allows `minCount` on at most one PodSet per Workload, and Grove reserves it for a standalone PodClique. The PodGang of a PCSG replica is therefore always admitted in full. The PCSG's own `minAvailable` can be lower than its `replicas`.
- **At most one standalone PodClique can set `minAvailable` lower than `replicas`.** Kueue allows `minCount` on at most one PodSet per Workload. Grove puts every standalone PodClique of a PCS replica in the same Workload, so only one of them can be admitted with fewer Pods than `replicas`.
- **A PodClique cannot set `autoScalingConfig`.** Kueue does not allow the PodSets of a Workload to change once it has reserved quota. Grove therefore does not resize a PodClique, and rejects `autoScalingConfig` on one. To scale a role, use a PCSG. See [Scaling a PodClique](#scaling-a-podclique).
- **The PodGang of a PCS replica can have at most 18 PodGroups.** Kueue v0.20.1 allows at most 18 PodSets per Workload. The PodGang has one PodGroup for each standalone PodClique, plus one for each PodClique of each PCSG replica up to `minAvailable`.
- **With `enablePodSetGroupTopology`, a PCSG with `pack.required` must have a shape that Kueue can place as one group.** See [Placing a Leader and Its Workers Together](#placing-a-leader-and-its-workers-together).
- **A PodClique cannot resolve both a required and a preferred topology domain.** Kueue rejects a Pod with more than one topology annotation. Inherited constraints count. For example, a PCS-level `pack.required: rack` with a PodClique-level `pack.preferred: host` is rejected, as in the [Preferred Host Packing](topology-aware-scheduling.md#preferred-host-packing) example.

### Other Limitations

- **The `Coherent` update strategy is not supported.** A Coherent update splits the Pods of a PodClique across PodGroups in several PodGangs, but Grove sizes each of their PodSets for the full PodClique. Grove does not reject the strategy at admission. If an update changes only some PodCliques, the old Workload keeps counting the Pods that moved and never becomes ready, so `waitForPodsReady` evicts it repeatedly and restarts the PodCliques that did not change. Use the default `RollingRecreate` strategy or `OnDelete`.
- **Do not change PodClique `replicas` in the PCS template.** Grove does not apply the change to existing PodCliques. The Kueue backend still uses the new value for the Workloads and Pods that Grove creates later, so they no longer match the running PodCliques.
- **An existing PCS cannot move to the Kueue backend.** `schedulerName` is immutable on a PCS, and the queue label cannot be added later. Recreate the PCS with `schedulerName: kueue` in every PodClique and with the queue label. See [Selecting the Backend](#selecting-the-backend) for a PCS that omits `schedulerName`.
- **Kueue places each PodClique independently, except a leader and its workers.** With `enablePodSetGroupTopology`, a PCSG with a single-Pod leader and one worker PodClique is placed in one domain. Any other set of PodCliques cannot be kept in one domain. See [Placing a Leader and Its Workers Together](#placing-a-leader-and-its-workers-together).
- **Partial admission undercounts quota.** Kueue can admit a PodSet with fewer Pods than its count, down to `minCount`, but it releases every Pod of the PodSet. The ClusterQueue then reports less usage than the Pods consume. See [Partial Admission](#partial-admission).
- **No gang scheduling at bind time.** Kueue admits a Workload against quota but does not bind its Pods. The scheduler binds each Pod on its own. If nodes change between admission and binding, some Pods of an admitted Workload can stay pending until `waitForPodsReady` evicts the Workload.
