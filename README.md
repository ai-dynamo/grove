# Grove
[![Go Report Card](https://goreportcard.com/badge/github.com/ai-dynamo/grove/operator)](https://goreportcard.com/report/github.com/ai-dynamo/grove/operator)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![GitHub Release](https://img.shields.io/github/v/release/ai-dynamo/grove)](https://github.com/ai-dynamo/grove/releases/latest)
[![CNCF Slack](https://img.shields.io/badge/CNCF_Slack-%23grove-4A154B?logo=slack)](https://slack.cncf.io/)

**One workload API. Any AI workload. Pluggable schedulers.**

Grove is a Kubernetes API for running multi-pod AI workloads, such as disaggregated inference, distributed training, and RL pipelines, as one unit. You describe every component of the system in a single custom resource, and Grove schedules, starts, scales, and places those components together.

Frameworks and platforms such as Dynamo, Kubeflow Trainer, llm-d, Megatron-LM, Ray, and verl can generate Grove resources, so platform teams support them all without writing scheduler-specific controllers.

## Why Grove

Kubernetes schedules and scales individual pods. AI workloads need more:

- **Multi-pod scaling units** - A model instance or training job often spans many pods across many nodes. Grove scales that whole group as one unit, at several levels.
- **Hierarchical gang scheduling** - Grove schedules the pods a workload needs together or not at all, so partial placements don't sit idle or deadlock. This works at multiple levels, from leader/worker groups up to a full prefill/decode/routing pipeline.
- **Startup ordering** - Components can declare which others must be ready before they start, for example workers before an MPI leader.
- **Topology-aware placement** - Grove packs tightly coupled pods into the same network domain, such as a rack, a zone, or an accelerator interconnect domain, to cut communication overhead. On multi-node NVLink systems it can also set up the interconnect for workloads that opt in.
- **Your choice of scheduler** - Grove expresses gangs as scheduler-neutral `PodGang` resources. Gang-scheduling backends for KAI Scheduler, Volcano, and Kueue ship today, with more on the [roadmap](#roadmap).

## Install

Install a [released version](https://github.com/ai-dynamo/grove/releases) of the Grove operator with Helm:

```bash
helm upgrade -i grove oci://ghcr.io/ai-dynamo/grove/grove-charts --version <version>
```

See [Kubernetes compatibility](docs/installation.md#kubernetes-compatibility) for the Kubernetes versions Grove is tested on. See the **→ [Installation Docs](docs/installation.md)** for scheduler setup, GitOps, upgrades, and building from source.

### Try it on a local kind cluster

With Docker running and this repository checked out (the `make` targets download [kind](https://kind.sigs.k8s.io/) and other tools):

```bash
cd operator && make kind-up && make deploy
kubectl apply -f samples/simple/simple1.yaml
kubectl get pcs,pclq,pcsg,pg,pod -o wide
```

The **→ [Quickstart](docs/quickstart.md)** walks through what each resource is.

## How It Works

You describe a whole multi-pod system in one `PodCliqueSet` and state its scheduling requirements as fields. Here is the prefill part of a disaggregated serving stack. Each prefill instance is one leader and four GPU workers that must be placed together, start in order, sit on one rack, and scale as a unit:

```yaml
# Excerpt from a PodCliqueSet spec.template
cliques:
  - name: prefill-worker
    spec:
      replicas: 4
      minAvailable: 4                 # all four workers, or none of them
      podSpec: ...                    # 8 GPUs each
  - name: prefill-leader
    spec:
      replicas: 1
      startsAfter: [prefill-worker]   # the leader starts once its workers are Ready
      podSpec: ...
podCliqueScalingGroups:
  - name: prefill                     # one instance = 1 leader + 4 workers, scaled as a unit
    cliqueNames: [prefill-leader, prefill-worker]
    replicas: 2
    minAvailable: 1                   # instances needed to start; each extra one is its own gang
    topologyConstraint:
      pack: {required: rack}          # each instance's pods share a rack
```

Together with a frontend clique, Grove turns this into two PodGangs, gangs of pods that must be placed together, and feeds them to your scheduler one at a time:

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
    IN["translates each PodGang into its own gang objects"] --> PLACE["places each gang's required pods together or not at all"] --> BIND["pods bound to nodes"]
  end
  style BELT stroke-width:4px
```

You pick the backend per PodCliqueSet with `podSpec.schedulerName`, and Grove translates the PodGangs into that scheduler's own gang objects:

| Backend | `schedulerName` | Gang object | Queue | Not supported yet |
| :--- | :--- | :--- | :--- | :--- |
| [KAI Scheduler](docs/user-guide/kai-scheduler.md) | `kai-scheduler` | one PodGroup per PodCliqueSet replica, with a subgroup per PodGang | label `kai.scheduler/queue` (required) | |
| [Volcano](docs/proposals/376-volcano-scheduler-backend/README.md) | `volcano` | one PodGroup per PodGang | annotation `scheduling.grove.io/volcano-queue` (defaults to `default`) | `topologyConstraint` |
| [Kueue](docs/proposals/704-kueue-tas-integration/README.md) | `kueue` | one Workload per PodGang | label `kueue.x-k8s.io/queue-name` (required) | `autoScalingConfig` on a PodClique |
| Kubernetes default scheduler | `default-scheduler` (by default, also used when unset) | none yet | none | all-or-nothing gang placement and topology constraints ([in progress](docs/installation.md#default-kubernetes-scheduler)) |

With the default scheduler, Grove still manages the hierarchy, startup order, and scaling, but pods are placed one at a time. [Supported Schedulers](docs/installation.md#supported-schedulers) covers setup and the specialized `lpx-scheduler` profile, and more backends are on the [roadmap](#roadmap). You can scale each level on its own: `kubectl scale pcs` copies the whole system, `kubectl scale pcsg` adds prefill instances, and `kubectl scale pclq` adds pods to one role.

**→ [How Grove schedules a multi-node workload](docs/user-guide/01_core-concepts/how-grove-schedules.md)** builds the full spec one requirement at a time.

**→ [Core Concepts tutorial](docs/user-guide/01_core-concepts/01_overview.md)** · **→ [API Reference](docs/api-reference/operator-api.md)** · **→ [More samples](operator/samples)**

## Example Use Cases

- **Multi-node, disaggregated inference for large models** ***(Dynamo, llm-d, SGLang, vLLM, etc.)***: [Visualization](docs/assets/multinode-disaggregated.excalidraw.png)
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
