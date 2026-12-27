---
title: A first NodePool
weight: 1
---

# A first NodePool

**Not yet tested live as written.** The same steps, with test manifests, have been seen on VKE: scaling up from pending pods and removing an empty node on 2026-11-30 (v1.36.6, `ewr`), and again in the live suite on 2026-12-22 (v1.36.8, `ewr`).

This guide launches at least one Vultr instance, billed by the hour.

## The node class and the NodePool

[Resources](../resources.md) describes both objects. The other guides use this VultrNodeClass too.

```yaml
apiVersion: karpenter.ksroot.com/v1alpha1
kind: VultrNodeClass
metadata:
  name: default
spec: {}
---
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
        # Optional: Vultr has on-demand capacity only.
        - key: karpenter.sh/capacity-type
          operator: In
          values: ["on-demand"]
        - key: karpenter.ksroot.com/instance-family
          operator: In
          values: ["vc2", "vhp"]
      expireAfter: 720h
  limits:
    cpu: "16"
  disruption:
    consolidationPolicy: WhenEmptyOrUnderutilized
    consolidateAfter: 10m
```

`kubectl get vultrnodeclass,nodepool` should show both ready within seconds.

## A workload

Karpenter sizes nodes by what pods **request**, so every container needs requests. The node selector keeps these pods off your existing nodes.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hello
  namespace: default
spec:
  replicas: 3
  selector:
    matchLabels:
      app: hello
  template:
    metadata:
      labels:
        app: hello
    spec:
      nodeSelector:
        karpenter.sh/nodepool: default
      containers:
        - name: hello
          image: registry.k8s.io/pause:3.10
          resources:
            requests:
              cpu: 500m
              memory: 512Mi
```

```sh
kubectl get nodeclaims -w
```

The pods are pending, and a NodeClaim appears within seconds: one node for the three pods. It gets a type (the Vultr plan) and a `vultr://` provider id, the node joins some minutes later, and the pods start.

## Scale up and down

```sh
kubectl scale deployment hello --replicas=10   # more than the first node holds
kubectl scale deployment hello --replicas=1
kubectl delete deployment hello
```

After the second command Karpenter may move the pod to a smaller, cheaper node; after the third it removes the nodes. Both wait for `consolidateAfter`.

If something does not happen, `kubectl describe` on the pod, the NodeClaim or the node shows Karpenter's reason as an event. [Troubleshooting](../operations.md#troubleshooting) lists the usual causes.
