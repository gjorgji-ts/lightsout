# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	"$(CONTROLLER_GEN)" rbac:roleName=manager-role crd webhook paths="./..." output:crd:artifacts:config=config/crd/bases

.PHONY: helm-crds
helm-crds: manifests ## Sync generated CRDs into the Helm chart directory.
	cp config/crd/bases/*.yaml charts/lightsout/crds/

.PHONY: helm-rbac-check
helm-rbac-check: ## Verify Helm chart ClusterRole rules are in sync with config/rbac/role.yaml.
	if command -v uv > /dev/null 2>&1; then uv run hack/check-helm-rbac.py; else python3 hack/check-helm-rbac.py; fi

.PHONY: helm-sync
helm-sync: helm-crds helm-rbac-check ## Sync CRDs and verify RBAC rules into the Helm chart (run after 'make manifests').

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	"$(CONTROLLER_GEN)" object:headerFile="hack/boilerplate.go.txt" paths="./..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell "$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# E2E tests use Kind by default and build/load the manager image locally.
# CertManager is installed by default; skip with CERT_MANAGER_INSTALL_SKIP=true.
KIND_CLUSTER ?= lightsout-test-e2e

.PHONY: setup-test-e2e
setup-test-e2e: ## Set up a Kind cluster for e2e tests if it does not exist
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@case "$$($(KIND) get clusters)" in \
		*"$(KIND_CLUSTER)"*) \
			echo "Kind cluster '$(KIND_CLUSTER)' already exists. Skipping creation." ;; \
		*) \
			echo "Creating Kind cluster '$(KIND_CLUSTER)'..."; \
			$(KIND) create cluster --name $(KIND_CLUSTER) $(if $(KIND_NODE_VERSION),--image kindest/node:$(KIND_NODE_VERSION)) ;; \
	esac

# The stuck-termination spec waits out two controller poll intervals, which puts
# the suite near 30 minutes. 60m leaves room for a slow machine rather than
# killing the run partway and reporting specs that never executed.
E2E_TIMEOUT ?= 60m

.PHONY: test-e2e
test-e2e: reject-operator-arg setup-test-e2e manifests generate fmt vet ## Run the e2e tests. Expected an isolated environment using Kind.
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) go test -tags=e2e ./test/e2e/ -v -ginkgo.v -timeout $(E2E_TIMEOUT)
	$(MAKE) cleanup-test-e2e

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the Kind cluster used for e2e tests
	@$(KIND) delete cluster --name $(KIND_CLUSTER)

# Operator integration e2e tests. Each case installs a real operator and its data
# plane, so they are opt-in and run one at a time. OPERATOR accepts a single key,
# a comma-separated list, or "all" (needs a large machine).
# Keys: rabbitmq clickhouse cnpg eck keycloak mariadb redis strimzi starrocks starrocks-shared
OPERATOR ?=
E2E_OPERATOR_TIMEOUT ?= 90m
# E2E_REUSE=true keeps cert-manager, the CRDs and the controller deployed between
# invocations, saving ~70-110s each. The controller is restarted so a rebuilt image
# still takes effect. Tear everything down with `make cleanup-test-e2e`.
E2E_REUSE ?= false

# Guard runs before setup-test-e2e so a missing OPERATOR does not leave a Kind
# cluster behind.
.PHONY: check-operator-arg
.PHONY: reject-operator-arg
reject-operator-arg:
	@if [ -n "$(OPERATOR)" ]; then \
		echo "OPERATOR is only read by test-e2e-operator. This target ignores it and runs the core suite."; \
		echo "  make test-e2e-operator OPERATOR=$(OPERATOR)"; \
		exit 1; \
	fi

check-operator-arg:
	@if [ -z "$(OPERATOR)" ]; then \
		echo "Set OPERATOR to one or more of: rabbitmq clickhouse cnpg eck keycloak mariadb redis strimzi starrocks starrocks-shared (or 'all')."; \
		echo "  make test-e2e-operator OPERATOR=rabbitmq"; \
		echo "See test/e2e/README.md for the resource footprint of each case."; \
		exit 1; \
	fi

.PHONY: test-e2e-operator
test-e2e-operator: check-operator-arg setup-test-e2e manifests generate fmt vet ## Run operator integration e2e tests. Usage: make test-e2e-operator OPERATOR=cnpg
	KIND=$(KIND) KIND_CLUSTER=$(KIND_CLUSTER) OPERATORS=$(OPERATOR) E2E_REUSE=$(E2E_REUSE) \
		go test -tags='e2e operators' ./test/e2e/ -v -ginkgo.v \
		-ginkgo.focus='Operator Integration' -ginkgo.silence-skips -timeout $(E2E_OPERATOR_TIMEOUT)

.PHONY: lint
lint: golangci-lint helm-rbac-check ## Run golangci-lint linter and verify Helm chart RBAC rules.
	"$(GOLANGCI_LINT)" run

.PHONY: helm-lint
helm-lint: helm ## Lint the Helm chart.
	"$(HELM)" lint charts/lightsout

GENERATED_PATHS = ':(glob)api/**/zz_generated.*' config/crd/bases/ config/rbac/ charts/lightsout/crds/

