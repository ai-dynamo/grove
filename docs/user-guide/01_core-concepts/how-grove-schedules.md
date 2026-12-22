# How Grove Schedules a Multi-Node Workload

This page walks through one workload to show how deployment requirements map to Grove's API: gang placement, startup order, scaling units, topology, autoscaling, and recovery.

> The spec here explains the API rather than being ready to apply: it uses placeholder images, and it is written for KAI Scheduler with a queue, a ClusterTopologyBinding named `gpu-fabric` that defines `zone` and `rack` levels, and topology-aware scheduling enabled in the operator (`config.topologyAwareScheduling.enabled=true`; it is off by default). [Other schedulers](#run-it-on-another-scheduler) need small changes. To run a complete pipeline on a local cluster, see [Example 5 in the takeaways](04_takeaways.md#example-5-complete-inference-pipeline).

Say you're deploying the prefill part of a disaggregated LLM serving stack: a lightweight frontend plus prefill instances, where the model is too big for one node, so each instance is a leader plus four workers with 8 GPUs each. This page builds the PodCliqueSet one requirement at a time, then shows what Grove creates from it and how it reaches the scheduler.

**Start with the frontend.** You describe the whole system in one PodCliqueSet, the only object you apply. Each component is a PodClique: a set of identical pods with one role.

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: disagg-serving
spec:
  replicas: 1
  template:
    cliques:
      - name: frontend
        spec:
          roleName: frontend
          replicas: 2
          podSpec:
            containers:
              - name: frontend
                image: my-frontend:latest
```

**The model spans five nodes, so it has to be placed all or nothing.** If three of the four workers land and the fourth doesn't fit, the instance can't serve and those 24 GPUs sit idle. Add a clique for the leader and one for the workers, and say how many pods each needs with `minAvailable`. Grove turns those minimums into a PodGang that the scheduler places all at once.

```yaml
      - name: prefill-worker
        spec:
          roleName: worker
          replicas: 4
          minAvailable: 4                 # all four workers, or none of them
          podSpec:
            schedulerName: kai-scheduler  # a backend that can gang-schedule
            ...
```

**The workers should start only after their leader is ready.** Set the startup order between cliques. The workers' pods are scheduled with the rest of the gang; their containers wait for the leader.

```yaml
    cliqueStartupType: CliqueStartupTypeExplicit
    cliques:
      - name: prefill-worker
        spec:
          startsAfter: [prefill-leader]
```

**You need more prefill instances, and each one is five pods.** Scaling the worker clique alone would break the one-leader-to-four-workers ratio. A PodCliqueScalingGroup bundles the two cliques, so each replica is one complete instance. `minAvailable` on the group is how many instances the system needs to start; each extra instance gets its own PodGang, so it can be placed without waiting for the others.

```yaml
    podCliqueScalingGroups:
      - name: prefill
        cliqueNames: [prefill-leader, prefill-worker]
        replicas: 2
        minAvailable: 1
```

**Each instance's pods must sit close together.** An instance that spans racks pays for every cross-rack hop. Put topology constraints at any level: here each prefill instance shares a rack, and the whole system stays in one zone.

```yaml
    topologyConstraint:               # on the PodCliqueSet
      topologyName: gpu-fabric
      pack: {required: zone}
    podCliqueScalingGroups:
      - name: prefill
        topologyConstraint:           # on each prefill instance
          pack: {required: rack}
```

**It has to run unattended.** The frontend autoscales on CPU with `autoScalingConfig`. If a running instance loses pods and stays below its minimums for longer than `terminationDelay`, Grove recreates that instance, or the whole system copy if needed.

Put together, the full spec reads:

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: disagg-serving
  labels:
    kai.scheduler/queue: my-queue   # KAI needs a queue that exists in your cluster
spec:
  replicas: 1                     # copies of the whole system; scale with `kubectl scale pcs`
  template:
    # Start cliques in the order given by `startsAfter` below.
    cliqueStartupType: CliqueStartupTypeExplicit
    # If a running gang stays below its minimums this long, Grove recreates the
    # affected prefill instance, or the whole PodCliqueSet replica.
    terminationDelay: 5m
    # Keep each replica of the whole system inside one zone.
    # Needs a ClusterTopologyBinding named gpu-fabric (see the topology-aware scheduling guide).
    topologyConstraint:
      topologyName: gpu-fabric
      pack:
        required: zone
    cliques:
      - name: frontend
        spec:
          roleName: frontend
          replicas: 2
          minAvailable: 1         # the gang needs at least 1 frontend pod
          autoScalingConfig:      # Grove creates an HPA for this clique
            maxReplicas: 4
            metrics:
              - type: Resource
                resource:
                  name: cpu
                  target: {type: Utilization, averageUtilization: 80}
          podSpec:
            schedulerName: kai-scheduler  # selects the gang-scheduling backend; every clique sets the same one
            containers:
              - name: frontend
                image: my-frontend:latest
                resources: {requests: {cpu: 500m}}   # CPU utilization autoscaling needs a CPU request
      - name: prefill-leader
        spec:
          roleName: leader
          replicas: 1
          minAvailable: 1
          podSpec:
            schedulerName: kai-scheduler
            containers:
              - name: leader
                image: my-engine:latest
                resources: {limits: {nvidia.com/gpu: 8}}   # use your accelerator's resource name
      - name: prefill-worker
        spec:
          roleName: worker
          replicas: 4
          minAvailable: 4         # all 4 workers or none
          startsAfter: [prefill-leader]   # the workers' containers start once their leader is Ready
          podSpec:
            schedulerName: kai-scheduler
            containers:
              - name: worker
                image: my-engine:latest
                resources: {limits: {nvidia.com/gpu: 8}}   # use your accelerator's resource name
    podCliqueScalingGroups:
      # One prefill instance = 1 leader + 4 workers, scaled as a unit.
      - name: prefill
        cliqueNames: [prefill-leader, prefill-worker]
        replicas: 2               # two prefill instances
        minAvailable: 1           # instances needed to start; each extra one is its own gang
        topologyConstraint:
          pack:
            required: rack        # each instance's pods share a rack; inherits topologyName
```

## What Grove creates and how it reaches the scheduler

From this one object, Grove creates the cliques, the scaling group, and two PodGangs. PodGang 1 holds the minimum the system needs to start: at least 1 frontend pod and one full prefill instance. Grove doesn't place pods itself: it feeds the PodGangs to the scheduler backend chosen by `schedulerName`, one gang at a time.

```mermaid
flowchart TD
  PCS["PodCliqueSet: disagg-serving"] --> FE
  PCS --> SG["PodCliqueScalingGroup: prefill (2 replicas)"]
  SG --> P0
  SG --> P1
  subgraph G1["PodGang 1: what the system needs to start"]
    FE["PodClique: frontend (2 desired, 1 required)"]
    P0["prefill instance 0: leader (1 pod) + workers (4 pods)"]
  end
  subgraph G2["PodGang 2: the extra instance"]
    P1["prefill instance 1: leader (1 pod) + workers (4 pods)"]
  end
  G1 -->|"sent first"| BELT
  G2 -->|"sent once PodGang 1 is placed"| BELT
  subgraph BELT["Scheduler backend, chosen by schedulerName"]
    direction LR
    IN["translates each PodGang into its own gang objects"] --> PLACE["places each gang's required pods together or not at all, within topology constraints"] --> BIND["pods bound to nodes"]
  end
  style BELT stroke-width:4px
```

Each pod waits behind a scheduling gate until its PodGang exists and lists it. Pods of the extra instance also wait until PodGang 1 has been scheduled, so the extra instance never competes with the minimum the system needs. Placing each gang's pods together is then the backend's job. The backend translates the PodGangs into the scheduler's own format: one PodGroup per PodGang for Volcano, one Workload per PodGang for Kueue, and for KAI Scheduler one PodGroup per PodCliqueSet replica with a subgroup for each PodGang.

You can scale each level on its own: `kubectl scale pcs` copies the whole system, `kubectl scale pcsg` adds prefill instances, and `kubectl scale pclq` adds pods to one role. A decode stage would be one more scaling group in the same spec.

### Why is a Pod still gated?

Run `kubectl get pod <pod> -n <namespace> -o yaml` and check `status.conditions`.
When a Pod still waits on `grove.io/podgang-pending-creation` about 30 seconds after
its creation, Grove records the first unmet prerequisite in `grove.io/SchedulingGated=True`.
Shorter waits are normal during a rollout and are not recorded.
Grove emits a Normal event when the explanation changes. Check recent events
with `kubectl describe pod <pod> -n <namespace>`.

| Reason | What to check |
| --- | --- |
| `WaitingForPodGangLabel` | Does the Pod have a `grove.io/podgang` label? |
| `WaitingForPodGang` | Does the named PodGang exist in this namespace? |
| `WaitingForPodReference` | Does the PodGroup in the PodGang list this Pod? |
| `WaitingForEpoch` | Does the PodGang have a `grove.io/epoch` label that matches a PodGangMap entry? |
| `WaitingForDependency` | Have all PodGangs in the indicated dependency epoch been scheduled at least once? |

Grove removes its condition when it releases its gate. Other gates, such as
Kueue admission, can still keep the Pod pending. Check `spec.schedulingGates`
and the scheduler's `PodScheduled` condition for those waits.

## Run it on another scheduler

Backends support different parts of the API, so the spec above, written for KAI Scheduler, needs a few changes on another backend:

**On Volcano**, set `schedulerName: volcano` on every clique and remove the `topologyConstraint` blocks, which the Volcano backend doesn't support yet. Pick a queue with an annotation, or leave it out to use the `default` queue. Grove rejects the PodCliqueSet if that queue does not exist or is not open:

```yaml
metadata:
  annotations:
    scheduling.grove.io/volcano-queue: my-queue
```

**On Kueue**, set `schedulerName: kueue` on every clique and name a local queue with a label. Grove creates one Kueue Workload per PodGang. Kueue admits each PodGang all-or-nothing, then the default scheduler places its pods. Kueue doesn't accept `autoScalingConfig` on a PodClique, so drop the frontend's autoscaling or put the frontend in a PodCliqueScalingGroup with `scaleConfig`. It also rejects changes to a PodClique's replica count, so scale prefill with `kubectl scale pcsg`, not `kubectl scale pclq`. By default Kueue packs each clique into a rack of its own, so a leader and its workers can land in different racks; the Kueue backend's `enablePodSetGroupTopology` option packs them together:

```yaml
metadata:
  labels:
    kueue.x-k8s.io/queue-name: my-queue
```

**On the default Kubernetes scheduler**, set `schedulerName: default-scheduler` (or leave it unset, if the operator's default profile is still `default-scheduler`), and remove the `topologyConstraint` blocks. Grove still creates the cliques and scaling groups, applies the startup order, and scales and recovers each level. The default scheduler places pods one at a time, though, so nothing guarantees that all five pods of a prefill instance land together. Gang scheduling through the Kubernetes Workload API is in progress; see [Default Kubernetes scheduler](../../installation.md#default-kubernetes-scheduler) for its status and requirements.

Apart from these changes, the rest of the spec, from cliques and scaling groups to startup order and minimums, stays the same on every backend. See [Supported Schedulers](../../installation.md#supported-schedulers) for each backend's setup.

For KAI Scheduler with topology-aware scheduling, see the [KAI](../kai-scheduler.md) and [topology-aware scheduling](../topology-aware-scheduling.md) guides. The API types are [PodCliqueSet](../../../operator/api/core/v1beta1/podcliqueset.go), [PodClique](../../../operator/api/core/v1beta1/podclique.go), [PodCliqueScalingGroup](../../../operator/api/core/v1beta1/scalinggroup.go), and [PodGang](../../../scheduler/api/core/v1alpha1/podgang.go).

## Next

- [Core Concepts overview](01_overview.md) for the step-by-step tutorial with runnable examples
- [API Reference](../../api-reference/operator-api.md) for every field
