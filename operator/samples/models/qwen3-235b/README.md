# Deploy Qwen3-235B-A22B with Grove

[Qwen3-235B-A22B-FP8](https://huggingface.co/Qwen/Qwen3-235B-A22B-FP8) is a 235B-parameter mixture-of-experts model (22B active) with FP8 weights. This sample serves it with [SGLang](https://docs.sglang.io/) as a plain Grove `PodCliqueSet` on one 8-GPU node. It does not need Dynamo or any other operator.

| File | What it deploys | GPUs |
| --- | --- | --- |
| [`model-cache.yaml`](model-cache.yaml) | A PVC and a Job that download `Qwen/Qwen3-235B-A22B-FP8` (~239 GB) | none |
| [`qwen3-235b-sglang-single-node.yaml`](qwen3-235b-sglang-single-node.yaml) | One TP8/EP8 engine on one node | 8x B200 |

Tested end to end on 8x B200 (Grove v0.2.0-beta1, `lmsysorg/sglang:v1.0.0`, December 2026): `model-cache.yaml` filled an empty RWX volume in about 3 minutes (a rerun skips the finished download), and the serving manifest then read from it. The engine answered chat, reasoning-off and tool-call requests through the Service at about 139 tokens/s for one stream.

## Prerequisites

- Kubernetes with the NVIDIA GPU Operator (or device plugin).
- Grove v0.2.0-beta1 or later (`grove.io/v1beta1`). See the [installation guide](../../../../docs/installation.md).
- A storage class with `ReadWriteMany` access (the PVC asks for 400Gi).
- A namespace that allows the `IPC_LOCK` and `SYS_RESOURCE` capabilities. The Pod Security `baseline` and `restricted` levels reject them.

## Deploy

```bash
# 1. Download the weights (once). Set storageClassName in the file first.
kubectl apply -f model-cache.yaml
kubectl wait --for=condition=complete job/qwen3-235b-model-download --timeout=3h

# 2. Start the engine. It is Ready 5 to 10 minutes after the image is pulled.
kubectl apply -f qwen3-235b-sglang-single-node.yaml
kubectl get pods -l app.kubernetes.io/part-of=qwen3-235b -w
```

Send a request. Run the port-forward in one terminal and `curl` in another:

```bash
kubectl port-forward svc/qwen3-235b 30000:30000

curl http://localhost:30000/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model": "qwen3-235b", "messages": [{"role": "user", "content": "What is Daft Punk?"}], "max_tokens": 1024}'
```

Qwen3 reasons by default. The answer is in `content` and the reasoning in `reasoning_content`. To turn reasoning off for one request, add `"chat_template_kwargs": {"enable_thinking": false}`.

## Adapt the sample

**More capacity.** Raise `spec.replicas`. Each replica is another independent 8-GPU engine, and the Service balances across all of them.

**Other GPUs.** The FP8 weights need about 30 GB per GPU at TP8, so the same layout should fit 8x H100, H200 or B300. Only B200 was tested.

**Multi-node engines.** See the [Ergo multi-node sample](../ergo/README.md#how-the-multi-node-sample-works) for how to split one engine across nodes with a PodCliqueScalingGroup.

## Troubleshooting

- **Pods stay Pending.** No node has 8 free GPUs. If your GPU nodes are tainted, add a toleration to `podSpec`.
- **Startup stops after the all-reduce workspace is set up, with idle GPUs.** Keep `--disable-custom-all-reduce`. Without it, startup hung on the B200 test cluster with both `lmsysorg/sglang:v1.0.0` and the Ergo image.
- **Pods are Running but never Ready.** Check the engine log. Keep `timeoutSeconds: 10` on the probes; SGLang's `/health` runs a short generation.
- **The engine fails with "couldn't connect to huggingface.co".** `--model-path` must point at a directory that holds `config.json` and the weights. If your cache uses the Hugging Face hub layout (`models--Qwen--Qwen3-235B-A22B-FP8/snapshots/<revision>`), point at the snapshot directory.
