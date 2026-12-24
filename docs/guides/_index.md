---
title: Guides
weight: 5
---

# Guides

Common setups, with manifests that can be applied as written once Karpenter is [installed](../installation.md).

| Guide | What it covers |
|---|---|
| [A first NodePool](first-nodepool.md) | A node class, a NodePool, and a workload that scales it up and down |
| [Keeping costs bounded](cost-bounds.md) | Limits, consolidation and expiry with hourly billing, and how a plan is chosen |
| [Dedicated and tainted nodes](dedicated-nodes.md) | Taints, startup taints, and what VKE does with them |
| [Workload-driven scaling](workload-scaling.md) | Karpenter with the Horizontal Pod Autoscaler or KEDA |
| [Safe disruption](safe-disruption.md) | PodDisruptionBudgets, `karpenter.sh/do-not-disrupt`, disruption budgets, and what a drain does |
| [Storage and load balancers](storage-and-load-balancers.md) | Block storage volumes and `LoadBalancer` Services on nodes that come and go |
| [Beside VKE's own node pools](beside-vke-node-pools.md) | Fixed pools, the VKE autoscaler, and where the controller runs |
| [GitOps installs](gitops.md) | The chart with Argo CD or Flux, and the API key Secret |

**None has yet been followed on a real cluster.** Each says at its top what has been seen live. On every change, the integration suite applies the manifests that use only Kubernetes' and Karpenter's own kinds to a local Kubernetes API server, and runs Karpenter's scheduler over the NodePools and most of the workloads against a fake of the Vultr API. For Argo CD, Flux, KEDA and External Secrets it checks only that the manifests are well formed, and that the chart values they set exist.
