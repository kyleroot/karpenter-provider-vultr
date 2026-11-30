# Karpenter provider for Vultr (VKE): design

## Context

This project is a Karpenter cloud provider for Vultr, modelled on the AWS and Azure providers but much simpler. Karpenter picks a right-sized instance per pending pod, uses prices, consolidates and replaces drifted nodes. Vultr today only has the cluster autoscaler, which resizes hand-made VKE node pools and never chooses a plan.

Decisions so far (2026-11-29):

- **Target:** managed VKE clusters, through node pools. Raw instances on self-managed clusters are out of scope for now.
- **Audience:** public open source, Apache-2.0, at `github.com/kyleroot/karpenter-provider-vultr`.
- **Testing:** property-based tests (`pgregory.net/rapid`) are required alongside unit tests; each feature lands with its properties.
- **Test setup:** no Vultr account yet, so early work runs against a fake Vultr API.

Research findings that shape the design:

- Vultr documents no way to join a plain instance to VKE. Workers come only from node pools: one plan per pool, minimum one node, pools created and deleted by API.
- Mixed node sizes still work, because the provider creates one pool per node Karpenter asks for, each with the plan Karpenter chose. The Scaleway and DigitalOcean providers do exactly this; Linode's shares pools per plan and pays for it with about 300 lines of claim-and-lock code.
- Karpenter core is v1.15.1 (`karpenter.sh/v1`, Go 1.26.10, controller-runtime v0.24). The provider interface is ten methods; the kwok provider in the core repo is the wiring reference.
- Vultr has no zones, no spot on ordinary plans and no ARM. Prices, including per-region overrides, come from the public `GET /v2/plans`, but govultr's `Plan` struct drops the cost fields, so the provider decodes that response itself.
- The Vultr cloud controller sets providerID `vultr://<instance-id>`. A VKE node id appears to equal the instance id (two Vultr codebases rely on it; not documented).
- Prior art `crob1140/karpenter-provider-vultr` is small, self-managed only and never run on a real cluster. Read it, don't build on it.

## Design

### Pool strategy: one pool per NodeClaim

Each NodeClaim gets its own pool: `node_quantity=1`, `min_nodes=max_nodes=1`, `auto_scaler=false`, plan chosen by Karpenter.

- Ownership is recorded in the pool's `labels` map, all under `karpenter.ksroot.com/` (managed, nodeclaim, nodeclaim-uid, nodepool, pool-strategy), since tag character rules are unknown. A pool without the managed label is never modified or deleted, even if it carries a NodeClaim's uid.
- This removes node claiming, concurrent-create races and last-node handling. Delete is "delete the pool".
- A quota preflight (`VKE_NODE_POOL_QUOTA`, off by default until the real cap is known) refuses to create past the per-cluster pool cap and reports a plain retryable error, never a capacity error.
- The strategy sits behind an `instance.Provider` interface, so a shared-pool or raw-instance backend can be added later. The pool-strategy label lets strategies coexist.

### Repository layout (about 4k lines excluding tests)

- `cmd/controller/main.go`: wiring, following `kwok/main.go` in core.
- `pkg/apis/v1alpha1/`: `VultrNodeClass` type, status, labels; generated CRDs.
- `pkg/operator/options/`: flags and environment.
- `pkg/vultr/`: narrow `API` interface with its own small HTTP client, custom plans decode, shared rate limiter (API allows about 30 requests/s) and retry. It does not use govultr: the provider needs only seven endpoints, needs HTTP status codes that govultr's delete calls do not return, and must not retry a pool creation that may have taken effect.
- `pkg/providers/instance/`: the interface, plus `vke/` (pool create/find/delete, ownership, quota, error mapping).
- `pkg/providers/instancetype/`: catalogue, filtering, capacity and overhead, pricing.
- `pkg/cache/`: unavailable-offerings cache.
- `pkg/cloudprovider/`: the ten interface methods and drift.
- `pkg/controllers/`: NodeClass status, orphan-pool garbage collection, catalogue refresh.
- `pkg/fake/`: stateful fake Vultr API.
- `charts/`, `examples/`, `docs/`, `test/e2e/`.

