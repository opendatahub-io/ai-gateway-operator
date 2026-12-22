# Include local overrides if present (gitignored).
-include local.mk

# Image URL to use all building/pushing image targets
IMG ?= ttl.sh/ai-gateway-operator-$(shell git rev-parse --short HEAD 2>/dev/null || echo dev):1h
# YEAR defines the year value used for substituting the YEAR placeholder in the boilerplate header.
YEAR ?= $(shell date +%Y)

# CONTAINER_TOOL defines the container tool to be used for building images.
CONTAINER_TOOL ?= podman

# Setting SHELL to bash allows bash commands to be executed by recipes.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

## Tool Versions
CONTROLLER_GEN_VERSION ?= v0.20.1
KUSTOMIZE_VERSION      ?= v5.8.1
GOLANGCI_LINT_VERSION  ?= v2.15.0

## Tool Commands
CONTROLLER_GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)
KUSTOMIZE      = go run sigs.k8s.io/kustomize/kustomize/v5@$(KUSTOMIZE_VERSION)
GOLANGCI_LINT  = go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

KUBECTL ?= kubectl

MODULE_NAME ?= $(notdir $(CURDIR))

.PHONY: all
all: build

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt",year=$(YEAR) paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint linter.
	$(GOLANGCI_LINT) run

.PHONY: lint-fix
lint-fix: ## Run golangci-lint linter and perform fixes.
	$(GOLANGCI_LINT) run --fix

.PHONY: get-manifests
get-manifests: ## Download component manifests.
	./hack/scripts/get-manifests.sh

.PHONY: verify-manifest-flags
verify-manifest-flags: ## Check vendored manifest flags against the images that run with them.
	./hack/scripts/verify-manifest-flags.sh

.PHONY: update-refs-shas
update-refs-shas: ## Bump branch@sha refs in get-manifests.sh to the tip of each branch and refresh the vendored trees (requires network).
	@status=0; ./hack/scripts/update-manifest-shas.sh || status=$$?; \
	./hack/scripts/get-manifests.sh || status=$$?; \
	exit $$status

.PHONY: deps
deps: ## Tidy and verify Go module dependencies.
	go mod tidy
	go mod verify

.PHONY: test
test: manifests generate fmt vet ## Run unit tests.
	go test -ldflags "$(LDFLAGS)" $$(go list ./... | grep -v /integration) -coverprofile cover.out

.PHONY: test-integration-run
test-integration-run: ## Run integration tests only (cluster must be prepared).
	INTEGRATION_TEST_NAMESPACE="$(INTEGRATION_TEST_NAMESPACE)" go test -ldflags "$(LDFLAGS)" ./test/integration/ -tags=integration -v -timeout 10m -failfast

.PHONY: prepare-integration
prepare-integration: manifests generate ## Clean cluster state and install CRDs for integration tests.
	$(MAKE) cleanup-integration
	$(MAKE) install

.PHONY: test-integration
test-integration: prepare-integration test-integration-run ## Run integration tests (assumes cluster is available, starts in-process manager).

.PHONY: test-e2e-run
test-e2e-run: ## Run e2e tests only (operator must already be deployed).
	OPERATOR_NAMESPACE="$(OPERATOR_NAMESPACE)" go test -ldflags "$(LDFLAGS)" ./test/e2e/ -tags=e2e -v -timeout 10m -failfast

.PHONY: test-e2e
test-e2e: cleanup-e2e deploy test-e2e-run ## Run e2e tests (cleans cluster, deploys operator, then tests).

.PHONY: cleanup-integration
cleanup-integration: ## Clean up integration test resources from the cluster.
	./hack/scripts/cleanup-integration.sh "$(INTEGRATION_TEST_NAMESPACE)"

.PHONY: cleanup-e2e
cleanup-e2e: ## Clean up e2e test resources and uninstall operator from the cluster.
	./hack/scripts/cleanup-e2e.sh "$(OPERATOR_NAMESPACE)"

##@ Manifest lint

# kube-linter profile registry (see docs/kube-linter.md). One explicit
# target per deployed Kustomize root calls the generic engine
# (hack/scripts/lint-manifests.sh), which renders the root with pinned
# Kustomize and lints the stream with pinned kube-linter. Targets are
# enumerated, not a pattern rule, so a mistyped profile name fails with
# "No rule to make target" instead of linting nothing.
#
# The registry lives in this Makefile rather than an included
# hack/lint-manifests.mk because both Dockerfiles COPY the Makefile
# without hack/ and run make in the image build: a plain include of a
# file missing from the build context would break the image build.
#
# Profile names are lowercase alphanumeric segments with hyphens or
# underscores; the CI workflow validates this shape before use.
#
# Findings fail by default (KUBE_LINTER_FAIL_ON_FINDINGS=true). A profile
# is made advisory only with a target-specific
# `export KUBE_LINTER_FAIL_ON_FINDINGS = false` next to its target, with
# the rationale and re-arm path above it. Advisory downgrades findings
# only: render and lint errors still fail.
#
# Renderer: standalone Kustomize, the same KUSTOMIZE_VERSION pin used
# above. --enable-helm is passed on every render; none of these roots
# declares helmCharts, so no Helm executable is needed.
LINT_KUSTOMIZE := sigs.k8s.io/kustomize/kustomize/v5@$(KUSTOMIZE_VERSION)

