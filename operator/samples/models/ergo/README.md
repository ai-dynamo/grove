# Deploy Ergo with Grove

[Ergo](https://huggingface.co/Amazon-FMR/Ergo) is a 1.1T-parameter mixture-of-experts model from Amazon. These samples serve it with [SGLang](https://docs.sglang.io/cookbook/autoregressive/Amazon/Ergo) as a plain Grove `PodCliqueSet`. They do not need Dynamo or any other operator. The single-node sample needs only a storage class; the multi-node sample also needs a gang scheduler and multi-node NVLink set up (see [Prerequisites](#prerequisites)).

| File | What it deploys | GPUs |
| --- | --- | --- |
| [`model-cache.yaml`](model-cache.yaml) | A PVC and a Job that download `Amazon-FMR/Ergo` (MXFP4, ~626 GB) and the `Amazon-FMR/Ergo-dspark` draft model | none |
| [`ergo-sglang-single-node.yaml`](ergo-sglang-single-node.yaml) | One TP8/EP8 engine on one node | 8x B200 or B300 |
| [`ergo-sglang-multi-node.yaml`](ergo-sglang-multi-node.yaml) | One TP8/EP8 engine across 2 nodes (leader + worker), with multi-node NVLink | 2 x 4 GB300 or GB200 |

Both serving manifests use the MXFP4 checkpoint, an FP8 KV cache, and DSpark speculative decoding. Their engine flags follow the SGLang Ergo cookbook. The FP8 KV cache with a BF16 draft KV cache follows the Dynamo recipe measured on B200 and GB300. Treat them as a working starting point, not as a tuned benchmark configuration.

Tested: the multi-node sample's engine command ran on 2 GB300 nodes (Grove v0.2.0-beta1, December 2026) and answered chat, reasoning-off and tool-call requests through the Service at about 325 tokens/s for one warm stream. That cluster had auto-MNNVL off, so the run used the [manual ComputeDomain](#without-auto-mnnvl), [KAI](#gang-scheduling-with-kai), and weights already in a shared cache. Not yet run on hardware: the multi-node manifest as shipped (with auto-MNNVL), the single-node sample, and the `model-cache.yaml` download Job.

## Prerequisites

- Kubernetes with the NVIDIA GPU Operator (or device plugin).
- Grove v0.2.0-beta1 or later (`grove.io/v1beta1`). See the [installation guide](../../../../docs/installation.md).
- A storage class with `ReadWriteMany` access (the PVC asks for 1000Gi). Every engine pod mounts the same volume.
- A namespace that allows the `IPC_LOCK` and `SYS_RESOURCE` capabilities. The Pod Security `baseline` and `restricted` levels reject them.
- For the multi-node sample only:
  - GB300 or GB200 NVL72 nodes, with both pods of an engine in one NVLink domain.
  - The NVIDIA DRA driver (ComputeDomain CRD), and either Grove auto-MNNVL enabled (`--set config.network.autoMNNVLEnabled=true`, see [Auto MNNVL](../../../../docs/user-guide/auto-mnnvl.md)) or a ComputeDomain that you create yourself (see [Without auto-MNNVL](#without-auto-mnnvl)).
- For the multi-node sample, a gang scheduler. With Grove's default `default-scheduler`, pods are placed one at a time, so a half-placed engine can hold GPUs. See [Gang scheduling with KAI](#gang-scheduling-with-kai).

## Deploy

```bash
# 1. Download the weights (once). Set storageClassName in the file first.
kubectl apply -f model-cache.yaml
kubectl wait --for=condition=complete job/ergo-model-download --timeout=6h

# 2a. Single node: 8x B200/B300
kubectl apply -f ergo-sglang-single-node.yaml

# 2b. Or multi-node: 2 x 4 GB300/GB200
kubectl apply -f ergo-sglang-multi-node.yaml

# 3. Watch the gang come up. Expect about 15 minutes after the image is
#    pulled (measured on GB300).
kubectl get pcs ergo-multi-node
kubectl get pods -l app.kubernetes.io/part-of=ergo-multi-node -w
```

Send a request (`ergo-single-node` or `ergo-multi-node`). Run the port-forward in one terminal and `curl` in another:

```bash
kubectl port-forward svc/ergo-multi-node 30000:30000

curl http://localhost:30000/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model": "ergo", "messages": [{"role": "user", "content": "Reply with exactly: READY"}], "max_tokens": 512}'
```

Ergo reasons by default. The answer is in `content` and the reasoning in `reasoning_content`. To turn reasoning off for one request, add `"chat_template_kwargs": {"thinking": false}`.

## How the multi-node sample works

SGLang runs one engine across nodes as ranks that meet at a rendezvous address. Rank 0 serves the API. Grove gives each pod what it needs to find its place, so the leader and the worker run the same command:

| SGLang flag | Value | Source |
| --- | --- | --- |
| `--node-rank` | `0` for the leader, `1` for the worker | `GROVE_PCSG_POD_INDEX` (index across `cliqueNames`, leader first) |
| `--nnodes` | `2` | `GROVE_PCSG_TEMPLATE_NUM_PODS` |
| `--dist-init-addr` | `ergo-multi-node-0-engine-0-leader-0.<headless service>:20000` | `GROVE_PCSG_NAME`, `GROVE_PCSG_INDEX`, `GROVE_HEADLESS_SERVICE` |

See [Environment variables for pod discovery](../../../../docs/user-guide/03_environment-variables-for-pod-discovery/01_overview.md) for all injected variables.

Grove adds the rest:

- **Gang scheduling.** The `engine` PodCliqueScalingGroup makes leader + worker one PodGang. With a gang scheduler such as KAI, both pods are placed together or not at all, so a half-placed engine never holds 4 GPUs it cannot use.
- **Multi-node NVLink.** The `grove.io/mnnvl-group` annotation makes Grove create one ComputeDomain per PodCliqueSet replica for this group and attach every GPU pod in it. You do not write `ComputeDomain` or `resourceClaims` objects. A ComputeDomain does not choose nodes for you: see [Keep an engine in one NVLink domain](#keep-an-engine-in-one-nvlink-domain).
- **Startup order.** Not needed here. The worker waits for the rendezvous on its own. Do not make the worker start after the leader (`CliqueStartupTypeExplicit`): the leader is not Ready until the worker joins, so the two would deadlock.
- **Serving.** Grove creates only a headless Service for discovery. The sample adds a normal Service that selects `role: leader` pods, because worker ranks answer `/health` but do not serve the API.

## Adapt the samples

**More capacity.** Raise `spec.replicas`. Each PodCliqueSet replica is another independent engine, and the Service balances across all of them. With auto-MNNVL, each replica gets its own ComputeDomain; with a [manual ComputeDomain](#without-auto-mnnvl), all replicas share one.

**Larger engines.** For layouts such as TP16 with attention data parallelism over 4 GB300 nodes, set the `worker` clique to `replicas: 3` and `minAvailable: 3`, and use the matching flags from the [SGLang Ergo cookbook](https://docs.sglang.io/cookbook/autoregressive/Amazon/Ergo) in both cliques. `minAvailable` defaults to 1, so without it the gang can be admitted with only some ranks placed, and those pods hold GPUs while SGLang waits for the rest. `--nnodes` follows the template. Do not `kubectl scale` the worker clique of a running engine: every rank reads `--nnodes` once at start, and all ranks must agree on it.

**Tuned settings.** For measured settings (HiCache, DeepEP v2, KV-aware routing, disaggregated prefill/decode), see the [Dynamo Ergo recipes](https://github.com/ai-dynamo/dynamo/tree/main/recipes/ergo). They run on Grove through Dynamo's `DynamoGraphDeployment`.

## Gang scheduling with KAI

Install [KAI Scheduler](https://github.com/NVIDIA/KAI-Scheduler). The Grove Helm chart enables its `kai-scheduler` profile by default. Then set the scheduler in both cliques' `podSpec` and a KAI queue on the PodCliqueSet. Grove rejects a KAI PodCliqueSet without a queue:

```yaml
metadata:
  name: ergo-multi-node
  labels:
    kai.scheduler/queue: <your-queue>   # an existing KAI queue
...
        podSpec:
          schedulerName: kai-scheduler
          tolerations:                   # if your GPU nodes are tainted
          - {key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}
```

## Keep an engine in one NVLink domain

Both pods of an engine must be in one NVLink domain (one `nvidia.com/gpu.clique` value). A ComputeDomain does not enforce this. If your cluster has more than one NVLink domain, pick one of these when you create the PodCliqueSet; Grove rejects topology changes afterwards.

- **Pin to one domain.** Add `nodeSelector: {nvidia.com/gpu.clique: <clique-id>}` to both cliques' `podSpec`.
- **Let the scheduler pack.** Enable topology-aware scheduling in Grove (`config.topologyAwareScheduling.enabled=true`), use a topology-aware backend such as KAI, create the binding below, and uncomment `topologyConstraint` in the manifest. See [Topology-aware scheduling](../../../../docs/user-guide/topology-aware-scheduling.md).

```yaml
apiVersion: grove.io/v1beta1
kind: ClusterTopologyBinding
metadata:
  name: gb300-nvl
spec:
  levels:
  - domain: zone
    key: topology.kubernetes.io/zone
  - domain: nvl-domain
    key: nvidia.com/gpu.clique
  - domain: host
    key: kubernetes.io/hostname
```

## Without auto-MNNVL

If Grove runs with auto-MNNVL off, remove the `grove.io/mnnvl-group` annotation, create a ComputeDomain, and attach its channel to both cliques. Add to each clique's `podSpec`:

```yaml
resourceClaims:
- name: compute-domain-channel
  resourceClaimTemplateName: ergo-compute-domain-channel
```

and to the `sglang` container's `resources`:

```yaml
claims:
- name: compute-domain-channel
```

Then apply the ComputeDomain with the PodCliqueSet:

```yaml
apiVersion: resource.nvidia.com/v1beta1
kind: ComputeDomain
metadata:
  name: ergo-compute-domain
spec:
  numNodes: 0
  channel:
    resourceClaimTemplate:
      name: ergo-compute-domain-channel
```

Every replica of the PodCliqueSet uses the same claim template, so all engines of this PodCliqueSet share this one ComputeDomain and must fit in one NVLink domain. For engines in separate NVLink domains, deploy one PodCliqueSet per ComputeDomain (unique names and claim templates), or enable auto-MNNVL, which creates a ComputeDomain per replica. The `grove.io/mnnvl-group` annotation is immutable, so switching modes means recreating the PodCliqueSet. The tested GB300 run used this setup.

## Troubleshooting

- **Pods stay Pending.** No set of nodes can hold the whole engine. Check free GPUs, the scheduler name, and for multi-node the ComputeDomain: `kubectl get computedomains`.
- **The PodCliqueSet is rejected with "MNNVL is not enabled".** Enable auto-MNNVL in Grove, or follow [Without auto-MNNVL](#without-auto-mnnvl).
- **Pods are Running but never Ready, and the Service refuses connections.** SGLang's `/health` runs a one-token generation that takes about 1 s. Keep `timeoutSeconds: 10` on the probes; with the 1 s default, the probe fails and the Service has no endpoint.
- **The worker logs connection errors to the leader.** This is expected for a short time while the leader starts. If it continues, check that both pods use the same `--nnodes` and that the headless Service name resolves from the worker.
- **OOMKilled at startup.** Each pod reads hundreds of GB of weights through the page cache. The samples request 512Gi and set no memory limit on purpose; if you add a limit, keep it well above the request.
- **Low speculative acceptance (~1.1 tokens per step).** Keep `--speculative-draft-kv-cache-dtype bf16` when the target KV cache is FP8.
