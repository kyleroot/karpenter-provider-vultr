---
title: Operations
weight: 5
---

# Operations

## Finding what Karpenter created

In the cluster:

```sh
kubectl get nodeclaims.karpenter.sh -o wide
kubectl get nodes -l karpenter.ksroot.com/managed=true
```

In Vultr, Karpenter's node pools are the ones labelled `karpenter.ksroot.com/managed: "true"`. Each is named after its NodeClaim:

```sh
curl -s -H "Authorization: Bearer $VULTR_API_KEY" \
  "https://api.vultr.com/v2/kubernetes/clusters/$CLUSTER_ID/node-pools?per_page=500" |
  jq -r '.node_pools[] | select(.labels["karpenter.ksroot.com/managed"] == "true") | [.id, .label, .plan, .status] | @tsv'
```

## Cleaning up by hand

Normally you never need to: deleting a NodePool or NodeClaim removes its pool, and a pool whose NodeClaim is gone is collected after about two minutes while Karpenter runs.

If Karpenter is no longer running, delete what the listing above shows:

```sh
curl -s -X DELETE -H "Authorization: Bearer $VULTR_API_KEY" \
  "https://api.vultr.com/v2/kubernetes/clusters/$CLUSTER_ID/node-pools/$POOL_ID"
```

A pool whose status is still `pending` answers 403 "Cannot close Node Pool until it is active" (or "until all nodes are active"). Wait for it to turn `active`, which takes a few minutes, and delete again.

Once, on 2026-12-22, a pool's instance never started and the pool stayed `pending`. Neither the pool nor its cluster could then be deleted through the API (the cluster answers 409 "Cannot close until all node pools are active"), which leaves it to Vultr support to remove. Karpenter cannot remove such a pool either, but it reports it: once a managed pool has been `pending` for half an hour, its NodeClaim gets a `NodePoolStuckPending` warning event, the controller's log names the pool, and the `karpenter_vultr_node_pool_oldest_pending_seconds` metric shows its age (see [Monitoring](monitoring.md)). Leave the pool's instance alone, since deleting it did not help, and ask Vultr support to remove the pool. Whether anything through the API clears such a pool is [not yet known](https://github.com/kyleroot/karpenter-provider-vultr/issues/18).

VKE also refuses to delete a pool whose status is `active` while a node of it is not (seen on 2026-12-22, VKE v1.36.8 in `ewr`: 403 "Cannot close Node Pool until all nodes are active"). Karpenter keeps trying. Once VKE has refused for half an hour, the NodeClaim gets a `NodePoolDeletionRefused` warning event with VKE's last answer, the controller's log names the pool, and the `karpenter_vultr_node_pool_oldest_refused_deletion_seconds` metric shows how long it has lasted. A pool with no NodeClaim is only in the log and the metric. Whether such a refusal can last has not been observed; if it does, ask Vultr support.

Deleting the VKE cluster removes its node pools, instances and VPC. The API refuses to delete a cluster while one of its pools is `pending`. Load balancers and block storage volumes that workloads created are separate Vultr resources and keep billing until deleted.

## Upgrading the cluster's Kubernetes version

VKE replaces every non-bare-metal node during a cluster upgrade: node IPs change and data on the nodes is lost. Each replaced node gets a new instance id, so Karpenter sees its NodeClaim's instance as gone, removes the NodeClaim and launches new capacity for the pods.

**This has not been tested with Karpenter nodes yet.** Until it has, the cautious procedure is:

1. Check the target version in the [compatibility table](compatibility.md).
2. Make sure workloads have PodDisruptionBudgets and can tolerate a rolling replacement.
3. Upgrade at a quiet time and watch `kubectl get nodeclaims -w`.

## Cost