LINT_PROFILES := \
	ai-gateway-operator-odh \
	ai-gateway-operator-rhoai \
	aigatewaycontroller-default \
	maascontroller-default \
	maascontroller-xks \
	batchgateway-base \
	aigrid-crds \
	aigrid-openshift \
	metering-default \
	metering-rhoai

.PHONY: lint-manifests print-lint-profiles lint-kube-linter-fixtures $(addprefix lint-manifests/,$(LINT_PROFILES))

# This operator, as opendatahub-operator deploys it on ODH
# (internal/controller/modules/aigateway: manifests/ai-gateway-operator/overlays/odh).
lint-manifests/ai-gateway-operator-odh:
	bash ./hack/scripts/lint-manifests.sh ai-gateway-operator-odh \
	  config/manifests/ai-gateway-operator/overlays/odh/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/ai-gateway-operator/overlays/odh

# This operator on self-managed RHOAI (overlays/rhoai).
lint-manifests/ai-gateway-operator-rhoai:
	bash ./hack/scripts/lint-manifests.sh ai-gateway-operator-rhoai \
	  config/manifests/ai-gateway-operator/overlays/rhoai/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/ai-gateway-operator/overlays/rhoai

# Vendored operands below (make get-manifests): the paths are the
# ManifestInfo SourcePath values in internal/controller/aigateway/aigateway.go.
# Fix findings upstream and re-vendor; edits here are wiped by get-manifests.
#
# ADVISORY profiles: every operand profile that has findings at onboarding
# runs with findings downgraded to warnings (still uploaded to Code
# Scanning; render and lint errors still fail). This repository cannot fix
# them, and some only exist because the static render lacks the namespace
# this operator forces at runtime. Re-arm a profile by deleting its
# override line once `make lint-manifests/<profile>` is clean after
# re-vendoring. Findings and owners: docs/kube-linter.md.

# ai-gateway-controller (aiGatewayControllerMI, SourcePath "default").
# Re-arm after opendatahub-io/ai-gateway-controller#292 (RHAI-138192) reaches
# the vendored stable branch.
lint-manifests/aigatewaycontroller-default: export KUBE_LINTER_FAIL_ON_FINDINGS = false
lint-manifests/aigatewaycontroller-default:
	bash ./hack/scripts/lint-manifests.sh aigatewaycontroller-default \
	  config/manifests/aigatewaycontroller/default/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/aigatewaycontroller/default

# models-as-a-service controller on OpenShift (maasMI, SourcePath "default").
# Re-arm after the models-as-a-service onboarding (RHAI-138211).
lint-manifests/maascontroller-default: export KUBE_LINTER_FAIL_ON_FINDINGS = false
lint-manifests/maascontroller-default:
	bash ./hack/scripts/lint-manifests.sh maascontroller-default \
	  config/manifests/maascontroller/default/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/maascontroller/default

# models-as-a-service controller on xKS (maasMI, SourcePath "overlays/xks").
# Re-arm after the models-as-a-service onboarding (RHAI-138211).
lint-manifests/maascontroller-xks: export KUBE_LINTER_FAIL_ON_FINDINGS = false
lint-manifests/maascontroller-xks:
	bash ./hack/scripts/lint-manifests.sh maascontroller-xks \
	  config/manifests/maascontroller/overlays/xks/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/maascontroller/overlays/xks

# llm-d batch gateway operator (batchMI, SourcePath "base").
# Re-arm after llm-d-batch-gateway-operator sets the NetworkPolicy namespace
# (no tracking issue yet; see docs/kube-linter.md).
lint-manifests/batchgateway-base: export KUBE_LINTER_FAIL_ON_FINDINGS = false
lint-manifests/batchgateway-base:
	bash ./hack/scripts/lint-manifests.sh batchgateway-base \
	  config/manifests/batchgateway/base/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/batchgateway/base

# AI Grid CRDs (aiGridMI, SourcePath "crds").
lint-manifests/aigrid-crds:
	bash ./hack/scripts/lint-manifests.sh aigrid-crds \
	  config/manifests/aigrid/crds/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/aigrid/crds

# AI Grid operator (aiGridOperatorMI, SourcePath "overlays/openshift").
# Re-arm after praxis-ai-grid-operator resolves its findings (no tracking
# issue yet; see docs/kube-linter.md).
lint-manifests/aigrid-openshift: export KUBE_LINTER_FAIL_ON_FINDINGS = false
lint-manifests/aigrid-openshift:
	bash ./hack/scripts/lint-manifests.sh aigrid-openshift \
	  config/manifests/aigrid/overlays/openshift/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/aigrid/overlays/openshift

# Metering service (meteringMI). Unlike the operands above, these manifests
# are maintained in this repository (make get-manifests does not touch
# them), so both profiles are strict: fix a finding here.

