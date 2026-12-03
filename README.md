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

Grove introduces four concepts:

| Concept                                                             | Description                                                                                                                                                                                              |
|---------------------------------------------------------------------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| [PodClique](operator/api/core/v1beta1/podclique.go)                | A group of pods representing a specific role (e.g., leader, worker, frontend). Each clique has an independent configuration and supports custom scaling logic.                                           |
| [PodCliqueScalingGroup](operator/api/core/v1beta1/scalinggroup.go) | A set of PodCliques that scale and are scheduled together as a gang. Ideal for tightly coupled roles like training coordinator and workers, or prefill leader and worker.                                |
| [PodCliqueSet](operator/api/core/v1beta1/podcliqueset.go)          | The top-level Grove object that defines a workload composed of colocated components. Also supports autoscaling with topology-aware spread of PodCliqueSet replicas for availability.                     |
| [PodGang](scheduler/api/core/v1alpha1/podgang.go)                   | The scheduler API that defines a unit of gang-scheduling. A PodGang is a collection of groups of similar pods, where each pod group defines a minimum number of replicas guaranteed for gang-scheduling. |

A PodCliqueSet for a disaggregated serving system might look like this. It has a frontend and a prefill stage with two replicas. Each prefill replica is one leader and four workers that are scheduled together, and the workers start before the leader:

```yaml
apiVersion: grove.io/v1beta1
kind: PodCliqueSet
metadata:
  name: disagg-serving
spec:
  replicas: 1
  template:
    cliqueStartupType: CliqueStartupTypeExplicit
    cliques:
      - name: frontend
        spec:
          roleName: frontend
          replicas: 2
          podSpec:
            containers: [{name: frontend, image: my-frontend:latest}]
      - name: prefill-worker
        spec:
          roleName: worker
          replicas: 4
          podSpec:
            containers: [{name: worker, image: my-engine:latest}]
      - name: prefill-leader
        spec:
          roleName: leader
          replicas: 1
          startsAfter: [prefill-worker]
          podSpec:
            containers: [{name: leader, image: my-engine:latest}]
    podCliqueScalingGroups:
      - name: prefill
        cliqueNames: [prefill-leader, prefill-worker]
        replicas: 2
```

Grove turns this into `PodGang` resources that tell the configured scheduler which pods must be placed together.

**→ [Core Concepts tutorial](docs/user-guide/01_core-concepts/01_overview.md)** · **→ [API Reference](docs/api-reference/operator-api.md)** · **→ [More samples](operator/samples)**

## Example Use Cases

- **Multi-node, disaggregated inference for large models** ***(Dynamo, llm-d, SGLang, etc.)***: [Visualization](docs/assets/multinode-disaggregated.excalidraw.png)
- **Distributed training jobs** ***(Megatron-LM, PyTorch Distributed, Kubeflow Trainer, etc.)***
- **RL and hybrid training/serving pipelines** ***(verl, Ray, etc.)***
- **Single-node, disaggregated inference**: [Visualization](docs/assets/singlenode-disaggregated.excalidraw.png)
- **Agentic pipelines of models**: [Visualization](docs/assets/agentic-pipeline.excalidraw.png)
- **Aggregated single-node or single-GPU inference**: [Visualization](docs/assets/singlenode-aggregated.excalidraw.png)

## Roadmap

Each item links to its Grove Enhancement Proposal (GREP) or tracking issue, which hold the current status.

### Shipped

- Hierarchical gang scheduling, multi-level horizontal autoscaling, startup ordering, rolling updates
- Topology-aware scheduling ([GREP-244](docs/proposals/244-topology-aware-scheduling/README.md), [guide](docs/user-guide/topology-aware-scheduling.md)), preferred topology packing ([GREP-0368](docs/proposals/0368-preferred-topology-constraint/README.md)), and multiple cluster topologies ([#369](https://github.com/ai-dynamo/grove/issues/369))
- Beta API: `grove.io/v1beta1` in v0.2.0-beta1 ([release notes](docs/release-notes/v0.2.0-beta1.md), [upgrade guide](docs/user-guide/upgrading-to-v1beta1-v0.2.0-beta1.md))
- Scheduler backend framework ([GREP-375](docs/proposals/375-scheduler-backend-framework/README.md)) with KAI ([GREP-525](docs/proposals/525-KAI-Scheduler-Backend/README.md), [guide](docs/user-guide/kai-scheduler.md)), Volcano ([GREP-376](docs/proposals/376-volcano-scheduler-backend/README.md)), and Kueue ([GREP-704](docs/proposals/704-kueue-tas-integration/README.md)) backends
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
- Gang scheduling with the default Kubernetes scheduler through workload-aware scheduling ([GREP-531](docs/proposals/531-default-scheduler-hierarchical-scheduling/README.md), [#854](https://github.com/ai-dynamo/grove/issues/854))
- `kubectl-grove` CLI and agent skills ([GREP-373](https://github.com/ai-dynamo/grove/issues/373))
- Scale-to-zero component hibernation ([GREP-0677](https://github.com/ai-dynamo/grove/pull/686)) and steerable scale-in ([GREP-970](https://github.com/ai-dynamo/grove/pull/971))
- Observability: gated-pod reasons, workload metrics, dashboards ([#904](https://github.com/ai-dynamo/grove/issues/904))
- Larger-scale deployments ([#940](https://github.com/ai-dynamo/grove/issues/940))
- Version-pinned routing for llm-d ([GREP-0947](https://github.com/ai-dynamo/grove/pull/1001))

### Exploring

- Snapshot capture and restore ([GREP-1020](https://github.com/ai-dynamo/grove/issues/1020))
- Koordinator scheduler backend ([GREP-537](https://github.com/ai-dynamo/grove/pull/562))
- External scheduler integration ([GREP-787](https://github.com/ai-dynamo/grove/pull/794))
- Rollout stabilization window ([#950](https://github.com/ai-dynamo/grove/issues/950))
- Third-party CRD support
- Framework integrations such as Ray, Kubeflow Trainer, and RL frameworks

Have a use case that isn't covered? Open a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) or start a [discussion](https://github.com/ai-dynamo/grove/discussions).

## Contributions

Please read the [contribution guide](CONTRIBUTING.md) before opening your first PR.

## Community, Discussion, and Support

Grove is an open-source project and we welcome community engagement!

Please feel free to start a [discussion thread](https://github.com/ai-dynamo/grove/discussions) if you want to discuss a topic of interest.

If you run into an issue or would like a feature enhancement, please create a [GitHub Issue](https://github.com/ai-dynamo/grove/issues) with the appropriate tag.

To directly reach out to the Grove user and developer community, please join the [#grove channel on CNCF Slack](https://slack.cncf.io/), or [Grove mailing list](https://groups.google.com/g/grove-k8s).
