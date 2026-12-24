---
title: Keeping costs bounded
weight: 2
---

# Keeping costs bounded

**Not yet tested live as written.** Limits are covered by the integration suite only. Removing an empty node, and replacing one with a cheaper plan, passed in the live suite on 2026-12-22 (VKE v1.36.8, `ewr`).

This uses the `default` VultrNodeClass from [A first NodePool](first-nodepool.md).

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: bounded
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
          values: ["vc2"]
        # No single node above 4 vCPUs.
        - key: karpenter.ksroot.com/instance-cpu
          operator: Lt
          values: ["5"]
      expireAfter: 720h
  # The most this NodePool may have running in total.
  limits:
    cpu: "12"
    memory: 48Gi
  disruption:
    consolidationPolicy: WhenEmptyOrUnderutilized
    consolidateAfter: 30m
    budgets:
      - nodes: "1"
```

## Limits

`limits` is what caps spending. Karpenter adds up the capacity of the NodePool's nodes and launches nothing that would go over; further pods stay pending.

- Each NodePool has its own limit. Two with a limit of 12 can run 24 vCPUs.
- A limit counts resources, not money. A vCPU costs more in some plan families than in others, so restrict `instance-family` as well.
- While a node is being replaced, the old one and the new one both run, and the NodePool can be above its limit by that node.

The chart's `vultr.nodePoolQuota` is a second stop, for the whole cluster (see [Settings](../installation.md#settings)).

## How a plan is chosen

Karpenter works out which pending pods can share a node and which plans would hold them. Of those, the provider takes the cheapest in stock in the cluster's region. If Vultr refuses it at launch, the next cheapest is tried. So the more plans a NodePool allows, the more often a cheap one fits.

## Consolidation and expiry

An instance that lives ten minutes is billed for an hour. Karpenter compares hourly prices and does not know that part of an hour is already paid for.

- **`consolidateAfter`** is how long a node must have had no pods come or go before Karpenter considers it. For load that rises and falls within the hour, half an hour or more avoids paying for the same capacity twice.
- **`consolidationPolicy: WhenEmpty`** removes empty nodes only. Choose it when moving pods costs more than an oversized node.
- **The budget of `nodes: "1"`** holds consolidation and drift to one node at a time. Expiry does not wait for it.
- **`expireAfter`** replaces nodes at an age, here 30 days. The old and new nodes overlap while pods move, so a short expiry costs money. `Never` switches it off.
