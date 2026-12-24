---
title: Safe disruption
weight: 5
---

# Safe disruption

**Not yet tested live as written.** Replacing and removing nodes passed in the live suite on 2026-12-22 (VKE v1.36.8, `ewr`), with workloads that had none of the protections below. Those are Karpenter's own, and are covered here by the integration suite and by reading Karpenter v1.15.3.

Karpenter removes nodes for its own reasons: they are empty or underused, they have drifted from their configuration, or they have reached their age. This is how to have it do so without hurting what runs there.

## Protecting a service

Several replicas, spread over nodes, and a PodDisruptionBudget. Karpenter evicts pods through the Eviction API, which honours the budget.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: shop
  namespace: default
spec:
  replicas: 3
  selector:
    matchLabels:
      app: shop
  template:
    metadata:
      labels:
        app: shop
    spec:
      topologySpreadConstraints:
        - maxSkew: 1
          topologyKey: kubernetes.io/hostname
          whenUnsatisfiable: DoNotSchedule
          labelSelector:
            matchLabels:
              app: shop
      containers:
        - name: shop
          image: registry.k8s.io/pause:3.10
          resources:
            requests:
              cpu: 500m
              memory: 512Mi
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: shop
  namespace: default
spec:
  maxUnavailable: 1
  selector:
    matchLabels:
      app: shop
```

Spread over `kubernetes.io/hostname`, not over zones: a Vultr region has none. A budget that never allows an eviction, such as `maxUnavailable: 0`, keeps its node from being removed at all.

## Protecting a job

`karpenter.sh/do-not-disrupt` on a pod keeps Karpenter from choosing its node for consolidation or drift. Its value is `"true"`, or a time such as `"2h"`, after which the pod counts as any other.

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: long-import
  namespace: default
spec:
  template:
    metadata:
      annotations:
        karpenter.sh/do-not-disrupt: "2h"
    spec:
      restartPolicy: Never
      containers:
        - name: import
          image: registry.k8s.io/e2e-test-images/busybox:1.36.1-1
          command: ["sh", "-c", "echo importing; sleep 3600"]
          resources:
            requests:
              cpu: "1"
              memory: 1Gi
```

## Pacing a NodePool

Disruption budgets limit how many of a NodePool's nodes go at once, and when. This uses the `default` VultrNodeClass from [A first NodePool](first-nodepool.md).

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: steady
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
      # A drain that takes longer than this is forced.
      terminationGracePeriod: 24h
  limits:
    cpu: "32"
  disruption:
    consolidationPolicy: WhenEmptyOrUnderutilized
    consolidateAfter: 15m
    budgets:
      # One node at a time.
      - nodes: "1"
      # On weekdays from 08:00 to 18:00 UTC, only empty nodes.
      - nodes: "0"
        schedule: "0 8 * * mon-fri"
        duration: 10h
        reasons: ["Underutilized", "Drifted"]
```

Where several budgets apply, the strictest counts. Schedules are in UTC.

## What holds back what

| | Consolidation | Drift | Expiry | You delete the NodeClaim |
|---|---|---|---|---|
| Disruption budget | Waits | Waits | No effect | No effect |
| `do-not-disrupt` pod | Node not chosen | Node not chosen, unless the node has a `terminationGracePeriod` | Drain starts, and waits for the pod | Drain starts, and waits for the pod |
| PodDisruptionBudget that allows no eviction | Node not chosen | Node not chosen, unless the node has a `terminationGracePeriod` | Drain starts, and waits | Drain starts, and waits |

**`terminationGracePeriod` ends the waiting.** When it runs out, remaining pods are deleted whatever protects them. Without it, a drain can wait for ever, and the node is billed meanwhile. With it, drift may start draining a node with protected pods. So choose a period longer than your longest job.

## What a drain looks like on VKE

1. Karpenter launches a replacement if one is needed, and waits until it is ready: minutes, on VKE.
2. It taints the old node `karpenter.sh/disrupted:NoSchedule`, and labels it so that load balancers leave it out.
3. It evicts the pods, ordinary ones first and critical system pods last.
4. It waits for volumes to detach.
5. The provider deletes the VKE node pool, and the instance with it. On 2026-11-30 (v1.36.6, `ewr`) that took 4 to 17 seconds.

A pool that VKE still reports as `pending` cannot be deleted; Karpenter tries again until it is active (see [Architecture](../architecture.md#removing-a-node)).

To follow one:

```sh
kubectl get events -A --field-selector involvedObject.kind=Node -w
kubectl describe nodeclaim <name>      # conditions Drained and VolumesDetached
```

A VKE cluster upgrade is not Karpenter's doing, and none of these settings is known to hold it back: see [Upgrading the cluster's Kubernetes version](../operations.md#upgrading-the-clusters-kubernetes-version).