.PHONY: verify-generated
verify-generated: generate helm-crds ## Fail if generated code or the chart CRDs differ from the committed files.
	git diff --exit-code -- $(GENERATED_PATHS)
	@untracked=$$(git ls-files --others --exclude-standard -- $(GENERATED_PATHS)); \
	if [ -n "$$untracked" ]; then echo "Generated files not added to git:"; echo "$$untracked"; exit 1; fi

# Commit range for secrets-scan. CI sets it to the pull request commits.
SECRETS_RANGE ?= origin/main..HEAD

.PHONY: secrets-scan
secrets-scan: gitleaks ## Scan the commits in SECRETS_RANGE for secrets.
	"$(GITLEAKS)" git --redact --verbose --log-opts="$(SECRETS_RANGE)"

.PHONY: govulncheck
govulncheck: ## Report known vulnerabilities that the code reaches.
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	"$(GOLANGCI_LINT)" run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	"$(GOLANGCI_LINT)" config verify

# Every dependency must stay compatible with this project's Apache-2.0 license.
# "forbidden" and "restricted" cover the copyleft families (GPL, AGPL, LGPL) whose
# terms would reach into this codebase. "reciprocal" covers MPL and CDDL, which are
# weaker but still place conditions on the files they touch.
.PHONY: license-check
license-check: go-licenses ## Fail if any dependency carries a copyleft license.
	"$(GO_LICENSES)" check ./... \
		--disallowed_types=forbidden,restricted,reciprocal

.PHONY: license-report
license-report: go-licenses ## Print every dependency and its license as CSV.
	@"$(GO_LICENSES)" csv ./...

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	go build -o bin/manager cmd/main.go

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host.
	go run ./cmd/main.go

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	# Prefer Dockerfile.local for local builds (supports building from source)
	if [ -f Dockerfile.local ]; then \
		$(CONTAINER_TOOL) build -f Dockerfile.local -t ${IMG} .; \
	else \
		$(CONTAINER_TOOL) build -t ${IMG} .; \
	fi

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	# copy existing Dockerfile and insert --platform=${BUILDPLATFORM} into Dockerfile.cross, and preserve the original Dockerfile
	sed -e '1 s/\(^FROM\)/FROM --platform=\$$\{BUILDPLATFORM\}/; t' -e ' 1,// s//FROM --platform=\$$\{BUILDPLATFORM\}/' Dockerfile > Dockerfile.cross
	- $(CONTAINER_TOOL) buildx create --name lightsout-builder
	$(CONTAINER_TOOL) buildx use lightsout-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --tag ${IMG} -f Dockerfile.cross .
	- $(CONTAINER_TOOL) buildx rm lightsout-builder
	rm Dockerfile.cross

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/default > dist/install.yaml

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" apply -f -; else echo "No CRDs to install; skipping."; fi

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	@out="$$( "$(KUSTOMIZE)" build config/crd 2>/dev/null || true )"; \
	if [ -n "$$out" ]; then echo "$$out" | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -; else echo "No CRDs to delete; skipping."; fi

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && "$(KUSTOMIZE)" edit set image controller=${IMG}
	"$(KUSTOMIZE)" build config/overlays/with-certmanager | "$(KUBECTL)" apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	"$(KUSTOMIZE)" build config/overlays/with-certmanager | "$(KUBECTL)" delete --ignore-not-found=$(ignore-not-found) -f -

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p "$(LOCALBIN)"

