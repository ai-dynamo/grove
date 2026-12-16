# Copyright 2024 The Grove Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

MODULE_ROOT     := $(shell dirname "$(realpath $(lastword $(MAKEFILE_LIST)))")
MODULE_HACK_DIR := $(MODULE_ROOT)/hack
REPO_ROOT       := $(shell dirname "$(MODULE_ROOT)")
REPO_HACK_DIR   := $(REPO_ROOT)/hack
KUBECONFIG_PATH := $(if $(KUBECONFIG),$(KUBECONFIG),$(MODULE_HACK_DIR)/kind/kubeconfig)
# Path of the package that ld-flags writes to
LD_PACKAGE_PATH := "github.com/ai-dynamo/grove/operator/internal"
OPERATOR_NAME        := "grove-operator"
INITC_NAME           := "grove-initc"
INSTALL_CRDS_NAME    := "grove-install-crds"
K3S_IMAGE       ?= rancher/k3s:v1.35.5-k3s1
E2E_REGISTRY_PORT ?= 5001
E2E_CREATE_FLAGS  ?=
E2E_GO_TEST_FLAGS ?=
ifndef DIAG_DIR
DIAG_DIR := $(if $(GROVE_E2E_DIAG_DIR),$(GROVE_E2E_DIAG_DIR),$(MODULE_ROOT)/e2e-diagnostics)
endif

# Include tools targets
include $(REPO_HACK_DIR)/tools.mk

kind-up kind-down deploy deploy-dev deploy-debug undeploy deploy-addons: export KUBECONFIG = $(KUBECONFIG_PATH)

.PHONY: tidy
tidy:
	@go mod tidy

# Builds grove-operator for the current platform.
.PHONY: build-operator
build-operator:
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${OPERATOR_NAME} $(MODULE_HACK_DIR)/build-operator.sh

# Builds grove-operator for the specified platform.
# Usage: make build-operator-<os>-<arch>
# Example: make build-operator-linux-amd64, make build-operator-darwin-amd64, make build-operator-darwin-arm64, make build-operator-linux-arm64
.PHONY: build-operator-%
build-operator-%:
	@GOOS=$$(echo $* | cut -d- -f 1) GOARCH=$$(echo $* | cut -d- -f 2) PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${OPERATOR_NAME} $(MODULE_HACK_DIR)/build-operator.sh

# Builds grove-initc for the current platform.
.PHONY: build-initc
build-initc:
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${INITC_NAME} $(MODULE_HACK_DIR)/build-initc.sh

# Builds grove-initc for the specified platform.
# Usage: make build-initc-<os>-<arch>
# Example: make build-initc-linux-amd64, make build-initc-darwin-amd64, make build-initc-darwin-arm64, make build-initc-linux-arm64
.PHONY: build-initc-%
build-initc-%:
	@GOOS=$$(echo $* | cut -d- -f 1) GOARCH=$$(echo $* | cut -d- -f 2) PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${INITC_NAME} $(MODULE_HACK_DIR)/build-initc.sh

# Builds grove-install-crds for the current platform.
.PHONY: build-install-crds
build-install-crds:
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${INSTALL_CRDS_NAME} $(MODULE_HACK_DIR)/build-install-crds.sh

# Builds grove-install-crds for the specified platform.
# Usage: make build-install-crds-<os>-<arch>
# Example: make build-install-crds-linux-amd64, make build-install-crds-linux-arm64
.PHONY: build-install-crds-%
build-install-crds-%:
	@GOOS=$$(echo $* | cut -d- -f 1) GOARCH=$$(echo $* | cut -d- -f 2) PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${INSTALL_CRDS_NAME} $(MODULE_HACK_DIR)/build-install-crds.sh

# Lints the codebase using GOLANGCI_LINT.
.PHONY: lint
lint: $(GOLANGCI_LINT)
	@$(GOLANGCI_LINT) run -c $(REPO_ROOT)/.golangci.yaml ./...

# Formats the codebase
.PHONY: format
format: $(GOIMPORTS_REVISER)
	@$(REPO_HACK_DIR)/format.sh ./api/ ./cmd/ ./initc/ ./internal/ ./test/

# Prepare Grove CRDs for a downgrade to v1alpha1.
.PHONY: run-api-downgrade
run-api-downgrade:
	@$(REPO_HACK_DIR)/prepare-downgrade.sh

# Make targets for tests
# -------------------------------------------------------------

