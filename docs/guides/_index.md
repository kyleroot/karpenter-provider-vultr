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

**None has yet been followed on a real cluster.** Each says at its top what has been seen live. The integration suite applies the manifests to a local Kubernetes API server on every change, and runs Karpenter's scheduler over them against a fake of the Vultr API.
