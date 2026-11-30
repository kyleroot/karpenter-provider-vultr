# Installing

**The chart has not been installed on a real VKE cluster yet, and no container image is published.** These are the intended steps; expect them to change after the first live test.

## Before you start

- A VKE cluster with at least one ordinary node pool that Karpenter does not manage. Karpenter's own pods run there: the chart keeps them off the nodes Karpenter launches.
- A Vultr API key. Vultr API keys give access to the whole account, not one cluster, so store it in a Secret and limit who can read it.
- The VKE autoscaler turned off for the pools Karpenter creates. Karpenter creates them that way and treats a pool that has been switched on or resized as drifted.

## Install

Create the Secret, then install the chart:

```sh
kubectl create namespace karpenter
kubectl -n karpenter create secret generic vultr-api-key --from-literal=api-key="$VULTR_API_KEY"

helm install karpenter charts/karpenter-provider-vultr \
  --namespace karpenter \
  --set vultr.clusterID="<your VKE cluster id>" \
  --set vultr.apiKey.existingSecret=vultr-api-key
```

Then create a VultrNodeClass and a NodePool. [examples/default.yaml](../examples/default.yaml) is a starting point:

```sh
kubectl apply -f examples/default.yaml
```

Helm installs the CRDs in the chart's `crds/` directory on first install but does not upgrade them. When upgrading the chart, apply them yourself first:

```sh
kubectl apply --server-side -f charts/karpenter-provider-vultr/crds/
```

## Settings

Chart values under `vultr`:

| Value | Meaning |
|---|---|
| `clusterID` | ID of the VKE cluster. Required. |
| `apiKey.existingSecret`, `apiKey.key` | Secret and key holding the Vultr API key. |
| `apiKey.value` | The key itself; the chart then creates the Secret. Prefer `existingSecret`. |
| `nodePoolQuota` | The most node pools the cluster may hold, counting your own. Karpenter stops creating pools at this number. Empty means no check. |
| `allowedPlanTypes` | Plan families to offer, comma-separated. Default: `vc2,vhf,vhp,voc`. |
| `vmMemoryOverheadPercent` | Share of a plan's memory assumed unavailable to the operating system. Default: `0.05`. |

## VultrNodeClass

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: default
spec:
  tag: team-a            # one tag, applied to each node pool
  vpcOnly: false         # true: no public IPv4 address
  userData: |            # extra cloud-init, run on first boot
    #cloud-config
    packages: [htop]
  kubelet:               # estimates only; see below
    maxPods: 110
```

`kubelet` does not configure the kubelet. VKE does that. It tells Karpenter what your nodes reserve, so that its estimate of how much fits on a node matches reality. The defaults are estimates too; if pods that Karpenter expected to fit stay pending, compare `kubectl describe node` with the values here.

## Labels you can select on

| Label | Example |
|---|---|
| `node.kubernetes.io/instance-type` | `vc2-2c-4gb` (the Vultr plan id) |
| `karpenter.ksroot.com/instance-family` | `vc2`, `vhf`, `vhp`, `voc` |
| `karpenter.ksroot.com/instance-cpu` | `2` |
| `karpenter.ksroot.com/instance-memory` | `4096` (MiB) |
| `karpenter.ksroot.com/instance-cpu-vendor` | `amd`, `intel` |
| `topology.kubernetes.io/region` and `topology.kubernetes.io/zone` | `ewr` |

Vultr regions have no zones, so the zone label carries the region. Every node is `karpenter.sh/capacity-type: on-demand`.

## How it works

Each node Karpenter launches is a VKE node pool holding exactly one node, on the plan Karpenter picked. The pools carry labels under `karpenter.ksroot.com/`, and Karpenter only ever changes or deletes pools with its `managed` label. Pools you create yourself are left alone.

A pool whose NodeClaim has disappeared is deleted after about two minutes.

## Known limits

- Tested once on a real cluster (2026-11-30); the chart itself has not been installed on one.
- Every NodePool needs the requirement `karpenter.sh/capacity-type In [on-demand]`, as in the example. Without it Karpenter asks for spot nodes when consolidating, which Vultr does not have, so nodes are never replaced. Karpenter puts a `CapacityTypeNotRestricted` warning event on a NodePool that lacks it.
- A plan that Vultr refuses at launch (out of stock, for example) is avoided for about three minutes.
- No node repair and no in-place reboot.
- Only x86 plans with local disks. GPU plans are off by default.
- Deleting a VultrNodeClass that NodePools still use is not prevented.
