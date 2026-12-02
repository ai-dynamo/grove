# Hack Scripts

This directory contains utility scripts for Grove operator development and testing.

## Directory Structure

```
hack/
├── infra-manager.py          # Primary CLI for cluster infrastructure management
├── config-cluster.py         # Declarative cluster configuration (fake GPU, MNNVL)
├── infra_manager/            # Python package with modular cluster management
│   ├── __init__.py
│   ├── cluster.py            # k3d cluster operations
│   ├── components.py         # Kai, Grove, Pyroscope installation
│   ├── config.py             # Configuration models
│   ├── constants.py          # Constants and dependency loading
│   ├── kwok.py               # KWOK simulated node management
│   ├── orchestrator.py       # Workflow orchestration
│   ├── utils.py              # Shared utilities
│   ├── dependencies.yaml     # Centralized dependency versions
│   └── pyroscope-values.yaml # Pyroscope Helm values
├── e2e-autoMNNVL/            # Auto-MNNVL E2E test runners
├── kind/                     # Kind cluster configuration
├── build-operator.sh         # Build operator image
├── build-initc.sh            # Build init container image
├── build-install-crds.sh     # Build grove-install-crds image
├── docker-build.sh           # Docker build helper
├── deploy.sh                 # Deploy operator
├── deploy-addons.sh          # Deploy addon components
├── prepare-charts.sh         # Prepare Helm charts (copy CRDs to charts/crds/)
├── kind-up.sh                # Create Kind cluster
└── kind-down.sh              # Delete Kind cluster
```

## Python Scripts

### infra-manager.py (Primary)

Unified CLI for Grove infrastructure management. Delegates to the `infra_manager` package.

**Installation:**

Python dependencies are declared in `operator/pyproject.toml` and locked in
`operator/uv.lock`. The Python version is pinned in `operator/.python-version`
(currently 3.12) — `uv` will download a managed interpreter automatically.

```bash
# Install uv (one-time setup, if not already installed)
curl -LsSf https://astral.sh/uv/install.sh | sh

# From operator/, create .venv and install the locked dependencies. uv reads
# .python-version and downloads the matching CPython if it isn't already cached.
cd operator
uv sync --locked
```

**Usage:**

The hack scripts use a `#!/usr/bin/env -S uv run` shebang, so direct invocation
auto-resolves the project venv. The first invocation will trigger `uv sync` if
the venv doesn't exist yet.

```bash
# Full e2e setup (default preset)
./hack/infra-manager.py setup

# View all options
./hack/infra-manager.py setup --help

# Skip specific components
./hack/infra-manager.py setup --set grove.enabled=false
./hack/infra-manager.py setup --set scheduler.kai.enabled=false --set cluster.prepull_images=false

# Scale test setup with KWOK simulated nodes
./hack/infra-manager.py setup --config scale.yaml --set kwok.nodes=1000
```

### scale-history.py

Stores a scale-test result in Grove's benchmark history format and copies the
static dashboard files into the history root.

```bash
# Local testing; writes history under /tmp/grove-scale-history by default.
./hack/scale-history.py local \
  --input e2e/tests/scale/ScaleTest_1000

# CI/history branch mode; fetches, commits, and pushes scale-test-history.
./hack/scale-history.py branch \
  --input "$RUNNER_TEMP/grove-scale" \
  --commit "$GITHUB_SHA" \
  --run-url "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
```

The history contains full `scale-test-results.json` files and one run record per
line in `index/runs.ndjson`. Profiling artifacts are not copied.

### scale-dashboard

Minimal static dashboard for validating local scale-test history. `scale-history.py`
copies these files into the history root automatically.

```bash
python3 -m http.server 8765 --directory /tmp/grove-scale-history
```

Open http://localhost:8765 to chart `index/runs.ndjson`.

### config-cluster.py

Declarative configuration for an existing E2E cluster. Supports fake GPU operator
and auto-MNNVL toggle.

```bash
./hack/config-cluster.py --fake-gpu=yes --auto-mnnvl=enabled
```

### Environment Variables

`infra-manager.py` accepts `E2E_` environment variables with `__` between nested
fields. For example, `E2E_CLUSTER__K3S_IMAGE` overrides `cluster.k3s_image`.
The defaults below apply to the [E2E preset](e2e.yaml).

**Cluster:**

- `E2E_CLUSTER__NAME` - Cluster name (default: `shared-e2e-test-cluster`)
- `E2E_CLUSTER__REGISTRY_PORT` - Registry port (default: `5001`)
- `E2E_CLUSTER__API_PORT` - Kubernetes API port (default: `6560`)
- `E2E_CLUSTER__LB_PORT` - Load balancer port mapping (default: `8090:80`)
- `E2E_CLUSTER__WORKER_NODES` - Number of k3d worker nodes (default: `0`)
- `E2E_CLUSTER__WORKER_MEMORY` - Memory per worker node (default: `150m`)
- `E2E_CLUSTER__K3S_IMAGE` - K3s container image (default: `rancher/k3s:v1.37.2-k3s1`)
- `E2E_CLUSTER__PREPULL_IMAGES` - Pre-pull images into the local registry (default: `true`)
- `E2E_CLUSTER__REGISTRY` - External registry; set `E2E_CLUSTER__PREPULL_IMAGES=false` to use it
- `E2E_CLUSTER__MAX_RETRIES` - Maximum cluster creation attempts (default: `3`)

**Components:**

- `E2E_SCHEDULER__KAI__VERSION` - Kai Scheduler version (default: from `dependencies.yaml`)
- `E2E_GROVE__LOCAL__SKAFFOLD_PROFILE` - Skaffold profile for Grove (default: `topology-test`)
- `E2E_GROVE__NAMESPACE` - Grove operator namespace (default: `grove-system`)

**KWOK and observability:**

- `E2E_KWOK__NODES` - Number of simulated nodes (default: `30`)
- `E2E_KWOK__BATCH_SIZE` - Batch size for KWOK node creation (default: `150`)
- `E2E_KWOK__NODE_CPU` - CPU capacity per KWOK node (default: `4`)
- `E2E_KWOK__NODE_MEMORY` - Memory capacity per KWOK node (default: `150Mi`)
- `E2E_KWOK__MAX_PODS` - Max pods per KWOK node (default: `110`)
- `E2E_PYROSCOPE__NAMESPACE` - Pyroscope namespace (default: `pyroscope`)

## Shell Scripts

Other scripts in this directory are bash scripts that handle building, deploying, and managing the Grove operator.
