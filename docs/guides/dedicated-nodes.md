---
title: Dedicated and tainted nodes
weight: 3
---

# Dedicated and tainted nodes

**Not yet tested live as written.** Taints from a NodePool passed in the live suite on 2026-12-22 (VKE v1.36.8, `ewr`): the node carried the taint, a pod that tolerated it ran, and one that did not stayed pending. Startup taints have been checked only against the fake Vultr API.

## Nodes for one kind of work

A taint keeps other pods off the nodes, and a node selector keeps this work off other nodes. This uses the `default` VultrNodeClass from [A first NodePool](first-nodepool.md).

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: batch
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
          values: ["vhp"]
      taints:
        - key: dedicated
          value: batch
          effect: NoSchedule
      expireAfter: 720h
  limits:
    cpu: "16"
  disruption:
    consolidationPolicy: WhenEmpty
    consolidateAfter: 10m
---
apiVersion: batch/v1
kind: Job
metadata:
  name: nightly-report
  namespace: default
spec:
  template:
    spec:
      restartPolicy: Never
      nodeSelector:
        karpenter.sh/nodepool: batch
      tolerations:
        - key: dedicated
          operator: Equal
          value: batch
          effect: NoSchedule
      containers:
        - name: report
          image: registry.k8s.io/e2e-test-images/busybox:1.36.1-1
          command: ["sh", "-c", "echo working; sleep 60"]
          resources:
            requests:
              cpu: "1"
              memory: 1Gi
```

DaemonSets need the toleration too if they are to run on these nodes.

## What VKE does with taints

The provider puts the NodePool's `taints` on the VKE node pool. On 2026-12-22 (v1.36.8, `ewr`) VKE was seen to apply them to the node **again**, 13 to 40 seconds after it had joined; and on 2026-12-26, to every node of a pool about once a minute while the pool was growing. So do not remove one from a node by hand, or have an agent remove it: VKE may put it back. Change the NodePool instead, and Karpenter replaces its nodes.

## Startup taints

For a taint that an agent removes once it has prepared the node, use `startupTaints`. They are kept off the VKE node pool, so VKE does not bring them back (see [Resources](../resources.md#nodepool)). Workloads need no toleration for them.

**Apply this only if something in your cluster removes the taint**, such as a DaemonSet of your own that tolerates it. Until then no ordinary pod runs on the node.

```yaml
apiVersion: karpenter.sh/v1
kind: NodePool
metadata:
  name: with-agent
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
      startupTaints:
        - key: example.com/agent-not-ready
          effect: NoSchedule
      expireAfter: 720h
  limits:
    cpu: "8"
  disruption:
    consolidationPolicy: WhenEmptyOrUnderutilized
    consolidateAfter: 10m
```