### VultrNodeClass (`v1alpha1`, cluster-scoped)

- **Spec:** `tag` (VKE allows one per pool), `userData` (extra cloud-init), `vpcOnly`, and `kubelet` reservations used only to estimate allocatable.
- **Status:** `Ready` and `ValidationSucceeded` conditions, observed cluster version and region.
- **Cluster-level settings** (Helm values and env, not in the NodeClass): API key Secret, VKE cluster id (region discovered from it), pool cap and threshold, plan-type allowlist.
- **API group:** `karpenter.ksroot.com`, held in one constant. The project is not Vultr's, so it avoids `*.vultr.com`. The README carries a "community project, not affiliated with Vultr" notice.

### CloudProvider behaviour

- **Create:** require a Ready NodeClass; pick the cheapest available offering; look for an existing pool by NodeClaim UID (crash recovery, makes Create idempotent); otherwise preflight and create the pool. If the node id is not in the response, poll briefly, then return a retryable error. Return `vultr://<node-id>` with instance-type, zone, region and capacity-type labels and the NodeClass hash. Do not wait for Ready; core's registration does that.
- **Delete:** find the pool by UID, cross-check the providerID, delete the pool, and return not-found only once the pool is really gone.
- **Get / List:** owned pools that have a node id, one NodeClaim each. If VKE has replaced the node inside a pool, Get reports not-found so core retires the claim.
- **GetInstanceTypes:** cached catalogue minus unavailable offerings.
- **IsDrifted:** NodeClass hash mismatch, or a pool that no longer has quantity 1, autoscaler off and the expected plan.
- **Reboot:** not implemented (VKE "recycle" destroys and redeploys).
- **Errors:** plan-unavailable maps to an insufficient-capacity error and a roughly 3-minute unavailable-offerings entry; unrecognised 400s are logged, not guessed at.
- **Zone:** the region id is used as the zone value, as the Linode provider does. The Vultr CSI driver uses its own bare `region` key, so there is no collision.
- **Taints:** the pool carries the NodeClaim's lasting taints only. Startup taints and `karpenter.sh/unregistered` are not sent, because a pool taint may be re-applied by VKE after Karpenter removes it; core v1.15.1 registers nodes without the unregistered taint (it only logs an event). Revisit after the live spike.

### Instance catalogue

- Source: `GET /v2/plans` plus `GET /v2/regions/{id}/availability`, refreshed hourly and every 5 minutes respectively, serving the last good copy on failure.
- Filter: at least 1 vCPU and 2 GB, on-demand deployable, available in the cluster's region, type in the allowlist (default `vc2`, `vhf`, `vhp`, `voc`; GPU `vcg` opt-in; `vx1` and `vdm` excluded until checked on VKE).
- Price: the region's `location_cost` hourly rate if present, else `hourly_cost`.
- Capacity: plan vCPU, RAM less a VM overhead percentage, 110 pods, tiered kube-reserved, corrected later from real nodes' reported capacity.
- Every offering is `on-demand`.

### Deployment

- Two Helm charts (CRDs, controller), API key from a Secret, two replicas with leader election.
- The controller runs on a static, non-Karpenter VKE pool, which must exist; documented, with a node selector.
- Known limitation to document: the Vultr API key is account-wide.

### Testing

- **Fake Vultr API** with injectable latency, delayed node ids, errors and a pool cap.
- **Unit tests** per package.
- **Property tests (rapid)**, including a state machine that runs random create, delete, crash-restart and API-failure sequences and checks:
  - each NodeClaim maps to at most one pool node, and the reverse;
  - no owned pool survives without a NodeClaim once garbage collection settles;
  - Create retried after a crash at any point never yields a second node;
  - Delete converges to not-found and never touches a pool Karpenter doesn't own;
  - catalogue: allocatable never exceeds capacity, every offering has zone and capacity type, regional prices are applied.