# Run all unit tests
.PHONY: test-unit
test-unit: $(SETUP_ENVTEST)
	@KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use -p path)" go test -race ./...

# Run all unit tests with code coverage
.PHONY: test-cover
test-cover: $(SETUP_ENVTEST)
	@KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use -p path)" go test ./... -coverprofile=coverage.out

# Generate HTML coverage report
.PHONY: cover-html
cover-html: test-cover
	@go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated at coverage.html"

# Run e2e tests against an existing cluster
# Requires: E2E_USE_EXISTING_CLUSTER=true and a pre-created cluster
# Usage: make run-e2e [TEST_PATTERN=<pattern>] [DIAG_DIR=<path>] [DIAG_MODE=<mode>]
# Examples:
#   make run-e2e                              # Run all tests
#   make run-e2e TEST_PATTERN=Test_GS         # Run gang scheduling tests
#   make run-e2e TEST_PATTERN=Test_GS1        # Run specific test
#   make run-e2e TEST_PATTERN=Test_TAS        # Run topology tests
#   GROVE_E2E_DIAG_MODE=both make run-e2e     # Output to stdout and file
#   GROVE_E2E_DIAG_MODE=stdout make run-e2e   # Output to stdout only
#
# Environment variables:
#   GROVE_E2E_DIAG_MODE - Diagnostic output mode: stdout, file, both (default: file)
#   GROVE_E2E_DIAG_DIR  - Directory for diagnostic files (default: operator/)
.PHONY: run-e2e
run-e2e: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-e2e: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-e2e:
	@echo "> Preparing charts (copying CRDs)..."
	@$(MODULE_HACK_DIR)/prepare-charts.sh
	@echo "> Running e2e tests (compilation may take a few minutes with no output)..."
	@cd e2e && go test -count=1 -tags=e2e $(E2E_GO_TEST_FLAGS) ./tests/... -v -timeout 45m $(if $(TEST_PATTERN),-run '$(TEST_PATTERN)')

# Same as run-e2e but with gotestsum for cleaner pass/fail summaries and colored output
.PHONY: run-e2e-verbose
run-e2e-verbose: $(GOTESTSUM)
	@echo "> Running e2e tests (verbose)..."
	@cd e2e && $(GOTESTSUM) --format short-verbose -- -count=1 -tags=e2e $(E2E_GO_TEST_FLAGS) ./tests/... -timeout 45m $(if $(TEST_PATTERN),-run '$(TEST_PATTERN)')

# Run upgrade tests with KAI installed and Grove managed by the test harness.
# Each test installs its source release, then upgrades to the current checkout.
.PHONY: run-upgrade-e2e
run-upgrade-e2e: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-upgrade-e2e: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-upgrade-e2e: $(GOTESTSUM)
	@echo "> Running e2e upgrade tests (verbose)..."
	@$(MAKE) e2e-cluster-up E2E_CREATE_FLAGS="$(E2E_CREATE_FLAGS) --set grove.enabled=false"
	$(GOTESTSUM) --format short-verbose -- -count=1 -tags=e2e,e2eupgrade ./e2e/tests/upgrade/ -timeout 45m $(if $(TEST_PATTERN),-run '$(TEST_PATTERN)') || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down

# Run the downgrade tests: upgrade from the latest published GitHub release to the operator built from the
# current checkout, run the API downgrade script, and roll back to the release. They share the package and the
# cluster setup of the upgrade tests.
.PHONY: run-downgrade-e2e
run-downgrade-e2e:
	@$(MAKE) run-upgrade-e2e TEST_PATTERN='$(or $(TEST_PATTERN),^Test_VDGR)'

# Run the KAI backend migration scenario in its own KAI-enabled cluster.
.PHONY: run-kai-backend-upgrade-e2e
run-kai-backend-upgrade-e2e: export E2E_SCHEDULER__KAI__ENABLED = true
run-kai-backend-upgrade-e2e:
	@$(MAKE) run-upgrade-e2e TEST_PATTERN='^Test_VUPG3_KAIBackendReplicaPodGroupMigration$$'

# Create a k3d cluster for e2e testing (with Grove and Kai scheduler deployed)
# This is optional - tests work with any Kubernetes cluster that has the required components
.PHONY: e2e-cluster-up
e2e-cluster-up: $(UV)
	@$(MODULE_HACK_DIR)/infra-manager.py setup $(E2E_CREATE_FLAGS)

