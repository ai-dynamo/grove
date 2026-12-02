# Set Up a Development Environment

This guide takes you from a clean machine to a local cluster that runs Grove built from your own checkout. It takes about 30 minutes, most of it downloads.

To let a coding agent do the setup for you, use the [agent setup prompt](agent-setup-prompt.md) instead of the steps below.

## Prerequisites

| Tool | Notes |
| --- | --- |
| macOS or Linux | On Windows, use WSL2 |
| Git and a GitHub account | |
| [Go](https://go.dev/doc/install) | [operator/go.mod](../../operator/go.mod) declares the required version |
| [Docker](https://docs.docker.com/get-docker/), running | Docker Desktop, Colima or Rancher Desktop |
| [kubectl](https://kubernetes.io/docs/tasks/tools/) | |
| [Helm](https://helm.sh/docs/intro/install/) | |
| make, curl | |

On macOS with Homebrew:

```bash
brew install go kubectl helm
```

The `make` targets download everything else (kind, Skaffold, yq, linters) into `hack/tools/bin` in your checkout.

## Steps

### 1. Fork and clone

Fork [ai-dynamo/grove](https://github.com/ai-dynamo/grove), then clone your fork:

```bash
git clone https://github.com/<your-username>/grove.git
cd grove
git remote add upstream https://github.com/ai-dynamo/grove.git
```

### 2. Build and run the unit tests

```bash
make build
make test-unit
```

### 3. Create a local cluster and deploy Grove

All operator `make` targets run from the `operator/` directory.

```bash
cd operator
make kind-up
export KUBECONFIG=$(pwd)/hack/kind/kubeconfig
make deploy
```

`make kind-up` creates a [kind](https://kind.sigs.k8s.io/) cluster with a local image registry. `make deploy` builds the Grove images from your checkout and installs the CRDs and the operator.

### 4. Verify

```bash
kubectl get pods -l app.kubernetes.io/name=grove-operator
kubectl apply -f samples/simple/simple1.yaml
kubectl get pcs,pclq,pcsg,pg,pod -o wide
```

Your environment works when the operator pod is `Running` and the sample creates 9 pods. The [workload quickstart](../quickstart.md) explains what each resource in that output is.

## Clean up

```bash
kubectl delete -f samples/simple/simple1.yaml
make kind-down
```

## Troubleshooting

| Error | Fix |
| --- | --- |
| `No rule to make target 'deploy'` | Run the command from the `operator/` directory |
| `unable to connect to Kubernetes` | `KUBECONFIG` is not set. Repeat the `export` line in step 3 |
| `make kind-up` fails | Check that Docker is running |
| `make kind-up` fails because the cluster already exists | Run `make kind-down`, then `make kind-up` again |

See the [installation guide](../installation.md#troubleshooting) for more.

## Next steps

- Follow the [workload quickstart](../quickstart.md) to scale the sample and watch gang scheduling.
- Read [CONTRIBUTING.md](../../CONTRIBUTING.md) before you open a pull request. Commits must be signed off, and every pull request must reference an open issue.
- Run `make install-hooks` from the repository root to validate your changes before each commit and push.
- See the [e2e test guide](../../operator/e2e/README.md) to run the end-to-end tests locally.
