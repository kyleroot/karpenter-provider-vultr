---
title: Architecture
weight: 3
---

# Architecture

The provider is Karpenter's core (`sigs.k8s.io/karpenter`, the scheduler, the disruption logic and the NodePool and NodeClaim controllers) built into one binary with a Vultr implementation of its cloud-provider interface and five small controllers of its own. It talks to two APIs: the cluster's Kubernetes API and the Vultr API.

## One node pool per node

VKE accepts workers only through node pools, and a node pool has one plan. A cluster autoscaler therefore scales pools you sized in advance. To let Karpenter choose a plan per node, the provider gives **every NodeClaim its own node pool holding exactly one node**:

- `node_quantity: 1`, `min_nodes: 1`, `max_nodes: 1`, `auto_scaler: false`
- the plan Karpenter chose
- labels recording which NodeClaim owns it

Deleting the node is deleting the pool. Nothing is shared between NodeClaims, so there is no pool to lock and no last-node case to handle.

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
       |                         |   (one for this claim already?)          |
       |                         |-- create pool, ------->|                 |
       |                         |   1 node, chosen plan  |-- boots ------->|
       |                         |<-- pool and node id ---|                 |
       |<-- vultr://<node id> ---|                        |                 |
       |                         |                        |                 |
       |<------------------- kubelet registers the Node --------------------|
       |                         |                        |                 |
  matches Node to NodeClaim,     |                        |                 |
  lifts the unregistered taint   |                        |                 |
```

1. **Catalogue.** The provider keeps the Vultr plan list (`GET /v2/plans`, refreshed hourly) and the plans in stock in the cluster's region (`GET /v2/regions/{id}/availability`, every five minutes). It turns each eligible plan into an instance type with a price, capacity and allocatable resources. If a refresh fails it keeps serving the last good copy.
2. **Scheduling.** Core decides which pods need a node and which instance types would do, and creates a NodeClaim.
3. **Create.** The provider picks the cheapest in-stock plan that satisfies the NodeClaim (at the prices of any [NodeOverlays](resources.md#nodeoverlay), if they are turned on), looks for a pool already labelled with the NodeClaim's UID, and creates one only if there is none. That lookup is what makes a retried Create safe after a crash or a lost response: it never launches a second node. A pool creation is never retried blindly, because it may have taken effect.
4. **Registration.** VKE boots the instance and the kubelet registers. The Node's provider id is `vultr://<instance id>`, which equals the node id in the pool, so core can match Node to NodeClaim. The pool carries the NodeClaim's taints and `karpenter.sh/unregistered`; core lifts the last one when it has adopted the node, and adds the startup taints then. VKE applies the pool's taints to the node again a little later, so the provider's node controller lifts the unregistered taint once more if it returns.

## Removing a node

When core deletes a NodeClaim (scale-down, consolidation, drift, expiry) it calls Delete until the provider reports the instance gone. The provider finds the pool by NodeClaim UID and deletes it. Two details come from how VKE behaves:

- A pool that is still `pending` cannot be deleted. The provider reports "not yet" and the next call tries again. A pool whose instance never starts stays `pending`, and so cannot be removed this way. The provider reports it after half an hour, with a warning event on the NodeClaim; removing it is left to Vultr support (see [Operations](operations.md#cleaning-up-by-hand)). VKE also refuses while a node of an `active` pool is not active; a refusal that lasts half an hour is reported in the same way.
- Delete is synchronous on VKE: when the call returns, pool and instance are gone.

The provider never modifies or deletes a pool that lacks its `managed` label, even one that carries a NodeClaim's UID.

## Controllers the provider adds

| Controller | What it does |
|---|---|
| NodeClass status | Validates each `VultrNodeClass`, checks the cluster is reachable, and sets `Ready`. Records the cluster's version and region in status. |
| Garbage collection | Every minute, deletes a managed pool that has had no NodeClaim for two minutes. Core does not do this itself. The two minutes are timed from when the pool was first seen orphaned. The same pass reports a managed pool that has been `pending` for half an hour, with a `NodePoolStuckPending` warning on its NodeClaim, and one that VKE has refused to delete for half an hour, with a `NodePoolDeletionRefused` warning. |
| Catalogue refresh | Keeps plans and stock current. |
| NodePool check | Warns on a NodePool that would accept spot capacity (see [Resources](resources.md#nodepool)). |
| Node taints | Lifts `karpenter.sh/unregistered` from a registered node of Karpenter's when VKE has put it back (see Registration above). It touches no other taint and no other node. |

## Drift

A node is drifted, and core replaces it, when:

- the `VultrNodeClass` settings that shape a node (`tag`, `userData`, `vpcOnly`) differ from those the node was launched with (`NodeClassDrift`). The settings' hash is recorded on the pool when it is created, so a Create that is retried later cannot record newer settings than the node has; or
- its pool no longer has one node, autoscaling off and the expected plan (`NodePoolAltered`).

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
| `pkg/providers/instance/vke` | Node pools: create, find, delete, ownership |
| `pkg/providers/instancetype` | Plans to instance types: filtering, capacity, prices |
| `pkg/controllers` | The five controllers above |
| `pkg/metrics` | The provider's Prometheus metrics; see [Monitoring](monitoring.md) |
| `pkg/vultr` | A small Vultr API client with rate limiting and retry rules |
| `pkg/fake` | An in-memory Vultr API for tests |
