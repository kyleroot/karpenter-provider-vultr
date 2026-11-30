CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1
SETUP_ENVTEST := go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.24
ENVTEST_K8S_VERSION := 1.36.x

.PHONY: all generate build test test-unit fuzz vet verify

all: generate build test

generate: ## Regenerate deepcopy code and CRDs
	$(CONTROLLER_GEN) object:headerFile=hack/boilerplate.go.txt paths=./pkg/apis/...
	$(CONTROLLER_GEN) crd paths=./pkg/apis/... output:crd:artifacts:config=pkg/apis/crds

build: ## Build the controller binary into bin/
	go build -o bin/controller ./cmd/controller

vet:
	go vet ./...

test: ## Run unit, property and integration tests (downloads a test API server on first use)
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" go test ./...

test-unit: ## Run the tests that need no API server
	go test ./pkg/...

fuzz: ## Fuzz the plans decoder for 30 seconds
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzDecodePlansPage -fuzztime 30s

verify: generate vet ## Fail if generated files are out of date
	git diff --exit-code -- pkg/apis
