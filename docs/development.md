---
title: Development
weight: 8
---

# Development

Requires Go 1.26.12 or later. Go downloads the right toolchain on first build. The `Dockerfile` builds the image with Go 1.27.

| Command | What it does |
|---|---|
| `make build` | Builds the controller into `bin/` |
| `make generate` | Regenerates the CRD and deepcopy code |
| `make test` | Unit, property and integration tests. Downloads a local test API server on first use. |
| `make test-unit` | Only the tests that need no API server |
| `make fuzz` | Fuzzes all input parsers (`FUZZTIME ?= 10s` per target) |
| `make chart-lint` | Lints and renders the Helm chart |
| `make e2e-lint` | Checks the live test scenario files, without a cluster |
| `make docs`, `make docs-serve` | Builds or previews this documentation site with [Hugo](https://gohugo.io). The layout and stylesheet are in `website/`. |
| `make vuln` | Runs `govulncheck`: known vulnerabilities in the Go release and the modules this code calls. CI runs it on every change and once a day |
| `make verify` | Regenerates code and CRDs, vets, lints the chart, and fails if generated files were out of date |

## How the project is tested

No test below the last row needs a Vultr account or costs anything.

| Layer | Where | What it covers |
|---|---|---|
| Unit tests | Beside each package | Individual behaviours, including responses recorded from the real Vultr API |
| Property tests | Beside each package, using [rapid](https://pgregory.net/rapid) | Rules that must hold for any input: allocatable never exceeds capacity; the cheapest plan that fits is the one launched; taints reach the pool exactly once |
| State-machine properties | `pkg/providers/instance/vke`, `pkg/controllers/garbagecollection` | Random sequences of create, delete, crash, lost response and API failure against the fake Vultr API. They check that a NodeClaim never has two nodes, that no pool outlives its NodeClaim, and that pools Karpenter does not own are never touched. |
| Fuzzing | `pkg/vultr`, `pkg/providers/instance`, `pkg/providers/instancetype`, `pkg/controllers/nodeclass`, `pkg/operator/options` | External and user-supplied inputs: Vultr JSON decoders, `Retry-After` headers, API error matching, provider IDs, kubelet eviction strings, `userData` validation, and environment variables |
| Integration | `test/integration` | Karpenter's real scheduler, consolidation, drift, expiry and garbage collection, with this provider, against a local Kubernetes API server and the fake Vultr API. CI runs it on every Kubernetes minor VKE offers. |
| Live | `test/e2e`, `hack/test-cluster` | Fourteen scenarios run with [Chainsaw](https://kyverno.github.io/chainsaw/) against a real VKE cluster: scale up and down, scheduling, storage, consolidation, drift, and lifecycle. First run on 2026-12-22 with the controller on a workstation, not yet with the chart installed; nine of thirteen scenarios passed and the rest were corrected afterwards; see [the suite's README](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/README.md). |

**Every new feature lands with property tests**, not only examples. When a property fails, rapid prints the smallest sequence that breaks it.

### Continuous integration

Every push and pull request runs, side by side: formatting and the build; `make verify`; `make e2e-lint`; `make test` against each Kubernetes minor version VKE offers; `make fuzz`; and an image build. A separate workflow runs `make vuln` on every change and once a day. [Dependabot](https://docs.github.com/en/code-security/dependabot) proposes updates to Go modules, GitHub Actions and the image base each week; it leaves the Kubernetes libraries on the minor version Karpenter core builds against. The live suite runs only when started by hand, since it spends money.

### Testing requirements

Use each layer for what it is best at:

- **Unit tests (required for every behaviour change):** cover concrete examples, edge cases, error paths, and payloads recorded from the real Vultr API. Aim for clear coverage of all branches introduced by a change; regression tests for bugs belong here (or as a minimized fuzz corpus entry).
- **Property tests with `rapid` (required for every new feature):** use when stating an invariant that should hold across broad input spaces (ordering, monotonicity, clamping, round-trips, set/map equivalence, idempotency). Use state-machine properties whenever code coordinates retries, crashes, async delays, or partial failures against the fake Vultr API.
- **Fuzz testing with Go native fuzzing (required for every input parser or boundary):** add a `Fuzz*` target whenever new code parses or validates untrusted/external data — HTTP responses or headers, JSON payloads, CRD string fields, environment variables, or ID/quantity formats — and wire it into `make fuzz`. Keep minimized crash inputs under `testdata/fuzz/`.
- **Integration tests (required for scheduling/controller interactions):** add an envtest spec under `test/integration/` when changing how the provider interacts with Karpenter core's scheduler, consolidation, drift, expiry, limits, or garbage collection.
- **Live e2e tests (required for VKE-only behaviour):** add a Chainsaw scenario under `test/e2e/` for anything the fake API cannot prove — real node provisioning, taints/labels on VKE nodes, CSI volumes, cloud-init/`userData`, out-of-band pool mutation, or finalizer/deletion timing. Every scenario should pass `make e2e-lint` before merge.

### The fake Vultr API

`pkg/fake` is an in-memory Vultr API. It can delay a node's appearance, keep a pool pending, refuse to delete a pending pool as the real API does, run out of stock, enforce a pool cap, and fail any call either before or after it takes effect. The last is what lets tests cover "the pool was created but the response was lost".

When the real API turns out to behave differently from the fake, the fake is corrected and the difference becomes a test.

## Running against a real cluster

[`hack/test-cluster`](https://github.com/kyleroot/karpenter-provider-vultr/tree/main/hack/test-cluster) holds Terraform for a small VKE cluster. **It spends money**: read its README first.

With the cluster up, the controller can run from your machine, with no image needed:

```sh
export KUBECONFIG=...                 # the test cluster's kubeconfig
kubectl apply --server-side -f charts/karpenter-provider-vultr/crds/
kubectl create namespace karpenter

make build
SYSTEM_NAMESPACE=karpenter DISABLE_LEADER_ELECTION=true \
VKE_CLUSTER_ID=... VULTR_API_KEY=... \
  bin/controller
```

Then apply `examples/default.yaml` and a workload, as in [Installation](installation.md#scale-up).

Destroy the cluster when done, and check the Vultr console for anything left.

## Environment variables

The chart sets these from its values.

| Variable | Meaning |
|---|---|
| `VULTR_API_KEY` | The Vultr API key. Required. |
| `VKE_CLUSTER_ID` | The VKE cluster's id. Required. |
| `VKE_NODE_POOL_QUOTA` | Most node pools the cluster may hold. Unset means no check. |
| `VULTR_ALLOWED_PLAN_TYPES` | Plan families to offer, comma-separated |
| `VM_MEMORY_OVERHEAD_PERCENT` | Share of plan memory assumed unavailable, from 0 up to 1 |

Karpenter core's own settings (log level, batching, feature gates) are in [its documentation](https://karpenter.sh/docs/reference/settings/).

## Contributing

Issues and pull requests are welcome. Please run `make verify` and `make test` before sending a change, and include property tests for new behaviour. Never put a Vultr API key, a kubeconfig or Terraform state in a commit.
