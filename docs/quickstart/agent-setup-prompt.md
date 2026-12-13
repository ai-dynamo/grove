# Set Up a Development Environment with a Coding Agent

This prompt asks a coding agent to do the steps in [Set Up a Development Environment](development-environment.md) for you and to prove that the result works.

## How to use

1. Open a terminal in the directory where you want the Grove repository.
2. Start your coding agent there.
3. Paste the prompt below.
4. Answer its questions. It asks before it installs anything.

## Prompt

```text
Set up a working development environment for the Grove project
(https://github.com/ai-dynamo/grove) on this machine, then prove it works.

1. Check the prerequisites: git, Go (the version declared in
   operator/go.mod), Docker (installed and running), kubectl, helm, make,
   curl. List what is missing or too old. Ask me before installing or
   upgrading anything.

2. Get the code. If I have a fork of ai-dynamo/grove, clone it and add
   ai-dynamo/grove as the "upstream" remote. If I have no fork, ask me
   whether to create one or to clone upstream directly. If the repository
   is already cloned here, reuse it.

3. From the repository root, run `make build` and `make test-unit`.

4. From the `operator/` directory, run `make kind-up`, then set
   KUBECONFIG to `operator/hack/kind/kubeconfig`, then run `make deploy`.

5. Verify:
   - `kubectl get pods -l app.kubernetes.io/name=grove-operator` shows the
     operator pod Running.
   - `kubectl apply -f samples/simple/simple1.yaml` succeeds.
   - `kubectl get pcs,pclq,pcsg,pg,pod -o wide` shows 9 pods, all Running.

6. If a step fails, read the error, check the Troubleshooting section of
   docs/installation.md in the repository, fix it, and retry. Do not skip
   a failing step.

Leave the cluster running when you finish. End with a short report: the
tool versions found, what you installed, the result of each step, and the
exact `export KUBECONFIG=...` line I need in a new terminal.
```

## When it finishes

Your environment works when the report shows the operator pod `Running` and 9 sample pods `Running`.

The agent leaves the cluster running. To remove it, run `make kind-down` from the `operator/` directory.
