---
title: Design notes
weight: 10
---

# Karpenter provider for Vultr (VKE): design

## Context

This project is a Karpenter cloud provider for Vultr, modelled on the AWS and Azure providers but much simpler. Karpenter picks a right-sized instance per pending pod, uses prices, consolidates and replaces drifted nodes. Vultr today only has the cluster autoscaler, which resizes hand-made VKE node pools and never chooses a plan.

Decisions so far (2026-11-29):

- **Target:** managed VKE clusters, through node pools. Raw instances on self-managed clusters are out of scope for now.
- **Audience:** public open source, Apache-2.0, at `github.com/kyleroot/karpenter-provider-vultr`.
- **Testing:** property-based tests (`pgregory.net/rapid`) are required alongside unit tests; each feature lands with its properties.
- **Test setup:** unit, property and integration tests run against a fake Vultr API; live tests use a throwaway cluster from `hack/test-cluster`.

Research findings that shape the design:

- Vultr documents no way to join a plain instance to VKE. Workers come only from node pools: one plan per pool, minimum one node, pools created and deleted by API.
- Mixed node sizes still work, because the provider creates one pool per node Karpenter asks for, each with the plan Karpenter chose. The Scaleway and DigitalOcean providers do exactly this; Linode's has also worked on sharing a pool per plan among nodes, which needs extra logic to decide which node belongs to which claim.
- Karpenter core is v1.15.1 (`karpenter.sh/v1`, Go 1.26.10, controller-runtime v0.24). The provider interface is ten methods; the kwok provider in the core repo is the wiring reference.
- Vultr has no zones, no spot on ordinary plans and no ARM. Prices, including per-region overrides, come from the public `GET /v2/plans`, but govultr's `Plan` struct drops the cost fields, so the provider decodes that response itself.
- The Vultr cloud controller sets providerID `vultr://<instance-id>`. A VKE node id appears to equal the instance id (two Vultr codebases rely on it; not documented).
- An earlier project, [crob1140/karpenter-provider-vultr](https://github.com/crob1140/karpenter-provider-vultr), launches Vultr instances for self-managed clusters. This project targets VKE instead, so it starts from a different design and shares no code with it.

## Design

### Pool strategy: one pool per NodeClaim

Each NodeClaim gets its own pool: `node_quantity=1`, `min_nodes=max_nodes=1`, `auto_scaler=false`, plan chosen by Karpenter.

- Ownership is recorded in the pool's `labels` map, all under `karpenter.ksroot.com/` (managed, nodeclaim, nodeclaim-uid, nodepool, pool-strategy, vultrnodeclass-hash), since tag character rules are unknown. A pool without the managed label is never modified or deleted, even if it carries a NodeClaim's uid.
- This removes node claiming, concurrent-create races and last-node handling. Delete is "delete the pool".
- A quota preflight (`VKE_NODE_POOL_QUOTA`, off by default until the real cap is known) refuses to create past the per-cluster pool cap and reports a plain retryable error, never a capacity error.
- The strategy sits behind an `instance.Provider` interface, so a shared-pool or raw-instance backend can be added later. The pool-strategy label lets strategies coexist.

### Repository layout (about 4k lines excluding tests)

- `cmd/controller/main.go`: wiring, following `kwok/main.go` in core.
- `pkg/apis/v1alpha1/`: `VultrNodeClass` type, status, labels; generated CRDs.
- `pkg/operator/options/`: flags and environment.
- `pkg/vultr/`: narrow `API` interface with its own small HTTP client, custom plans decode, shared rate limiter (API allows about 30 requests/s) and retry. A 429 with a `Retry-After` in seconds waits that long, up to 30 seconds, when it is longer than the backoff. It does not use govultr: the provider needs only seven endpoints, needs HTTP status codes that govultr's delete calls do not return, and must not retry a pool creation that may have taken effect.
- `pkg/providers/instance/`: the interface, plus `vke/` (pool create/find/delete, ownership, quota, error mapping).
- `pkg/providers/instancetype/`: catalogue, filtering, capacity and overhead, pricing.
- `pkg/cache/`: unavailable-offerings cache.
- `pkg/cloudprovider/`: the ten interface methods and drift.
- `pkg/controllers/`: NodeClass status, orphan-pool garbage collection, catalogue refresh, and lifting the unregistered taint when VKE puts it back.
- `pkg/fake/`: stateful fake Vultr API.
- `charts/`, `examples/`, `docs/`, `test/e2e/`.

### VultrNodeClass (`v1alpha1`, cluster-scoped)

- **Spec:** `tag` (VKE allows one per pool), `userData` (extra cloud-init), `vpcOnly`, and `kubelet` reservations used only to estimate allocatable.
- **Status:** `Ready` and `ValidationSucceeded` conditions, observed cluster version and region.
- **Cluster-level settings** (Helm values and env, not in the NodeClass): API key Secret, VKE cluster id (region discovered from it), pool cap and threshold, plan-type allowlist.
- **API group:** `karpenter.ksroot.com`, held in one constant. The project is not Vultr's, so it avoids `*.vultr.com`. The README carries a "community project, not affiliated with Vultr" notice.

### CloudProvider behaviour

- **Create:** require a Ready NodeClass; pick the cheapest available offering; look for an existing pool by NodeClaim UID (crash recovery, makes Create idempotent); otherwise preflight and create the pool. If the node id is not in the response, poll briefly, then return a retryable error. Return `vultr://<node-id>` with instance-type, zone, region and capacity-type labels and the NodeClass hash. The hash is also stored on the pool (`vultrnodeclass-hash`), so that a Create retried after the NodeClass changed reports the hash the pool was really made with, and drift then replaces it. Do not wait for Ready; core's registration does that.
- **Delete:** find the pool by UID, cross-check the providerID, delete the pool, and return not-found only once the pool is really gone.
- **Get / List:** owned pools that have a node id, one NodeClaim each. If VKE has replaced the node inside a pool, Get reports not-found so core retires the claim.
- **GetInstanceTypes:** cached catalogue minus unavailable offerings.
- **IsDrifted:** NodeClass hash mismatch, or a pool that no longer has quantity 1, autoscaler off and the plan named by the NodeClaim's instance-type label (all reported as `NodePoolAltered`).
- **Reboot:** not implemented. VKE's "recycle" replaces the node: by Vultr's documentation (read 2026-12-26) it adds the new node, then drains and removes the old one. The instance itself could be rebooted through Vultr's instance API, which the provider does not use.
- **Errors:** plan-unavailable maps to an insufficient-capacity error and a roughly 3-minute unavailable-offerings entry; unrecognised 400s are logged, not guessed at.
- **Zone:** the region id is used as the zone value, as the Linode provider does. The Vultr CSI driver uses its own bare `region` key, so there is no collision.
- **Taints:** the pool carries the NodeClaim's taints and `karpenter.sh/unregistered`. VKE passes them to the kubelet to register with, and applies them to the node once more some time after it has joined (about 40 seconds, seen live on 2026-12-22; the 2026-11-30 run did not show it). That can be after Karpenter has lifted the unregistered taint, and core does not look again once a node is registered, so the provider's node controller (`pkg/controllers/node`) removes the taint from any registered node of a managed pool. Startup taints are not put on the pool, since VKE would restore them after their owner had removed them: core adds them to the node when it registers it, while the unregistered taint still keeps pods away. Still to check: that a node reboot does not bring pool taints back.

### Instance catalogue

- Source: `GET /v2/plans` plus `GET /v2/regions/{id}/availability`, refreshed hourly and every 5 minutes respectively, serving the last good copy on failure.
- Filter: at least 1 vCPU and 2 GB, on-demand deployable, available in the cluster's region, type in the allowlist (default `vc2`, `vhf`, `vhp`, `voc`; GPU `vcg` and `vdm` opt-in and not yet tested on VKE; `vx1` boots from block storage and is not offered).
- Price: the region's `location_cost` hourly rate if present, else `hourly_cost`.
- Capacity: plan vCPU, RAM less 5% VM overhead, 97% of the plan's disk, 110 pods. Reserved: 200m CPU and 200Mi memory on every plan, as VKE's kubelet is configured (measured on v1.36; plans above 4 GB not yet measured).
- Every offering is `on-demand`.
- Every instance type also carries `node.kubernetes.io/kube-proxy-ds-ready=true`, a label VKE sets on all its nodes and its kube-proxy DaemonSet selects on. Core sets aside room on a new node only for DaemonSets whose node selector it knows the node will match. Without this, kube-proxy's 100m CPU was left out, and a pod that only just fitted the chosen plan never ran while Karpenter launched one node after another for it (seen live on 2026-12-22). Three other labels VKE sets were added on 2026-12-23 with the values seen that day: `vultr.com/baremetal=false`, `vke.vultr.com/gpu=false` on plans without a GPU, and `vke.vultr.com/private-only-node=false` unless the NodeClass is VPC-only. What a GPU plan and a VPC-only pool get has not been observed, so the labels are declared absent there ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)).

### Deployment

- Two Helm charts (CRDs, controller), API key from a Secret, two replicas with leader election.
- The controller runs on a static, non-Karpenter VKE pool, which must exist; documented, with a node selector.
- Known limitation to document: the Vultr API key is account-wide unless an access policy limits its user. Vultr's documentation (read 2026-12-26) says a policy can name one cluster; not yet tested with the controller ([#53](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)).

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
4. **VKE instance provider and CloudProvider (done 2026-11-29)**, with the state-machine properties. The catalogue is loaded once at start-up until the refresh controller of milestone 5 exists. Out-of-stock detection at launch was added after the live spike showed the real error.
5. **Controllers and envtest (done 2026-11-29):** NodeClass status, orphan-pool garbage collection, catalogue refresh, and an integration suite (`test/integration`) that runs core's scheduler and provisioner against the provider. There is no hash controller: drift compares the hash recorded on the NodeClaim with one computed from the NodeClass directly. Not done: a finalizer that keeps a NodeClass from being deleted while NodeClaims use it.
6. **Helm chart and docs (done 2026-11-29).** One chart, `charts/karpenter-provider-vultr`, adapted from core's reference chart, with the CRDs in its `crds/` directory; a separate CRD chart can follow if upgrades need it. `docs/installation.md` (then `install.md`), an example, and a `Dockerfile` that has not been built yet. The chart lints and renders but has not been installed anywhere.
7. **Live spike (done 2026-11-30)** on VKE v1.36.6 in `ewr`, using `hack/test-cluster`. Verdict: **go**. Results:
   - **Pool cap:** 60 pools in one cluster were accepted; the real limit is higher and still unknown.
   - **Node id:** present in the create response, and equal to the instance id and to the Node's `vultr://` providerID.
   - **Read after write:** a new pool is in the list immediately.
   - **Time to Ready:** 2m37s (`vhf-1c-2gb`), 3m53s (`vc2-1c-2gb`), 7m16s (`vhp-2c-4gb-amd`); Karpenter-launched nodes registered in about 3 to 4 minutes.
   - **Delete:** synchronous, 4 to 17 seconds, then the pool and instance are gone. No `deleting` status exists; a pool is `pending` or `active`. A `pending` pool cannot be deleted (403).
   - **Labels and taints:** `karpenter.sh/*` keys are accepted, reach the Node (taints through the kubelet's register-with-taints). The 2026-11-30 run saw no taint restored after removal; the 2026-12-22 run did (see Taints above).
   - **Kubelet:** 110 pods; kube-reserved and system-reserved are each 100m CPU and 100Mi memory on every plan size; no memory eviction threshold (VKE's changelog says that hard eviction thresholds were added in v1.26 and v1.27, in 2023; none was seen on v1.36). Memory capacity is about 4.5% below the plan's nominal figure. The provider's estimates were too generous on CPU.
   - **Errors:** too-small, unknown, out-of-region and out-of-stock plans all return 422 `Invalid NodePool plan`.
   - **Nodes carry no zone label** from VKE, only region; Karpenter adds the zone from the NodeClaim.
   - **End to end**, with the controller run from a workstation against the cluster: pending pods produced a pool of the chosen plan, the node registered and ran them, an empty node was removed, an underused node was replaced by a cheaper plan, and deleting the NodePool removed every pool. Nothing was left on the account after teardown.
   - **Bugs found:** allocatable overestimated (#3), spot requested for consolidation replacements unless the NodePool says on-demand (#4), and the smaller items in #5 to #8. Checks not yet done are in #15.
8. **First run of the live suite (2026-12-22)** on VKE v1.36.8 in `ewr`, with the controller run from a workstation. Results:
   - **Two provider faults**, each of which stopped any pod from running, both fixed the same day: VKE puts a pool's taints back on its node after it joins (see Taints above), and kube-proxy's DaemonSet was left out of node sizing (see Instance catalogue above).
   - **Suite:** 9 of 13 scenarios passed on the first full run (empty-node and replace-node consolidation, NodeClass drift, ephemeral storage, taints, node selector, instance size, block volume, delete while pending). The other four failed through faults in the scenarios, since corrected: the pool update call is `PATCH`, not `PUT`; events about cluster-scoped objects are in the `default` namespace; and a NodePool template label may not use the provider's own domain. Of those four, the capacity-type warning and NodeClass finalizer scenarios then ran through, and the altered-pool scenario saw its node replaced; the run was stopped before the last finished. `baseline-scale-up-down` was not run to the end; its scale-up was seen working by hand.
   - **A pool that never becomes active.** One pool's instance stayed `pending` for 25 minutes (another of the same plan, `vc2-2c-2gb`, was active within a minute). VKE refuses to delete a pending pool, and refuses to delete a cluster while any pool is pending, so nothing could remove it: not deleting the pool, the cluster, the cluster with its linked resources, nor resizing the pool. Deleting the stuck instance left the pool pending with no nodes, and is not worth trying again. The NodeClaim stays behind with its finalizer. It was left for Vultr support to remove. Karpenter cannot recover from this by itself; at most it could report it.
   - **A second wording** of the not-deletable answer: `Cannot close Node Pool until all nodes are active`.
   - **Time to Ready:** nodes registered 3.5 to 4 minutes after the pool was created; VKE put the pool's taints back 13 to 40 seconds after registration.
9. **Apply these results, finish the live suite, first release.**

The spike cost about $1.50. Open work is tracked in the repository's GitHub issues.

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
