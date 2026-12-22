# Grove
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![GitHub Release](https://img.shields.io/github/v/release/ai-dynamo/grove)](https://github.com/ai-dynamo/grove/releases/latest)
[![Ask DeepWiki](https://img.shields.io/badge/Ask-DeepWiki-blue)](https://deepwiki.com/ai-dynamo/grove)
[![CNCF Slack](https://img.shields.io/badge/CNCF_Slack-%23grove-4A154B?logo=slack)](https://slack.cncf.io/)

**One workload API. Any AI workload. Pluggable schedulers.**

Grove is a Kubernetes API for running multi-pod AI workloads, such as disaggregated inference, distributed training, and RL pipelines, as one unit. You describe every component of the system in a single custom resource, and Grove schedules, starts, scales, and places those components together. Inference runs on Grove today. Training and RL jobs that run to completion still need terminal states, termination, and restart policies, which are [in progress](#training-and-rl).

Any framework can run its workloads on Grove, so platform teams support them all without writing scheduler-specific controllers.

## Why Grove

Kubernetes schedules and scales individual pods. AI workloads need more:

- **Multi-pod scaling units** - A model instance or training job can span many pods and nodes. Grove scales at each level: individual PodCliques, coupled scaling groups, or full PodCliqueSet replicas.
- **Hierarchical gang scheduling** - Required pods are placed together or not at all, so partial placements don't sit idle or deadlock. This holds at every level, from a leader/worker group up to a full disaggregated pipeline (at least one prefill and one decode instance) or training job.
- **Startup ordering** - Components start only once the ones they depend on are ready, such as a leader before its workers or workers before an MPI leader.
- **Topology-aware placement** - Tightly coupled pods land in the same NVLink domain, rack, or zone to minimize communication overhead. Grove can also set up multi-node NVLink for workloads that opt in.
- **Your choice of scheduler** - Gangs are scheduler-neutral `PodGang` resources. KAI Scheduler, Volcano, and Kueue backends ship today, with Kubernetes workload-aware scheduling and more on the [roadmap](#roadmap).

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
export KUBECONFIG=$PWD/hack/kind/kubeconfig   # point kubectl at the kind cluster
kubectl apply -f samples/simple/simple1.yaml
kubectl get pcs,pclq,pcsg,pg,pod -o wide
```

Those are Grove's resources, explained in [How It Works](#how-it-works) below. The **→ [Quickstart](docs/quickstart.md)** walks through each one.

## How It Works

Grove adds four concepts to Kubernetes:

| Concept | What it is |
| :--- | :--- |
| [PodCliqueSet](operator/api/core/v1beta1/podcliqueset.go) | The top-level resource. It describes a whole multi-pod system, such as an inference stack or a training job, and scales by replicating the system with topology-aware spread for availability. |
| [PodClique](operator/api/core/v1beta1/podclique.go) | A group of pods with one role, such as frontend, leader, or worker. Each clique has its own pod spec, replica count, and startup dependencies. |
| [PodCliqueScalingGroup](operator/api/core/v1beta1/scalinggroup.go) | A set of cliques that scale together as one unit, such as a prefill leader and its workers. |
| [PodGang](scheduler/api/core/v1alpha1/podgang.go) | The scheduler-facing gang unit: a collection of pod groups, each with a guaranteed minimum replica count (`minAvailable`) placed all-or-nothing. Grove generates PodGangs from the other three resources. |

For example, say you're deploying a multi-node disaggregated inference stack. The model is too large for one node, so each prefill instance runs as one leader and four workers. Those five pods have to be placed together, start in order (leader first), sit on the same rack, and scale as one unit. Here is how the prefill part of that stack looks in a PodCliqueSet:

```yaml
# Excerpt from a PodCliqueSet spec.template
cliqueStartupType: CliqueStartupTypeExplicit   # start cliques in startsAfter order
cliques:
  - name: prefill-leader
    spec:
      replicas: 1
      podSpec: ...
  - name: prefill-worker
    spec:
      replicas: 4
      minAvailable: 4                 # all four workers, or none of them
      startsAfter: [prefill-leader]   # workers start once the leader is Ready
      podSpec: ...                    # a full node each
podCliqueScalingGroups:
  - name: prefill                     # one instance = 1 leader + 4 workers, scaled as a unit
    cliqueNames: [prefill-leader, prefill-worker]
    replicas: 2
    minAvailable: 1                   # instances needed to start; each extra one is its own gang
    topologyConstraint:
      pack: {required: rack}          # each instance's pods share a rack
```

You choose the scheduler per PodCliqueSet with `podSpec.schedulerName`. KAI Scheduler and Volcano place each PodGang all-or-nothing. Kueue admits each PodGang all-or-nothing, then the default scheduler places its pods. The default scheduler on its own places pods one at a time; gang scheduling there, through Kubernetes workload-aware scheduling, is in progress ([GREP-531](docs/proposals/531-default-scheduler-hierarchical-scheduling/README.md)). **→ [How Grove schedules a multi-node workload](docs/user-guide/01_core-concepts/how-grove-schedules.md)** builds this spec one requirement at a time and compares the backends.

**→ [Core Concepts tutorial](docs/user-guide/01_core-concepts/01_overview.md)** · **→ [API Reference](docs/api-reference/operator-api.md)** · **→ [More samples](operator/samples)**

## Example Use Cases

- **Multi-node, disaggregated inference for large models** ***(Dynamo, llm-d, SGLang, vLLM, etc.)***: [Visualization](docs/assets/multinode-disaggregated.excalidraw.png)
- **Distributed training** ***(Kubeflow Trainer, Megatron-LM, PyTorch Distributed, etc.)***: work in progress, see the [roadmap](#training-and-rl)
- **RL and hybrid training/serving pipelines** ***(Ray, verl, etc.)***: work in progress, see the [roadmap](#training-and-rl)
- **Single-node, disaggregated inference**: [Visualization](docs/assets/singlenode-disaggregated.excalidraw.png)
- **Agentic pipelines of models**: [Visualization](docs/assets/agentic-pipeline.excalidraw.png)
- **Aggregated single-node or single-accelerator inference**: [Visualization](docs/assets/singlenode-aggregated.excalidraw.png)

## Roadmap

✅ Shipped · 🚧 In progress · 🔭 Exploring. Each item links to its Grove Enhancement Proposal (GREP) or tracking issue, which hold the current status.

### Scheduling and placement

Place every part of a workload together, on the right hardware, with the scheduler you already run.

- ✅ Hierarchical gang scheduling and startup ordering
- ✅ Topology-aware scheduling ([GREP-244](docs/proposals/244-topology-aware-scheduling/README.md), [guide](docs/user-guide/topology-aware-scheduling.md)), preferred topology packing ([GREP-0368](docs/proposals/0368-preferred-topology-constraint/README.md)), and multiple cluster topologies ([#369](https://github.com/ai-dynamo/grove/issues/369))
- ✅ Automatic MNNVL ([GREP-417](docs/proposals/417-auto-mnnvl/README.md), [guide](docs/user-guide/auto-mnnvl.md)) and hierarchical resource sharing ([GREP-390](docs/proposals/390-hierarchical-resource-sharing/README.md))
- ✅ Scheduler backend framework ([GREP-375](docs/proposals/375-scheduler-backend-framework/README.md)) with KAI ([GREP-525](docs/proposals/525-KAI-Scheduler-Backend/README.md), [guide](docs/user-guide/kai-scheduler.md)), Volcano ([GREP-376](docs/proposals/376-volcano-scheduler-backend/README.md)), and Kueue ([GREP-704](docs/proposals/704-kueue-tas-integration/README.md), [guide](docs/user-guide/kueue-integration.md)) backends
- 🚧 Hierarchical topology constraints ([#756](https://github.com/ai-dynamo/grove/issues/756))
- 🚧 Gang scheduling with the default Kubernetes scheduler through workload-aware scheduling ([GREP-531](docs/proposals/531-default-scheduler-hierarchical-scheduling/README.md), [#854](https://github.com/ai-dynamo/grove/issues/854))
- 🔭 Koordinator backend ([GREP-537](https://github.com/ai-dynamo/grove/pull/562)) and external scheduler integration ([GREP-787](https://github.com/ai-dynamo/grove/pull/794))

### Updates and scaling

Change and resize running workloads without breaking the gangs they depend on.

- ✅ Multi-level horizontal autoscaling
- ✅ `RollingRecreate`, `OnDelete`, and `Coherent` update strategies ([GREP-291](docs/proposals/291-ondelete-update/README.md), [GREP-393](docs/proposals/393-coherent-rolling-updates/README.md)), with `maxUnavailable` at PodCliqueScalingGroup and PodClique scope
- ✅ Mutable `minAvailable` ([#889](https://github.com/ai-dynamo/grove/issues/889))
- 🚧 Split `minAvailable` into separate admission, update, and termination minimums ([#836](https://github.com/ai-dynamo/grove/issues/836))
- 🚧 PodCliqueSet-level `maxSurge` and `maxUnavailable` ([#890](https://github.com/ai-dynamo/grove/issues/890), [#888](https://github.com/ai-dynamo/grove/issues/888)), which build on the `minAvailable` split
- 🚧 Scale-to-zero component hibernation ([GREP-0677](https://github.com/ai-dynamo/grove/pull/686)) and steerable scale-in ([GREP-970](https://github.com/ai-dynamo/grove/pull/971))
- 🔭 Rollout stabilization window ([#950](https://github.com/ai-dynamo/grove/issues/950))

### Training and RL

Run training jobs and mixed training/serving pipelines on the same primitives as inference. Gang scheduling, startup ordering, and placement already apply to these pods; what is missing is the job lifecycle.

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
- 🚧 `kubectl-grove` CLI and agent skills ([GREP-373](https://github.com/ai-dynamo/grove/pull/1002))
- 🚧 Observability: gated-pod reasons, workload metrics, dashboards ([#904](https://github.com/ai-dynamo/grove/issues/904))
- 🚧 Larger-scale deployment testing ([#940](https://github.com/ai-dynamo/grove/issues/940))
- 🔭 Snapshot capture and restore ([GREP-1020](https://github.com/ai-dynamo/grove/issues/1020))

Have a use case that isn't covered? Open a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) or start a [discussion](https://github.com/ai-dynamo/grove/discussions).

## Contributing and Community

Read the [contribution guide](CONTRIBUTING.md) before opening your first PR. Report bugs and request features in [GitHub Issues](https://github.com/ai-dynamo/grove/issues), ask questions in [Discussions](https://github.com/ai-dynamo/grove/discussions), and find the community in [#grove on CNCF Slack](https://slack.cncf.io/) or on the [mailing list](https://groups.google.com/g/grove-k8s).
