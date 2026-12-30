---
title: Architecture
weight: 3
---

# Architecture

The provider is Karpenter's core (`sigs.k8s.io/karpenter`, the scheduler, the disruption logic and the NodePool and NodeClaim controllers) built into one binary with a Vultr implementation of its cloud-provider interface and five small controllers of its own. It talks to two APIs: the cluster's Kubernetes API and the Vultr API.

## Shared node pools

VKE accepts workers only through node pools, and a node pool has one plan. A cluster autoscaler therefore scales pools you sized in advance. Karpenter chooses a plan for each node, and the provider then gets a node of that plan:

- **If there is a node pool of that kind already, it is scaled up.** Pools are of the same kind when the plan, the taints and the settings of the VultrNodeClass are the same. Which Karpenter NodePool the node is for makes no difference.
- **Only if there is none, or none that can grow, a pool is created.** A pool cannot grow while VKE refuses it, while a node of it is stuck, or if somebody has switched its autoscaler on.

Nodes that Karpenter asks for together come in one request. When a node is no longer needed, that node is deleted and the others stay; the pool goes with its last node.

Pools are created with `auto_scaler: false`, and only the provider changes their size. The steps in full are in the [design notes](design.md#pool-strategy-shared-pools).

This was first run on a real cluster on 2026-12-30 (VKE v1.36.8, `ord`): in an hour the provider created 15 pools, and 10 times it grew one that was there instead. VKE refused a second pool of the same kind beside one that could not be grown, because both had the same name; this has been fixed since, and not yet been run on a real cluster ([#82](https://github.com/kyleroot/karpenter-provider-vultr/issues/82)).

## From pending pod to node

```text
 Karpenter core            Vultr provider             Vultr API         VKE node
       |                         |                        |                 |
       |-- GetInstanceTypes ---->|                        |                 |
       |<-- plans in stock, -----|                        |                 |
       |    prices, allocatable  |                        |                 |
       |                         |                        |                 |
  schedules pending pods,        |                        |                 |
  creates a NodeClaim            |                        |                 |
       |                         |                        |                 |
       |-- Create(NodeClaim) --->|                        |                 |
       |                         |-- list node pools ---->|                 |
       |                         |   (one of this kind?)  |                 |
       |                         |-- grow it by a node, ->|                 |
       |                         |   or create a pool     |-- boots ------->|
       |                         |<-- pool and node ids --|                 |
       |<-- vultr://<node id> ---|                        |                 |
       |                         |                        |                 |
       |<------------------- kubelet registers the Node --------------------|
       |                         |                        |                 |
  matches Node to NodeClaim,     |                        |                 |
  registers it                   |                        |                 |
       |                         |-- lifts the unregistered taint --------->|
```

1. **Catalogue.** The provider keeps the Vultr plan list (`GET /v2/plans`, refreshed hourly) and the plans in stock in the cluster's region (`GET /v2/regions/{id}/availability`, every five minutes). It turns each eligible plan into an instance type with a price, capacity and allocatable resources. If a refresh fails it keeps serving the last good copy.
2. **Scheduling.** Core decides which pods need a node and which instance types would do, and creates a NodeClaim.
3. **Create.** The provider picks the cheapest in-stock plan that satisfies the NodeClaim (at the prices of any [NodeOverlays](resources.md#nodeoverlay), if they are turned on), and looks at the node pools of that kind. It takes a node that no NodeClaim has, grows a pool, or creates one, in that order. Looking first is what makes a retried Create safe after a lost response: a node that arrived after all is found and used. No change is repeated blindly after an unclear answer, because it may have taken effect or may do so yet. The pool in question is left alone for 2 minutes, and so is every existing pool after the controller has started; launches that need it wait (see [Design](design.md#selection)).
4. **Registration.** VKE boots the instance and the kubelet registers. The Node's provider id is `vultr://<instance id>`, which equals the node id in the pool, so core can match Node to NodeClaim. The pool carries the NodeClaim's taints and `karpenter.ksroot.com/unregistered:NoSchedule`, which keeps pods off the node until core has registered it and added the startup taints. The provider's node controller then lifts it. VKE applies the pool's taints again shortly after a node joins, and to every node of the pool about once a minute while the pool grows, so the controller lifts the taint each time it returns. Karpenter's own taint for this is not used, because its effect is `NoExecute`: put back on a node in use, it evicts the pods there (seen on VKE, 2026-12-26).

## Removing a node

When core deletes a NodeClaim (scale-down, consolidation, drift, expiry) it calls Delete until the provider reports the instance gone. The provider deletes that node, or the whole pool if it is the last one. The details come from how VKE behaves:

- A node or pool that is still `pending` cannot be deleted. The provider reports "not yet" and the next call tries again. A pool whose instance never starts stays `pending`, and so cannot be removed this way. The provider reports it after half an hour, with a warning event on the NodeClaim; removing it is left to Vultr support (see [Operations](operations.md#cleaning-up-by-hand)). VKE also refuses while a node of an `active` pool is not active; a refusal that lasts half an hour is reported in the same way.
- VKE does not put another node in the place of one that is deleted by its id, and lowers the pool's size itself. A pool cannot go below a size of one, which is why the last node goes with its pool.
- When a pool of two nodes was deleted, VKE started a new instance meanwhile (2026-12-26). So the provider removes nodes one by one and deletes a pool only with its last.

The provider never modifies or deletes a pool that lacks its `managed` label, and never removes a node that another NodeClaim has.

## Controllers the provider adds

| Controller | What it does |
|---|---|
| NodeClass status | Validates each `VultrNodeClass`, checks the cluster is reachable, and sets `Ready`. Records the cluster's version and region in status. |
| Garbage collection | Every minute, deletes a node of a managed pool that has had no NodeClaim for two minutes, and a managed pool that has had no node for as long. Core does not do this itself. The two minutes are timed from when it was first seen so. A node that a launch may still want is kept for up to half an hour. The same pass reports a node or managed pool that has been `pending` for half an hour, with a `NodePoolStuckPending` warning on its NodeClaim, and one that VKE has refused to delete for half an hour, with a `NodePoolDeletionRefused` warning. |
| Catalogue refresh | Keeps plans and stock current. |
| NodePool check | Warns on a NodePool that does not accept on-demand capacity (see [Resources](resources.md#nodepool)). |
| Node taints | Lifts `karpenter.ksroot.com/unregistered` from a node of Karpenter's once it is registered, and each time VKE puts it back (see Registration above). It does the same for `karpenter.sh/unregistered`, which the pools of earlier versions carry. It touches no other taint and no other node. |

## Drift

A node is drifted, and core replaces it, when:

- the `VultrNodeClass` settings that shape a node (`tag`, `userData`, `vpcOnly`) differ from those the node was launched with (`NodeClassDrift`). The settings' hash is recorded on the pool when it is created, so a Create that is retried later cannot record newer settings than the node has; or
- its pool has autoscaling on or another plan than expected (`NodePoolAltered`). A change of a pool's size is not drift: a node added by hand goes to a launch that comes before it has registered, or is garbage collected.

Core adds its own drift checks for NodePool changes.

## What Vultr does not have

- **Zones.** A Vultr region has none. The region id is used as the zone label, so zone-based topology spread sees one zone.
- **Spot.** Every offering is `on-demand`.
- **ARM.** Every instance type is `amd64`.
- **In-place reboot.** VKE's "recycle" replaces a node with a new one, so the provider does not implement Karpenter's reboot.

## Code layout

| Path | Contents |
|---|---|
| `cmd/controller` | Wiring |
| `pkg/apis/v1alpha1` | `VultrNodeClass` and its CRD |
| `pkg/cloudprovider` | The Karpenter cloud-provider interface, and drift |
| `pkg/providers/instance/vke` | Node pools: grow, create, remove nodes, ownership |
| `pkg/providers/instancetype` | Plans to instance types: filtering, capacity, prices |
| `pkg/controllers` | The five controllers above |
| `pkg/metrics` | The provider's Prometheus metrics; see [Monitoring](monitoring.md) |
| `pkg/vultr` | A small Vultr API client with rate limiting and retry rules |
| `pkg/fake` | An in-memory Vultr API for tests |
