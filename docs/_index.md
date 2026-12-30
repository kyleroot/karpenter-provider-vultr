---
title: Karpenter provider for Vultr
weight: 1
---

# Karpenter provider for Vultr

A [Karpenter](https://karpenter.sh) cloud provider for [Vultr Kubernetes Engine](https://www.vultr.com/kubernetes/) (VKE).

Karpenter watches for pods that cannot be scheduled, launches nodes sized for them, and removes or replaces nodes as demand changes. This provider lets it do that on VKE: it picks a Vultr plan for each node from the whole catalogue, by price, and creates and deletes VKE node pools to match.

This is a community project. It is not affiliated with or endorsed by Vultr.

## Status

Early development, not ready for production.

- On 2026-11-30 the provider launched, consolidated and removed nodes on a real VKE cluster (Kubernetes v1.36), with the controller run from a workstation.
- On 2026-12-30 the whole live test suite ran for the first time, on VKE v1.36.8 with the Helm chart installed in the cluster: 17 of 22 scenarios passed, and one more when it was run again. The other four are [still open](https://github.com/kyleroot/karpenter-provider-vultr/issues/20), one of them for a [fault in the provider](https://github.com/kyleroot/karpenter-provider-vultr/issues/82) that has been fixed since and not yet been tried on a real cluster.
- Since 2026-12-26 nodes of the same kind share a node pool. That run was its first on a real cluster.
- There is no release yet. Test images of `main` are public, and the Helm chart is installed from a clone. See [Installation](installation.md).
- The API (`karpenter.ksroot.com/v1alpha1`) may change.
- What has to hold before a first alpha release, and before beta, is set out in [Release stages](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/policies/releases.md).

Open work is tracked in the [GitHub issues](https://github.com/kyleroot/karpenter-provider-vultr/issues).

## Where to go

| Page | What it covers |
|---|---|
| [Installation](installation.md) | Prerequisites, installing the chart, a first NodePool, scaling up and down, removing everything |
| [Architecture](architecture.md) | How a pending pod becomes a VKE node, and what each part of the controller does |
| [Resources](resources.md) | `VultrNodeClass`, what a NodePool needs on Vultr, labels, and the node pools Karpenter creates |
| [Guides](guides/_index.md) | Common setups: a first NodePool, cost bounds, dedicated and tainted nodes |
| [Operations](operations.md) | Upgrades, finding and cleaning up what Karpenter made, troubleshooting, limits |
| [Monitoring](monitoring.md) | Collecting the controller's metrics, the metrics this provider adds, example alerts |
| [Compatibility](compatibility.md) | Supported Kubernetes and Karpenter versions |
| [Comparison](comparison.md) | How this differs from the VKE cluster autoscaler and from other Karpenter providers |
| [Development](development.md) | Building, the test layers, running against a throwaway cluster |
| [Design notes](design.md) | The original design, the live test results and open risks |
| [Upstream watch](upstream-watch.md) | Changes coming in Karpenter core and what they mean here |

Karpenter itself is documented at [karpenter.sh](https://karpenter.sh/docs/). NodePools, scheduling and disruption work the same here as there; these pages cover only what is specific to Vultr.
