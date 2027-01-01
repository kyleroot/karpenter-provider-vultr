---
title: Operations
weight: 5
---

# Operations

## Finding what Karpenter created

In the cluster:

```sh
kubectl get nodeclaims.karpenter.sh -o wide
kubectl get nodes -l karpenter.ksroot.com/managed
```

In Vultr, Karpenter's node pools are the ones with the label `karpenter.ksroot.com/managed`. Its value is `shared`, or `true` on pools made before 2026-12-26, which held one node each. A shared pool is named after its plan, followed by a part of its key, for example `vc2-2c-4gb-1f0c9a3e`. The same kind of node can have more than one pool, for example when the first cannot grow; the further ones end in a number, such as `vc2-2c-4gb-1f0c9a3e-2`, because VKE wants every pool of a cluster to have a name of its own (seen on 2026-12-30, VKE v1.36.8 in `ord`).

```sh
curl -s -H "Authorization: Bearer $VULTR_API_KEY" \
  "https://api.vultr.com/v2/kubernetes/clusters/$CLUSTER_ID/node-pools?per_page=500" |
  jq -r '.node_pools[] | select(.labels["karpenter.ksroot.com/managed"] // "" | IN("shared", "true")) | [.id, .label, .plan, .status, .node_quantity] | @tsv'
```

Which node belongs to which NodeClaim is recorded in the cluster only. A NodeClaim's `status.providerID` is `vultr://` and the id of the node, which each pool lists under `nodes`.

## Cleaning up by hand

Normally you never need to: deleting a NodePool or NodeClaim removes its nodes, a pool goes with its last node, and a node whose NodeClaim is gone is collected after about two minutes while Karpenter runs.

To remove one node and keep the others, delete its NodeClaim. Do not lower a pool's size instead: that does not say which node is to go, and it may be one in use.

If Karpenter is no longer running, delete the pools that the listing above shows, **with all their nodes**:

```sh
curl -s -X DELETE -H "Authorization: Bearer $VULTR_API_KEY" \
  "https://api.vultr.com/v2/kubernetes/clusters/$CLUSTER_ID/node-pools/$POOL_ID"
```

Afterwards, look at the account's instances too. When a pool of two nodes was deleted on 2026-12-26 (VKE v1.36.8, `ewr`), VKE started another instance meanwhile, which was still there a minute and a half after the pool had gone.

A pool whose status is still `pending` answers 403 "Cannot close Node Pool until it is active" (or "until all nodes are active"). Wait for it to turn `active`, which takes a few minutes, and delete again.

