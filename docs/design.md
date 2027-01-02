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
- Mixed node sizes still work, because each pool has the plan Karpenter chose for its nodes. The Scaleway and DigitalOcean providers create one pool per node; Linode's has also worked on sharing a pool per plan among nodes, which needs extra logic to decide which node belongs to which claim. This provider created one pool per node until 2026-12-26 and has shared pools since (see [Pool strategy](#pool-strategy-shared-pools)).
- Karpenter core is v1.16.0 (`karpenter.sh/v1`, controller-runtime v0.24; v1.15.1 when this was written). The provider interface is ten methods; the kwok provider in the core repo is the wiring reference.
- Vultr has no zones, no spot on ordinary plans and no ARM. Prices, including per-region overrides, come from the public `GET /v2/plans`, but govultr's `Plan` struct drops the cost fields, so the provider decodes that response itself.
- The Vultr cloud controller sets providerID `vultr://<instance-id>`. A VKE node id appears to equal the instance id (two Vultr codebases rely on it; not documented).
- An earlier project, [crob1140/karpenter-provider-vultr](https://github.com/crob1140/karpenter-provider-vultr), launches Vultr instances for self-managed clusters. This project targets VKE instead, so it starts from a different design and shares no code with it.

## Design

### Pool strategy: shared pools

Decided on 2026-12-26 ([#52](https://github.com/kyleroot/karpenter-provider-vultr/issues/52)): when there is already a node pool of the size a node is to have, scale that pool up; create a pool only when it is needed. Until then each NodeClaim had a pool of its own.

A pool serves every NodeClaim that needs the same **kind** of node, meaning everything a pool decides about its nodes: plan, `tag`, `userData`, `vpcOnly`, the NodeClass hash and the taints. The pool label `pool-key` holds a hash of these. The Karpenter NodePool is not part of it, so two NodePools can share a pool.

- Pools are created with `min_nodes` 1 and `auto_scaler` false. Their labels are all under `karpenter.ksroot.com/`: `managed`, `pool-strategy`, `pool-key` and `vultrnodeclass-hash`. A pool without the `managed` label is never modified or deleted.
- `managed` is `shared` on these pools and `true` on those of earlier versions, which are still served and removed as before. The values differ so that an earlier version, after a rollback, leaves shared pools alone: it would find no NodeClaim named on them and delete them.
- Which node belongs to which NodeClaim is recorded in the cluster only: in the NodeClaim's provider id, and in the Node once it has registered. The provider reads both from the API server, not from a cache, and remembers the nodes it has just handed out.
- The strategy sits behind an `instance.Provider` interface, so a raw-instance backend can be added later.

#### Selection

Karpenter's scheduler and `cheapestCompatible` choose the plan first, at the prices of any NodeOverlays if their gate is on; pools have no say in it, unless the NodeClass accepts a [premium](#pool-reuse-premium). Then, for one kind of node at a time (a lock for each `pool-key`):

1. **Gather.** Karpenter launches the NodeClaims it has decided on at the same time. Each waits one second, and the first to go on acts for all that wait for the same kind, except those deleted meanwhile.
2. **Look.** List the pools, then the NodeClaims and Nodes, in that order: a node that is taken between the two is then seen as taken. Looks overlap, so each also counts the nodes that had been given out before it read the NodeClaims, even if another look has seen them recorded since.
3. **Hand out free nodes**, active ones first, to the NodeClaims that have waited longest. A node is free if no NodeClaim has it, it has never registered, and its deletion was never asked for, or VKE refused it. A node that has been used is not handed on.
4. **Count what is coming:** nodes that a pool's size promises and that are not listed yet.
5. **Grow a pool** for those still lacking, by one request for the whole batch. Of several pools that can grow, take the largest, so that small ones empty over time. The request states the size wanted, never a difference, so that repeating it adds nothing.
6. **Create a pool** only if none can grow, with the whole batch as its quantity. The quota (`VKE_NODE_POOL_QUOTA`, off by default until the real cap is known) is checked here only, and exceeding it is a plain retryable error, never a capacity error. VKE refuses a pool whose name (`label`) another pool of the cluster has: 422 `cannot have duplicate node pool labels` (seen on 2026-12-30, VKE v1.36.8 in `ord`). The name is made of the plan and the beginning of the key, so further pools of a kind get a number, the lowest that is free among all pools listed. It is not random, so that a creation tried again after a lost answer asks for the same name and cannot make a second pool.

A pool cannot grow while its autoscaler is on; while a node of it has been pending for 15 minutes; while it has listed fewer nodes than its size for 4 minutes; for 10 minutes after VKE refused to grow it; or when its size has twice in a row not gone down after a deletion. If the reported size only trails a deletion made a moment ago, the provider waits instead of creating a pool.

**A plan is avoided for 10 minutes** when VKE accepted a request for a node of it and the node did not come: it was not listed for 4 minutes, or was still pending after 15. The plan may have run out while the pool grew. That has not been seen on VKE, nor is it known how VKE would show it; if it refuses the request instead, the plan is avoided for 3 minutes. One faulty node looks the same as a plan out of stock. Added on 2026-12-31, in `undelivered.go`:

- Without it, the provider went on to another pool of the same plan, and with VKE delivering nothing made a pool every four or five minutes, while Karpenter never tried another plan.
- Launches that wait for such a node get an insufficient-capacity error at once, and Karpenter goes on to the next plan that fits. In a batch that was partly delivered, only those without a node do.
- Each missing or stuck node counts once, so the pause ends by itself and the plan is tried again, in a new pool if the old one still cannot grow. It ends early if one of the nodes comes after all, unless another is given up on at that moment. That node goes to a launch that wants it, or is garbage collected. No pool is made smaller.
- If the plan has three or more pools without a working node that VKE does not let go, it is avoided for an hour instead. They would otherwise pile up while a NodePool allows only that plan.
- Nodes that run are not touched: core is still shown the plan, as one with nothing available. Once the pause is over, consolidation may replace a dearer node that was launched meanwhile, as after any shortage.
- A restart forgets the pause, and the 4 and 15 minutes start again. Trouble that is there at the start and that no NodeClaim waits for does not count again, unless a later one comes to rely on the same node or pool.

NodeClaims that arrive while a pool grows begin again at step 2, and find either a free node or a pool to grow further. After a clear refusal (out of stock, quota, any 4xx but the one about the name) the launch is forgotten and the next attempt may choose another plan. After a lost or unclear answer, or when VKE says that the name of the pool is taken, since an earlier creation may have come through, it is remembered, and the next attempt first looks for a node of the first kind.

**A pool is left alone for 2 minutes** when a request about it may still take effect. Launches that need such a pool wait for it, and do not get a pool of their own. This was added on 2026-12-30, after a [model of the shared pools](https://github.com/kyleroot/karpenter-provider-vultr/tree/main/test/model) had shown what could go wrong without it:

- After a resize that ended in an error of the server or the connection, the pool is not grown. A resize names the size wanted, so one that is carried out late would undo a larger one made meanwhile, and VKE would choose the node to remove. Nodes the pool already has are handed out.
- After the deletion of a pool that ended so, its nodes are not handed out either.
- After the controller has started, neither is done with any pool that it has not created itself. The controller before it may have asked for a change, or given a node to a NodeClaim that does not say so yet.

Whether VKE ever carries out a request after its error is not known ([#77](https://github.com/kyleroot/karpenter-provider-vultr/issues/77)). The 2 minutes are therefore a choice and not a measurement: they are well above the 17 seconds that deleting a pool took at most (2026-11-30), and well below the 5 minutes that core gives a launch. A request that VKE carries out later than that could still do harm.

#### Pool reuse premium

Decided on 2026-12-26: the cheapest plan is the default, and `spec.poolReusePremiumPercent` of the NodeClass lets a user pay up to that much more to reuse a pool. In `pkg/cloudprovider/reuse.go`, with a premium of N percent:

- **Create** takes the plans that fit in order of price, after NodeOverlays. If the cheapest has no pool that can grow, it launches the first that is in use, provided that its price is at most (1 + N/100) times that of the cheapest and it has a pool that can grow. Otherwise it launches the cheapest. A pool whose plan is not in use is about to go, so paying to keep it would save none. If the pool turns out not to grow, no other is created for the more expensive plan: the same call goes on with the cheapest.
- **Karpenter is shown** the plans that are in use at their price divided by (1 + N/100), by a decorator around core's own for NodeOverlays. A plan is in use if a NodeClaim of the same kind, but for the plan, has a node of it and is not being deleted. Consolidation, which only takes a strictly cheaper replacement, then leaves a node alone for which a premium was paid.
- **Why "in use" and not "can grow":** the price shown for a running node's plan must not change when its pool stops growing, or all nodes of the pool would become candidates for replacement at once. It also comes from the cluster's NodeClaims, so it is right immediately after a restart and costs no request.
- **Why no premium over a cheaper plan in use:** both would be shown lowered, and the new node would be replaced at once.
- **It comes to an end:** within NodePools of the same premium, each replacement costs less than the node it replaces.
- With 0, Karpenter gets the same instance types as without the field, and nothing more is asked of VKE.

#### Removing nodes

Under the same lock, after looking again:

1. Never remove a node that another NodeClaim has.
2. If other nodes stay in the pool, delete this node by its id. VKE lowers the size itself.
3. If it is the pool's last node, delete the pool. VKE keeps the size of a pool at 1 when its last node is deleted, with no node in it.
4. If it is not clear whether it is the last, because other nodes are on their way out, wait for up to 2 minutes and look again. The provider therefore never deletes a pool with two nodes: VKE was seen to start a new instance while it did so.
5. If a pool keeps its size when nodes are deleted, VKE is putting new nodes in their place. Such a pool is deleted as a whole once no NodeClaim uses it.

VKE refuses to delete a node or a pool that is not active yet; core calls Delete again until it is gone.

**Garbage collection** looks once a minute for nodes that no NodeClaim has, and for pools without nodes, and removes them in the same way after 2 minutes. It leaves a free node while a launch may still want it, for at most 30 minutes.

**A pool that lists more nodes than its size** has a node that is about to go: one that VKE is recycling, with its replacement beside it, or one whose deletion was asked for before a restart. Which of them it is cannot be told, so none is handed out or collected while both are listed, nor for 2 minutes after. A launch that grows such a pool takes the new nodes from VKE's answer. This relies on VKE listing a new node at once, as it did on 2026-12-26: one that is asked for and not listed would make up for the one too many. Recycling itself has not yet been observed (O32 and O34 in the [test plan](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/PLAN.md) are open).

**After a restart** only the memory is lost, not the ownership, and the pools found are left alone for 2 minutes (see [Selection](#selection)). What can go wrong then: if a launch is tried again with another plan than before, the first node is left over until garbage collection takes it.

### Repository layout (about 4k lines excluding tests)

- `cmd/controller/main.go`: wiring, following `kwok/main.go` in core.
- `pkg/apis/v1alpha1/`: `VultrNodeClass` type, status, labels; generated CRDs.
- `pkg/operator/options/`: flags and environment.
- `pkg/vultr/`: narrow `API` interface with its own small HTTP client, custom plans decode, shared rate limiter (API allows about 30 requests/s) and retry. A 429 with a `Retry-After` in seconds waits that long, up to 30 seconds, when it is longer than the backoff. It does not use govultr: the provider needs only nine endpoints, needs HTTP status codes that govultr's delete calls do not return, and must not repeat a change that may have taken effect: after an error of the server or the connection only reads are repeated, so that the provider knows of every unclear answer.
- `pkg/providers/instance/`: the interface, plus `vke/` (`launch.go`: which pool a node comes from; `undelivered.go`: what follows when a node does not come; `remove.go`: removing nodes and pools; `pool.go`: what kind of node a pool is for and what it has to offer; `cluster.go`: which nodes are taken).
- `pkg/providers/instancetype/`: catalogue, filtering, capacity and overhead, pricing.
- `pkg/cache/`: unavailable-offerings cache.
- `pkg/cloudprovider/`: the ten interface methods and drift.
- `pkg/controllers/`: NodeClass status, garbage collection of nodes and pools, catalogue refresh, and lifting the unregistered taint.
- `pkg/fake/`: stateful fake Vultr API.
- `charts/`, `examples/`, `docs/`, `test/e2e/`.

### VultrNodeClass (`v1alpha1`, cluster-scoped)

- **Spec:** `tag` (VKE allows one per pool), `userData` (extra cloud-init), `vpcOnly`, `poolReusePremiumPercent` (see [Pool reuse premium](#pool-reuse-premium)), and `kubelet` reservations used only to estimate allocatable.
- **Status:** `Ready` and `ValidationSucceeded` conditions, observed cluster version and region.
- **Cluster-level settings** (Helm values and env, not in the NodeClass): API key Secret, VKE cluster id (region discovered from it), pool cap and threshold, plan-type allowlist.
- **API group:** `karpenter.ksroot.com`, held in one constant. The project is not Vultr's, so it avoids `*.vultr.com`. The README carries a "community project, not affiliated with Vultr" notice.

### CloudProvider behaviour

- **Create:** require a Ready NodeClass; pick the cheapest available offering; then give the NodeClaim a node of that plan as under [Selection](#selection). If no node is listed within 20 seconds, return a retryable error; the next call goes on where this one stopped. Return `vultr://<node-id>` with instance-type, zone, region and capacity-type labels and the NodeClass hash. The hash is also stored on the pool (`vultrnodeclass-hash`), so that a Create retried after the NodeClass changed reports the hash the pool was really made with, and drift then replaces it. Do not wait for Ready; core's registration does that.
- **Delete:** find the node by its id and remove it as under [Removing nodes](#removing-nodes). Return not-found only once the node is really gone.
- **Get / List:** the nodes of owned pools, one NodeClaim each. If VKE has replaced a node inside a pool, Get reports not-found so core retires the claim.
- **GetInstanceTypes:** cached catalogue minus unavailable offerings.
- **GetDriftStatus:** NodeClass hash mismatch, or a pool that has its autoscaler on or another plan than the NodeClaim's instance-type label names (both reported as `NodePoolAltered`). A pool's size is not drift: it changes with every launch. Drift is always resolved by a new node, never by a reboot.
- **RepairPolicies:** a node whose `Ready` condition has been `False` or `Unknown` for 30 minutes is replaced, with at most 10 minutes for its pods to leave. Used only with core's `NodeRepair` gate, which is off by default. Thirty minutes is well beyond the time a node takes to join, and is what Vultr's cluster-autoheal waits by default (its README, read 2026-12-29). VKE itself did nothing about a halted instance in the 30 minutes it was watched (once, on 2026-12-30, VKE v1.36.8 in `ord`). With the gate on, a halted instance's node was replaced after 30 minutes (once, on 2026-12-31, the same version in `ewr`) ([#47](https://github.com/kyleroot/karpenter-provider-vultr/issues/47)).
- **Reboot:** not implemented. VKE's "recycle" replaces the node: by Vultr's documentation (read 2026-12-26) it adds the new node, then drains and removes the old one. The instance itself could be rebooted through Vultr's instance API, which the provider does not use.
- **Errors:** plan-unavailable maps to an insufficient-capacity error and a roughly 3-minute unavailable-offerings entry, and a node that never comes to the same error and [a longer one](#selection). If no plan is left, the error and a `NoPlanAvailable` event on the NodePool name the plans, what Vultr did and when they are tried again; core's own event, `NoCompatibleInstanceTypes`, says none of that. Unrecognised 400s are logged, not guessed at.
- **Zone:** the region id is used as the zone value, as the Linode provider does. The Vultr CSI driver uses its own bare `region` key, so there is no collision.
- **Taints:** the pool carries the NodeClaim's taints and `karpenter.ksroot.com/unregistered:NoSchedule`, which keeps pods off a node until Karpenter has registered it. VKE passes them to the kubelet to register with, and applies them again later: once, 13 to 40 seconds after the node joined (2026-12-22; the 2026-11-30 run did not show it), and, while a pool is growing, to **every** node of the pool about once a minute until the new node has joined (2026-12-26).
  - Karpenter's own `karpenter.sh/unregistered` has the effect `NoExecute`. Applied again to a node in use, it evicts the node's pods (seen live, 2026-12-26). So the pool carries a taint of the provider's own with `NoSchedule`, which leaves running pods alone.
  - The provider's node controller (`pkg/controllers/node`) lifts that taint once core has registered the node, and again each time it returns. Between VKE's putting it back and the controller's lifting it, new pods stay off the node for a moment, and Karpenter's scheduler may see the node as tainted. The taint is declared to core as one that passes, so that a node which has it is not taken for unusable.
  - Core logs and reports with an event, `UnregisteredTaintMissing`, that a node registered without core's taint. This is expected.
  - Startup taints are not put on the pool, since VKE would restore them after their owner had removed them. Core adds them when it registers the node, while the provider's taint still keeps pods away.
  - A reboot did not bring the taint back: it was not seen in the three minutes after one (2026-12-30, VKE v1.36.8 in `ord`). A pool taint removed by hand stayed away for the eight minutes in which the pool did not grow, and was back 1 minute 40 seconds after it began to. A taint that is not on the pool stayed. Each was watched once, on one node.

### Instance catalogue

- Source: `GET /v2/plans` plus `GET /v2/regions/{id}/availability`, refreshed hourly and every 5 minutes respectively, serving the last good copy on failure.
- Filter: at least 1 vCPU and 2 GB, on-demand deployable, available in the cluster's region, type in the allowlist (default `vc2`, `vhf`, `vhp`, `voc`; GPU `vcg` and `vdm` opt-in: on 2026-12-31 VKE v1.36.8 in `ewr` accepted a `vdm` plan (`vcg-a16-6c-60g-16vram`), but its node did not register within 15 minutes, and `vcg` is not yet tested; `vx1` boots from block storage and is not offered).
- Price: the region's `location_cost` hourly rate if present, else `hourly_cost`.
- Capacity: plan vCPU, RAM less 5% VM overhead, 97% of the plan's disk, 110 pods. Reserved: 200m CPU and 200Mi memory on every plan, as VKE's kubelet is configured (measured on v1.36; estimates held on 2026-12-30 on a plan of 8 GB; on 2026-12-31 a plan of 16 GB had the CPU estimated and 2.7% more memory; larger ones not yet measured).
- Every offering is `on-demand`.
- Every instance type also carries `node.kubernetes.io/kube-proxy-ds-ready=true`, a label VKE sets on all its nodes and its kube-proxy DaemonSet selects on. Core sets aside room on a new node only for DaemonSets whose node selector it knows the node will match. Without this, kube-proxy's 100m CPU was left out, and a pod that only just fitted the chosen plan never ran while Karpenter launched one node after another for it (seen live on 2026-12-22). Three other labels VKE sets were added on 2026-12-23 with the values seen that day: `vultr.com/baremetal=false`, `vke.vultr.com/gpu=false` on plans without a GPU, and `vke.vultr.com/private-only-node=false`. On nodes of a VPC-only pool that last one is `true`, seen on 2026-12-31; VKE runs a DaemonSet of its own there, `calico-node-private`, with 250m CPU. Until then the provider declared the label absent, and Karpenter launched six `vc2-1c-2gb` nodes one after another for a pod that did not fit beside that DaemonSet. What a GPU plan gets has not been observed, so `vke.vultr.com/gpu` is declared absent there ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)).

### Deployment

- Two Helm charts (CRDs, controller), API key from a Secret, two replicas with leader election.
- The controller runs on a static, non-Karpenter VKE pool, which must exist; documented, with a node selector.
- Known limitation to document: the Vultr API key is account-wide unless an access policy limits its user. Vultr's documentation (read 2026-12-26) says a policy can name one cluster; not yet tested with the controller ([#53](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)).

### Testing

- **Fake Vultr API** with injectable latency, delayed node ids, errors and a pool cap.
- **Unit tests** per package.
- **Property tests (rapid)**, including a state machine that runs random create, delete, crash-restart and API-failure sequences and checks:
  - each NodeClaim maps to at most one node, and the reverse;
  - no node of an owned pool, and no owned pool, survives without a NodeClaim once garbage collection settles;
  - no pool is created while one of the same kind can grow, and no node is removed that a NodeClaim has;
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
   - **Bugs found:** allocatable overestimated (#3), spot requested for consolidation replacements unless the NodePool says on-demand (#4; no longer so since Karpenter 1.16), and the smaller items in #5 to #8. Checks not yet done are in #15.
8. **First run of the live suite (2026-12-22)** on VKE v1.36.8 in `ewr`, with the controller run from a workstation. Results:
   - **Two provider faults**, each of which stopped any pod from running, both fixed the same day: VKE puts a pool's taints back on its node after it joins (see Taints above), and kube-proxy's DaemonSet was left out of node sizing (see Instance catalogue above).
   - **Suite:** 9 of 13 scenarios passed on the first full run (empty-node and replace-node consolidation, NodeClass drift, ephemeral storage, taints, node selector, instance size, block volume, delete while pending). The other four failed through faults in the scenarios, since corrected: the pool update call is `PATCH`, not `PUT`; events about cluster-scoped objects are in the `default` namespace; and a NodePool template label may not use the provider's own domain. Of those four, the capacity-type warning and NodeClass finalizer scenarios then ran through, and the altered-pool scenario saw its node replaced; the run was stopped before the last finished. `baseline-scale-up-down` was not run to the end; its scale-up was seen working by hand.
   - **A pool that never becomes active.** One pool's instance stayed `pending` for 25 minutes (another of the same plan, `vc2-2c-2gb`, was active within a minute). VKE refuses to delete a pending pool, and refuses to delete a cluster while any pool is pending, so nothing could remove it: not deleting the pool, the cluster, the cluster with its linked resources, nor resizing the pool. Deleting the stuck instance left the pool pending with no nodes, and is not worth trying again. The NodeClaim stays behind with its finalizer. It was left for Vultr support to remove. Karpenter cannot recover from this by itself; at most it could report it.
   - **A second wording** of the not-deletable answer: `Cannot close Node Pool until all nodes are active`.
   - **Time to Ready:** nodes registered 3.5 to 4 minutes after the pool was created; VKE put the pool's taints back 13 to 40 seconds after registration.
9. **Check of resizing pools (2026-12-26)** on VKE v1.36.8 in `ewr`, with pools of `vc2-1c-2gb` changed by hand through the API, in under an hour and for about $0.15. The provider was not run. It was made to answer whether pools can be shared:
   - **Growing:** a `PATCH` of `node_quantity` returned 202 in 2 to 4 seconds. The new node was listed at once, `pending`, and active 5 to 10 seconds later. It works with the autoscaler off and past `max_nodes`; the pool stays `active`. The node registered 3.5 to 4 minutes after the request and was Ready about 50 seconds later. The pool's size and its list of nodes never disagreed. A `pending` pool can be grown too.
   - **Taints** are applied again to every node of a growing pool, about once a minute (see Taints above).
   - **Deleting one node:** 204 in about 5 seconds. The size went down at once, only that node went, and none came in its place in the ten minutes watched. The Kubernetes Node object went about 55 seconds later. A pending node is refused: 403 `Cannot close node until it is active.`
   - **Deleting a pool's last node** is accepted. The pool stays `active` with size 1 and no node, and was not refilled in the 6.5 minutes watched.
   - **Deleting a pool of two nodes** removed the pool from the list at once, but VKE started another instance meanwhile, which was still there 98 seconds after the pool had gone. It went with the cluster. Whether it would have gone by itself is not known, nor whether the same happens with a pool of one node.
   - **Dates:** `date_created` of a pool, in listings and in the answer to a `PATCH`, was five hours earlier than the pool's creation although marked as UTC; in the answer to the creation it was right. The provider no longer uses it, and times pending pools itself.
   - **The cluster's own network** (VPC) was still there after `terraform destroy`, and was removed by hand. `hack/e2e/down.sh` does this now.
   - Creating the cluster took about 17 minutes; its system pool was active after about ten.
10. **Shared node pools (built 2026-12-26)**, with state-machine properties. First run on a real cluster on 2026-12-30, see below.
11. **First run of the whole live suite (2026-12-30)** on VKE v1.36.8 in `ord`, with the chart installed in the cluster (one replica), Karpenter 1.16 and the image of commit `cf20d75`. That is before the change of the same day by which a pool is left alone for 2 minutes. Results:
    - **Suite:** 17 of 22 scenarios passed in one hour, and NodePool template drift when run again. Each result is in the [test plan](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/PLAN.md#scenarios).
    - **A fault in the provider, fixed since** ([#82](https://github.com/kyleroot/karpenter-provider-vultr/issues/82)), tested only against the fake API. VKE wants the `label` of a node pool to be unique in its cluster: 422 `Cannot add NodePool: cannot have duplicate node pool labels`. The provider made it from the plan and the pool key only, so a second pool of the same kind got the name of the first and was refused. Seen when a pool had been altered; from the code the same held beside a pool that cannot grow. The launch was tried again without end (63 refusals in the suite), and Karpenter held back other replacements while its NodeClaim had no node. The fake API accepted duplicates, which is why no test showed it.
    - **Requests:** 743 in that hour, none retried, none rate-limited, none ended in a server error. 587 listed the pools (0.16 seconds on average); 15 pools were created, and 10 times one was grown (0.4 seconds); 10 single nodes (2.2 seconds) and 15 pools (9 seconds) were deleted. 63 were refused with 422.
    - **Wait for a node's id:** 2.1 seconds on average for 25 NodeClaims, all within 10.
    - **Time to Ready:** 157 to 218 seconds in the suite, of which 116 to 172 until the node registered. `vc2-1c-2gb` in checks by hand: 226 to 301. Two nodes took 618 and 677 seconds to register, each the next one in a pool that had just lost an instance; the reason is not known.
    - **Allocatable:** never estimated too high, on `vc2` plans of 1, 2 and 4 vCPUs, `vhf-2c-2gb` and `vhp-2c-2gb-amd`. A pod that only just fits its plan ran on the first node.
    - **`calico-typha`**, one of VKE's own Deployments, lands on Karpenter's nodes without Karpenter planning for it (250m CPU, 256Mi, high priority). On nodes with 1 vCPU it preempted running pods and led to more nodes than were needed. It also explains why `consolidation-replace-node` ended with two nodes: a `calico-typha` pod landed on the old node while Karpenter was replacing it, had no room on the new one, and got a node of its own. **Decision (2026-12-30):** the estimates stay as they are, since reserving 250m on every node would make small workloads dearer everywhere, for a pod that at most three nodes at a time had in this run. Users who want the room can [reserve it or keep to larger plans](resources.md#room-for-vkes-own-pods) ([#83](https://github.com/kyleroot/karpenter-provider-vultr/issues/83)).
    - **A destroyed instance** in an active pool was replaced by VKE within half a minute. Karpenter retired its NodeClaim after about 50 seconds and collected the new node some three minutes later.
    - **A halted instance** was left as it was for the 30 minutes watched: Node NotReady, pool `active`, same instance.
    - **VKE's own autoscaler** changed no pool in 30 minutes with five pods that nothing could take.
    - **Block storage:** a volume followed its pod to the replacement node with its data. PersistentVolumes carry no node affinity.
    - **`userData`** runs on a node's first boot.
    - **`vpcOnly`** pools are refused in a network without a NAT Gateway: 422 `VPC-only nodepools require a NAT Gateway`.
    - **Labels:** VKE sets the four the provider declares. Karpenter sets `node.kubernetes.io/instance-type` and `topology.kubernetes.io/region` at registration, before Vultr's cloud controller manager does.
    - **A LoadBalancer Service** with one pod went on working while drift replaced its node, except for at most 30 seconds: 63 of 66 requests were answered, and the other 3 followed one another ([#87](https://github.com/kyleroot/karpenter-provider-vultr/issues/87)). Karpenter evicted the pod at 18:46:53, and its replacement started at 18:47:10. That explains the first two failures. The third request was sent at 18:47:13, with the pod running, and timed out after 5 seconds; Calico reported the new node's network up at 18:47:18. That the missing network was the reason is likely, not proved: the request may also have been sent to the old node, whose removal finished at 18:47:07.
    - **Nodes are Ready before their network is up.** On each of the ten Karpenter nodes watched that day, `NetworkUnavailable` became `False` (reason `CalicoIsUp`) 14 to 38 seconds after `Ready`, and until then the node did not have the condition at all, so Kubernetes put no taint on it. Karpenter therefore took the node as initialized, and evicted pods from the one it replaced. On nine of the ten a test pod started 5 to 17 seconds before Calico was up. Whether such a pod can be reached in that time was not measured (O25 in the test plan).
    - **Teardown** left nothing of the run. The run cost $1.68.
12. **Second run of the whole live suite (2026-12-31)** on VKE v1.36.8 in `ord`, with the image of commit `9db95b3`, one replica, and a cluster whose system node is private, behind a NAT Gateway. Results:
    - **Suite:** 21 of 22 scenarios passed, in 39 minutes. The one that did not was `scheduling-vpc-only`.
    - **Suite once more, with the fix below** (commit `1af6b45`): again 21 of 22, in 51 minutes, `scheduling-vpc-only` among them. This time `drift-pool-altered`, which had passed the first time, did not: its first node took 13 minutes to register. So that was not a clean run either.
    - **Late nodes** ([#86](https://github.com/kyleroot/karpenter-provider-vultr/issues/86)): in that second suite 4 of 26 nodes registered after 222, 448, 448 and 783 seconds, the others after 125 to 163. Three of the four were the first of a new pool, so it is not, as was thought on 2026-12-30, a matter of pools that lost an instance. VKE listed them within seconds; their kubelets started late. Why is not known. Karpenter gives a node 15 minutes.
    - **A fault in the provider, fixed the same day**, with private nodes. VKE labels them `vke.vultr.com/private-only-node=true` and runs `calico-node-private` there (250m CPU) in place of `calico-node`. The provider had declared the label absent, because its value was not known. `calico-node` has two alternative node selector terms, one of which wants the label absent, so in the suite it was counted by chance in place of the other. When Karpenter looks at an ordinary NodePool first, it drops that term for the rest of its calculation; then neither DaemonSet was counted, and it launched six `vc2-1c-2gb` nodes one after another for a pod that did not fit. With the label declared, the scenario passed beside such a NodePool.
    - **Private nodes** join, run pods and serve a `LoadBalancer` Service. They have no public IPv4 address, but VKE lists the private one as `ExternalIP` too. They do have a public IPv6 address, from a network that the NAT Gateway announces on the VPC, and use it for outgoing connections, which the gateway passes on without translating them. In a separate test the same day, on a private node of VKE's own pool, only ping reached it on that address from another Vultr site, no TCP or UDP. From outside Vultr's network that is not yet tested. See [Private nodes](resources.md#private-nodes).
    - **NodeOverlays** work: the two scenarios passed ([#49](https://github.com/kyleroot/karpenter-provider-vultr/issues/49)).
    - **Requests:** 605 in the first suite and 621 in the second, none refused, retried or rate-limited. In the first, 521 listed the pools; 16 pools were created and 11 times one was grown.
    - **Time to Ready:** 143 to 209 seconds, of which 105 to 172 until the node registered, but for the late nodes.
    - **The controller killed in the middle of a launch**, before the NodeClaim had its node's id: the new one took over the node that was there.
    - **A LoadBalancer Service** with two replicas ([#87](https://github.com/kyleroot/karpenter-provider-vultr/issues/87)): the pods answered every direct request until they were shut down, and each new pod answered from the moment it was ready. So the reason suspected on 2026-12-30, that a node takes pods before its network is up, did not show, and the provider does not hold nodes back for it. What was lost, 42 of 1,588 requests, was lost at the load balancer, within 30 seconds of a change to its list of nodes. See [Load balancers](operations.md#load-balancers).
    - **`calico-typha`:** both remedies worked ([#83](https://github.com/kyleroot/karpenter-provider-vultr/issues/83)).
    - **A destroyed instance** was replaced by VKE within about a minute, and the replacement was put to use for the pod that had lost its node. New nodes of that pool registered about two minutes later than those of an untouched pool. A **halted instance** was left alone for 30 minutes, and its node was Ready again once it was started.
    - **Teardown** left nothing of the run. `terraform destroy` could not remove the NAT Gateway while VKE's instances were still going, and `down.sh` removed it afterwards. The run cost $3.49.
13. **Third run of the live suite (2026-12-31, the second that day)** on VKE v1.36.8 in `ewr`, with the image of commit `ea50155`, one replica and private nodes as before. Results:
    - **Suite:** 20 of 22 scenarios passed, in 46 minutes. `consolidation-replace-node` and `scheduling-taints-tolerations` failed together: a node of the first that held only VKE's `calico-typha` was replaced by a cheaper node, which Karpenter made in the NodePool of the second. That is how consolidation works, across NodePools. The scenarios now leave out plans with 1 vCPU, and the suite has a NodePool of its own, with the highest weight, for nodes that only VKE's pods need.
    - **Late nodes** ([#86](https://github.com/kyleroot/karpenter-provider-vultr/issues/86)) explained, for one node by its own records: Ubuntu's daily package upgrade started during VKE's set-up and held the package lock, and the set-up began again until it got it. Starting an upgrade on purpose had the same effect. See [Nodes that join late](operations.md#nodes-that-join-late).
    - **GPU** ([#19](https://github.com/kyleroot/karpenter-provider-vultr/issues/19)): VKE took the plan `vcg-a16-6c-60g-16vram` for a node pool and installed NVIDIA's operator, but the node did not register within the 15 minutes Karpenter gives it.
    - **Node repair** ([#47](https://github.com/kyleroot/karpenter-provider-vultr/issues/47)) works: a node whose instance was halted was replaced after 30 minutes, once, and VKE deleted the halted instance.
    - **Prometheus** ([#35](https://github.com/kyleroot/karpenter-provider-vultr/issues/35)) collects the metrics through the ServiceMonitor and through the plain scrape job.
    - **Private nodes without IPv6:** the `userData` in [Private nodes](resources.md#private-nodes) works on a new node and after a restart.
    - **A node with 16 GB** (`vc2-6c-16gb`): CPU as estimated, memory 2.7% above the estimate.
    - **Requests:** 684 in the suite, none refused, retried or rate-limited.
    - **Teardown** left nothing of the run. The run cost $2.26.
14. **First clean run of the live suite (2027-01-01)** on VKE v1.36.8 in `ewr`, with the scenarios and the image of commit `997b8bd`, one replica and private nodes as before. Nothing else ran on the cluster. Results:
    - **Suite:** all 22 scenarios passed, in 50 minutes.
    - **Nodes:** every node registered within 123 to 191 seconds and was Ready within 168 to 242. None was late.
    - **The NodePool for VKE's own pods** was asked for one node, at the very end, for a `calico-typha` pod whose node had gone, and was removed with the suite. What had failed the day before, a node with only such a pod that Karpenter replaces, did not come up, so that case is still tried only against the fake API.
    - **Two nodes for a while:** `consolidation-replace-node` had two small nodes for seven minutes before Karpenter removed one. It had asked for a replacement just as another new node, which would have done, became ready.
    - **Requests:** 683, none refused, retried or rate-limited.
    - **Teardown** left nothing of the run. It cost $1.19, since each of some thirty nodes is billed for a full hour.
15. **First alpha release (v0.1.0).** What it needs is in [Release stages](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/releases.md).
16. **Beta.** Its criteria are on the same page.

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
- After the spike: on a real VKE cluster, a pending pod produces a node of the expected plan, in a new pool or one more node of an existing pool; the node registers; scale-down removes the node, and the pool with its last node; and no owned pools are left behind.