# Delete the k3d e2e test cluster
.PHONY: e2e-cluster-down
e2e-cluster-down: $(UV)
	@$(MODULE_HACK_DIR)/infra-manager.py delete k3d-cluster

# Full e2e test run: create k3d cluster, run tests, then cleanup
# Usage: make run-e2e-full [TEST_PATTERN=<pattern>]
# Examples:
#   make run-e2e-full                          # Run all tests
#   make run-e2e-full TEST_PATTERN=Test_GS     # Run gang scheduling tests only
.PHONY: run-e2e-full
run-e2e-full: e2e-cluster-up
	@echo "> Running e2e tests..."
	@$(MAKE) run-e2e TEST_PATTERN='$(TEST_PATTERN)' || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down

# Run autoMNNVL e2e tests (all 4 configurations: supported/unsupported x enabled/disabled)
# Creates a lightweight k3d cluster (2 workers, no Kai/topology), runs all configurations
# sequentially via config-cluster.py, then cleans up. Uses the same e2e-cluster-up target
# with MNNVL-specific env overrides and flags.
# Usage: make run-e2e-mnnvl-full
.PHONY: run-e2e-mnnvl-full
run-e2e-mnnvl-full: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-e2e-mnnvl-full: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-e2e-mnnvl-full: export E2E_CLUSTER__WORKER_NODES = 2
run-e2e-mnnvl-full: export E2E_CLUSTER__K3S_IMAGE = $(K3S_IMAGE)
run-e2e-mnnvl-full: export E2E_CLUSTER__PREPULL_IMAGES = false
run-e2e-mnnvl-full: export E2E_KWOK__NODES = 0
run-e2e-mnnvl-full: e2e-cluster-up
	@echo "> Pushing alpine image to local registry..."
	@docker pull alpine:latest || true
	@docker tag alpine:latest localhost:$(E2E_REGISTRY_PORT)/alpine:latest
	@docker push localhost:$(E2E_REGISTRY_PORT)/alpine:latest
	@echo "> Running autoMNNVL e2e tests (all 4 configurations)..."
	@$(MODULE_HACK_DIR)/e2e-autoMNNVL/run_autoMNNVL_e2e_all.py || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down

# Full e2e test run with the Kueue scheduler backend enabled: create a k3d cluster with Kueue
# installed, run tests, then cleanup.
# Usage: make run-e2e-kueue-full [TEST_PATTERN=<pattern>]
# Examples:
#   make run-e2e-kueue-full                              # Run the Test_Kueue<N> tests
#   make run-e2e-kueue-full TEST_PATTERN='^Test_Kueue1_' # Run a single Kueue test
.PHONY: run-e2e-kueue-full
# Defaults to only the Kueue scenarios: the cluster this target brings up has Kai disabled, so an
# unset TEST_PATTERN would otherwise run the whole suite against a cluster missing a dependency most
# of it needs. Command-line TEST_PATTERN=... still overrides this (?= never wins over the command line).
# Test_KueueUpdate* run in their own invocation because their test package can't share a cluster with this one.
# Test_KueueReal* need real nodes and run under run-e2e-kueue-real-full instead.
run-e2e-kueue-full: TEST_PATTERN ?= ^Test_Kueue[0-9]
run-e2e-kueue-full: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-e2e-kueue-full: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-e2e-kueue-full: export E2E_SCHEDULER__KUEUE__ENABLED = true
run-e2e-kueue-full: export E2E_SCHEDULER__KAI__ENABLED = false
run-e2e-kueue-full: e2e-cluster-up
	@echo "> Running e2e Kueue tests..."
	@$(MAKE) run-e2e TEST_PATTERN='$(TEST_PATTERN)' || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down