- Vultr bills instances by the hour. A node that lives ten minutes costs an hour.
- Set `limits` on every NodePool. They are the only ceiling on what Karpenter launches.
- Keep `consolidateAfter` at several minutes or more, and consider [disruption budgets](https://karpenter.sh/docs/concepts/disruption/#nodepool-disruption-budgets) to slow replacement further.
- `vultr.nodePoolQuota` stops Karpenter creating pools beyond a number you choose.

## Troubleshooting

Work from the cluster outwards.

```sh
kubectl get nodepools,vultrnodeclasses,nodeclaims
kubectl describe nodeclaim <name>
kubectl get events -A --field-selector reason=CapacityTypeNotRestricted
kubectl -n karpenter logs deploy/karpenter
```

Set the chart's `logLevel` to `debug` for more. The controller's metrics show failing requests to the Vultr API and pools that never became active: see [Monitoring](monitoring.md).

| Symptom | Likely cause |
|---|---|
| Pods stay pending and no NodeClaim appears | The NodePool's `limits` are reached, its VultrNodeClass is not `Ready`, or no plan satisfies the pod's requests and the NodePool's requirements together. `kubectl describe pod` shows Karpenter's reason. |
| VultrNodeClass is not Ready, reason `ClusterUnreachable` | The API key is wrong, the cluster id is wrong, or the key's access control list does not include the address Karpenter calls from. |
| VultrNodeClass is not Ready, reason `InvalidSpec` | The message names the field. |
| A NodeClaim exists but no node joins | Normal for the first minutes. Past ten or so, look at the pool and its instance in the Vultr console. Karpenter gives up on a node that has not registered after 15 minutes and tries again. |
| NodeClaims fail with "insufficient capacity" | Vultr refused the plan, usually because it is out of stock in the region. Karpenter avoids that plan for about three minutes and tries the next cheapest. Allow more instance families if it keeps happening. |
| Replacement NodeClaims appear and vanish every half minute, with "no available Vultr plan" | The NodePool lacks the `capacity-type In [on-demand]` requirement. See [Resources](resources.md#nodepool). |
| A pod stays pending though Karpenter launched a node for it | Karpenter's estimate of the node's allocatable resources is too high. Compare `kubectl describe node` with the NodeClass's `kubelet` values, and please open an issue with the plan name. |
| Nodes with only system pods are replaced, not removed | VKE's own pods (for example `calico-typha`) have no node selector and can land on Karpenter's nodes. Karpenter must then move them before it can remove the node. |
| "Cannot close Node Pool until it is active" in the debug log | Expected when a node is deleted minutes after it was created. Karpenter retries. |
| A NodeClaim stays in deletion for a long time, and its pool is `pending` in Vultr | The pool's instance never started. After half an hour the NodeClaim carries a `NodePoolStuckPending` warning (`kubectl get events -A --field-selector reason=NodePoolStuckPending`). See [Cleaning up by hand](#cleaning-up-by-hand). |
| A NodeClaim stays in deletion for a long time, and its pool is `active` in Vultr | VKE refuses to delete the pool. After half an hour the NodeClaim carries a `NodePoolDeletionRefused` warning with VKE's answer (`kubectl get events -A --field-selector reason=NodePoolDeletionRefused`). See [Cleaning up by hand](#cleaning-up-by-hand). If there is no such event, the node may still be draining. |

## Known limits

- Tested twice on a real cluster (VKE v1.36, 2026-11-30 and 2026-12-22), both times with the controller run from a workstation. The live suite has not yet passed in full, and the Helm chart has not been installed on a real cluster.
- A node pool whose instance never starts cannot be removed by Karpenter or through the API; Karpenter can only report it ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/18)).
- No public image or release.
- One region per cluster, no zones, on-demand only, x86 only.
- No node auto-repair and no in-place reboot.
- GPU plans are off by default and not yet tested on VKE. See [Resources](resources.md#gpu-plans).
- The kubelet cannot be configured; `spec.kubelet` only informs Karpenter's estimates.
- The largest number of node pools a VKE cluster accepts is not known. Sixty were accepted in testing.
- Unless an access policy limits its user, the Vultr API key is account-wide: anyone who can read the Secret can act on the whole account. The controller has not yet been tested with a limited key ([issue](https://github.com/kyleroot/karpenter-provider-vultr/issues/53)).
