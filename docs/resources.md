---
title: Resources
weight: 4
---

# Resources

Karpenter is configured with three kinds of object. Two come from Karpenter itself and one from this provider.

| Kind | API group | Who creates it | Purpose |
|---|---|---|---|
| `NodePool` | `karpenter.sh/v1` | You | Which nodes Karpenter may create: requirements, limits, taints, disruption rules |
| `VultrNodeClass` | `karpenter.ksroot.com/v1alpha1` | You | Vultr-specific settings for the nodes of the NodePools that reference it |
| `NodeClaim` | `karpenter.sh/v1` | Karpenter | One per node Karpenter has asked for |

Behind each NodeClaim there is one node of a VKE node pool. The pools are described [below](#the-node-pools-karpenter-creates).

## VultrNodeClass

Cluster-scoped. A minimal one is valid:

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: default
spec: {}
```

A full one:

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: default
spec:
  tag: team-a
  vpcOnly: false
  userData: |
    #cloud-config
    packages: [htop]
  kubelet:
    maxPods: 110
    kubeReserved:
      cpu: 100m
      memory: 100Mi
    systemReserved:
      cpu: 100m
      memory: 100Mi
    evictionHard:
      memory.available: 100Mi
```

### Spec

| Field | Type | Meaning | Changing it |
|---|---|---|---|
| `tag` | string, up to 255 characters | Tag put on each node pool. VKE allows one tag per pool. | Replaces nodes (drift) |
| `userData` | string, up to 64 KiB | Extra cloud-init in plain text, run on first boot. The provider base64-encodes it for the API. | Replaces nodes (drift) |
| `vpcOnly` | boolean | `true` launches nodes with no public IPv4 address. **They still have a public IPv6 address**: see [Private nodes](#private-nodes). The VPC needs a [NAT Gateway](https://docs.vultr.com/how-to-deploy-a-vpc-only-vultr-kubernetes-engine-with-nat-gateway) for the nodes to reach the internet (Vultr's documentation, read 2026-12-26). Without one VKE refuses the node pool: 422 "VPC-only nodepools require a NAT Gateway" (seen on 2026-12-30, VKE v1.36.8 in `ord`). With one the nodes join, seen on 2026-12-31 (VKE v1.36.8 in `ord`). | Replaces nodes (drift) |
| `poolReusePremiumPercent` | integer, 0 to 100 | How much more than the cheapest plan that fits a node may cost, in percent, if that lets it join an existing node pool. Default: 0. See [below](#specpoolreusepremiumpercent). | Affects new nodes and consolidation; not drift |
| `kubelet` | object | What the nodes' kubelets reserve. See [below](#speckubelet). | Affects new scheduling decisions only |

### spec.poolReusePremiumPercent

By default Karpenter launches the cheapest plan that fits, even if that takes a new node pool. With this field you accept a somewhat higher price to have fewer pools:

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: fewer-pools
spec:
  poolReusePremiumPercent: 10
```

With 10, when the cheapest plan that fits costs $0.030 an hour, a plan of up to $0.033 is chosen instead if it has a node pool that can grow.

- **The limit is exact**, and counts from the cheapest plan in stock that fits. With [NodeOverlays](#nodeoverlay), it counts from the adjusted prices.
- **A premium is only paid to avoid a new pool.** It is not paid if the cheapest plan has a pool that can grow, or if the more expensive plan would need a new pool as well. Nor is it paid for a pool whose nodes are all being removed, or while a node of a cheaper plan that fits is running.
- **Consolidation follows it.** Karpenter replaces a node by a cheaper one in a new pool only if that saves more than the premium. If the cheaper plan is in use already, any saving counts, as without the field. So nodes you paid a premium for can still move to a cheaper plan that has come into use since.
- **Karpenter's cost figures read low.** To make consolidation follow the premium, the provider shows Karpenter the plans in use at a price divided by 1 plus the premium. This is in the `karpenter_nodepools_cost_total` metric and in the savings that consolidation reports. Vultr's bill does not change. The controller's log gives the real prices when it pays a premium.
- **Set the same value for NodePools that take the same pods.** Karpenter compares prices across NodePools. If only one accepts a premium, its plans look cheaper than they are beside those of the others, and a node may be replaced by one that costs up to the premium more.

Changing the field replaces no node by drift. Lowering it can lead consolidation to replace nodes that cost more than the new value allows.

Tested against the fake Vultr API and with Karpenter's own consolidation in the integration suite; not yet tested on a real cluster (2026-12-26).

### spec.kubelet

`kubelet` **does not configure the kubelet**. VKE does that, and offers no way to change it. These fields tell Karpenter what your nodes reserve so that its estimate of what fits on a node matches reality. Leave them unset unless your nodes differ from stock VKE, or you want to [leave room for VKE's own pods](#room-for-vkes-own-pods).

| Field | Default | Meaning |
|---|---|---|
| `maxPods` | `110` | Pod limit per node |
| `kubeReserved` | `cpu: 100m`, `memory: 100Mi` | Kubelet's kube-reserved |
| `systemReserved` | `cpu: 100m`, `memory: 100Mi` | Kubelet's system-reserved |
| `evictionHard` | none | Hard eviction thresholds. Only `memory.available` and `nodefs.available` are understood, as a quantity (`100Mi`) or a percentage (`10%`). |

The defaults are what VKE v1.36 nodes were measured to run with. If pods that Karpenter expected to fit stay pending, compare `kubectl describe node` with these values.

#### Room for VKE's own pods

VKE runs `calico-typha`, part of the cluster's network, as a Deployment. Its pods ask for 250m CPU and 256Mi memory, may run on any node, and have a higher priority than ordinary pods (`system-cluster-critical`). Karpenter sizes a new node for the pods that wait for it and for DaemonSets, so it does not count a `calico-typha` pod that arrives later. If there is no room, Kubernetes evicts one of your pods, and Karpenter may launch another node.

This matters most on plans with 1 vCPU. Of the 800m CPU such a node has for pods, VKE's DaemonSets take 350m; `calico-typha` leaves 200m of the rest. In the live run of 2026-12-30 (VKE v1.36.8 in `ord`) it evicted running pods three times on such nodes. The run had one `calico-typha` pod with 2 nodes in the cluster, two with 3, and three with 4 to 8, never two on one node. Larger clusters have not been observed.

There are two ways to avoid it. By default the provider does neither, because each makes some nodes more expensive, and in that run no more than three nodes at a time had a `calico-typha` pod.

**Keep to larger plans.** Add a requirement to the NodePool: `karpenter.ksroot.com/instance-cpu`, operator `Gt`, value `"1"`. This is the simpler way. The smallest node then costs more: $15 a month for `vc2-2c-2gb` instead of $10 for `vc2-1c-2gb` (Vultr's list prices on 2026-12-30). A larger node that is filled to the brim can still be short of room.

**Reserve the room on every new node.** Add what `calico-typha` asks for to the default `systemReserved`:

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: room-for-vke-pods
spec:
  kubelet:
    systemReserved:
      cpu: 350m       # 100m, and 250m for calico-typha
      memory: 356Mi   # 100Mi, and 256Mi for calico-typha
```

Karpenter then plans each new node with that much to spare, whatever its size, and uses 1-vCPU plans only for pods that ask for up to 200m CPU in all. The cost is up to 250m CPU and 256Mi of every node, also of those that never run `calico-typha`. The room is kept only in Karpenter's plan: once the node is ready, Karpenter goes by what the node reports, and later pods may use it. Changing `kubelet` replaces no existing node by drift.

Both follow from how Karpenter chooses plans. Both were tried on 2026-12-31 (VKE v1.36.8 in `ord`). With the room reserved, four pods of 200m CPU got four `vc2-1c-2gb` nodes; two of the nodes then took a `calico-typha` pod, and no pod was evicted and no further node launched in the ten minutes watched. On plans with 2 vCPUs `calico-typha` displaced nothing in the whole run.

### Private nodes

With `vpcOnly: true` in a network with a NAT Gateway, nodes join, run pods and serve a `LoadBalancer` Service. Seen on 2026-12-31, on VKE v1.36.8 in `ord`:

- The node has no public IPv4 address. VKE lists its private address under both `InternalIP` and `ExternalIP`.
- **It has a public IPv6 address**, which comes with the NAT Gateway: the gateway announces a public IPv6 network on the VPC, and each node takes an address from it. The 78 ordinary nodes in the same VPC took one as well, on their VPC interface; the nodes of the day before, in a VPC without a gateway, had none.
- **Its IPv6 traffic goes out through the gateway, but is not translated.** An outside service sees the node's own IPv6 address, where over IPv4 it sees the gateway's. An access list that admits only the gateway's IPv4 address therefore does not cover a process on the host's network that uses IPv6. An ordinary pod could not reach the internet over IPv6, only over IPv4.
- **From another Vultr site, only ping reached a node on that address.** Over IPv6, none of 320 TCP ports accepted a connection. We sent UDP packets to 8 ports as well, and the node's own counters showed that no TCP or UDP packet from there had arrived. The same held for the address that an ordinary node has from the gateway's network. Pings arrived, and the private node answered them. **From a machine outside Vultr's network it is not yet tested.** The nodes were of VKE's own pools, not launched by Karpenter. This is one test, of one gateway without port forwarding rules. Vultr's documentation says that [inbound traffic is not allowed without such rules](https://docs.vultr.com/support/products/network/vpc-networks/can-i-use-a-nat-gateway-for-inbound-traffic), but does not mention IPv6 there (read the same day).
- The IPv6 address that VKE lists as an `ExternalIP` of a private node is not the one the node has.
- VKE runs `calico-node-private` there instead of `calico-node`, with the same 250m CPU. Karpenter leaves room for it.

Vultr's documentation (read 2026-12-31) describes such nodes as having no public IP and reaching the internet through the gateway. We saw the traffic go that way for both, and the node's own address outside for IPv6. We found no setting for IPv6 on a node pool in Vultr's Go client or Terraform provider (read the same day).

To do without IPv6, tell the node's network service not to take an address from the gateway's announcement, with `userData`:

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: private-no-ipv6
spec:
  vpcOnly: true
  userData: |
    #cloud-config
    write_files:
      - path: /etc/systemd/network/10-netplan-enp1s0.network.d/no-ra.conf
        content: |
          [Network]
          IPv6AcceptRA=no
    runcmd:
      - networkctl reload
```

On 2026-12-31 (VKE v1.36.8 in `ewr`) Karpenter launched one node with it. The node became Ready, and had no public IPv6 address when we looked, three minutes after it started. After a restart it had none either, was Ready again, and VKE's pods on it were running. `enp1s0` was the name of the network interface on that node; the name of the directory depends on it. Until the script has run, during a new node's first boot, the node can have the address like any other. Check a new node with `ip -6 addr show scope global`: it should print nothing. VKE lists an IPv6 address on its Node all the same.

An earlier version of this page set `net.ipv6.conf.all.disable_ipv6` through `/etc/sysctl.d` instead. **That does not last:** a node launched with it had no IPv6 address at first, but had a public one again after a restart (2026-12-31). Changing `userData` replaces the nodes of the NodeClass by drift.

### What can connect to a node

VKE sets up each node's own firewall; this provider does not change it. Its rules were the same on ordinary nodes and on nodes with `vpcOnly: true`, as read on three nodes of VKE's own pools on 2026-12-31 (VKE v1.36.8 in `ord`, plans `vc2-2c-2gb` and `vc2-2c-4gb`):

| From | What the node's firewall lets in |
|---|---|
| Anywhere | SSH (port 22) and the NodePort range (30000 to 32767), over IPv4 and IPv6 |
| The node's VPC | All TCP and UDP |

From a server at another Vultr site, SSH and a NodePort did answer on the public addresses of the ordinary node, over IPv4 and IPv6. A node with `vpcOnly: true` has the NAT Gateway in front of it, which let only ping through in the same test: see [Private nodes](#private-nodes) for what that covered and what is not yet tested.

- **A Service of type `NodePort` is therefore public on ordinary nodes** as soon as it exists. So are the node ports that Kubernetes opens for a `LoadBalancer` Service, unless the Service sets `allocateLoadBalancerNodePorts: false`, which is not yet tested on VKE.
- **Share a VPC only with machines you trust.** What listens on the node's own network can be reached from all of it.

To close ordinary nodes to the internet, use the [VKE firewall](https://docs.vultr.com/products/compute/kubernetes/features/firewall). It belongs to the cluster, not to a NodeClass. From Vultr's documentation, read on 2026-12-31 and 2027-01-01:

- The Vultr Console can turn it on for a cluster that is there already. The API and the command line can do so only when the cluster is created, and Terraform replaces the cluster.
- It admits everything until it has a rule, then only what the rules allow.
- VKE links every worker node to it, and attaches `LoadBalancer` Services to the VPC.

In our test on 2026-12-31 it had one rule for IPv4 and one for IPv6, which admitted SSH from addresses nobody uses. About a minute after the second rule, SSH and a NodePort of an ordinary node no longer answered over either. Vultr says that its firewall groups filter an instance's [public network interface](https://docs.vultr.com/products/compute/instances/cloud-gpu/networking/enable-firewall), which would leave traffic within the VPC alone. Not yet tested: that, a `LoadBalancer` Service with such rules, and nodes that Karpenter launches.

### Status

| Field | Meaning |
|---|---|
| `conditions` | `ValidationSucceeded` and `Ready`. A NodePool whose NodeClass is not Ready launches nothing. |
| `clusterVersion` | The VKE cluster's Kubernetes version, as last seen |
| `region` | The cluster's Vultr region |

A VultrNodeClass that you delete stays, marked for deletion, until no NodeClaim uses it: Karpenter needs it to manage the nodes launched from it. Delete or repoint the NodePools that reference it and it goes once their nodes are gone. A `WaitingOnNodeClaimTermination` event on the NodeClass says what it is waiting for.

`ValidationSucceeded` is `False` with reason `InvalidSpec` for a setting Karpenter cannot use, and `ClusterUnreachable` when the Vultr API could not be reached for a NodeClass that has never been validated. An outage does not un-ready a NodeClass that was working.

## NodePool

NodePools are Karpenter's own; see [the Karpenter documentation](https://karpenter.sh/docs/concepts/nodepools/). On Vultr:

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: default
spec:
  template:
    spec:
      nodeClassRef:
        group: karpenter.ksroot.com
        kind: VultrNodeClass
        name: default
      requirements:
        - key: karpenter.sh/capacity-type
          operator: In
          values: ["on-demand"]
        - key: karpenter.ksroot.com/instance-family
          operator: In
          values: ["vc2", "vhp"]
      expireAfter: 720h
  limits:
    cpu: "64"
  disruption:
    consolidationPolicy: WhenEmptyOrUnderutilized
    consolidateAfter: 10m
```

- **Capacity type.** Vultr has on-demand capacity only. A NodePool may say so with `karpenter.sh/capacity-type In [on-demand]`, as the example does, or leave the requirement out. One that does not accept on-demand, such as `In [spot]`, can launch no node, and the provider puts an `OnDemandNotAllowed` warning event on it. Before Karpenter 1.16 the requirement was needed: without it, no node was ever replaced by a cheaper one.
- **Set `limits`.** They are the cap on what Karpenter can spend.
- **Keep `consolidateAfter` generous.** Vultr bills by the hour, and a node takes minutes to join.
- **Taints** in the template are put on the node pool, and so are on the node from the moment it registers. NodePools with different taints therefore do not share node pools. **Startup taints** are added by Karpenter when it registers the node, before any pod can be scheduled there. They are kept off the node pool because VKE applies a pool's taints to its node again after it has joined, which would bring a startup taint back after it had been removed.

## NodeOverlay

**Alpha in Karpenter, and off by default.** On 2026-12-31 (VKE v1.36.8 in `ord`) an overlay that halved a plan's price made Karpenter launch that plan, and one that added a resource got a pod that asked for it a node. Turn it on with the chart value `settings.featureGates.nodeOverlay=true`.

A NodeOverlay changes the price Karpenter sees for chosen plans, or adds resources to them. This one stands for a discount of 20% on the `vhp` family:

```yaml
apiVersion: karpenter.sh/v1alpha1
kind: NodeOverlay
metadata:
  name: vhp-discount
spec:
  requirements:
    - key: karpenter.ksroot.com/instance-family
      operator: In
      values: ["vhp"]
  priceAdjustment: "-20%"
```

- The provider launches the cheapest plan at the adjusted prices. What Vultr bills does not change.
- `price` sets an hourly price instead of adjusting it. `capacity` adds a resource, such as one that a device plugin offers. The node must come to report that resource itself, or Karpenter does not count it as initialized.
- `kubectl get nodeoverlays` shows whether an overlay is `Ready`. One that conflicts with another of the same weight is not, and is left out.
- After the gate is turned on or the controller starts, a launch waits until the overlays have been read. A NodeClaim that waits says `NodeOverlaysNotEvaluated`.

## Labels to select on

Use these in NodePool requirements and in pod node selectors and affinities.

| Label | Example | Notes |
|---|---|---|
| `node.kubernetes.io/instance-type` | `vc2-2c-4gb` | The Vultr plan id |
| `karpenter.ksroot.com/instance-family` | `vc2`, `vhf`, `vhp`, `voc` | The plan's type |
| `karpenter.ksroot.com/instance-cpu` | `2` | vCPUs. Supports `Gt` and `Lt`. |
| `karpenter.ksroot.com/instance-memory` | `4096` | MiB. Supports `Gt` and `Lt`. |
| `karpenter.ksroot.com/instance-cpu-vendor` | `amd`, `intel` | Absent where Vultr does not say |
| `karpenter.sh/capacity-type` | `on-demand` | Always |
| `kubernetes.io/arch` | `amd64` | Always |
| `topology.kubernetes.io/region` | `ewr` | The cluster's region |
| `topology.kubernetes.io/zone` | `ewr` | The region again: Vultr regions have no zones |
| `karpenter.sh/nodepool` | `default` | Set by Karpenter |

VKE sets labels of its own on every node. Karpenter has to know of them in advance: it sets aside room on a new node only for the DaemonSets whose node selector it can tell the node will match. The provider declares these, with the values seen on VKE v1.36.8 on 2026-12-22 (on `vc2` plans, in pools that were not VPC-only) and again on 2026-12-30 (on a `vhf` plan, in `ord`):

| Label | Declared as | Notes |
|---|---|---|
| `node.kubernetes.io/kube-proxy-ds-ready` | `true` | VKE's kube-proxy DaemonSet selects on it |
| `vultr.com/baremetal` | `false` | The provider offers no bare metal plans |
| `vke.vultr.com/gpu` | `false` on plans without a GPU | Not declared on GPU plans: what VKE sets there has not yet been observed |
| `vke.vultr.com/private-only-node` | `true` for a NodeClass with `vpcOnly: true`, otherwise `false` | `true` was seen on 2026-12-31. VKE's Calico DaemonSets select on it |

Where a label is not declared, a DaemonSet that selects on it is left out of Karpenter's sizing of the node, and a pod that selects on it gets no node from that NodeClass or plan. VKE also labels each node with its pool and version (`vke.vultr.com/node-pool`, `vke.vultr.com/node-pool-id`, `vke.vultr.com/node-id`, `vke.vultr.com/version`); those differ per node and are not declared.

### Which plans are offered

A plan is offered when it has at least 1 vCPU and 2 GB of memory, has local disk, can be deployed on demand, has a price, and its family is in `allowedPlanTypes` (default `vc2`, `vhf`, `vhp`, `voc`). GPU plans are [opt-in](#gpu-plans). A plan that is out of stock in the region is offered as unavailable, and one that Vultr refuses at launch, or of which a node does not come, is [avoided for a while](operations.md#troubleshooting).

Prices are Vultr's published hourly prices, including per-region prices where a region has its own.

### GPU plans

**Not yet seen to work** (2026-12-31). Tried once, with `vcg-a16-6c-60g-16vram` on VKE v1.36.8 in `ewr`: VKE accepted the plan, started the instance within a minute, and installed NVIDIA's GPU operator in the cluster by itself. But the node had not joined after 15 minutes, when Karpenter gives a node up and deletes it. Whether it joins later is not known, nor whether it then offers `nvidia.com/gpu`, nor what VKE's own GPU label says there. Karpenter 1.16 has no setting for the 15 minutes.

GPU plans are in two families: `vcg` (L40S) and `vdm` (the others, such as A16 and A40). Neither is offered unless you add it to `allowedPlanTypes`, for example `vc2,vhf,vhp,voc,vcg,vdm`.

A plan with NVIDIA GPUs is offered with that many `nvidia.com/gpu`, so a pod that asks for one gets a node with one. For `vdm` plans the Vultr API leaves the number out (seen 2026-12-25), and the provider works it out from the GPU memory in the plan's id: `vcg-a16-12c-120g-32vram` has two A16 GPUs of 16 GB. A plan of a model it does not know, and an AMD plan, is offered without a GPU resource.

Give GPU nodes a NodePool of their own, with the taint `nvidia.com/gpu`, so that ordinary pods stay off them, and a limit. To choose a model, require its plans with `node.kubernetes.io/instance-type`; there is no label for the GPU model.

## The node pools Karpenter creates

A node pool holds all the nodes of one kind: those with the same plan, taints and VultrNodeClass settings, whichever NodePool they are for. When Karpenter needs a node, the provider scales up the pool of that kind, and creates one only if there is none that can grow. Each NodeClaim has one node of a pool. A pool goes with its last node. [Architecture](architecture.md#shared-node-pools) has more.

Karpenter recognises its pools by these pool labels, which VKE also copies onto the nodes:

| Pool label | Value |
|---|---|
| `karpenter.ksroot.com/managed` | `shared` |
| `karpenter.ksroot.com/pool-strategy` | `shared` |
| `karpenter.ksroot.com/pool-key` | A hash of what the nodes have in common: plan, taints, and the NodeClass's settings |
| `karpenter.ksroot.com/vultrnodeclass-hash` | A hash of the VultrNodeClass settings the nodes were launched with, used to detect drift |

Pools made before 2026-12-26 held one node each. They have `managed` = `true`, `pool-strategy` = `per-claim`, and the labels `nodeclaim`, `nodeclaim-uid` and `nodepool`. Karpenter keeps them until their node goes, and adds no nodes to them.

Karpenter only ever changes or deletes pools with the `managed` label. Pools you create yourself are left alone, and are never scaled up for a pod, even if they have the right plan.

Do not edit Karpenter's pools. If you raise the size of one, the extra node is deleted again after some minutes. If you lower it, you cannot say which node goes, and it may be one in use (what VKE does then has not been tested). If you switch a pool's autoscaler on or change its plan, Karpenter treats **all** its nodes as drifted and replaces them. Removing the labels makes Karpenter lose track of the pool, which then bills until you delete it.

A node whose NodeClaim no longer exists is deleted after about two minutes, or up to half an hour if a launch is waiting for a node of its kind.
