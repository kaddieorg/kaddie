# Kaddie build, test and lint targets.
#
# Every target runs under bash: Git Bash on Windows, bash in CI. Tools are
# installed into ./bin at pinned versions so local runs match CI.

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help
MAKEFLAGS += --no-print-directory

# --- Versions ---------------------------------------------------------------

CONTROLLER_TOOLS_VERSION ?= v0.23.0
GOLANGCI_LINT_VERSION    ?= v2.15.0
SETUP_ENVTEST_VERSION    ?= v0.25.3
BUF_VERSION               ?= v1.75.0
PROTOC_GEN_GO_VERSION     ?= v1.36.11
PROTOC_GEN_GO_GRPC_VERSION ?= v1.6.2
# Minimum supported Kubernetes (base §13). envtest always runs against it.
ENVTEST_K8S_VERSION      ?= 1.28.x

# --- Paths and helpers ------------------------------------------------------

ROOT     := $(abspath .)
LOCALBIN := $(ROOT)/bin
EXE      := $(if $(filter Windows_NT,$(OS)),.exe,)

CONTROLLER_GEN := $(LOCALBIN)/controller-gen$(EXE)
GOLANGCI_LINT  := $(LOCALBIN)/golangci-lint$(EXE)
SETUP_ENVTEST  := $(LOCALBIN)/setup-envtest$(EXE)
BUF            := $(LOCALBIN)/buf$(EXE)
PROTOC_GEN_GO  := $(LOCALBIN)/protoc-gen-go$(EXE)
PROTOC_GEN_GO_GRPC := $(LOCALBIN)/protoc-gen-go-grpc$(EXE)

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X github.com/kaddieorg/kaddie/pkg/version.Version=$(VERSION) \
           -X github.com/kaddieorg/kaddie/pkg/version.Commit=$(COMMIT)

comma := ,
# FOCUS is a comma-separated list of spec test IDs or test names, for example
# FOCUS=T6,T43,T53 or FOCUS=oidc-spike. It becomes a case-insensitive -run
# regex matching any underscore-separated part of a test function's name, so
# TestT9_GT6_GT40_StatusWrites runs for FOCUS=T9 and for FOCUS=GT40.
FOCUS ?=
FOCUS_RE := $(subst -,_,$(subst $(comma),|,$(FOCUS)))
RUN_FLAG := $(if $(FOCUS),-run '(?i)^Test(.*_)?($(FOCUS_RE))(_|$$)',)
# PKG narrows `make test` to some packages, e.g. PKG=./pkg/proposal/...
PKG ?= ./...

# kind cluster used by e2e tests.
K8S          ?= 1.28
KIND_CLUSTER ?= kaddie-e2e

# Component images: one Dockerfile builds any cmd/ binary.
IMAGE_REPO ?= ghcr.io/kaddieorg
IMAGE_TAG  ?= $(VERSION)
COMPONENT  ?=
# GO_TAGS stays empty in a release build; only the e2e agent image sets it.
GO_TAGS    ?=
IMAGE      = $(IMAGE_REPO)/$(COMPONENT):$(IMAGE_TAG)

WEB_DIR      := web
WEB_EMBED    := cmd/kaddie-ui/dist
WEB_MODULES  := $(WEB_DIR)/node_modules/.package-lock.json

##@ General

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make <target>\n"} \
	  /^[a-zA-Z0-9_-]+:.*?##/ { printf "  %-16s %s\n", $$1, $$2 } \
	  /^##@/ { printf "\n%s\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Development

.PHONY: build
build: ## Build every component binary into ./dist.
	@mkdir -p dist
	go build -trimpath -ldflags "$(LDFLAGS)" -o dist/ ./cmd/...

.PHONY: generate
generate: $(CONTROLLER_GEN) ## Regenerate deepcopy code and the CRDs in charts/kaddie/templates/crds.
	$(CONTROLLER_GEN) object paths=./pkg/apis/v1alpha1
	$(CONTROLLER_GEN) crd:crdVersions=v1 paths=./pkg/apis/v1alpha1 output:crd:artifacts:config=charts/kaddie/templates/crds
	go run ./hack/crdpost charts/kaddie/templates/crds

.PHONY: generate-proto
generate-proto: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC) ## Regenerate pkg/sessionstore/storepb from proto/.
	$(BUF) lint proto
	$(BUF) generate proto --template proto/buf.gen.yaml

# The store protocol must stay compatible with the last release, because
# kaddie-sessions and its store sidecar roll at different times on upgrade.
# AGAINST defaults to the newest release tag reachable from HEAD's parent (so a
# tagged commit compares with the release before it), and with no release yet
# there is nothing to compare.
AGAINST ?= $(shell git describe --tags --abbrev=0 --match 'v[0-9]*' --exclude '*-*' HEAD^ 2>/dev/null)

.PHONY: buf-breaking
buf-breaking: $(BUF) ## Check proto/ for breaking changes against the last release tag (AGAINST=vX.Y.Z overrides).
	@if [ -z "$(AGAINST)" ]; then echo "buf-breaking: no release tag yet, nothing to compare"; \
	else echo "buf-breaking: against $(AGAINST)"; $(BUF) breaking proto --against '.git#tag=$(AGAINST),subdir=proto'; fi

.PHONY: fmt
fmt: $(GOLANGCI_LINT) ## Format Go code.
	$(GOLANGCI_LINT) fmt ./...

.PHONY: lint
lint: $(GOLANGCI_LINT) ## Run golangci-lint, and ESLint for web/ when its node_modules are installed (make test-spa always does).
	$(GOLANGCI_LINT) run ./...
	@if [ -d $(WEB_DIR)/node_modules ]; then (cd $(WEB_DIR) && npm run lint); fi

