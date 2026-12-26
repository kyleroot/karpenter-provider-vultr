---
title: Installation
weight: 2
---

# Installation

**There is no public container image yet.** Until one is, installing the chart means building the image from the `Dockerfile` and pushing it to a registry your cluster can pull from, then pointing the chart's `controller.image` values at it. The chart itself has not yet been installed on a real cluster; the live test ran the controller from a workstation (see [Development](development.md)). Expect these steps to change.

## Prerequisites

Installation can succeed and node launches still fail later if one of these is missing.

- **A VKE cluster** on a Kubernetes version in the [compatibility table](compatibility.md).
- **At least one ordinary node pool** that Karpenter does not manage, with room for Karpenter's own pods. The chart keeps the controller off the nodes Karpenter launches. The chart runs two replicas that refuse to share a node, so use two nodes, or set `replicas=1`.
- **A Vultr API key**, with the cluster's nodes allowed in the key's access control list (Account → API in the Vultr console). Unless an access policy limits its user, a key gives access to the whole account, not one cluster: keep it in a Secret and limit who can read it. Vultr's documentation (read 2026-12-26) describes [policies](https://docs.vultr.com/platform/iam/policies/how-to-create-a-policy) that can name a single cluster; the controller has [not yet been tested](https://github.com/kyleroot/karpenter-provider-vultr/issues/53) with a key limited that way.
- **Helm 3** and `kubectl`.
- **Account limits high enough** for the instances Karpenter will create. Each Karpenter node is one instance.

Leave the VKE autoscaler off for pools Karpenter creates. Karpenter creates them that way, scales them itself, and treats the nodes of a pool that had autoscaling switched on as drifted.

## Install the chart

```sh
kubectl create namespace karpenter
kubectl -n karpenter create secret generic vultr-api-key --from-literal=api-key="$VULTR_API_KEY"

helm install karpenter charts/karpenter-provider-vultr \
  --namespace karpenter \
  --set vultr.clusterID="<your VKE cluster id>" \
  --set vultr.apiKey.existingSecret=vultr-api-key
```

The cluster id is in the Vultr console's URL for the cluster, and in `GET /v2/kubernetes/clusters`. Karpenter reads the cluster's region from it.

Check that the controller is running:

```sh
kubectl -n karpenter get pods
kubectl -n karpenter logs deploy/karpenter | grep "discovered VKE cluster"
```

### Settings

Chart values under `vultr`:

| Value | Meaning |
|---|---|
| `clusterID` | ID of the VKE cluster. Required. |
| `apiKey.existingSecret`, `apiKey.key` | Secret and key holding the Vultr API key. |
| `apiKey.value` | The key itself; the chart then creates the Secret. Prefer `existingSecret`. |
| `nodePoolQuota` | The most node pools the cluster may hold, counting your own. Karpenter stops creating pools at this number, but still adds nodes to the pools it has. Empty means no check. |
| `allowedPlanTypes` | Plan families to offer, comma-separated. Default: `vc2,vhf,vhp,voc`. For GPU plans see [Resources](resources.md#gpu-plans). |
| `vmMemoryOverheadPercent` | Share of a plan's memory assumed unavailable to the operating system. Default: `0.05`. |

The other values are those of Karpenter's own chart (replicas, resources, log level, feature gates).

`settings.featureGates.nodeOverlay` (default `false`) turns on [NodeOverlays](resources.md#nodeoverlay), an alpha feature of Karpenter that has not yet been tested on a real cluster (2026-12-26).

### Upgrading the chart

Helm installs the CRDs in the chart's `crds/` directory on first install but does not upgrade them. Apply them yourself before upgrading:

```sh
kubectl apply --server-side -f charts/karpenter-provider-vultr/crds/
```

## Create a VultrNodeClass and a NodePool

[`examples/default.yaml`](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/examples/default.yaml) is a starting point:

```sh
kubectl apply -f examples/default.yaml
kubectl get vultrnodeclass,nodepool
```

The VultrNodeClass should show `READY True` within a few seconds. [Resources](resources.md) describes both objects, and the [guides](guides/_index.md) show NodePools for common setups.

Every NodePool on Vultr needs this requirement, which the example includes:

```yaml
- key: karpenter.sh/capacity-type
  operator: In
  values: ["on-demand"]
```

Without it, Karpenter asks for spot nodes when consolidating. Vultr has none, so nodes would never be replaced by cheaper ones. Karpenter puts a `CapacityTypeNotRestricted` warning event on a NodePool that lacks it.

## Scale up

Create a workload that does not fit on the existing nodes:

```sh
kubectl create deployment inflate --image=registry.k8s.io/pause:3.10 --replicas=0
kubectl set resources deployment inflate --requests=cpu=500m,memory=512Mi
kubectl scale deployment inflate --replicas=3
kubectl get nodeclaims -w
```

A NodeClaim appears at once with a plan and a `vultr://` provider id. The node joins a few minutes later: in the live test, between two and a half and seven minutes depending on the plan.

## Scale down

```sh
kubectl delete deployment inflate
```

With the example's settings, Karpenter removes an empty node about ten minutes later (`consolidateAfter: 10m`). Vultr bills by the hour, so replacing nodes too eagerly costs money; the example is deliberately slow.

## Remove everything

Delete the NodePools first, so that Karpenter removes its node pools in an orderly way, then uninstall:

```sh
kubectl delete nodepools.karpenter.sh --all
kubectl get nodeclaims.karpenter.sh     # wait until none are left
helm uninstall karpenter --namespace karpenter
```

If you uninstall first, the node pools Karpenter created stay and keep billing. [Operations](operations.md#finding-what-karpenter-created) shows how to find them.
