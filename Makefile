CONTROLLER_GEN := go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1

.PHONY: all generate build test fuzz vet verify

all: generate build test

generate: ## Regenerate deepcopy code and CRDs
	$(CONTROLLER_GEN) object:headerFile=hack/boilerplate.go.txt paths=./pkg/apis/...
	$(CONTROLLER_GEN) crd paths=./pkg/apis/... output:crd:artifacts:config=pkg/apis/crds

build: ## Build the controller binary into bin/
	go build -o bin/controller ./cmd/controller

vet:
	go vet ./...

test: ## Run unit, property and integration tests
	go test ./...

fuzz: ## Fuzz the plans decoder for 30 seconds
	go test ./pkg/vultr/ -run '^$$' -fuzz FuzzDecodePlansPage -fuzztime 30s

verify: generate vet ## Fail if generated files are out of date
	git diff --exit-code -- pkg/apis