# Full e2e test run of the Kueue scenarios that need real kubelets (graceful termination, readiness
# probes): create a small real-node k3d cluster with Kueue installed, run tests, then cleanup. Real
# nodes start pods slower than KWOK, so Kueue gets a 2m waitForPodsReady timeout instead of 15s. Workers
# get 512m: at 150m, a Coherent update's new pods took up to ~2m to start while the old ones drained.
# Test_KueueRealUpdate* run in their own invocation, like Test_KueueUpdate*.
# Usage: make run-e2e-kueue-real-full [TEST_PATTERN=<pattern>]
.PHONY: run-e2e-kueue-real-full
run-e2e-kueue-real-full: TEST_PATTERN ?= ^Test_KueueReal[0-9]
run-e2e-kueue-real-full: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-e2e-kueue-real-full: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-e2e-kueue-real-full: export E2E_SCHEDULER__KUEUE__ENABLED = true
run-e2e-kueue-real-full: export E2E_SCHEDULER__KUEUE__PODS_READY_TIMEOUT = 2m
run-e2e-kueue-real-full: export E2E_SCHEDULER__KAI__ENABLED = false
run-e2e-kueue-real-full: export E2E_CLUSTER__WORKER_NODES = 4
run-e2e-kueue-real-full: export E2E_CLUSTER__WORKER_MEMORY = 512m
run-e2e-kueue-real-full: export E2E_KWOK__NODES = 0
run-e2e-kueue-real-full: e2e-cluster-up
	@echo "> Running e2e Kueue tests (real nodes)..."
	@$(MAKE) run-e2e TEST_PATTERN='$(TEST_PATTERN)' || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down

# Create a real-node k3d cluster for e2e testing (no KWOK virtual nodes)
# Uses 30 actual k3d worker containers with 150m memory each.
# Delegates to e2e-cluster-up with worker/KWOK overrides.
# Override defaults: make e2e-cluster-up-real E2E_CLUSTER__WORKER_NODES=10
.PHONY: e2e-cluster-up-real
e2e-cluster-up-real: export E2E_CLUSTER__WORKER_NODES = 30
e2e-cluster-up-real: export E2E_CLUSTER__WORKER_MEMORY = 150m
e2e-cluster-up-real: export E2E_KWOK__NODES = 0
e2e-cluster-up-real: e2e-cluster-up

# Full e2e test run on real k3d workers (no KWOK virtual nodes)
# Creates a 30-node real cluster, runs tests, then cleans up on success or failure.
# Usage: make run-e2e-real-full [TEST_PATTERN=<pattern>]
# Examples:
#   make run-e2e-real-full                          # Run all tests on real nodes
#   make run-e2e-real-full TEST_PATTERN=Test_GS     # Run gang scheduling tests only
.PHONY: run-e2e-real-full
run-e2e-real-full: e2e-cluster-up-real
	@echo "> Running e2e tests (real nodes)..."
	@$(MAKE) run-e2e TEST_PATTERN='$(TEST_PATTERN)' || \
		(echo "Tests failed, cleaning up cluster..."; $(MAKE) e2e-cluster-down; exit 1)
	@echo "> Tests passed, cleaning up cluster..."
	@$(MAKE) e2e-cluster-down


# Create a k3d cluster for scale testing (KWOK nodes + Pyroscope)
# Uses the scale.yaml preset with 100 KWOK virtual nodes.
# Override defaults: make scale-cluster-up E2E_CREATE_FLAGS="--set kwok.nodes=200"
.PHONY: scale-cluster-up
scale-cluster-up: $(UV)
	@$(MODULE_HACK_DIR)/infra-manager.py setup --config $(MODULE_HACK_DIR)/scale.yaml $(E2E_CREATE_FLAGS)

# Delete the scale test cluster
.PHONY: scale-cluster-down
scale-cluster-down: $(UV)
	@$(MODULE_HACK_DIR)/infra-manager.py delete k3d-cluster

# Run scale tests against an existing cluster
# Usage: make run-scale-test [TEST_PATTERN=<pattern>] [DIAG_DIR=<path>] [DIAG_MODE=<mode>]
# Examples:
#   make run-scale-test                                       # Run all scale tests
#   make run-scale-test TEST_PATTERN=Test_ScaleUp             # Run all scale-up variants
#   make run-scale-test TEST_PATTERN=Test_ScaleDown           # Run all scale-down variants
#   make run-scale-test TEST_PATTERN='Test_Scale(Up|Down)'    # Run both directions
#   make run-scale-test TEST_PATTERN=Test_ScaleUp_Tiny        # Run the sanity test only
.PHONY: run-scale-test
run-scale-test: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-scale-test: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-scale-test:
	@echo "> Running scale tests..."
	@cd e2e && go test -count=1 -tags=e2e ./tests/scale/... -v -timeout 40m $(if $(TEST_PATTERN),-run '$(TEST_PATTERN)')

