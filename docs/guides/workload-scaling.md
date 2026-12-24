---
title: Workload-driven scaling
weight: 4
---

# Workload-driven scaling

**Not yet tested live.** The HorizontalPodAutoscaler has been applied to a local API server only, and the KEDA manifest has not been run with KEDA.

## Who scales what

| | Decides | Looks at |
|---|---|---|
| [Horizontal Pod Autoscaler](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/) (HPA) | How many pods | Metrics, usually CPU used as a share of CPU requested |
| [KEDA](https://keda.sh) | How many pods, down to none | Events and external sources: queues, schedules, queries |
| Karpenter | Which nodes | Pods that cannot be scheduled, and what pods request |

They need no knowledge of each other. The autoscaler adds pods; those that do not fit are pending; Karpenter launches a node. When the autoscaler removes pods, Karpenter removes or replaces nodes that are no longer needed.

A new node takes minutes on VKE (two and a half to seven and a half in the live runs), so pods added to meet a sudden peak wait that long unless there is room already.

## With the Horizontal Pod Autoscaler

The HPA reads CPU from the cluster's metrics API. Check that the cluster has one; whether VKE installs it has not been checked for this guide:

```sh
kubectl get apiservice v1beta1.metrics.k8s.io
```

The Deployment sets no `replicas`, so that applying it again does not undo what the HPA decided.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: default
spec:
  selector:
    matchLabels:
      app: web
  template:
    metadata:
      labels:
        app: web
    spec:
      containers:
        - name: web
          image: registry.k8s.io/hpa-example
          ports:
            - containerPort: 80
          resources:
            requests:
              cpu: 500m
              memory: 256Mi
---
apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: web
  namespace: default
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: web
  minReplicas: 2
  maxReplicas: 20
  metrics:
    - type: Resource
      resource:
        name: cpu
        target:
          type: Utilization
          averageUtilization: 60
  behavior:
    scaleDown:
      # Drop pods only after ten quiet minutes.
      stabilizationWindowSeconds: 600
```

- **The same request drives both.** The HPA measures use against it, and Karpenter sizes nodes by it. A request far from what the pod uses misleads both.
- **`maxReplicas` and the NodePool's `limits` should agree.** Twenty pods of 500m need 10 vCPUs, plus what the system takes on each node. If the limit is lower, the last pods stay pending.
- **Spare room** is had by keeping `averageUtilization` well under 100, or by a higher `minReplicas`.

## With KEDA

KEDA creates an HPA of its own for the workload it scales. Do not give the same Deployment both. This one runs five workers in working hours and none otherwise, using KEDA's [cron scaler](https://keda.sh/docs/latest/scalers/cron/). KEDA has to be installed first.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: worker
  namespace: default
spec:
  selector:
    matchLabels:
      app: worker
  template:
    metadata:
      labels:
        app: worker
    spec:
      containers:
        - name: worker
          image: registry.k8s.io/pause:3.10
          resources:
            requests:
              cpu: "1"
              memory: 1Gi
---
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: worker
  namespace: default
spec:
  scaleTargetRef:
    name: worker
  minReplicaCount: 0
  maxReplicaCount: 5
  triggers:
    - type: cron
      metadata:
        timezone: Etc/UTC
        start: 0 8 * * 1-5
        end: 0 18 * * 1-5
        desiredReplicas: "5"
```

Start a schedule some ten minutes before the capacity is needed, to leave time for nodes to join. With no workers left, their nodes are empty and go after `consolidateAfter`.

## Avoiding churn

Two delays add up on the way down: the autoscaler's (`stabilizationWindowSeconds`, or KEDA's `cooldownPeriod` when scaling to none), then the NodePool's `consolidateAfter`. With [hourly billing](cost-bounds.md#consolidation-and-expiry) it seldom pays to make them short.
