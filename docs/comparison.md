---
title: Comparison
nav_order: 7
---

# Comparison

## With the VKE cluster autoscaler

VKE ships the Kubernetes [cluster autoscaler](https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler). You switch it on per node pool and it adds or removes nodes within the limits you set.

| | VKE cluster autoscaler | Karpenter with this provider |
|---|---|---|
| Node sizes | Fixed per pool. You decide the plans in advance, one pool each. | Chosen per node from the whole catalogue, to fit the pending pods |
| Price | Not considered | The cheapest plan that fits |
| Scale-down | Removes underused nodes from a pool | Also replaces nodes with cheaper ones and packs pods onto fewer nodes |
| Replacing old or changed nodes | No | Yes: expiry and drift |
| What it manages | Pools you created | Pools it creates itself, one per node |
| Maturity on Vultr | Supported by Vultr | Community project in early development |

They can run in the same cluster, because Karpenter creates its pools with autoscaling off and the cluster autoscaler only touches pools that have it on. The live test cluster ran both. Whether the two ever interfere in practice is still [to be confirmed](https://github.com/kyleroot/karpenter-provider-vultr/issues/15).

If your workloads fit a few node sizes you can name in advance, the cluster autoscaler is the simpler and supported choice.

## With other Karpenter providers

All of these share Karpenter's core: NodePools, scheduling, consolidation and drift behave the same. They differ in how a node comes to exist.

| Provider | Nodes are | Spot | Zones | Notes |
|---|---|---|---|---|
| [AWS](https://github.com/aws/karpenter-provider-aws) | EC2 instances launched directly | Yes | Yes | The original and most complete. Its [documentation](https://karpenter.sh/docs/) is the reference for Karpenter's concepts. |
| [Azure](https://github.com/Azure/karpenter-provider-azure) | VMs joined to AKS | Yes | Yes | Also offered managed, as AKS Node Auto Provisioning |
| [Linode](https://github.com/linode/karpenter-provider-linode) | LKE node pools | No | No | The closest relative of this project: a managed Kubernetes service that only takes workers through pools |
| [Oracle](https://docs.oracle.com/en-us/iaas/Content/ContEng/Tasks/conteng-kpo.htm) | Compute instances joined to OKE | See its docs | Yes | Publishes a Kubernetes version table per release |
| [Cluster API](https://github.com/kubernetes-sigs/karpenter-provider-cluster-api) | Cluster API machines | Depends | Depends | Works through whatever infrastructure Cluster API manages |
| **Vultr (this project)** | VKE node pools, one node each | No | No | |

### What is simpler on Vultr

Vultr's model is small, and the provider is correspondingly small.

- **No images, subnets, security groups or instance profiles to select.** VKE supplies the node image and joins the node to the cluster. `VultrNodeClass` has four fields; AWS's `EC2NodeClass` has about twenty.
- **No spot and no zones**, so no interruption handling and no zonal capacity logic.
- **No bootstrap code.** The provider never renders kubelet configuration or user data to join a node.
- **Prices come from one public API call.**

### What it costs

- **The kubelet is VKE's.** Its settings cannot be changed, only described to Karpenter.
- **Nodes arrive in minutes, not seconds.** A node pool takes longer to produce a node than a bare instance would.
- **Hourly billing** makes aggressive consolidation expensive.
- **One node pool per node** means a cluster with many Karpenter nodes has many pools. The limit on pools per cluster is not published; sixty were accepted in testing.

### Why node pools and not instances

VKE documents no way to join a plain Vultr instance to a VKE cluster, so node pools are the only supported way to add a worker. Managing instances directly would mean running Kubernetes yourself, without VKE, which is a different project.

Giving each node its own pool is what lets Karpenter choose a plan per node. The alternative, sharing one pool per plan among NodeClaims, needs logic to decide which NodeClaim owns which node of a pool and to guard concurrent resizes. That path stays open: the pool strategy sits behind an interface and is recorded on each pool.

## Other work on Karpenter for Vultr

[crob1140/karpenter-provider-vultr](https://github.com/crob1140/karpenter-provider-vultr) is an earlier, independent project that launches Vultr instances for self-managed clusters. This project targets VKE and shares no code with it.
