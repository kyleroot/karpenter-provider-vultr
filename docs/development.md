---
title: Development
weight: 9
---

# Development

Requires Go 1.26.12 or later. Go downloads the right toolchain on first build. The `Dockerfile` builds the image with Go 1.27.

| Command | What it does |
|---|---|
| `make build` | Builds the controller into `bin/` |
| `make generate` | Regenerates the CRD and deepcopy code |
| `make test` | Unit, property and integration tests. Downloads a local test API server on first use. |
| `make test-scripts` | Tests of the scripts in `hack/` against a fake Vultr API. Part of `make test`. Needs Python 3. |
| `make test-unit` | Only the tests that need no API server |
| `make fuzz` | Fuzzes all input parsers (`FUZZTIME ?= 10s` per target) |
| `make chart-lint` | Lints and renders the Helm chart, and checks its feature gates, image tag and notices |
| `make chart-test` | Installs the Helm chart on a throwaway local cluster and checks that the controller runs; see [The chart on a local cluster](#the-chart-on-a-local-cluster). Needs Docker, `kubectl` and OpenSSL, and `make chart-test-images` first. |
| `make chart-publish TAG=v1.2.3` | Pushes the Helm chart to GitHub's container registry, if that is the chart's version. The `image` workflow does this for a version tag; see [Making a release](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/releases.md#making-a-release) |
| `make alerts-check` | Checks the example alert rules in [Monitoring](monitoring.md#example-alerts) with `promtool`, and tests when each one fires. Needs Python 3. |
| `make e2e-lint` | Checks the live test scenario files, without a cluster |
| `make docs`, `make docs-serve` | Builds or previews this documentation site with [Hugo](https://gohugo.io). The layout and stylesheet are in `website/`. |
| `make docs-check` | Checks the site against [its policies](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/README.md): links, structure, contrast, no scripts. `make docs-check-links` also requests every external link. |
| `make vuln` | Runs `govulncheck`: known vulnerabilities in the Go release and the modules this code calls. CI runs it on every change and once a day |
| `make verify` | Regenerates code and CRDs, vets, lints the chart, and fails if generated files were out of date |

## How the project is tested

No test below the last row needs a Vultr account or costs anything.

| Layer | Where | What it covers |
|---|---|---|
| Unit tests | Beside each package | Individual behaviours, including responses recorded from the real Vultr API |
| Property tests | Beside each package, using [rapid](https://pgregory.net/rapid) | Rules that must hold for any input: allocatable never exceeds capacity; the cheapest plan that fits is the one launched; taints reach the pool exactly once |
| State-machine properties | `pkg/providers/instance/vke`, `pkg/controllers/garbagecollection` | Random sequences of create, delete, crash, lost response and API failure against the fake Vultr API. They check that a NodeClaim never has two nodes, that no pool is created while one of its kind can grow, that no node outlives its NodeClaim and none is removed that a NodeClaim has, and that pools Karpenter does not own are never touched. |
| Model | `test/model` | TLA+ models of how nodes of shared pools are handed out and removed, checked over every order of events within small bounds. They are run by hand and check the design, not the code. |
| Fuzzing | `pkg/vultr`, `pkg/providers/instance`, `pkg/providers/instancetype`, `pkg/controllers/nodeclass`, `pkg/operator/options` | External and user-supplied inputs: Vultr JSON decoders, `Retry-After` headers, API error matching, provider IDs, kubelet eviction strings, `userData` validation, and environment variables |
| Integration | `test/integration` | Karpenter's real scheduler, registration, consolidation, drift, expiry, disruption budgets and garbage collection, with this provider, and a controller restart in the middle of a launch, against a local Kubernetes API server and the fake Vultr API. It also applies the manifests in the [guides](guides/_index.md) and runs the scheduler over them. CI runs it on every Kubernetes minor VKE offers. |
| Chart | `test/chart` | The Helm chart, installed on a local cluster beside a fake Vultr API: the controller starts and keeps running with the chart's permissions. No node is launched. |
| Alert rules | `test/alerts` | The example alert rules, taken from the [Monitoring](monitoring.md#example-alerts) page: `promtool` checks them and plays made-up series to them, such as a long outage and a short run of errors. |
| Live | `test/e2e`, `hack/test-cluster` | Twenty-five scenarios run with [Chainsaw](https://kyverno.github.io/chainsaw/) against a real VKE cluster: scale up and down, scheduling, storage, consolidation, drift, and lifecycle. The whole suite of 22 last ran on 2026-12-31, three times, with the chart installed in the cluster: 21 passed, 21, and 20. The other three, for GPU plans and NodeOverlays, run only when asked for. Those for NodeOverlays passed the same day; the one for GPU plans did not, because its node did not register in time. [The live test plan](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/PLAN.md) lists every scenario with its last result, and the observations made by hand. |

**Every new feature lands with property tests**, not only examples. When a property fails, rapid prints the smallest sequence that breaks it.

### Continuous integration

Every push and pull request runs, side by side: formatting and the build; `make verify`; `make alerts-check`; `make e2e-lint`; `make test` against each Kubernetes minor version VKE offers; `make fuzz`; an image build; and `make chart-test`. A separate workflow runs `make vuln` on every change and once a day. [Dependabot](https://docs.github.com/en/code-security/dependabot) proposes updates to Go modules, GitHub Actions and the image base each week; it leaves the Kubernetes libraries on the minor version Karpenter core builds against. The live suite runs only when started by hand, since it spends money.

The `image` workflow publishes the controller image to GitHub's container registry for every push to `main`, tagged `sha-` and the first seven characters of the commit, and for version tags, with which it publishes the Helm chart too. The `sha-` images are for testing: they are published without waiting for the checks above, and anyone can pull them. A pull request publishes nothing.

The `review` workflow has a language model (Gemini Helium) read each pull request when it is opened, and post its findings as a comment. It is advice for the author and the maintainer, and approves nothing. It is skipped for a pull request from a fork, which cannot be given the key.

### Testing requirements

Which of these layers a change needs, and the rules for runs against a real cluster, are in the [testing policy](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/testing.md). In short: unit tests for every change in behaviour, property tests for every new feature, a fuzz target for every parser of outside input, an integration spec for anything that touches Karpenter core, and a live scenario for what only VKE can show.

### The fake Vultr API

`pkg/fake` is an in-memory Vultr API. It can grow a pool and delete single nodes as VKE was seen to do on 2026-12-26, delay a node's appearance, keep a pool pending, refuse to delete a pending pool or node as the real API does, run out of stock, enforce a pool cap, and fail any call either before or after it takes effect. The last is what lets tests cover "the pool was created but the response was lost".

The fake API is the Vultr side only. For the Kubernetes side of what VKE does, `fake.NodeFor` builds the Node that VKE registers for a pool, with the pool's labels and taints, and `fake.ReapplyPoolTaints` puts a pool's taints back on a node as VKE does shortly after it joins, and on every node while the pool grows. The registration specs in `test/integration` use both. `NeverActive` on the fake makes new pools stay pending for ever, as one did on VKE on 2026-12-22. `SetRefusesDelete` makes the fake refuse to delete a pool that is `active`, with the answer VKE gave that day.

When the real API turns out to behave differently from the fake, the fake is corrected and the difference becomes a test.

### The chart on a local cluster

`make chart-test` creates a [kind](https://kind.sigs.k8s.io) cluster with two workers and installs the chart on it as [Installation](installation.md) says, with its two replicas. The Vultr API is `test/chart/fakevultr`, which serves `pkg/fake` over HTTPS, accepts one made-up key, and refuses any request it does not know. The cluster is deleted afterwards.

**It shows** that:

- the image runs, and the CRDs and the controller install;
- both replicas become ready on different nodes, one holds the leader lease, and neither restarts while it is watched (100 seconds);
- probes and metrics answer;
- the key in the Secret is the one the controller sends;
- the chart's permissions cover start-up, the regular work, events, and lifting finalizers: nothing is logged as forbidden, and no error is logged, except the one line of a replica that finds the leader lease just created by the other;
- `examples/default.yaml` is accepted and becomes Ready;
- with the `NodeOverlay` feature gate on, a NodeOverlay becomes Ready;
- everything can be removed again.

**It does not show** anything about VKE: how it behaves, its networking, storage or timing, or whether a node joins. No node is launched, so the permissions that are used only then (binding a node to its NodeClaim, evicting pods, removing a node) are not exercised. The fake knows only what has been seen of the Vultr API so far. The ServiceMonitor is not installed. The [live test plan](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/PLAN.md) covers what needs a real cluster.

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

The controller serves its metrics on `localhost:8080/metrics`; `hack/e2e/metrics.py` saves them and reports what a run did (see [Monitoring](monitoring.md#during-a-live-test-run)).

Then apply `examples/default.yaml` and a workload, as in [Installation](installation.md#scale-up).

Destroy the cluster when done, and check the Vultr console for anything left.

## Environment variables

The chart sets these from its values, except `VULTR_API_URL`.

| Variable | Meaning |
|---|---|
| `VULTR_API_KEY` | The Vultr API key. Required. |
| `VKE_CLUSTER_ID` | The VKE cluster's id. Required. |
| `VKE_NODE_POOL_QUOTA` | Most node pools the cluster may hold. Unset means no check. |
| `VULTR_ALLOWED_PLAN_TYPES` | Plan families to offer, comma-separated |
| `VM_MEMORY_OVERHEAD_PERCENT` | Share of plan memory assumed unavailable, from 0 up to 1 |
| `VULTR_API_URL` | For tests only: the root of another API to use in place of `https://api.vultr.com/v2`. **The API key is sent there.** Only an `https://` address is accepted, without a user name, query or fragment; there is no exception for `http`. The controller logs the address when it starts. The chart has no value for it: set it through `controller.env`. To have the controller trust a test certificate, set `SSL_CERT_FILE`. |

Karpenter core's own settings (log level, batching, feature gates) are in [its documentation](https://karpenter.sh/docs/reference/settings/).

## Contributing

Issues and pull requests are welcome; [CONTRIBUTING.md](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/CONTRIBUTING.md) is the short version. The project's [policies](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/README.md) say what a change needs: tests, security and dependencies, compatibility, and the rules for this site. Please run `make verify` and `make test` before sending a change (and `make docs-check` for a change to the documentation), and include property tests for new behaviour. Never put a Vultr API key, a kubeconfig or Terraform state in a commit.
