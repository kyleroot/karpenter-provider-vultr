---
title: Compatibility
weight: 7
---

# Compatibility

## Karpenter

The provider is built on Karpenter core [`sigs.k8s.io/karpenter`](https://github.com/kubernetes-sigs/karpenter) **v1.16.0**, with the `karpenter.sh/v1` API for NodePools and NodeClaims.

## Kubernetes

Karpenter publishes which Kubernetes versions each of its releases supports in its [compatibility matrix](https://karpenter.sh/docs/upgrading/compatibility/). As of 2026-12-27 it lists Karpenter 1.16.x for Kubernetes 1.32 to 1.37.

VKE offers three Kubernetes minor versions at a time. On 2026-11-30 and again on 2026-12-25 those were v1.35, v1.36 and v1.37. The integration suite runs against a local API server of each of the three on every change; "tested live" means on a real VKE cluster.

| Kubernetes on VKE | Karpenter core says | This provider |
|---|---|---|
| v1.37 | Supported (1.15 and later) | Integration suite only; not yet tested live |
| v1.36 | Supported (1.13 and later) | Tested live (v1.36.6, v1.36.8), and in the integration suite |
| v1.35 | Supported (1.9 and later) | Integration suite only; not yet tested live |

The live tests from 2026-12-30 to 2027-01-01 (v1.36.8) ran with Karpenter 1.16; those before it with 1.15.

"Not yet tested live" means exactly that: nothing is known to be wrong. Testing every version VKE offers, on every release, is [planned](https://github.com/kyleroot/karpenter-provider-vultr/issues/9).

## Vultr

- Any VKE region. The provider reads the region from the cluster.
- Plan families `vc2`, `vhf`, `vhp` and `voc` by default.
- Values measured on VKE, such as the kubelet's reservations, were taken on v1.36 in `ewr` with 2 GB and 4 GB plans, and held in `ord` on 2026-12-30 and 2026-12-31 with 2 GB and 8 GB plans. On a 16 GB plan in `ewr` on 2026-12-31 the CPU was as estimated, and the memory 2.7% more. Other versions and sizes may differ; see [Resources](resources.md#speckubelet).

## API stability

`VultrNodeClass` is `v1alpha1`. Fields may change or be removed between releases without a conversion path until it reaches `v1beta1`.