# Run the soak / churn benchmark against an existing cluster.
# Gated behind the `soak` build tag so it does NOT run as part of
# run-e2e or run-scale-test. Long-running (~30 min default).
#
# Usage: make run-soak-test [DIAG_DIR=<path>] [DIAG_MODE=<mode>] \
#                           [SOAK_BASE=<n>] [SOAK_PEAK=<n>] [SOAK_CYCLES=<n>]
# Examples:
#   make run-soak-test                                       # Defaults: 25 → 50 PCS, 10 cycles
#   make run-soak-test SOAK_CYCLES=3                         # Shorter run for quick validation
#   make run-soak-test DIAG_DIR=/tmp/soak-baseline           # Capture artifacts for later comparison
.PHONY: run-soak-test
run-soak-test: export GROVE_E2E_DIAG_DIR = $(DIAG_DIR)
run-soak-test: export GROVE_E2E_DIAG_MODE = $(DIAG_MODE)
run-soak-test:
	@echo "> Running soak / churn benchmark (long-running, on-demand)..."
	@cd e2e && SOAK_BASE=$(SOAK_BASE) SOAK_PEAK=$(SOAK_PEAK) SOAK_CYCLES=$(SOAK_CYCLES) \
		go test -count=1 -tags='e2e soak' ./tests/scale/... -v -timeout 60m -run Test_SoakChurn

# Make targets for local development and testing
# -------------------------------------------------------------
# Starts a local k8s cluster using kind.
# Usage: make kind-up [FAKE_NODES=<count>] [WORKERS=<count>]
# Example: make kind-up FAKE_NODES=20
# Example: make kind-up WORKERS=1   # 2-node cluster (control-plane + 1 worker)
.PHONY: kind-up
kind-up: $(KIND) $(YQ)
	@$(MODULE_HACK_DIR)/kind-up.sh $(if $(FAKE_NODES),--fake-nodes $(FAKE_NODES)) $(if $(WORKERS),--workers $(WORKERS))

# Stops the local k8s cluster.
.PHONY: kind-down
kind-down: $(KIND)
	@$(MODULE_HACK_DIR)/kind-down.sh

# Make targets for docker images
# -------------------------------------------------------------

# Builds the grove-initc and grove-operator docker images for the specified platform.
# Usage: PLATFORM=linux/amd64 make docker-build
# Multiplatform builds: PLATFORM=linux/amd64,linux/arm64 make docker-build
.PHONY: docker-build
docker-build:
	@$(MODULE_HACK_DIR)/docker-build.sh

# Make targets for deploying grove-operator to a k8s cluster via skaffold
# -------------------------------------------------------------
# Deploys grove-operator to a k8s cluster using skaffold.

ifndef NAMESPACE
override NAMESPACE = default
endif

# Deploys grove-operator to a k8s cluster using skaffold.
.PHONY: deploy
deploy: $(SKAFFOLD)
	@$(MODULE_HACK_DIR)/prepare-charts.sh
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${OPERATOR_NAME} $(MODULE_HACK_DIR)/deploy.sh run -m grove-operator -n $(NAMESPACE)

# Deploys grove-operator to a k8s cluster using skaffold in dev mode.
.PHONY: deploy-dev
deploy-dev: $(SKAFFOLD)
	@$(MODULE_HACK_DIR)/prepare-charts.sh
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${OPERATOR_NAME} $(MODULE_HACK_DIR)/deploy.sh dev --cleanup=false --keep-running-on-failure -m grove-operator --trigger='manual' -n $(NAMESPACE)

# Deploys grove-operator to a k8s cluster using skaffold in debug mode.
.PHONY: deploy-debug
deploy-debug: $(SKAFFOLD)
	@$(MODULE_HACK_DIR)/prepare-charts.sh
	@PACKAGE_PATH=${LD_PACKAGE_PATH} PROGRAM_NAME=${OPERATOR_NAME} $(MODULE_HACK_DIR)/deploy.sh debug --cleanup=false -m grove-operator -p debug -n $(NAMESPACE)

# Undeploys grove-operator from a k8s cluster using skaffold.
.PHONY: undeploy
undeploy: $(SKAFFOLD)
	@$(SKAFFOLD) delete -m grove-operator -n $(NAMESPACE)

# Deploys all the add-ons to a k8s cluster.
.PHONY: deploy-addons
deploy-addons:
	@$(MODULE_HACK_DIR)/deploy-addons.sh --all

.PHONY: clean-chart-resources
clean-chart-resources:
	@rm -f $(MODULE_ROOT)/charts/crds/*.yaml