.PHONY: web
web: ## Build the SPA and copy it into cmd/kaddie-ui/dist (overwrites the placeholder index.html).
	cd $(WEB_DIR) && npm ci && npm run build
	rm -rf $(WEB_EMBED)
	mkdir -p $(WEB_EMBED)
	cp -R $(WEB_DIR)/dist/. $(WEB_EMBED)/

.PHONY: web-clean
web-clean: ## Remove the SPA build from cmd/kaddie-ui/dist and restore the placeholder index.html.
	git clean -fdXq -- $(WEB_EMBED)
	git checkout -- $(WEB_EMBED)/index.html

$(WEB_MODULES): $(WEB_DIR)/package.json $(WEB_DIR)/package-lock.json
	cd $(WEB_DIR) && npm ci

.PHONY: tidy
tidy: ## Run go mod tidy.
	go mod tidy

##@ Tests

.PHONY: test
test: ## Run unit tests (go test). PKG=... narrows the packages.
	go test -count=1 $(PKG)
	go test -count=1 -tags adversarialprompts ./prompts/...

.PHONY: test-timing
# Wall-clock bounds from the spec, run as the only test binary so the time is
# the code's and not the load of other packages' tests.
test-timing: ## Run the spec's wall-clock tests (HS4 rebuild) alone.
	KADDIE_TIMING_TESTS=1 go test -count=1 -run '^TestHS4_RebuildOfAThousandSessions' -v ./pkg/sessions/rebuild/

.PHONY: test-envtest
test-envtest: $(SETUP_ENVTEST) envtest-clean ## Run CRD/CEL tests against a real 1.28 kube-apiserver. FOCUS=crd narrows them.
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN)/k8s -p path)" \
	  go test -count=1 -tags envtest ./test/envtest/... $(RUN_FLAG) -v

.PHONY: vendor-openapi
vendor-openapi: $(SETUP_ENVTEST) envtest-clean ## Re-record pkg/proposal/schema/openapi from a real 1.28 kube-apiserver.
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN)/k8s -p path)" \
	  go run ./hack/vendor-openapi

.PHONY: envtest-clean
envtest-clean: ## Stop etcd and kube-apiserver left running by interrupted envtest runs.
	bash test/infra/envtest-clean.sh

.PHONY: chart-test
# helm lint can't pass --api-versions, so it lints with tls.mode=existing; the
# render tests cover the default cert-manager mode.
chart-test: ## helm lint plus render tests, with GitOps on and off.
	helm lint charts/kaddie --set tls.mode=existing
	helm lint charts/kaddie --set tls.mode=existing --set gitops.enabled=true
	go test -count=1 ./test/chart/...

.PHONY: e2e
e2e: ## Run kind e2e tests (cluster from kind-up). FOCUS=T6,T43 narrows them.
	KIND_CLUSTER=$(KIND_CLUSTER) go test -count=1 -tags e2e -timeout 30m ./test/e2e/... $(RUN_FLAG) -v

.PHONY: traceability
traceability: ## Check test/TRACEABILITY.md against the tests that claim spec IDs.
	go run ./hack/traceability

##@ SPA

.PHONY: test-spa
test-spa: $(WEB_MODULES) ## Lint, typecheck, unit-test and build the SPA, then check the build against the CSP.
	cd $(WEB_DIR) && npm run lint && npm run typecheck && npm test && npm run build && npm run check-csp

##@ Clusters

.PHONY: kind-up
kind-up: ## Create the e2e kind cluster (K8S=1.28 or K8S=latest), with OIDC and audit logging.
	bash test/infra/kind-up.sh "$(K8S)" "$(KIND_CLUSTER)"

.PHONY: kind-down
kind-down: ## Delete the e2e kind cluster and the mock OIDC issuer.
	bash test/infra/kind-down.sh "$(KIND_CLUSTER)"

.PHONY: image
image: $(if $(filter kaddie-ui,$(COMPONENT)),web) ## Build a component image. COMPONENT=kaddie-sessions (a cmd/ directory name); kaddie-ui builds the SPA first.
	@test -n "$(COMPONENT)" || { echo "COMPONENT is required, e.g. make image COMPONENT=kaddie-sessions" >&2; exit 2; }
	docker build -f build/Dockerfile --build-arg COMPONENT=$(COMPONENT) \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg GO_TAGS=$(GO_TAGS) -t $(IMAGE) .

.PHONY: kind-load
kind-load: ## Load a built component image into the e2e kind cluster. COMPONENT=kaddie-sessions.
	@test -n "$(COMPONENT)" || { echo "COMPONENT is required, e.g. make kind-load COMPONENT=kaddie-sessions" >&2; exit 2; }
	kind load docker-image $(IMAGE) --name $(KIND_CLUSTER)

##@ Tools

.PHONY: tools
tools: $(CONTROLLER_GEN) $(GOLANGCI_LINT) $(SETUP_ENVTEST) $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC) ## Install pinned tools into ./bin.

$(CONTROLLER_GEN):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

$(GOLANGCI_LINT):
	GOBIN=$(LOCALBIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(SETUP_ENVTEST):
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@$(SETUP_ENVTEST_VERSION)

$(BUF):
	GOBIN=$(LOCALBIN) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)

$(PROTOC_GEN_GO):
	GOBIN=$(LOCALBIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)

$(PROTOC_GEN_GO_GRPC):
	GOBIN=$(LOCALBIN) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)
