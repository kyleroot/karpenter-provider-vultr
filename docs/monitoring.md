---
title: Monitoring
weight: 6
---

# Monitoring

The controller serves [Prometheus](https://prometheus.io) metrics on port 8080 at `/metrics` (the chart's `controller.metrics.port`). Most of them are Karpenter core's and are described in [Karpenter's metrics reference](https://karpenter.sh/docs/reference/metrics/). This page covers how to collect them, and the metrics this provider adds.

**Status (2026-12-31):** the provider's metrics are covered by unit and property tests, and were read from a controller on a real cluster on 2026-12-30. On 2026-12-31 (VKE v1.36.8 in `ewr`) both ways of collecting below worked as written, with one controller replica: the ServiceMonitor with Prometheus Operator v0.96.0, and the scrape job with Prometheus v3.17.0. The alert rules are a starting point. They ran in that Prometheus for an hour without an error and none fired, which was right. That they fire when they should is tested only with `promtool`, against made-up series.

## Collecting

The chart creates a Service named after the release with a port called `http-metrics`.

With the [Prometheus Operator](https://prometheus-operator.dev), have the chart create a ServiceMonitor:

```yaml
serviceMonitor:
  enabled: true
  additionalLabels:
    release: prometheus     # whatever label your Prometheus selects ServiceMonitors by
```

Without the operator, point a scrape job at the Service's endpoints:

```yaml
scrape_configs:
  - job_name: karpenter
    kubernetes_sd_configs:
      - role: endpoints
        namespaces:
          names: [karpenter]
    relabel_configs:
      - source_labels: [__meta_kubernetes_endpoint_port_name]
        regex: http-metrics
        action: keep
```

The chart runs two replicas and only the leader does the work, so most series move on one pod only and sit at zero on the other. Aggregate across pods in queries: `sum` for counters, `max` for gauges.

To look by hand:

```sh
kubectl -n karpenter port-forward deploy/karpenter 8080:8080
curl -s localhost:8080/metrics | grep '^karpenter_vultr_'
```

## The provider's metrics

All of them begin `karpenter_vultr_`. Their labels take values from small fixed sets: no pool id, node name or plan name is ever a label.

### Vultr API

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `karpenter_vultr_api_requests_total` | counter | `operation`, `status` | Requests sent to the Vultr API, one for each attempt. `status` is the HTTP status code, or `error` when no usable response arrived. |
| `karpenter_vultr_api_request_duration_seconds` | histogram | `operation` | How long each attempt took. Waiting for the client's own rate limit, or before a retry, is not included. |
| `karpenter_vultr_api_retries_total` | counter | `operation` | Requests sent again after a rate-limit response (429) or, if they only read, after a server error or a transport error. |

`operation` is one of `list_plans`, `list_available_plans`, `get_cluster`, `list_node_pools`, `get_node_pool`, `create_node_pool`, `resize_node_pool`, `delete_node_pool`, `delete_node`.

Two statuses are part of normal running and are not faults: a 404 on `get_node_pool`, `delete_node_pool` or `delete_node` for what is already gone, and a 403 on `delete_node_pool` or `delete_node` for what VKE is still setting up. A 403 that lasts is reported by the pool metrics and events below (see [Architecture](architecture.md)).

### Node pools and nodes

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `karpenter_vultr_node_pool_node_wait_duration_seconds` | histogram | | Time from when Karpenter first asked for a node until a pool listed one and it was handed to Karpenter, whether the pool was grown or created for it. The node joining the cluster comes later, and is in core's metrics. |
| `karpenter_vultr_node_pools` | gauge | `status` | Node pools the provider manages, by status: `active`, `pending` or `other`. Refreshed once a minute by garbage collection. |
| `karpenter_vultr_node_pool_oldest_pending_seconds` | gauge | | Longest time for which a managed pool, or a node of one, has been seen not active; zero when there is none. Refreshed once a minute; the time starts again when the controller restarts. |
| `karpenter_vultr_node_pool_oldest_refused_deletion_seconds` | gauge | | Longest time for which VKE has been refusing to delete a managed pool, or a node of one, that Karpenter wants gone; zero when it refuses none. It counts pools of any status, so a pool that is stuck `pending` and being deleted shows here too. Some minutes are normal while a node is being set up. Refreshed once a minute; the time starts again when the controller restarts. |
| `karpenter_vultr_node_pools_garbage_collected_total` | counter | | Nodes of managed pools, or whole pools, deleted because no NodeClaim needed them. |
| `karpenter_vultr_node_unregistered_taints_removed_total` | counter | | Times the provider removed the `unregistered` taint from a registered node: once when the node was registered, and each time VKE put the taint back (see [Architecture](architecture.md)). While a pool grows, that is about once a minute for each of its nodes. |

### Plan catalogue

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `karpenter_vultr_catalogue_last_refresh_timestamp_seconds` | gauge | `kind` | Unix time of the last successful refresh. `kind` is `plans` (the plans and their prices, hourly) or `availability` (stock in the region, every five minutes). |
| `karpenter_vultr_catalogue_plans` | gauge | | Plans offered as instance types, in stock or not. |
| `karpenter_vultr_catalogue_plans_available` | gauge | | Plans offered that can be launched in the cluster's region now. |

The metric names and labels may still change while the API is `v1alpha1`; a change is called out as a change of interface.

## Core metrics worth watching

A few of [Karpenter's own](https://karpenter.sh/docs/reference/metrics/) say most about the provider:

| Metric | Why |
|---|---|
| `karpenter_cloudprovider_errors_total` | Calls into this provider that failed, by method and kind of error. Insufficient capacity shows here. |
| `karpenter_cloudprovider_duration_seconds` | How long each provider method took. `Create` includes a second in which launches gather, and the wait for a pool to list the node, up to twenty seconds. |
| `karpenter_nodeclaims_created_total`, `karpenter_nodeclaims_terminated_total`, `karpenter_nodeclaims_disrupted_total` | Nodes launched, removed and replaced, with reasons. |
| `karpenter_nodepools_cost_total` | What a NodePool's nodes cost by the hour, as Karpenter sees it. Reads low if the VultrNodeClass accepts a [pool reuse premium](resources.md#specpoolreusepremiumpercent). |

## Example alerts

```yaml
groups:
  - name: karpenter-provider-vultr
    rules:
      - alert: VultrAPIFailing
        expr: sum(rate(karpenter_vultr_api_requests_total{status=~"5..|error"}[20m])) > 0
        for: 30m
        annotations:
          summary: Requests to the Vultr API have been failing for half an hour.
      - alert: VultrAPIUnauthorized
        expr: sum(rate(karpenter_vultr_api_requests_total{status="401"}[20m])) > 0
        for: 5m
        annotations:
          summary: The Vultr API is refusing the key, or the key's access list does not include the controller's address.
      - alert: VultrAPIRateLimited
        expr: sum(rate(karpenter_vultr_api_requests_total{status="429"}[20m])) > 0
        for: 30m
        annotations:
          summary: The Vultr API has been rate limiting the controller for half an hour.
      - alert: VultrNodePoolStuckPending
        expr: max(karpenter_vultr_node_pool_oldest_pending_seconds) > 1800
        annotations:
          summary: A node pool, or a node of one, has been pending for 30 minutes.
      - alert: VultrNodePoolDeletionRefused
        expr: max(karpenter_vultr_node_pool_oldest_refused_deletion_seconds) > 1800
        annotations:
          summary: Vultr has been refusing to delete a node pool, or a node of one, for more than 30 minutes.
      - alert: VultrCatalogueStale
        expr: time() - max(karpenter_vultr_catalogue_last_refresh_timestamp_seconds{kind="plans"}) > 3 * 3600
        annotations:
          summary: The plan catalogue has not been refreshed for three hours; prices and plans may be out of date.
```

The 20 minutes over which the first three rules look back are deliberate. When calls keep failing, the controller tries less and less often, in the end about every 17 minutes (1,000 seconds). A shorter look-back finds no errors between two attempts, and the alert would stop firing in the middle of an outage. The first and third rules wait half an hour, longer than they look back, so that a short run of errors does not set them off.

None of these alerts fires when the controller is not running or its metrics are not collected. Watch for that separately, for example with the `up` series of the scrape job.

The half hour in `VultrNodePoolStuckPending` is a guess from one case: on 2026-12-22 a pool of plan `vc2-2c-2gb` was active within a minute of being created, and another of the same plan stayed pending for 25 minutes and never became active. The provider's own warning event uses the same half hour. On 2026-12-26 a node added to a pool was active within ten seconds. A pool in that state cannot be removed by Karpenter: see [Operations](operations.md#cleaning-up-by-hand).

`VultrNodePoolDeletionRefused` uses that half hour too. VKE refuses to delete a pool while its node is being set up, so a shorter time would fire in normal running. Whether VKE can refuse for longer once a pool is active has not been observed. A pool that is stuck pending and is being deleted sets off both alerts, and a restart of the controller starts the half hour again. [Operations](operations.md#cleaning-up-by-hand) says what to do.

## Events

The provider also reports through Kubernetes events and conditions:

| Where | Reason | Meaning |
|---|---|---|
| Event on a NodePool | `OnDemandNotAllowed` | The NodePool does not accept on-demand capacity, the only kind Vultr has, so it can launch no node. See [Resources](resources.md#nodepool). |
| Event on a NodePool | `NoPlanAvailable` | None of the plans the NodePool allows can be launched now. The message names them, what Vultr did and when they are tried again. Repeated every ten minutes while it lasts. See [Troubleshooting](operations.md#troubleshooting). |
| Event on a NodeClaim | `NodePoolStuckPending` | The NodeClaim's node, or its VKE node pool, has been pending for half an hour and cannot be deleted while it is. See [Operations](operations.md#cleaning-up-by-hand). |
| Event on a NodeClaim | `NodePoolDeletionRefused` | The NodeClaim is being deleted, and VKE has refused for half an hour to delete its node or node pool although it is not pending. The message has VKE's last answer. Repeated every quarter of an hour while it lasts. See [Operations](operations.md#cleaning-up-by-hand). |
| Event on a VultrNodeClass | `WaitingOnNodeClaimTermination` | The NodeClass is being deleted and waits for the NodeClaims that use it. |
| `Ready` condition on a VultrNodeClass | `InvalidSpec`, `ClusterUnreachable` | See [Troubleshooting](operations.md#troubleshooting). |

## During a live test run

[`hack/e2e/metrics.py`](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/hack/e2e/metrics.py) saves the metrics page before and after a run and reports the difference: requests to the Vultr API by operation and status, retries, how long launches waited for a node, and how often a taint had to be removed. [The suite's README](https://github.com/kyleroot/karpenter-provider-vultr/blob/main/test/e2e/README.md) says how it is used.
