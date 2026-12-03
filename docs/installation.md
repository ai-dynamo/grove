# Installation

## Kubernetes compatibility

Grove validates the following Kubernetes minor release lines in CI. The minimum tested version is 1.34.

| Kubernetes | K3s image | CI coverage |
| :--- | :--- | :--- |
| `1.34` | `rancher/k3s:v1.34.11-k3s1` | Compatibility smoke suite |
| `1.35` | `rancher/k3s:v1.35.5-k3s1` | Regular E2E jobs |

The compatibility smoke suite exercises representative installation, scheduling, deletion, update, topology, and resource-sharing paths on the minimum supported version. Full behavioral coverage runs through the regular E2E jobs on Kubernetes 1.35. Scale, AutoMNNVL, startup-ordering, and upgrade tests remain on their dedicated CI targets.

To install Grove, you can choose one of the following options:
- Install Grove from the published Helm charts under the [GitHub packages section](https://github.com/orgs/ai-dynamo/packages?repo_name=grove).
- Build from source and install Grove using the `make` targets we provide as a part of the repository.

## Install Grove from published packages

You can directly install Grove in your cluster using the published [`grove-charts`](https://github.com/ai-dynamo/grove/pkgs/container/grove%2Fgrove-charts) Helm packages.
Locate the [release tag](https://github.com/ai-dynamo/grove/releases) to install.
Set the `KUBECONFIG` in your shell session, and run the following:

```bash
helm upgrade -i grove oci://ghcr.io/ai-dynamo/grove/grove-charts --version <version>
```

## Build and install Grove from source (*for developers*)

You can build and deploy Grove to your local kind cluster or remote cluster using the provided `make` targets in the repository.
All grove operator `make` targets are located in [Operator Makefile](../operator/Makefile).

### Local Kind cluster set-up

In case you wish to develop Grove using a local [kind](https://kind.sigs.k8s.io/) cluster or are following along with our tutorials on your local machine, please do the following:

- **Navigate to the operator directory:**

  ```bash
  cd operator
  ```

- **Set up a KIND cluster with local docker registry:**

  ```bash
  make kind-up
  ```

- **Optional**: To create a KIND cluster with fake nodes for testing at scale, specify the number of fake nodes:

  ```bash
  # Create a cluster with 20 fake nodes
  make kind-up FAKE_NODES=20
  ```

  This will automatically install [KWOK](https://kwok.sigs.k8s.io/) (Kubernetes WithOut Kubelet) and create the specified number of fake nodes. These fake nodes are tainted with `fake-node=true:NoSchedule`, so you'll need to add the following toleration to your pod specs to schedule on them:

  ```yaml
  tolerations:
  - key: fake-node
    operator: Exists
    effect: NoSchedule
  ```

- Specify the `KUBECONFIG` environment variable in your shell session to the path printed out at the end of the previous step:

  ```bash
  # You would see something like `export KUBECONFIG=/path-to-your-grove-clone/grove/operator/hack/kind/kubeconfig` printed.
  # If you are already in `/path-to-your-grove-clone/grove/operator`, then you can simply:
  export KUBECONFIG=./hack/kind/kubeconfig
  ```

### Remote cluster set-up

If you wish to use your own Kubernetes cluster instead of the local KIND cluster, follow these steps:

- **Set the KUBECONFIG environment variable** to point to your Kubernetes cluster configuration:

  ```bash
  # Set KUBECONFIG to use your Kubernetes cluster kubeconfig
  export KUBECONFIG=/path/to/your/kubernetes/kubeconfig
  ```

- **Set the CONTAINER_REGISTRY environment variable** to specify your container registry:

  ```bash
  # Set a container registry to push your images to
  export CONTAINER_REGISTRY=your-container-registry
  ```

### Installation using make targets

> **Important:** All commands in this section must be run from the `operator/` directory.

```bash
# Navigate to the operator directory (if not already there)
cd operator

# Optional: Deploy to a custom namespace
export NAMESPACE=custom-ns

# Deploy Grove operator and all resources
make deploy
```

This make target installs all relevant CRDs, builds `grove-operator`, `grove-initc`, and deploys the operator to the cluster.
You can configure the Grove operator by modifying the [values.yaml](../operator/charts/values.yaml).

This make target leverages Grove [Helm](https://helm.sh/) charts and [Skaffold](https://skaffold.dev/) to install the following resources to the cluster:

- [CRDs](../operator/charts):
  - Grove operator CRDs - `podcliquesets.grove.io`, `podcliques.grove.io`, `podcliquescalinggroups.grove.io`,
    `clustertopologybindings.grove.io`, and `podgangmaps.grove.io`.
  - Grove scheduler CRD - `podgangs.scheduler.grove.io`.
- All Grove operator resources defined as a part of [Grove Helm chart templates](../operator/charts/templates).

## Certificate Management

By default, Grove automatically generates and manages TLS certificates for its webhook server. For production environments, you may want to use certificates from your organization's PKI or a certificate manager like cert-manager.

See the [Certificate Management Guide](user-guide/certificate-management.md) for detailed configuration options.

## Auto MNNVL (Multi-Node NVLink)

On clusters with NVIDIA MNNVL support, you can enable automatic Multi-Node NVLink for GPU workloads by setting `config.network.autoMNNVLEnabled: true` in the operator configuration (e.g. via Helm `--set config.network.autoMNNVLEnabled=true`). See the [Auto MNNVL user guide](user-guide/auto-mnnvl.md) for prerequisites, enabling the feature, and usage.

## Verify Installation

Follow the instructions in the [quickstart guide](quickstart.md) to deploy a PodCliqueSet and validate your installation.

## Upgrade Notes

### v0.2.0-beta1: grove.io/v1beta1

v0.2.0-beta1 stores Grove objects as `grove.io/v1beta1` and deprecates `grove.io/v1alpha1`. Existing objects move
to `v1beta1` the next time they are written. See [Upgrading to v0.2.0-beta1](user-guide/upgrading-to-v1beta1-v0.2.0-beta1.md)
for the upgrade, its verification, and the downgrade procedure.

### ClusterTopology renamed to ClusterTopologyBinding

Grove does not provide automatic migration for existing `ClusterTopology`
resources.

If `ClusterTopology` resources already exist in the cluster:

1. Re-create them manually as `ClusterTopologyBinding` resources.
2. Delete the old `ClusterTopology` instances.
3. Delete the old `ClusterTopology` CRD.

Example:

```bash
# 1. Verify any old ClusterTopology instances that still exist
kubectl get clustertopologies.grove.io

# 2. Re-create any ClusterTopology resources you want to keep as
#    ClusterTopologyBinding resources

# 3. Delete the old ClusterTopology instances
kubectl delete clustertopologies.grove.io --all

# 4. Delete the old ClusterTopology CRD
kubectl delete crd clustertopologies.grove.io
```

This is expected to be a low-impact change because Grove has not yet had a
release containing the update that allowed administrators to create
`ClusterTopology` resources freely.

## Advanced: `helm template` and GitOps

`helm template` does not render the chart's `crds/` directory unless
`--include-crds` is passed. Use that flag for a fresh install. The CRD installer
init container always configures the PodCliqueSet conversion webhook. Set
`crdInstaller.upgradeCRDs=true` to also upgrade existing CRDs from the operator bundle.

In the same workflows you should also set `webhookServerSecret.enabled=false`:
the chart otherwise renders an empty `grove-webhook-server-cert` Secret that
overwrites the auto-generated TLS material on every re-apply or GitOps sync,
breaking the webhook. With it disabled, the operator creates and manages the
Secret itself.

> **Note:** Reapplying the generated PodCliqueSet CRD after the operator Pod starts can restore the generated
> conversion webhook address. Restart the operator Pod after such a sync so that the CRD installer configures
> the address for the release namespace and `service.name`.

```bash
helm template grove oci://ghcr.io/ai-dynamo/grove/grove-charts \
  --version <version> \
  --include-crds \
  --set crdInstaller.upgradeCRDs=true \
  --set webhookServerSecret.enabled=false \
  | kubectl apply -f -
```

See [GREP-436](proposals/436-crd-upgrader/README.md) for the CRD design details.

## Troubleshooting

### Deployment Issues

#### `make deploy` fails with "No rule to make target 'deploy'"

**Cause:** You're running the command from the wrong directory.

**Solution:** Ensure you're in the `operator/` directory:
```bash
cd operator
make deploy
```

#### `make deploy` fails with "unable to connect to Kubernetes"

**Cause:** The `KUBECONFIG` environment variable is not set correctly.

**Solution:** Export the kubeconfig for your kind cluster:
```bash
kind get kubeconfig --name grove-test-cluster > hack/kind/kubeconfig
export KUBECONFIG=$(pwd)/hack/kind/kubeconfig
make deploy
```

#### Grove operator pod is in `CrashLoopBackOff`

**Cause:** Check the operator logs for specific errors.

**Solution:**
```bash
kubectl logs -l app.kubernetes.io/name=grove-operator
```

#### `kubectl edit cm grove-operator-cm-*` fails with `field is immutable`

**Cause:** The operator ConfigMap is rendered with `immutable: true` by design and cannot be edited in place.

**Solution:** Change configuration via `helm upgrade`; a new ConfigMap is created and the operator rolls automatically.

```bash
helm upgrade grove oci://ghcr.io/ai-dynamo/grove/grove-charts \
  --version <version> \
  --set config.network.autoMNNVLEnabled=false
```

### Runtime Issues

#### Pods stuck in `Pending` state

**Cause:** Gang scheduling requirements might not be met, or there aren't enough resources.

**Solution:**
1. Check PodGang status:
   ```bash
   kubectl get pg -o yaml
   ```
2. Check if MinAvailable requirements can be satisfied by your cluster resources
3. Check node resources:
   ```bash
   kubectl describe nodes
   ```

#### `kubectl scale` command fails with "not found"

**Cause:** The resource name might be incorrect.

**Solution:** List the actual resource names first:
```bash
# For PodCliqueScalingGroups
kubectl get pcsg

# For PodCliqueSets
kubectl get pcs
```

Then use the exact name from the output.

#### PodCliqueScalingGroup not auto-scaling

**Cause:** HPA might not be created or metrics-server might be missing.

**Solution:**
1. Verify HPA exists:
   ```bash
   kubectl get hpa
   ```
2. Check if metrics-server is running (required for HPA):
   ```bash
   kubectl get deployment metrics-server -n kube-system
   ```
3. For kind clusters, you may need to install metrics-server separately (*choose one of following methods*):
  * Use `operator/Makefile` target
  ```bash
  make deploy-addons
  ```
  * Manual setup
  ```bash
  kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml
  ```

### Getting Help

If you encounter issues not covered here:
1. Check the [GitHub Issues](https://github.com/NVIDIA/grove/issues) for similar problems
2. Join the [Grove mailing list](https://groups.google.com/g/grove-k8s)
3. Start a [discussion thread](https://github.com/NVIDIA/grove/discussions)

## Supported Schedulers

Grove hands each `PodGang` to a scheduler backend. Enable a backend by listing its profile under `config.scheduler.profiles`
in the Helm values, and choose the default with `config.scheduler.defaultProfileName`. Install the scheduler itself first.

| Profile | Scheduler | Gang scheduling | Notes |
| :--- | :--- | :--- | :--- |
| `kai-scheduler` | [KAI Scheduler](https://github.com/kai-scheduler/kai-scheduler) | Yes | Enabled in the default Helm values. Details below. |
| `volcano` | [Volcano](https://volcano.sh/) | Yes | Does not support `topologyConstraint`. See [GREP-376](proposals/376-volcano-scheduler-backend/README.md). |
| `kueue` | [Kueue](https://kueue.sigs.k8s.io/) | Yes, through Kueue admission | Grove creates a prebuilt Kueue `Workload` per `PodGang`. Does not support `autoScalingConfig` on a PodClique; set it on a PodCliqueScalingGroup instead. See [GREP-704](proposals/704-kueue-tas-integration/README.md). |
| `default-scheduler` | Kubernetes default scheduler | Not yet | Always available. Used when a PodCliqueSet sets no `schedulerName`, unless `defaultProfileName` names another profile. See [Default Kubernetes scheduler](#default-kubernetes-scheduler) below. |
| `lpx-scheduler` | LPX scheduler, for pods that request an `lpu.nvidia.com/lpu` or `nvidia.com/lpu` resource | Not for LPX pods; the other pods through KAI Scheduler, if enabled | Grove sends pods that request an LPX resource to `lpx-scheduler` and creates no gang object for them. The other pods in the PodCliqueSet go to KAI Scheduler if the `kai-scheduler` profile is also enabled, or to the default scheduler otherwise. Does not support `topologyConstraint`. |

KAI Scheduler requirements:

- [kai-scheduler/kai-scheduler](https://github.com/kai-scheduler/kai-scheduler)
  - Topology Aware Scheduling (TAS) requires [v0.15.2](https://github.com/kai-scheduler/kai-scheduler/releases/tag/v0.15.2)+
  - Grove disables KAI stale-gang eviction on the PodGroups it creates, because Grove terminates a gang
    itself after the PodCliqueSet's `terminationDelay`. This requires
    [v0.17.0](https://github.com/kai-scheduler/kai-scheduler/releases/tag/v0.17.0)+.
  - With an older KAI version, disable stale-gang eviction for the whole cluster with
    `--set-string scheduler.args.default-staleness-grace-period=-1s`.
  - See the [KAI Scheduler user guide](user-guide/kai-scheduler.md) for the KAI metadata Grove reads from a PodCliqueSet.
- [Kueue](https://kueue.sigs.k8s.io/) v0.20.1
  - Kueue reserves quota for a whole PodGang at admission. The scheduler then binds each Pod on its own.
  - See the [Kueue integration user guide](user-guide/kueue-integration.md).

### Default Kubernetes scheduler

**Current behavior.** The `default-scheduler` backend creates no gang object and is not topology-aware. The scheduler places each pod on its own, so a gang can be partly placed, and `topologyConstraint` is not enforced. Grove still creates the cliques and scaling groups, applies startup order, scales each level, and terminates gangs that stay below their minimums.

**Planned: gang scheduling through the Kubernetes Workload API.** [GREP-531](proposals/531-default-scheduler-hierarchical-scheduling/README.md) maps each PodGang onto the upstream workload-aware scheduling objects, including required topology constraints. It will be opt-in, and needs:

- Kubernetes 1.37 or later.
- The `GenericWorkload` feature gate on kube-apiserver, kube-scheduler, and kube-controller-manager. It is beta and disabled by default in Kubernetes 1.37.
- The `CompositePodGroup` and `TopologyAwareWorkloadScheduling` feature gates on kube-apiserver and kube-scheduler. Both are alpha and disabled by default in Kubernetes 1.37.

Per GREP-531, gang scheduling for `default-scheduler` is off by default, and the Grove operator fails at startup if it is enabled without these prerequisites. Managed Kubernetes services often do not allow alpha feature gates.

Tracking: epic [#854](https://github.com/ai-dynamo/grove/issues/854), implementation [#893](https://github.com/ai-dynamo/grove/pull/893), and the Kubernetes 1.37 dependency upgrade [#855](https://github.com/ai-dynamo/grove/pull/855). Upstream: [Kubernetes v1.37 workload-aware scheduling](https://kubernetes.io/blog/2026/09/08/kubernetes-v1-37-advancing-workload-aware-scheduling/).
