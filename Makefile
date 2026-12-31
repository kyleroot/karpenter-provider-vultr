CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1
SETUP_ENVTEST := go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.24
ENVTEST_K8S_VERSION := 1.36.x
HELM := go run helm.sh/helm/v3/cmd/helm@v3.19.0
CHART := charts/karpenter-provider-vultr
KIND := go run sigs.k8s.io/kind@v0.33.0
CHAINSAW := go run github.com/kyverno/chainsaw@v0.2.15
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@v1.11.0
# Prometheus 3.17.0: its Go module numbers releases 0.<major><minor>.<patch>.
PROMTOOL := go run github.com/prometheus/prometheus/cmd/promtool@v0.317.0
# Which live tests to run: all=true, smoke=true, or category=<name>.
E2E_SELECTOR := all=true

.PHONY: all generate build test test-unit test-scripts fuzz vet vuln verify chart-crds chart-notices chart-lint chart-publish chart-test-images fake-vultr-image chart-test docs docs-serve docs-check docs-check-links alerts-check e2e e2e-lint

all: generate build test

generate: ## Regenerate deepcopy code and CRDs
	$(CONTROLLER_GEN) object:headerFile=hack/boilerplate.go.txt paths=./pkg/apis/...
	$(CONTROLLER_GEN) crd paths=./pkg/apis/... output:crd:artifacts:config=pkg/apis/crds

build: ## Build the controller binary into bin/
	go build -o bin/controller ./cmd/controller

vet:
	go vet ./...

vuln: ## Report known vulnerabilities in the code this project calls
	$(GOVULNCHECK) ./...

test: test-scripts ## Run unit, property and integration tests (downloads a test API server on first use)
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" go test ./...

test-unit: test-scripts ## Run the tests that need no API server
	go test ./pkg/...

test-scripts: ## Test the scripts in hack/ against a fake Vultr API
	python3 -m unittest discover -s hack/tests -p 'test_*.py'

FUZZTIME ?= 10s
fuzz: ## Fuzz all input parsers
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzDecodePlansPage -fuzztime $(FUZZTIME)
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzParseRetryAfter -fuzztime $(FUZZTIME)
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzAPIErrorIs -fuzztime $(FUZZTIME)
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzDecodeNodePools -fuzztime $(FUZZTIME)
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzPlanGPUs -fuzztime $(FUZZTIME)
	go test ./pkg/providers/instance/ -run '^$$' -fuzz FuzzParseProviderID -fuzztime $(FUZZTIME)
	go test ./pkg/providers/instancetype/ -run '^$$' -fuzz FuzzEvictionQuantity -fuzztime $(FUZZTIME)
	go test ./pkg/controllers/nodeclass/ -run '^$$' -fuzz FuzzValidateUserData -fuzztime $(FUZZTIME)
	go test ./pkg/operator/options/ -run '^$$' -fuzz FuzzFromEnv -fuzztime $(FUZZTIME)

chart-crds: ## Copy the CRDs (core's and the provider's) into the Helm chart
	cp "$$(go list -m -f '{{.Dir}}' sigs.k8s.io/karpenter)"/pkg/apis/crds/*.yaml $(CHART)/crds/
	cp pkg/apis/crds/*.yaml $(CHART)/crds/
	chmod u+w $(CHART)/crds/*.yaml

chart-notices: ## Copy LICENSE and NOTICE into the Helm chart
	cp LICENSE NOTICE $(CHART)/

chart-lint: ## Lint the Helm chart, render it, and check its feature gates, image tag and notices
	$(HELM) lint $(CHART) --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example
	$(HELM) template karpenter $(CHART) --namespace karpenter --set vultr.clusterID=example --set vultr.apiKey.existingSecret=example > /dev/null
	HELM="$(HELM)" test/chart/feature-gates.sh
	HELM="$(HELM)" test/chart/image-tag.sh
	HELM="$(HELM)" test/chart/notices.sh

chart-publish: ## Package the Helm chart and push it to GHCR, for the git tag in TAG (the image workflow does this)
	HELM="$(HELM)" hack/publish-chart.sh publish "$(TAG)"

chart-test-images: ## Build the images chart-test installs: the controller, and a fake Vultr API
	docker build -t karpenter-provider-vultr:ci .
	$(MAKE) fake-vultr-image

fake-vultr-image:
	@! go list -deps ./cmd/controller | grep -E 'pkg/fake|test/chart' || { echo "the controller depends on test code"; exit 1; }
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/fakevultr ./test/chart/fakevultr
	docker build -t fake-vultr:ci -f test/chart/Dockerfile .

chart-test: ## Install the chart on a throwaway local cluster (kind) against a fake Vultr API; needs the images
	KIND="$(KIND)" HELM="$(HELM)" test/chart/run.sh

verify: generate chart-crds chart-notices vet chart-lint ## Fail if generated files are out of date
	git diff --exit-code -- pkg/apis $(CHART)/crds $(CHART)/LICENSE $(CHART)/NOTICE

docs: ## Build the documentation site into website/public
	cd website && hugo --gc --minify

docs-check: ## Check the documentation site against policies/site
	hack/docs-check.py

docs-check-links: ## The same, and request every external link (needs the network)
	hack/docs-check.py --links

alerts-check: ## Check and test the example alert rules in docs/monitoring.md with promtool
	PROMTOOL="$(PROMTOOL)" hack/alerts-check.py

docs-serve: ## Preview the documentation site at http://localhost:1313
	cd website && hugo server

e2e: ## Run the live end-to-end suite against the cluster in KUBECONFIG (costs money; see test/e2e/README.md)
	@test -n "$$VULTR_API_KEY" -a -n "$$VKE_CLUSTER_ID" || { echo "VULTR_API_KEY and VKE_CLUSTER_ID must be set; see test/e2e/README.md"; exit 2; }
	@mkdir -p reports
	kubectl apply -f test/e2e/common/nodepool.yaml
	$(CHAINSAW) test test/e2e --config .chainsaw.yaml --selector $(E2E_SELECTOR)

e2e-lint: ## Check the end-to-end scenario files, without a cluster
	$(CHAINSAW) lint configuration -f .chainsaw.yaml
	@for f in test/e2e/*/chainsaw-test.yaml; do $(CHAINSAW) lint test -f $$f || exit 1; done
