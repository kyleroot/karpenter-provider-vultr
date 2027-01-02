---
title: Installation
weight: 2
---

# Installation

**There is no release yet.** What there is:

- **Container images** at `ghcr.io/kyleroot/karpenter-provider-vultr`, for `linux/amd64` only, which anyone can pull without signing in (checked on 2026-12-27). One is built from each push to `main` and tagged `sha-` and the first seven characters of its last commit. They are for testing, and are published without waiting for the commit's checks. There is no version tag and no `latest`.
- **The Helm chart**, in this repository only. From the first release on it is also published to GitHub's container registry, at `oci://ghcr.io/kyleroot/charts/karpenter-provider-vultr` (set up on 2026-12-31, not yet used). It has been installed on four real clusters, from 2026-12-30 to 2027-01-01 (VKE v1.36.8, twice in `ord` and twice in `ewr`), with one replica, and ran the live suite there. Two replicas have not yet been tested on VKE.

Expect these steps to change.

## Prerequisites

Installation can succeed and node launches still fail later if one of these is missing.

- **A VKE cluster** on a Kubernetes version in the [compatibility table](compatibility.md).
- **At least one ordinary node pool** that Karpenter does not manage, with room for Karpenter's own pods. The chart keeps the controller off the nodes Karpenter launches. The chart runs two replicas that refuse to share a node, so use two nodes, or set `replicas=1`.
- **A Vultr API key**, with the cluster's nodes allowed in the key's access control list (Account → API in the Vultr console). Unless an access policy limits its user, a key gives access to the whole account, not one cluster: keep it in a Secret and limit who can read it. Vultr's documentation (read 2026-12-26) describes [policies](https://docs.vultr.com/platform/iam/policies/how-to-create-a-policy) that can name a single cluster; the controller has [not yet been tested](https://github.com/kyleroot/karpenter-provider-vultr/issues/53) with a key limited that way.
- **Helm 3** and `kubectl`.
- **Account limits high enough** for the instances Karpenter will create. Each Karpenter node is one instance.

Leave the VKE autoscaler off for pools Karpenter creates. Karpenter creates them that way, scales them itself, and treats the nodes of a pool that had autoscaling switched on as drifted.

## Install the chart

First give the API key to the cluster:

```sh
kubectl create namespace karpenter
kubectl -n karpenter create secret generic vultr-api-key --from-literal=api-key="$VULTR_API_KEY"
```

### From a release

**This works from the first release on, `v0.1.0`, which does not exist yet.** Until then, install [from a clone](#from-a-clone).

```sh
version=0.1.0
helm install karpenter oci://ghcr.io/kyleroot/charts/karpenter-provider-vultr --version "$version" \
  --namespace karpenter \
  --set vultr.clusterID="<your VKE cluster id>" \
  --set vultr.apiKey.existingSecret=vultr-api-key
```

The chart uses the image of its own version. No clone and no login are needed.

### From a clone

For a commit of `main` that is not a release. Install the chart from the clone, and name the image of the same commit, because the chart's default is the image of a release:

```sh
git clone https://github.com/kyleroot/karpenter-provider-vultr
cd karpenter-provider-vultr
tag="sha-$(git rev-parse HEAD | cut -c1-7)"
```

Look up the commit on GitHub first: its checks should be green. The image takes some minutes to appear after a push.

```sh
helm install karpenter charts/karpenter-provider-vultr \
  --namespace karpenter \
  --set vultr.clusterID="<your VKE cluster id>" \
  --set vultr.apiKey.existingSecret=vultr-api-key \
  --set controller.image.tag="$tag"
```

### Either way

To run the image from a registry of your own, set `controller.image.repository`, and `imagePullSecrets` if it needs a login.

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

`settings.featureGates.nodeOverlay` (default `false`) turns on [NodeOverlays](resources.md#nodeoverlay), an alpha feature of Karpenter, tried on a real cluster on 2026-12-31. `settings.featureGates.nodeRepair` (default `false`) lets Karpenter [replace unhealthy nodes](operations.md#replacing-unhealthy-nodes); it is alpha too, and was tried on a real cluster once, on 2026-12-31.

### Upgrading the chart

Helm installs the CRDs in the chart's `crds/` directory on first install but does not upgrade them. Apply those of the new version yourself first, then upgrade:

```sh
chart=oci://ghcr.io/kyleroot/charts/karpenter-provider-vultr
version=0.2.0      # the version to upgrade to
helm show crds "$chart" --version "$version" | kubectl apply --server-side --force-conflicts -f -
helm upgrade karpenter "$chart" --version "$version" --namespace karpenter --reset-then-reuse-values
```

From a clone, apply the directory instead, and upgrade from the same clone with `controller.image.tag` set to its commit as above:

```sh
kubectl apply --server-side --force-conflicts -f charts/karpenter-provider-vultr/crds/
```

`--force-conflicts` is needed because Helm made the CRDs, and Kubernetes otherwise refuses to let `kubectl` change them (seen on 2026-12-31 with a local API server, v1.36.2).

`--reset-then-reuse-values` keeps the values you set before. If you first installed from a clone, add `--set controller.image.tag=` when you go over to a release, or the old image stays.

An upgrade from one version of the chart to another has not yet been tested on a real cluster (2026-12-31). If you pass `--reuse-values` to `helm upgrade`, pass `--reset-then-reuse-values` instead: the former leaves out the new chart's defaults.

### From Karpenter 1.15 to 1.16

- Check that the cluster runs Kubernetes 1.32 or later ([Compatibility](compatibility.md#kubernetes)).
- Apply the CRDs first, as above. If you go back to the earlier chart later, leave the newer CRDs in place.
- A disruption budget without `reasons` now gets them filled in by the API server: `Empty`, `Drifted` and `Underutilized`. Such a budget does not limit [node repair](operations.md#replacing-unhealthy-nodes) (`Unhealthy`), which is off by default. A GitOps tool may report a difference; write the three out in the NodePool to settle it.
- The requirement `karpenter.sh/capacity-type In [on-demand]` is no longer needed. NodePools that have it work as before.
- The warning event `CapacityTypeNotRestricted` is gone. `OnDemandNotAllowed` takes its place, on NodePools that do not accept on-demand capacity. Change any alert that looks for the old reason.
- Karpenter's metrics `operator_status_condition_*` and `operator_termination_*` are gone. Use the ones named after the kind of object, such as `operator_nodeclaim_status_condition_*`.
- `karpenter_scheduler_unschedulable_pods_count` no longer has the label `controller`.

## Create a VultrNodeClass and a NodePool

[`examples/default.yaml`](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/examples/default.yaml) is a starting point. From a clone:

```sh
kubectl apply -f examples/default.yaml
kubectl get vultrnodeclass,nodepool
```

Without one, download that file, from the tag of your release, and apply it.

The VultrNodeClass should show `READY True` within a few seconds. [Resources](resources.md) describes both objects, and the [guides](guides/_index.md) show NodePools for common setups.

The example has this requirement, which says that Vultr has on-demand capacity only:

```yaml
- key: karpenter.sh/capacity-type
  operator: In
  values: ["on-demand"]
```

You may leave it out. A NodePool that does not accept on-demand can launch no node, and gets an `OnDemandNotAllowed` warning event.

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