Once, on 2026-12-22, a pool's instance never started and the pool stayed `pending`. Neither the pool nor its cluster could then be deleted through the API (the cluster answers 409 "Cannot close until all node pools are active"), which leaves it to Vultr support to remove. Karpenter cannot remove such a pool either, but it reports it: once a managed pool, or a node of one, has been `pending` for half an hour, its NodeClaim gets a `NodePoolStuckPending` warning event, the controller's log names it, and the `karpenter_vultr_node_pool_oldest_pending_seconds` metric shows for how long (see [Monitoring](monitoring.md)). Karpenter adds no nodes to such a pool. It creates another if it needs one. Other nodes of the pool go on working. Leave the instance alone, since deleting it did not help, and ask Vultr support to remove the pool. Whether anything through the API clears such a pool is [not yet known](https://github.com/kyleroot/karpenter-provider-vultr/issues/18).

VKE also refuses to delete a pool whose status is `active` while a node of it is not (seen on 2026-12-22, VKE v1.36.8 in `ewr`: 403 "Cannot close Node Pool until all nodes are active"). Karpenter keeps trying. Once VKE has refused for half an hour, the NodeClaim gets a `NodePoolDeletionRefused` warning event with VKE's last answer, the controller's log names the pool, and the `karpenter_vultr_node_pool_oldest_refused_deletion_seconds` metric shows how long it has lasted. A pool with no NodeClaim is only in the log and the metric. Whether such a refusal can last has not been observed; if it does, ask Vultr support.

Deleting the VKE cluster removes its node pools and instances. The API refuses to delete a cluster while one of its pools is `pending`. The network (VPC) that VKE made for the cluster can stay behind, as it did on 2026-12-26 after a `terraform destroy`; it is named `VKE-Network-` and the cluster's id. While the cluster's instances are still going, deleting the network can answer 400 (seen on 2026-12-30, VKE v1.36.8 in `ord`); try again after a moment. Load balancers and block storage volumes that workloads created are separate Vultr resources and keep billing until deleted.

## Upgrading the cluster's Kubernetes version

**This has not been tested with Karpenter nodes yet** (2026-12-30). [The plan for it](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/PLAN.md#e-a-cluster-upgrade) is written.

Vultr's [upgrade guide](https://docs.vultr.com/products/compute/kubernetes/management/upgrade) (read 2026-12-30) says that VKE replaces every worker node that is not bare metal during a cluster upgrade: node IPs change and data on the nodes is lost. A replaced node has a new instance id, so Karpenter should see its NodeClaim's instance as gone, remove the NodeClaim and find other nodes for the pods. A [support page](https://docs.vultr.com/support/products/compute/kubernetes/how-does-vultr-kubernetes-engine-cluster-handle-upgrades) (read the same day) says instead that you upgrade the worker nodes yourself, so look at the versions of the nodes afterwards.

Until it has been tested, the cautious procedure is:

1. Check the target version in the [compatibility table](compatibility.md).
2. Make sure workloads have PodDisruptionBudgets and can tolerate a rolling replacement. Neither a NodePool's disruption budgets nor `karpenter.sh/do-not-disrupt` is known to hold VKE back.
3. If the Vultr API key's access control list names the addresses of single nodes, expect them to change. Karpenter cannot reach the API from an address that is not on the list.
4. Upgrade at a quiet time and watch `kubectl get nodeclaims -w`.
5. Afterwards, `kubectl get nodes` shows the version of each node. Delete the NodeClaim of a Karpenter node that is still on the old version, one at a time, to have it replaced if its pods still need it. Whether the new node gets the new version has not been tested either.

## Replacing unhealthy nodes

Karpenter can replace a node that stays unhealthy. This is alpha in Karpenter and off by default; the chart value `settings.featureGates.nodeRepair=true` turns it on. On 2026-12-31 (VKE v1.36.8 in `ewr`) it was tried once on a real cluster, on one of two nodes whose instance we halted: 30 minutes after the node became NotReady Karpenter replaced it, and VKE deleted the halted instance at once. The pool grew meanwhile, for the pod that had moved off the node after five minutes.

A node is replaced once its `Ready` condition has been `False` or `Unknown` for 30 minutes, which also covers a node that joined and never became ready. Its pods then get up to 10 minutes to leave, less if the NodePool's `terminationGracePeriod` is shorter. PodDisruptionBudgets and `karpenter.sh/do-not-disrupt` on a pod hold for that time and no longer. These times are not settings.

- The annotation `karpenter.sh/do-not-repair: "true"` on a node keeps it from being replaced.
- Karpenter replaces none while more than 20% of a NodePool's nodes, rounded up, are unhealthy.
- A disruption budget limits these replacements only if its `reasons` include `Unhealthy`.

Two things to know before turning it on:

- VKE left a halted instance alone for the 30 minutes it was watched (on 2026-12-30 and twice on 2026-12-31, VKE v1.36.8). Whether it replaces such a node later is not known; if it does, both could act on the same node. If VKE ever refuses to delete a node in that state, see [Cleaning up by hand](#cleaning-up-by-hand).
- Do not let Vultr's [cluster-autoheal](https://github.com/vultr/cluster-autoheal) act on Karpenter's nodes at the same time. By default it also acts after 30 minutes (its README, read 2026-12-29).

## Nodes that join late

Most nodes register two and a half to four minutes after Karpenter asked for them. On 2026-12-30 and 2026-12-31 (VKE v1.36.8 in `ord` and `ewr`) a few took between 4 and 13 minutes. Karpenter waits 15 minutes, so none was given up for that.

We could read the records of one such node, which registered after 328 seconds. Ubuntu's daily package upgrade (`apt-daily-upgrade`) had started by itself, 41 seconds after the start of the boot, and held the package lock for two minutes. VKE's set-up of the node installs a package, could not get the lock, and began again from the start, twice. A node on which we started an upgrade on purpose registered after 305 seconds, against about 180 for three others launched around the same time. The timer runs at a random moment, which fits that only some nodes are late. That the slower nodes of the days before had the same cause is likely, but was not seen.

To rule it out, stop the timers before they start, with the VultrNodeClass's `userData`:

```yaml
spec:
  userData: |
    #cloud-config
    bootcmd:
      - systemctl mask --now apt-daily.timer apt-daily-upgrade.timer
```

One node was launched with it (2026-12-31): it registered after 181 seconds, and no upgrade ran. **The node then never installs security updates by itself.** That suits nodes that are replaced regularly, for example with `expireAfter`, but a new node has only the updates of VKE's image. The provider does not do this by default.

## Load balancers

Vultr's load balancer for a Service of type `LoadBalancer` sends requests to every node of the cluster, whether or not the Service has a pod there. So each node that Karpenter adds or removes changes the load balancer too.

**Expect to lose a few requests at each change.** On 2026-12-31 (VKE v1.36.8 in `ord`), two Services with two replicas each got a request every second for 13 minutes, while nodes came and went. Of 1,588 requests, 42 were not answered within 5 seconds. All 42 fell within 30 seconds of a change to the load balancer's list of nodes, also when the node had none of the Service's pods. Of the 655 requests further from a change, none failed. The pods themselves answered every direct request until they were shut down. The list changed about 17 times in those minutes, far more often than in an ordinary cluster. Whether the requests would have been answered after a longer wait was not tried.

In the first 45 seconds after a new load balancer had its address, about a third of the requests failed as well.

What helps:

- Clients that try again.
- Fewer changes: a generous `consolidateAfter`, and [disruption budgets](https://karpenter.sh/docs/concepts/disruption/#nodepool-disruption-budgets) that keep replacements to quiet hours.
- Two or more replicas on different nodes, a PodDisruptionBudget, a readiness probe, and a pod that goes on answering for some seconds after it is told to stop. With one replica the Service is also down while its pod moves.

## Cost

- Vultr bills instances by the hour. A node that lives ten minutes costs an hour.
- Set `limits` on every NodePool. They are the only ceiling on what Karpenter launches.
- Keep `consolidateAfter` at several minutes or more, and consider [disruption budgets](https://karpenter.sh/docs/concepts/disruption/#nodepool-disruption-budgets) to slow replacement further.
- `vultr.nodePoolQuota` stops Karpenter creating pools beyond a number you choose. It does not limit the number of nodes, since pools are shared: only a NodePool's `limits` do that.

## Troubleshooting

Work from the cluster outwards.

```sh
kubectl get nodepools,vultrnodeclasses,nodeclaims
kubectl describe nodeclaim <name>
kubectl get events -A --field-selector reason=OnDemandNotAllowed
kubectl -n karpenter logs deploy/karpenter
```

Set the chart's `logLevel` to `debug` for more. The controller's metrics show failing requests to the Vultr API and pools that never became active: see [Monitoring](monitoring.md).

| Symptom | Likely cause |
|---|---|
| Pods stay pending and no NodeClaim appears | The NodePool's `limits` are reached, its VultrNodeClass is not `Ready`, or no plan satisfies the pod's requests and the NodePool's requirements together. `kubectl describe pod` shows Karpenter's reason. |
| Pods stay pending, and the NodePool has an `OnDemandNotAllowed` warning | The NodePool accepts only spot or reserved capacity, which Vultr does not have. See [Resources](resources.md#nodepool). |
| VultrNodeClass is not Ready, reason `ClusterUnreachable` | The API key is wrong, the cluster id is wrong, or the key's access control list does not include the address Karpenter calls from. |
| VultrNodeClass is not Ready, reason `InvalidSpec` | The message names the field. |
| A NodeClaim exists but no node joins | Normal for the first minutes. Past ten or so, look at the pool, its nodes and the instance in the Vultr console. Karpenter gives up on a node that has not registered after 15 minutes and tries again. Most nodes register within about three minutes, but a few took between 4 and 13: see [Nodes that join late](#nodes-that-join-late). |
| NodeClaims fail with "insufficient capacity" | Vultr refused the plan, or accepted the request and no working node came. The plan may be out of stock in the region. Karpenter avoids it for 3 minutes after a refusal and for 10 (an hour if it keeps happening) after a node that did not come, and tries the next cheapest that the NodePool allows. That a plan runs out while a node pool grows has not been seen on VKE; this is tested against a simulated API only. |
| Pods stay pending, and the NodePool has a `NoPlanAvailable` warning | None of the plans it allows can be launched now. The message names them, what Vultr did, and when Karpenter tries again, which it does by itself. Allowing more instance types in the NodePool's requirements gives it more to choose from. The warning is not taken back, and is renewed at most every ten minutes: go by the times in it, and by the events of the NodeClaims for newer ones. |
| A pod stays pending though Karpenter launched a node for it | Karpenter's estimate of the node's allocatable resources is too high. Compare `kubectl describe node` with the NodeClass's `kubelet` values, and please open an issue with the plan name. |
| On nodes with 1 vCPU, your pods are evicted ("Preempted"), or Karpenter launches more nodes than they need | VKE's `calico-typha` pods, which Karpenter does not plan for, take the room (seen on 2026-12-30, VKE v1.36.8 in `ord`, on `vc2-1c-2gb`). Keep to larger plans, or have Karpenter leave room (both worked on 2026-12-31): see [Room for VKE's own pods](resources.md#room-for-vkes-own-pods). |
| Requests to a Service fail for some seconds while Karpenter replaces a node | With one replica this is expected: Karpenter evicts the pod, and only then does another start on the new node (at most 30 seconds on 2026-12-30, VKE v1.36.8 in `ord`). Run two or more replicas on different nodes, with a PodDisruptionBudget and a readiness probe. Through a load balancer a few requests are still lost whenever a node comes or goes: see [Load balancers](#load-balancers). |
| Nodes with only system pods are replaced, not removed | VKE's own pods (for example `calico-typha`) have no node selector and can land on Karpenter's nodes. Karpenter must then move them before it can remove the node. |
| "Cannot close Node Pool until it is active" or "Cannot close node until it is active" in the log | Expected when a node is deleted minutes after it was created. Karpenter retries. |
| A NodeClaim stays in deletion for a long time, and its node or pool is `pending` in Vultr | The instance never started. After half an hour the NodeClaim carries a `NodePoolStuckPending` warning (`kubectl get events -A --field-selector reason=NodePoolStuckPending`). See [Cleaning up by hand](#cleaning-up-by-hand). |
| A NodeClaim stays in deletion for a long time, and its pool is `active` in Vultr | VKE refuses to delete the node or pool. After half an hour the NodeClaim carries a `NodePoolDeletionRefused` warning with VKE's answer (`kubectl get events -A --field-selector reason=NodePoolDeletionRefused`). See [Cleaning up by hand](#cleaning-up-by-hand). If there is no such event, the node may still be draining. |
| An `UnregisteredTaintMissing` event on each new NodeClaim | Expected. Karpenter looks for its own taint, and this provider uses another. See [Architecture](architecture.md#from-pending-pod-to-node). |
| Karpenter's nodes briefly carry `karpenter.ksroot.com/unregistered:NoSchedule`, about once a minute | Expected while their pool grows: VKE applies the pool's taints again and Karpenter lifts this one. Running pods stay. If it does not go, the controller is not running. |
| New nodes take about 2 minutes longer just after an upgrade or restart of the controller | Expected if they belong in a node pool that was there before. The new controller leaves such pools alone for 2 minutes, in case the one before it was still changing them. The same happens to one pool after the log says "no clear answer" about it. |
| Karpenter creates a second pool of the same plan | The pools are for different taints or VultrNodeClass settings, or the first cannot grow, for example because a node of it never came. |
| Karpenter tries to create a pool for every batch of nodes, and the log says "VKE refused to grow a node pool" each time | VKE refuses every growth, not one pool's. If its answer in the log is a 403, the API key's user may lack the permission to change node pools. What Vultr answers to such a key has not yet been observed. `karpenter_vultr_api_requests_total{operation="resize_node_pool"}` counts the answers by status. |

## Known limits

- Tested on real clusters on four days (VKE v1.36, 2026-11-30, 2026-12-22, 2026-12-30 and 2026-12-31), the last two with the Helm chart and shared node pools. Each scenario of the live suite has passed, but not yet all of them in one run: on 2026-12-31, 21 of 22 did, twice, and then 20.
- Ordinary nodes accept SSH and NodePorts from the internet (seen on 2026-12-31 on VKE v1.36.8, on nodes of VKE's own pools). VKE sets this up, and the VKE firewall can close them; with `LoadBalancer` Services and nodes that Karpenter launches that is not yet tested. See [What can connect to a node](resources.md#what-can-connect-to-a-node).
- Nodes with `vpcOnly: true` have a public IPv6 address and use it for outgoing connections, past any access list that admits only the NAT Gateway's IPv4 address. In a test on 2026-12-31 only ping reached such a node from another Vultr site; from outside Vultr's network that is not yet tested. See [Private nodes](resources.md#private-nodes).
- The provider does not notice if somebody changes the tag, labels or taints of one of its pools by hand.
- A node pool whose instance never starts cannot be removed by Karpenter or through the API; Karpenter can only report it ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)).
- No release: only test images of `main`, and the chart in the repository.
- One region per cluster, no zones, on-demand only, x86 only.
- [Replacing unhealthy nodes](#replacing-unhealthy-nodes) is off by default, and was tried on a real cluster once (2026-12-31). There is no in-place reboot.
- GPU plans are off by default. The one GPU node tried (2026-12-31) did not join in the 15 minutes Karpenter allows. See [Resources](resources.md#gpu-plans).
- The kubelet cannot be configured; `spec.kubelet` only informs Karpenter's estimates.
- The largest number of node pools a VKE cluster accepts is not known. Sixty were accepted in testing. Nor is the largest number of nodes in a pool; if VKE refuses to grow one, the provider tries to create another, which does not work at present (see above).
- Unless an access policy limits its user, the Vultr API key is account-wide: anyone who can read the Secret can act on the whole account. The controller has not yet been tested with a limited key ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)).