# SourcePath "default" (ODH).
lint-manifests/metering-default:
	bash ./hack/scripts/lint-manifests.sh metering-default \
	  config/manifests/metering/default/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/metering/default

# SourcePath "overlays/rhoai" (applications namespace redhat-ods-applications).
lint-manifests/metering-rhoai:
	bash ./hack/scripts/lint-manifests.sh metering-rhoai \
	  config/manifests/metering/overlays/rhoai/kustomization.yaml \
	  $(LINT_KUSTOMIZE) build --enable-helm \
	  config/manifests/metering/overlays/rhoai

lint-manifests: ## Lint every kube-linter manifest profile (all run; fails afterwards).
	@failed=0; for profile in $(LINT_PROFILES); do \
	  $(MAKE) --no-print-directory lint-manifests/$$profile || failed=1; done; exit $$failed

# CI discovers its matrix from this target: the workflow converts the
# output to a JSON matrix object. The contract (one plain profile per
# line, nothing else) is load-bearing.
print-lint-profiles: ## Print the kube-linter profile list, one per line.
	@printf '%s\n' $(LINT_PROFILES)

lint-kube-linter-fixtures: ## Run the positive/negative fixtures for the custom kube-linter checks.
	bash ./test/kube-linter/custom-checks.sh

##@ Build

VERSION_PKG    = github.com/opendatahub-io/ai-gateway-operator/pkg/version
VERSION       ?= 0.0.0-dev
GIT_COMMIT    ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
GIT_BRANCH    ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)
GIT_REPO      ?= $(shell git remote get-url origin 2>/dev/null || echo unknown)
GOOS          ?= $(shell go env GOOS)
GOARCH        ?= $(shell go env GOARCH)
CGO_ENABLED   ?= 0
BIN_DIR       ?= bin
BIN_NAME      ?= manager
LDFLAGS        = -X $(VERSION_PKG).Version=$(VERSION) \
                 -X $(VERSION_PKG).Commit=$(GIT_COMMIT) \
                 -X $(VERSION_PKG).Branch=$(GIT_BRANCH) \
                 -X $(VERSION_PKG).Repo=$(GIT_REPO)

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	mkdir -p "$(BIN_DIR)"
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) \
		go build -ldflags "$(LDFLAGS)" -o "$(BIN_DIR)/$(BIN_NAME)" cmd/main.go

.PHONY: build-bin
build-bin: ## Build manager binary only (for Dockerfile; run container-prep on host first).
	mkdir -p "$(BIN_DIR)"
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) \
		go build -ldflags "$(LDFLAGS)" -o "$(BIN_DIR)/$(BIN_NAME)" cmd/main.go

.PHONY: container-prep
container-prep: manifests generate get-manifests ## On host: regenerate code and fetch manifests before container-build.

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	ODH_MODULE_OPERATOR_MANIFESTS_PATH=config/manifests go run -ldflags "$(LDFLAGS)" ./cmd/main.go operator

.PHONY: container-build
container-build: container-prep ## Build container image with the manager.
	$(CONTAINER_TOOL) build -f Dockerfile --build-arg LDFLAGS="$(LDFLAGS)" -t ${IMG} .

.PHONY: container-push
container-push: ## Push container image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

##@ Deployment

OPERATOR_NAMESPACE         ?= ai-gateway-system
INTEGRATION_TEST_NAMESPACE ?= integration-test

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: deploy
deploy: manifests ## Deploy controller to the K8s cluster via kustomize (config/default).
	@resolved_img="$$(bash ./hack/scripts/resolve-image-ref.sh "$(IMG)")"; \
		echo "Deploying image: $$resolved_img"; \
		tmp="$$(mktemp -d)"; trap 'rm -rf "$$tmp"' EXIT; \
		cp -r config "$$tmp/config"; \
		( cd "$$tmp/config/manager" && $(KUSTOMIZE) edit set image controller="$$resolved_img" ); \
		$(KUSTOMIZE) build "$$tmp/config/default" | $(KUBECTL) apply -f -
	$(KUBECTL) -n $(OPERATOR_NAMESPACE) rollout status deploy/ai-gateway-operator --timeout=5m

.PHONY: undeploy
undeploy: ## Undeploy controller from the K8s cluster.
	-$(KUSTOMIZE) build config/default | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: push-crc-image
push-crc-image: ## Push a built image to the CRC internal registry and print the pullspec.
	@bash ./hack/scripts/push-crc-image.sh "$(IMG)" "$(OPERATOR_NAMESPACE)" "$(MODULE_NAME)"

.PHONY: deploy-crc
deploy-crc: ## Build locally, push to CRC internal registry, and deploy via kustomize.
	$(MAKE) container-build
	@img="$$(bash ./hack/scripts/push-crc-image.sh "$(IMG)" "$(OPERATOR_NAMESPACE)" "$(MODULE_NAME)")"; \
		echo "Using image: $$img"; \
		$(MAKE) deploy IMG="$$img"

.PHONY: install
install: manifests ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( $(KUSTOMIZE) build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | $(KUBECTL) apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config.
	@out="$$( $(KUSTOMIZE) build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

##@ Helpers

.PHONY: kustomize
kustomize:

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
