---
title: Beside VKE's own node pools
weight: 7
---

# Beside VKE's own node pools

**Not yet tested live as written.** Both live runs (2026-11-30 and 2026-12-22, VKE v1.36 in `ewr`) had an ordinary node pool beside Karpenter's, which was left alone. Whether VKE's autoscaler ignores Karpenter's pools in every case is [still to be confirmed](https://github.com/kyleroot/karpenter-provider-vultr/issues/15).

A cluster with Karpenter always has at least one ordinary node pool, because Karpenter has to run somewhere.

## Which pools Karpenter touches

Only those labelled `karpenter.ksroot.com/managed: "true"`, which are the ones it created. It never resizes, changes or deletes any other. Do not put that label on a pool of your own: Karpenter would find no NodeClaim for it and delete it.

Karpenter does use the free room on your nodes. A pending pod that fits there is scheduled there, and no node is launched.

## Where the controller runs

On an ordinary node pool. The chart keeps the controller off nodes that carry `karpenter.sh/nodepool`, so that Karpenter cannot remove the node it runs on. Its two replicas do not share a node, so give the pool two nodes, or set `replicas=1`.

The same is wise for anything the cluster needs before Karpenter can launch a node. This Deployment stays on ordinary nodes:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cluster-service
  namespace: default
spec:
  replicas: 2
  selector:
    matchLabels:
      app: cluster-service
  template:
    metadata:
      labels:
        app: cluster-service
    spec:
      affinity:
        nodeAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            nodeSelectorTerms:
              - matchExpressions:
                  - key: karpenter.sh/nodepool
                    operator: DoesNotExist
      containers:
        - name: cluster-service
          image: registry.k8s.io/pause:3.10
          resources:
            requests:
              cpu: 100m
              memory: 128Mi
```

If the ordinary pool is full, these pods stay pending: Karpenter launches nothing for them.

## The VKE autoscaler

VKE's [autoscaler](https://docs.vultr.com/products/compute/kubernetes/management/node-pool/scale) is switched on for each node pool, with a least and a greatest number of nodes. Two rules keep it and Karpenter apart.

**Leave it off on Karpenter's pools.** Karpenter creates them with it off. Each stands for exactly one NodeClaim, so a second node in the pool would belong to nothing Karpenter knows. If autoscaling is switched on for one, or it is resized, Karpenter treats its node as drifted (`NodePoolAltered`) and replaces it.

**Do not let both answer the same pending pod.** The two do not coordinate. If your own pool has autoscaling on and a pod would fit either there or on a Karpenter node, both may launch a node for it, and you pay for both. Either

- switch autoscaling off on your own pools and let Karpenter do the scaling, which is the simpler way; or
- keep the workloads apart: a taint on the autoscaled pool, so that only its own workloads can go there, and `karpenter.sh/nodepool` `DoesNotExist` on those workloads, as above.

## Moving from fixed pools to Karpenter

1. Create a NodePool with `limits` high enough for the workloads that are to move.
2. Switch autoscaling off on the old pool.
3. Cordon and drain its nodes one at a time. The evicted pods are pending, and Karpenter launches nodes for them.
4. Shrink the old pool to what Karpenter and the system pods need.

[Comparison](../comparison.md#with-the-vke-cluster-autoscaler) sets the two side by side.