## Tool Binaries
KUBECTL ?= kubectl
KIND ?= kind
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
GO_LICENSES ?= $(LOCALBIN)/go-licenses
GITLEAKS ?= $(LOCALBIN)/gitleaks
HELM ?= $(LOCALBIN)/helm

## Tool Versions
KUSTOMIZE_VERSION ?= v5.8.3
CONTROLLER_TOOLS_VERSION ?= v0.23.0

#ENVTEST_VERSION is the version of controller-runtime release branch to fetch the envtest setup script (i.e. release-0.20)
ENVTEST_VERSION ?= $(shell v='$(call gomodver,sigs.k8s.io/controller-runtime)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_VERSION manually (controller-runtime replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?([0-9]+)\.([0-9]+).*/release-\1.\2/')

#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell v='$(call gomodver,k8s.io/api)'; \
  [ -n "$$v" ] || { echo "Set ENVTEST_K8S_VERSION manually (k8s.io/api replace has no tag)" >&2; exit 1; }; \
  printf '%s\n' "$$v" | sed -E 's/^v?[0-9]+\.([0-9]+).*/1.\1/')

GOLANGCI_LINT_VERSION ?= v2.16.0
GO_LICENSES_VERSION ?= v2.0.1
# Keep GITLEAKS_VERSION in sync with the gitleaks rev in .pre-commit-config.yaml.
GITLEAKS_VERSION ?= v8.30.1
GOVULNCHECK_VERSION ?= v1.11.0
# Keep HELM_VERSION in sync with azure/setup-helm in .github/workflows/main-release.yml.
HELM_VERSION ?= v4.3.3

# KIND_NODE_VERSION pins the Kind node image for e2e (e.g. v1.37.0). Empty = kind binary default.
# Set to match ENVTEST_K8S_VERSION once the installed kind binary publishes that node image.
KIND_NODE_VERSION ?=
.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@"$(ENVTEST)" use $(ENVTEST_K8S_VERSION) --bin-dir "$(LOCALBIN)" -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

.PHONY: go-licenses
go-licenses: $(GO_LICENSES) ## Download go-licenses locally if necessary.
$(GO_LICENSES): $(LOCALBIN)
	$(call go-install-tool,$(GO_LICENSES),github.com/google/go-licenses/v2,$(GO_LICENSES_VERSION))

.PHONY: gitleaks
gitleaks: $(GITLEAKS) ## Download gitleaks locally if necessary.
$(GITLEAKS): $(LOCALBIN)
	$(call go-install-tool,$(GITLEAKS),github.com/zricethezav/gitleaks/v8,$(GITLEAKS_VERSION))

.PHONY: helm
helm: $(HELM) ## Download helm locally if necessary.
$(HELM): $(LOCALBIN)
	@[ -f "$(HELM)-$(HELM_VERSION)" ] && [ "$$(readlink -- "$(HELM)" 2>/dev/null)" = "$(HELM)-$(HELM_VERSION)" ] || { \
	set -e; \
	platform=$$(go env GOOS)-$$(go env GOARCH); \
	echo "Downloading helm $(HELM_VERSION)"; \
	curl -fsSL "https://get.helm.sh/helm-$(HELM_VERSION)-$$platform.tar.gz" | tar -xzO "$$platform/helm" > "$(HELM)-$(HELM_VERSION)"; \
	chmod +x "$(HELM)-$(HELM_VERSION)"; \
	} ;\
	ln -sf "$$(realpath "$(HELM)-$(HELM_VERSION)")" "$(HELM)"

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] && [ "$$(readlink -- "$(1)" 2>/dev/null)" = "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f "$(1)" ;\
GOBIN="$(LOCALBIN)" go install $${package} ;\
mv "$(LOCALBIN)/$$(basename "$(1)")" "$(1)-$(3)" ;\
} ;\
ln -sf "$$(realpath "$(1)-$(3)")" "$(1)"
endef

define gomodver
$(shell go list -m -f '{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}' $(1) 2>/dev/null)
endef
