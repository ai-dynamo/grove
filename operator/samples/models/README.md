# Model deployment samples

These samples serve real models with a plain Grove `PodCliqueSet`, without Dynamo or any other operator. The other Grove samples use placeholder containers.

| Model | Engine | Layouts | Tested on |
| --- | --- | --- | --- |
| [Qwen3-235B-A22B](qwen3-235b/) (Qwen, 235B MoE, FP8) | SGLang | 1 node x 8 GPUs | B200 |
| [Ergo](ergo/) (Amazon, 1.1T MoE, MXFP4) | SGLang | 1 node x 8 GPUs (B200/B300); 2 nodes x 4 GPUs with multi-node NVLink (GB300/GB200) | GB300, 2 nodes |

## How the samples are built

Every model folder has the same parts:

- **`model-cache.yaml`**: a `ReadWriteMany` PVC and a Job that downloads the weights into it once. Every engine pod mounts the volume read-only, so pods start without downloading.
- **One manifest per layout**: a `PodCliqueSet` and a normal `Service`.
  - **One node:** the engine is a single standalone clique with one pod.
  - **Several nodes:** the engine is a `PodCliqueScalingGroup` of a leader clique and a worker clique. Grove schedules the pods as one gang and injects the environment variables that each rank needs to find the leader. See [Ergo](ergo/README.md#how-the-multi-node-sample-works).
  - Raise `spec.replicas` for more independent engines behind the same Service.
- **`README.md`**: prerequisites, deploy and test commands, what was tested, and troubleshooting.

Grove creates a headless Service per replica for pod discovery. The samples add a normal Service that selects the pods serving the API (label `role: engine`, or `role: leader` for multi-node engines). Grove sets `app.kubernetes.io/name` on pods itself, so the samples select on their own labels.

## Add a model

Copy the folder of the closest sample, then change the model path, the engine flags and the GPU count. Keep the startup probe generous (large models take tens of minutes to load) and set `timeoutSeconds` on the probes. In the README, say which hardware and versions you tested on, and list only troubleshooting specific to that model; common problems go in [Troubleshooting](#troubleshooting) below.

For deployments with KV-aware routing, disaggregated prefill/decode and autoscaling, use [Dynamo](https://github.com/ai-dynamo/dynamo). Its `DynamoGraphDeployment` runs on Grove, and its [recipes](https://github.com/ai-dynamo/dynamo/tree/main/recipes) include tuned and benchmarked configurations for many models.

## Troubleshooting

These problems apply to every sample. Each model README lists the ones specific to that model.

- **Pods stay Pending.** No node (or set of nodes, for multi-node engines) has enough free GPUs. Check the scheduler name, and if your GPU nodes are tainted, add a toleration to `podSpec`.
- **Pods are Running but never Ready, and the Service refuses connections.** SGLang's `/health` runs a one-token generation that can take about a second. Keep `timeoutSeconds: 10` on the probes; with the 1 s default, the probe fails and the Service has no endpoint. If that is not it, check the engine log.
- **OOMKilled at startup.** Each pod reads hundreds of GB of weights through the page cache. The samples request a large amount of memory and set no memory limit on purpose; if you add a limit, keep it well above the request.
- **The engine fails with "couldn't connect to huggingface.co".** `--model-path` must point at a directory that holds `config.json` and the weights. If your cache uses the Hugging Face hub layout (`models--<org>--<model>/snapshots/<revision>`), point at the snapshot directory, and mount the whole cache: snapshot files are symlinks into `blobs/`.
