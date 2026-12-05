# Model deployment samples

The other samples in this directory use placeholder containers to teach the Grove API. The samples here serve real models with a real inference engine, as a plain `PodCliqueSet`. Copy one, point it at your storage, and apply it.

| Model | Engine | Layouts |
| --- | --- | --- |
| [Ergo](ergo/) (Amazon, 1.1T MoE) | SGLang | 1 node x 8 GPUs (B200/B300), 2 nodes x 4 GPUs (GB300/GB200, multi-node NVLink) |

For deployments with KV-aware routing, disaggregated prefill/decode and autoscaling, use [Dynamo](https://github.com/ai-dynamo/dynamo). Its `DynamoGraphDeployment` runs on Grove, and its [recipes](https://github.com/ai-dynamo/dynamo/tree/main/recipes) include tuned and benchmarked configurations for many models.
