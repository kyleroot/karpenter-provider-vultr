---
title: Storage and load balancers
weight: 6
---

# Storage and load balancers

**Not yet tested live as written.** A pod with a block storage volume ran on a Karpenter node in the live suite on 2026-12-22 (VKE v1.36.8, `ewr`). A volume following its pod to another node, and a load balancer as nodes come and go, have not yet been observed.

Volumes and load balancers are not the provider's work. They belong to Vultr's [CSI driver](https://github.com/vultr/vultr-csi) and [cloud controller manager](https://github.com/vultr/vultr-cloud-controller-manager), which VKE runs. What is said about them here comes from their documentation and source as read on 2026-12-24, except where a live run is named. The versions a VKE cluster runs may differ.

## A workload with a volume

```yaml
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: notes
  namespace: default
spec:
  serviceName: notes
  replicas: 1
  selector:
    matchLabels:
      app: notes
  template:
    metadata:
      labels:
        app: notes
    spec:
      containers:
        - name: notes
          image: registry.k8s.io/e2e-test-images/busybox:1.36.1-1
          # Notes each start on the volume, and serves the list.
          command: ["sh", "-c", "date >> /data/index.html; exec httpd -f -p 8080 -h /data"]
          ports:
            - containerPort: 8080
          volumeMounts:
            - name: data
              mountPath: /data
          resources:
            requests:
              cpu: 500m
              memory: 256Mi
  volumeClaimTemplates:
    - metadata:
        name: data
      spec:
        accessModes: ["ReadWriteOnce"]
        storageClassName: vultr-block-storage
        resources:
          requests:
            storage: 10Gi
```

When Karpenter replaces the node:

1. The pod is evicted, and its volume detached.
2. Karpenter waits for the detachment before it deletes the instance. The NodeClaim's `VolumesDetached` condition shows it.
3. The volume is attached to the new node, and the pod starts there.

A block storage volume is attached to one instance at a time, so there is a pause with no pod running. Things to plan for:

- **Use a StatefulSet, or a Deployment with `strategy: Recreate`.** A rolling update starts the new pod first, which then waits for a volume the old one still holds.
- **Volumes per node.** The driver reports a limit of 11 for each node. Karpenter keeps to it on a node that exists, but does not count it when planning a new one. For many small pods with a volume each, set a lower pod density by their requests.
- **Zones do not matter.** A volume belongs to a region, and so does the cluster.
- **Volumes outlive nodes**, and are billed until their PersistentVolumeClaim is deleted.

## A load balancer

```yaml
apiVersion: v1
kind: Service
metadata:
  name: notes
  namespace: default
spec:
  type: LoadBalancer
  selector:
    app: notes
  ports:
    - name: http
      port: 80
      targetPort: 8080
```

This creates a Vultr load balancer, billed until the Service is deleted.

The cloud controller manager attaches the cluster's nodes to the load balancer, and updates the list as nodes come and go. A node Karpenter launches is added when it is ready. When Karpenter starts to drain a node it sets the label `node.kubernetes.io/exclude-from-external-load-balancers`, on which Kubernetes takes the node off the list before its instance is deleted.

- **Leave `externalTrafficPolicy` at its default, `Cluster`.** Any node then passes traffic on to a pod, wherever it runs.
- **Connections through a node end with it**, also those to pods elsewhere. Clients should retry. If that hurts, keep consolidation slow (see [Keeping costs bounded](cost-bounds.md)).
- **Do not edit the load balancer in the Vultr console.** Vultr's documentation asks for this: the controller sets it from the Service.

Deleting the cluster does not delete volumes and load balancers. Delete the Services and claims first.
