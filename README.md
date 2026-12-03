# Grove
[![Go Report Card](https://goreportcard.com/badge/github.com/ai-dynamo/grove/operator)](https://goreportcard.com/report/github.com/NVIDIA/grove/operator)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![GitHub Release](https://img.shields.io/github/v/release/ai-dynamo/grove)](https://github.com/ai-dynamo/grove/releases/latest)
[![CNCF Slack](https://img.shields.io/badge/CNCF_Slack-%23grove-4A154B?logo=slack)](https://slack.cncf.io/)

**One workload API. Any AI workload. Any scheduler.**

Grove is a Kubernetes workload API for AI systems across training, inference, and hybrid pipelines (e.g. RL). Grove's primitives are framework-agnostic: a controller, adapter, or platform layer can translate workload intent from systems such as Ray, Dynamo, llm-d, NeMo-RL, Megatron-LM, or Kubeflow Trainer into [PodCliqueSet](operator/api/core/v1beta1/podcliqueset.go), and Grove compiles that intent into scheduler-compatible `PodGang` resources composed of `PodGroup`s. From one declarative spec, Grove coordinates hierarchical gang scheduling, topology-aware placement, multi-level autoscaling, and explicit startup ordering, so platform teams can support flexible framework requirements for AI/ML workloads without stitching together scheduler-specific controllers, YAML, or scripts.

## Quick Start on Local Kind Cluster

Get Grove running in 5 minutes on a local [kind](https://kind.sigs.k8s.io/) cluster.

```bash
# 1. Create a local kind cluster
cd operator && make kind-up

# 2. Deploy Grove
make deploy

# 3. Deploy your first workload
kubectl apply -f samples/simple/simple1.yaml

# 4. Fetch the resources created by grove
kubectl get pcs,pclq,pcsg,pg,pod -o wide
```

Follow along with this example in the
**→ [Quickstart Doc](docs/quickstart.md)**

For more install options including local and remote K8s clusters, see the
**→ [Installation Docs](docs/installation.md)**

## Kubernetes Compatibility

Grove validates the following Kubernetes minor release lines in CI:

| Kubernetes | K3s image | CI coverage |
| :--- | :--- | :--- |
| `1.34` | `rancher/k3s:v1.34.11-k3s1` | Compatibility smoke suite |
| `1.35` | `rancher/k3s:v1.35.5-k3s1` | Regular E2E jobs |

The compatibility smoke suite exercises representative installation, scheduling, deletion, update, topology, and resource-sharing paths on the minimum supported version. Full behavioral coverage runs through the regular E2E jobs on Kubernetes 1.35. Scale, AutoMNNVL, startup-ordering, and upgrade tests remain on their dedicated CI targets.

## Motivation

Modern AI workloads need orchestration capabilities that Kubernetes doesn't provide out of the box:

- **Scaling for multi-node, multi-pod units** - Large model instances, training jobs, and hybrid pipelines may span multiple pods across multiple nodes. In these cases, the scaling unit is no longer an individual pod, but a group of pods that form one functional unit.
- **Hierarchical gang scheduling** - Distributed jobs require the right pods to be scheduled together; otherwise resources sit idle and the workload can deadlock. Grove supports gang semantics at multiple levels, from leader/worker training jobs to disaggregated inference pipelines with prefill, decode, routing, and other roles.
- **Startup ordering** - Even when components are scheduled together, they may need to start in a specific order. MPI workloads, parameter-server jobs, and leader/worker model instances often require workers to be ready before the coordinator launches the application.
- **Topology-aware placement** - AI workloads communicate heavily across components. Network-optimized placement, e.g. within NVLink domains, is crucial to reduce communication overhead and improve performance.
- **Network-aware GPU setup** - Multi-node GPU workloads often need more than placement; when enabled and opted into, Grove can automate MNNVL-related resource wiring for high-bandwidth GPU communication.

## How It Works

Grove introduces four simple concepts for expressing application workload intent:

| Concept                                                             | Description                                                                                                                                                                                              |
|---------------------------------------------------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| [PodClique](operator/api/core/v1beta1/podclique.go)                | A group of pods representing a specific role (e.g., leader, worker, frontend). Each clique has an independent configuration and supports custom scaling logic.                                           |
| [PodCliqueScalingGroup](operator/api/core/v1beta1/scalinggroup.go) | A set of PodCliques that scale and are scheduled together as a gang. Ideal for tightly coupled roles like training coordinator and workers, or prefill leader and worker.                                |
| [PodCliqueSet](operator/api/core/v1beta1/podcliqueset.go)          | The top-level Grove object that defines a workload composed of colocated components. Also supports autoscaling with topology-aware spread of PodCliqueSet replicas for availability.                     |
| [PodGang](scheduler/api/core/v1alpha1/podgang.go)                   | The scheduler API that defines a unit of gang-scheduling. A PodGang is a collection of groups of similar pods, where each pod group defines a minimum number of replicas guaranteed for gang-scheduling. |

Get started with a step-by-step hands-on Grove tutorial here
**→ [Core Concepts Overview](docs/user-guide/01_core-concepts/01_overview.md)**

Refer to all Grove APIs here
**→ [API Reference](docs/api-reference/operator-api.md)**

## Example Use Cases

- **Multi-Node, Disaggregated Inference for large models** ***(Dynamo, llm-d, SGLang, etc.)*** : [Visualization](docs/assets/multinode-disaggregated.excalidraw.png)
- **Distributed Training Jobs** ***(Megatron-LM, PyTorch Distributed, Kubeflow Trainer, etc.)***
- **RL and Hybrid Training/Serving Pipelines** ***(NeMo-RL, Ray, verl, etc.)***
- **Single-Node, Disaggregated Inference** : [Visualization](docs/assets/singlenode-disaggregated.excalidraw.png)
- **Agentic Pipeline of Models** : [Visualization](docs/assets/agentic-pipeline.excalidraw.png)
- **Standard Aggregated Single Node or Single GPU Inference** : [Visualization](docs/assets/singlenode-aggregated.excalidraw.png)

## Roadmap

Each item links to its Grove Enhancement Proposal (GREP) or tracking issue, which hold the current status.

### Shipped

- Hierarchical gang scheduling, multi-level horizontal autoscaling, startup ordering, rolling updates
- Topology-aware scheduling ([GREP-244](docs/proposals/244-topology-aware-scheduling/README.md), [guide](docs/user-guide/topology-aware-scheduling.md)), preferred topology packing ([GREP-0368](docs/proposals/0368-preferred-topology-constraint/README.md)), and multiple cluster topologies ([#369](https://github.com/ai-dynamo/grove/issues/369))
- Beta API: `grove.io/v1beta1` in v0.2.0-beta1 ([release notes](docs/release-notes/v0.2.0-beta1.md), [upgrade guide](docs/user-guide/upgrading-to-v1beta1-v0.2.0-beta1.md))
- Scheduler backend framework ([GREP-375](docs/proposals/375-scheduler-backend-framework/README.md)) with KAI ([GREP-525](docs/proposals/525-KAI-Scheduler-Backend/README.md), [guide](docs/user-guide/kai-scheduler.md)), Volcano ([GREP-376](docs/proposals/376-volcano-scheduler-backend/README.md)), and Kueue ([GREP-704](docs/proposals/704-kueue-tas-integration/README.md)) backends
- Hierarchical scheduling with the default scheduler ([GREP-531](docs/proposals/531-default-scheduler-hierarchical-scheduling/README.md))
- Automatic MNNVL ([GREP-417](docs/proposals/417-auto-mnnvl/README.md), [guide](docs/user-guide/auto-mnnvl.md))
- Hierarchical resource sharing ([GREP-390](docs/proposals/390-hierarchical-resource-sharing/README.md))
- `OnDelete` and coherent update strategies ([GREP-291](docs/proposals/291-ondelete-update/README.md), [GREP-393](docs/proposals/393-coherent-rolling-updates/README.md))
- Automated CRD upgrades ([GREP-436](docs/proposals/436-crd-upgrader/README.md))

### In Progress

- Split `minAvailable` into separate admission, update, and termination minimums, and make it mutable ([#836](https://github.com/ai-dynamo/grove/issues/836), [#889](https://github.com/ai-dynamo/grove/issues/889))
- PodCliqueSet replica `maxSurge` and `maxUnavailable` ([#890](https://github.com/ai-dynamo/grove/issues/890), [#888](https://github.com/ai-dynamo/grove/issues/888)), which build on the `minAvailable` split
- Hierarchical topology constraints ([#756](https://github.com/ai-dynamo/grove/issues/756))
- Terminal states, termination, and restart policies for training and RL workloads ([#397](https://github.com/ai-dynamo/grove/issues/397), [GREP-0877](https://github.com/ai-dynamo/grove/pull/878))
- Kueue integration hardening and user guide ([#911](https://github.com/ai-dynamo/grove/issues/911))
- Workload-aware scheduling ([#854](https://github.com/ai-dynamo/grove/issues/854))
- `kubectl-grove` CLI and agent skills ([GREP-373](https://github.com/ai-dynamo/grove/issues/373))
- Scale-to-zero component hibernation ([GREP-0677](https://github.com/ai-dynamo/grove/pull/686)) and steerable scale-in ([GREP-970](https://github.com/ai-dynamo/grove/pull/971))
- Observability: gated-pod reasons, workload metrics, dashboards ([#904](https://github.com/ai-dynamo/grove/issues/904))
- Larger-scale deployments ([#940](https://github.com/ai-dynamo/grove/issues/940))
- Version-pinned routing for llm-d ([GREP-0947](https://github.com/ai-dynamo/grove/pull/1001))

### Exploring

- Snapshot capture and restore ([GREP-1020](https://github.com/ai-dynamo/grove/issues/1020))
- External scheduler integration ([GREP-787](https://github.com/ai-dynamo/grove/pull/794))
- Rollout stabilization window ([#950](https://github.com/ai-dynamo/grove/issues/950))
- Third-party CRD support
- Framework integrations such as Ray, Kubeflow Trainer, and RL frameworks

Have a use case that isn't covered? Open a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) or start a [discussion](https://github.com/ai-dynamo/grove/discussions).

## Contributions

Please read the [contribution guide](CONTRIBUTING.md) before creating you first PR!

## Community, Discussion, and Support

Grove is an open-source project and we welcome community engagement!

Please feel free to start a [discussion thread](https://github.com/ai-dynamo/grove/discussions) if you want to discuss a topic of interest.

In case, you have run into any issue or would like a feature enhancement, please create a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) with the appropriate tag.

To directly reach out to the Grove user and developer community, please join the [#grove channel on CNCF Slack](https://slack.cncf.io/), or [Grove mailing list](https://groups.google.com/g/grove-k8s).
