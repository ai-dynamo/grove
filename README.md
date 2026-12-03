# Grove
[![Go Report Card](https://goreportcard.com/badge/github.com/ai-dynamo/grove/operator)](https://goreportcard.com/report/github.com/ai-dynamo/grove/operator)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![GitHub Release](https://img.shields.io/github/v/release/ai-dynamo/grove)](https://github.com/ai-dynamo/grove/releases/latest)
[![CNCF Slack](https://img.shields.io/badge/CNCF_Slack-%23grove-4A154B?logo=slack)](https://slack.cncf.io/)

**One workload API. Any AI workload. Any scheduler.**

Grove is a Kubernetes API for running multi-pod AI workloads, such as disaggregated inference, distributed training, and RL pipelines, as one unit. You describe every component of the system in a single custom resource, and Grove schedules, starts, scales, and places those components together.

Frameworks and platforms such as Dynamo, llm-d, Ray, verl, Megatron-LM, and Kubeflow Trainer can generate Grove resources, so platform teams support them all without writing scheduler-specific controllers.

## Why Grove

Kubernetes schedules and scales individual pods. AI workloads need more:

- **Multi-pod scaling units** - A model instance or training job often spans many pods across many nodes. Grove scales that whole group as one unit, at several levels.
- **Hierarchical gang scheduling** - Grove schedules the pods a workload needs together or not at all, so partial placements don't sit idle or deadlock. This works at multiple levels, from leader/worker groups up to a full prefill/decode/routing pipeline.
- **Startup ordering** - Components can declare which others must be ready before they start, for example workers before an MPI leader.
- **Topology-aware placement** - Grove packs tightly coupled pods into the same network domain, such as an NVLink domain, to cut communication overhead.
- **Automatic MNNVL setup** - Grove can wire up multi-node NVLink resources for workloads that opt in.
- **Your choice of scheduler** - Grove expresses gangs as scheduler-neutral `PodGang` resources. Gang-scheduling backends for KAI Scheduler, Volcano, and Kueue ship today, with more on the [roadmap](#roadmap).

## Install

Install a [released version](https://github.com/ai-dynamo/grove/releases) of the Grove operator with Helm:

```bash
helm upgrade -i grove oci://ghcr.io/ai-dynamo/grove/grove-charts --version <version>
```

Grove is tested on Kubernetes 1.34 and 1.35 ([details](docs/installation.md#kubernetes-compatibility)). See the **→ [Installation Docs](docs/installation.md)** for scheduler setup, GitOps, upgrades, and building from source.

### Try it on a local kind cluster

With Docker running and this repository checked out (the `make` targets download [kind](https://kind.sigs.k8s.io/) and other tools):

```bash
cd operator && make kind-up && make deploy
kubectl apply -f samples/simple/simple1.yaml
kubectl get pcs,pclq,pcsg,pg,pod -o wide
```

The **→ [Quickstart](docs/quickstart.md)** walks through what each resource is.

## How It Works

Say you're deploying a disaggregated LLM serving stack. It has a lightweight frontend and a prefill stage, and the model is too big for one node: each prefill instance is a leader plus four workers, each with 8 GPUs. Here is how the requirements map to the Grove API, one at a time.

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

**The leader should start only after its workers are ready.** Set the startup order between cliques. The leader's pods are scheduled with the rest of the gang; its containers wait for the workers.

```yaml
    cliqueStartupType: CliqueStartupTypeExplicit
    cliques:
      - name: prefill-leader
        spec:
          startsAfter: [prefill-worker]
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
      - name: prefill-worker
        spec:
          roleName: worker
          replicas: 4
          minAvailable: 4         # all 4 workers or none
          podSpec:
            schedulerName: kai-scheduler
            containers:
              - name: worker
                image: my-engine:latest
                resources: {limits: {nvidia.com/gpu: 8}}
      - name: prefill-leader
        spec:
          roleName: leader
          replicas: 1
          minAvailable: 1
          startsAfter: [prefill-worker]   # the leader's containers start once its workers are Ready
          podSpec:
            schedulerName: kai-scheduler
            containers:
              - name: leader
                image: my-engine:latest
                resources: {limits: {nvidia.com/gpu: 8}}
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

From this one object, Grove creates the cliques, the scaling group, and two PodGangs for the scheduler:

```mermaid
flowchart TD
  PCS["PodCliqueSet: disagg-serving"] --> FE
  PCS --> SG["PodCliqueScalingGroup: prefill (2 replicas)"]
  SG --> P0
  SG --> P1
  subgraph G1["PodGang 1: what the system needs to start"]
    FE["PodClique: frontend (2 pods)"]
    P0["prefill instance 0: leader (1 pod) + workers (4 pods)"]
  end
  subgraph G2["PodGang 2: the extra instance, placed on its own"]
    P1["prefill instance 1: leader (1 pod) + workers (4 pods)"]
  end
```

Grove doesn't schedule pods itself. It hands each PodGang to the scheduler backend picked by `schedulerName`, which translates it into that scheduler's own gang object:

```mermaid
sequenceDiagram
  actor You
  participant G as Grove operator
  participant B as Scheduler backend (inside Grove)
  participant S as Scheduler (e.g. KAI)
  You->>G: kubectl apply PodCliqueSet
  G->>G: create cliques and pods, held back by a scheduling gate
  G->>G: compute PodGangs from minAvailable
  G->>B: each PodGang
  B->>S: the scheduler's gang object (a PodGroup for KAI and Volcano, a Workload for Kueue)
  G->>S: lift the scheduling gate on PodGang 1's pods
  S->>S: place the gang all or nothing, within its topology constraints
  G->>S: once PodGang 1 is scheduled, lift the gate on PodGang 2
```

Because the scheduler only ever sees PodGangs, you switch between KAI Scheduler, Volcano, and Kueue by changing `schedulerName`, within each backend's requirements (see [Supported Schedulers](docs/installation.md#supported-schedulers)).

You can scale each level on its own: `kubectl scale pcs` copies the whole system, `kubectl scale pcsg` adds prefill instances, and `kubectl scale pclq` adds pods to one role. A decode stage would be one more scaling group in the same spec.

This example assumes KAI Scheduler with topology-aware scheduling enabled; see the [KAI](docs/user-guide/kai-scheduler.md) and [topology-aware scheduling](docs/user-guide/topology-aware-scheduling.md) guides. The API types are [PodCliqueSet](operator/api/core/v1beta1/podcliqueset.go), [PodClique](operator/api/core/v1beta1/podclique.go), [PodCliqueScalingGroup](operator/api/core/v1beta1/scalinggroup.go), and [PodGang](scheduler/api/core/v1alpha1/podgang.go).

**→ [Core Concepts tutorial](docs/user-guide/01_core-concepts/01_overview.md)** · **→ [API Reference](docs/api-reference/operator-api.md)** · **→ [More samples](operator/samples)**

## Example Use Cases

- **Multi-node, disaggregated inference for large models** ***(Dynamo, llm-d, SGLang, etc.)***: [Visualization](docs/assets/multinode-disaggregated.excalidraw.png)
- **Distributed training jobs** ***(Megatron-LM, PyTorch Distributed, Kubeflow Trainer, etc.)***
- **RL and hybrid training/serving pipelines** ***(verl, Ray, etc.)***
- **Single-node, disaggregated inference**: [Visualization](docs/assets/singlenode-disaggregated.excalidraw.png)
- **Agentic pipelines of models**: [Visualization](docs/assets/agentic-pipeline.excalidraw.png)
- **Aggregated single-node or single-GPU inference**: [Visualization](docs/assets/singlenode-aggregated.excalidraw.png)

## Roadmap

✅ Shipped · 🚧 In progress · 🔭 Exploring. Each item links to its Grove Enhancement Proposal (GREP) or tracking issue, which hold the current status.

### Scheduling and placement

Place every part of a workload together, on the right hardware, with the scheduler you already run.

- ✅ Hierarchical gang scheduling and startup ordering
- ✅ Topology-aware scheduling ([GREP-244](docs/proposals/244-topology-aware-scheduling/README.md), [guide](docs/user-guide/topology-aware-scheduling.md)), preferred topology packing ([GREP-0368](docs/proposals/0368-preferred-topology-constraint/README.md)), and multiple cluster topologies ([#369](https://github.com/ai-dynamo/grove/issues/369))
- ✅ Automatic MNNVL ([GREP-417](docs/proposals/417-auto-mnnvl/README.md), [guide](docs/user-guide/auto-mnnvl.md)) and hierarchical resource sharing ([GREP-390](docs/proposals/390-hierarchical-resource-sharing/README.md))
- ✅ Scheduler backend framework ([GREP-375](docs/proposals/375-scheduler-backend-framework/README.md)) with KAI ([GREP-525](docs/proposals/525-KAI-Scheduler-Backend/README.md), [guide](docs/user-guide/kai-scheduler.md)), Volcano ([GREP-376](docs/proposals/376-volcano-scheduler-backend/README.md)), and Kueue ([GREP-704](docs/proposals/704-kueue-tas-integration/README.md)) backends
- 🚧 Hierarchical topology constraints ([#756](https://github.com/ai-dynamo/grove/issues/756))
- 🚧 Kueue integration hardening and user guide ([#911](https://github.com/ai-dynamo/grove/issues/911))
- 🚧 Gang scheduling with the default Kubernetes scheduler through workload-aware scheduling ([GREP-531](docs/proposals/531-default-scheduler-hierarchical-scheduling/README.md), [#854](https://github.com/ai-dynamo/grove/issues/854))
- 🔭 Koordinator backend ([GREP-537](https://github.com/ai-dynamo/grove/pull/562)) and external scheduler integration ([GREP-787](https://github.com/ai-dynamo/grove/pull/794))

### Updates and scaling

Change and resize running workloads without breaking the gangs they depend on.

- ✅ Multi-level horizontal autoscaling
- ✅ Rolling, `OnDelete`, and coherent update strategies ([GREP-291](docs/proposals/291-ondelete-update/README.md), [GREP-393](docs/proposals/393-coherent-rolling-updates/README.md))
- 🚧 Split `minAvailable` into separate admission, update, and termination minimums, and make it mutable ([#836](https://github.com/ai-dynamo/grove/issues/836), [#889](https://github.com/ai-dynamo/grove/issues/889))
- 🚧 PodCliqueSet replica `maxSurge` and `maxUnavailable` ([#890](https://github.com/ai-dynamo/grove/issues/890), [#888](https://github.com/ai-dynamo/grove/issues/888)), which build on the `minAvailable` split
- 🚧 Scale-to-zero component hibernation ([GREP-0677](https://github.com/ai-dynamo/grove/pull/686)) and steerable scale-in ([GREP-970](https://github.com/ai-dynamo/grove/pull/971))
- 🔭 Rollout stabilization window ([#950](https://github.com/ai-dynamo/grove/issues/950))

### Training and RL

Run training jobs and mixed training/serving pipelines on the same primitives as inference.

- 🚧 Terminal states, termination, and restart policies ([#397](https://github.com/ai-dynamo/grove/issues/397), [GREP-0877](https://github.com/ai-dynamo/grove/pull/878))
- 🔭 Integrations with Ray, Kubeflow Trainer, and RL frameworks

### Ecosystem

Let other frameworks and controllers build on Grove.

- 🚧 Version-pinned routing for llm-d ([GREP-0947](https://github.com/ai-dynamo/grove/pull/1001))
- 🔭 Third-party CRD support

### Operations

Make Grove easy to upgrade, inspect, and run at scale.

- ✅ Beta API: `grove.io/v1beta1` in v0.2.0-beta1 ([release notes](docs/release-notes/v0.2.0-beta1.md), [upgrade guide](docs/user-guide/upgrading-to-v1beta1-v0.2.0-beta1.md))
- ✅ Automated CRD upgrades ([GREP-436](docs/proposals/436-crd-upgrader/README.md))
- 🚧 `kubectl-grove` CLI and agent skills ([GREP-373](https://github.com/ai-dynamo/grove/issues/373))
- 🚧 Observability: gated-pod reasons, workload metrics, dashboards ([#904](https://github.com/ai-dynamo/grove/issues/904))
- 🚧 Larger-scale deployments ([#940](https://github.com/ai-dynamo/grove/issues/940))
- 🔭 Snapshot capture and restore ([GREP-1020](https://github.com/ai-dynamo/grove/issues/1020))

Have a use case that isn't covered? Open a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) or start a [discussion](https://github.com/ai-dynamo/grove/discussions).

## Contributions

Please read the [contribution guide](CONTRIBUTING.md) before opening your first PR.

## Community, Discussion, and Support

Grove is an open-source project and we welcome community engagement!

Please feel free to start a [discussion thread](https://github.com/ai-dynamo/grove/discussions) if you want to discuss a topic of interest.

If you run into an issue or would like a feature enhancement, please create a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) with the appropriate tag.

To directly reach out to the Grove user and developer community, please join the [#grove channel on CNCF Slack](https://slack.cncf.io/), or [Grove mailing list](https://groups.google.com/g/grove-k8s).