- **Native fuzzing** for the plans decoder.
- **envtest** with core's `pkg/test/expectations` for controller integration.
- **Later:** the upstream e2e suites on a real cluster.

## Milestones

1. **Project setup (done 2026-11-29).** Repository, `README.md`, Apache-2.0 `LICENSE` and this design document.
2. **Scaffold (done 2026-11-29):** Go module, `VultrNodeClass` CRD, kwok-style wiring that compiles against core v1.15.1.
3. **Fake API and catalogue (done 2026-11-29)**, with properties and the decoder fuzz test. The fake covers plans and availability so far; its node-pool half lands with milestone 4. The catalogue is not yet wired into `GetInstanceTypes`, which needs the NodeClass lookup from milestone 4.
4. **VKE instance provider and CloudProvider (done 2026-11-29)**, with the state-machine properties. The catalogue is loaded once at start-up until the refresh controller of milestone 5 exists. Out-of-stock detection works against the fake only: the real API's error for it is unknown, so the client has no matcher yet.
5. **Controllers and envtest (done 2026-11-29):** NodeClass status, orphan-pool garbage collection, catalogue refresh, and an integration suite (`test/integration`) that runs core's scheduler and provisioner against the provider. There is no hash controller: drift compares the hash recorded on the NodeClaim with one computed from the NodeClass directly. Not done: a finalizer that keeps a NodeClass from being deleted while NodeClaims use it.
6. **Helm chart and docs (done 2026-11-29).** One chart, `charts/karpenter-provider-vultr`, adapted from core's reference chart, with the CRDs in its `crds/` directory; a separate CRD chart can follow if upgrades need it. `docs/install.md`, an example, and a `Dockerfile` that has not been built yet. The chart lints and renders but has not been installed anywhere.
7. **Live spike (needs a Vultr account).** `hack/test-cluster` holds the Terraform that creates and destroys the test cluster. Measure on a real VKE cluster:
   - maximum pools per cluster, and whether it can be raised;
   - whether the create response includes the node id, and how long until it appears;
   - whether node id = instance id = the providerID on the Node;
   - pool-create to Node-Ready time for three plans, and pool delete time;
   - whether VKE accepts `karpenter.sh/*` label and taint keys and re-applies them after removal;
   - real capacity, allocatable and max pods;
   - error bodies for an unavailable plan and for the pool cap;
   - whether PVs carry node affinity, and whether VKE replaces NotReady nodes;
   - whether a pool is listed immediately after it is created (the retry logic relies on it to avoid a second pool);
   - the pool `status` values, in particular while a pool is being deleted (the code assumes `deleting`), and the exact JSON of the pool and cluster responses.

   **Go:** cap of about 50 or more (or raisable), node id within about a minute, Ready in under about 5 minutes. **No-go on the cap** means switching to shared pools per plan or reconsidering raw instances.
8. **Apply spike results, live e2e, first release.**

Milestones 1 to 6 need no Vultr account. The spike is a small hourly cost (free control plane, a few small workers for an hour or two).

## Risks

- **Pool cap** is undocumented and is the main go/no-go.
- **Node creation time** through a pool may be noticeably slower than a bare instance.
- **Unknown VKE behaviours** (taint re-application, error strings, kubelet reservations) are kept behind options until the spike.
- **Hourly billing** makes aggressive consolidation churn costly; document sensible NodePool disruption settings.
- **Go toolchain:** local Go is 1.26.8 and core needs 1.26.10; Go fetches the newer toolchain on first build.

## Verification

- `go build ./...` and `go vet ./...` against core v1.15.1.
- `go test ./...` running unit, rapid property and envtest suites; `go test -fuzz` on the plans decoder.
- CRD generation is reproducible (`make generate` leaves no diff).
- `helm lint` and `helm template` on both charts.
- After the spike: on a real VKE cluster, a pending pod produces a pool of the expected plan, the node registers, scale-down deletes the pool, and no owned pools are left behind.
