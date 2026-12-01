CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1
SETUP_ENVTEST := go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.24
ENVTEST_K8S_VERSION := 1.36.x
HELM := go run helm.sh/helm/v3/cmd/helm@v3.19.0
CHART := charts/karpenter-provider-vultr
CHAINSAW := go run github.com/kyverno/chainsaw@v0.2.15
# Which live tests to run: all=true, smoke=true, or category=<name>.
E2E_SELECTOR := all=true

.PHONY: all generate build test test-unit fuzz vet verify chart-crds chart-lint docs docs-serve e2e e2e-lint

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

chart-crds: ## Copy the CRDs (core's and the provider's) into the Helm chart
	cp "$$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)"/pkg/apis/crds/*.yaml $(CHART)/crds/
	cp pkg/apis/crds/*.yaml $(CHART)/crds/
	chmod u+w $(CHART)/crds/*.yaml

chart-lint: ## Lint the Helm chart and render it once
	$(HELM) lint $(CHART) --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example
	$(HELM) template karpenter $(CHART) --namespace karpenter --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example > /dev/null

verify: generate chart-crds vet chart-lint ## Fail if generated files are out of date
	git diff --exit-code -- pkg/apis $(CHART)/crds

docs: ## Build the documentation site into website/public
	cd website && hugo --gc --minify

docs-serve: ## Preview the documentation site at http://localhost:1313
	cd website && hugo server

e2e: ## Run the live end-to-end suite against the cluster in KUBECONFIG (costs money; see test/e2e/README.md)
	@test -n "$$VULTR_API_KEY" -a -n "$$VKE_CLUSTER_ID" || { echo "VULTR_API_KEY and VKE_CLUSTER_ID must be set; see test/e2e/README.md"; exit 2; }
	$(CHAINSAW) test test/e2e --config .chainsaw.yaml --selector $(E2E_SELECTOR)

e2e-lint: ## Check the end-to-end scenario files, without a cluster
	$(CHAINSAW) lint configuration -f .chainsaw.yaml
	@for f in test/e2e/*/chainsaw-test.yaml; do $(CHAINSAW) lint test -f $$f || exit 1; done
