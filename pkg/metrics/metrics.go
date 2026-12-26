/*
Copyright The karpenter-provider-vultr Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/
// Package metrics holds the Prometheus metrics the provider adds to those of
// Karpenter core. They are served on the controller's metrics endpoint.
//
// Every label has a small, fixed set of values: no pool id, node name or
// other value taken from the API or the cluster is ever a label value.
package metrics

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	coremetrics "sigs.k8s.io/karpenter/pkg/metrics"
)

const (
	// Namespace is Karpenter core's, so the provider's metrics sort with it.
	Namespace = coremetrics.Namespace
	// Subsystem marks the metrics that are this provider's.
	Subsystem = "vultr"

	LabelOperation = "operation"
	LabelStatus    = "status"
	LabelKind      = "kind"
)

// Operations of the Vultr API, the values of the operation label.
const (
	OpListPlans          = "list_plans"
	OpListAvailablePlans = "list_available_plans"
	OpGetCluster         = "get_cluster"
	OpListNodePools      = "list_node_pools"
	OpGetNodePool        = "get_node_pool"
	OpCreateNodePool     = "create_node_pool"
	OpResizeNodePool     = "resize_node_pool"
	OpDeleteNodePool     = "delete_node_pool"
	OpDeleteNode         = "delete_node"
)

// Operations lists every value of the operation label.
var Operations = []string{
	OpListPlans, OpListAvailablePlans, OpGetCluster, OpListNodePools,
	OpGetNodePool, OpCreateNodePool, OpResizeNodePool, OpDeleteNodePool, OpDeleteNode,
}

const (
	// StatusError is the status of a request that got no usable response.
	StatusError = "error"
	// StatusOther stands for a status code outside 100 to 599.
	StatusOther = "other"
)

// Pool statuses, the values of the status label of NodePools.
const (
	PoolActive  = "active"
	PoolPending = "pending"
	PoolOther   = "other"
)

// PoolStatuses lists every value PoolStatus returns.
var PoolStatuses = []string{PoolActive, PoolPending, PoolOther}

// Kinds of catalogue refresh, the values of the kind label.
const (
	KindPlans        = "plans"
	KindAvailability = "availability"
)

var (
	APIRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "api_requests_total",
		Help: "Requests sent to the Vultr API, one per attempt, by operation and by HTTP status code. The status is \"error\" when no usable response arrived.",
	}, []string{LabelOperation, LabelStatus})

	APIRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "api_request_duration_seconds",
		Help:    "Duration of each attempt of a request to the Vultr API, by operation. Time spent waiting for the client's own rate limit or before a retry is not included.",
		Buckets: coremetrics.DurationBuckets(),
	}, []string{LabelOperation})

	APIRetries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "api_retries_total",
		Help: "Requests to the Vultr API sent again after a rate-limit response, a server error or a transport error, by operation.",
	}, []string{LabelOperation})

	NodePoolNodeWait = prometheus.NewHistogram(prometheus.HistogramOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_pool_node_wait_duration_seconds",
		Help:    "Time from when Karpenter first asked for a node until a node pool listed one and it was handed to Karpenter.",
		Buckets: []float64{1, 2, 5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300, 600},
	})

	NodePools = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_pools",
		Help: "VKE node pools the provider manages, by status, as of the last garbage collection pass.",
	}, []string{LabelStatus})

	OldestPendingNodePool = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_pool_oldest_pending_seconds",
		Help: "Longest time for which a managed node pool, or a node of one, has been seen not active, as of the last garbage collection pass. Zero when there is none.",
	})

	OldestRefusedNodePoolDeletion = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_pool_oldest_refused_deletion_seconds",
		Help: "Longest time for which VKE has been refusing to delete a managed node pool or a node of one, pending or active, as of the last garbage collection pass. Zero when it refuses none.",
	})

	NodePoolsGarbageCollected = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_pools_garbage_collected_total",
		Help: "Nodes of managed node pools, or whole pools, deleted because no NodeClaim needed them.",
	})

	CatalogueRefresh = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "catalogue_last_refresh_timestamp_seconds",
		Help: "Unix time of the last successful refresh of the plan catalogue, by kind: the plans and their prices, or their availability in the region.",
	}, []string{LabelKind})

	CataloguePlans = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "catalogue_plans",
		Help: "Plans the provider offers as instance types, in stock or not.",
	})

	CataloguePlansAvailable = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "catalogue_plans_available",
		Help: "Plans the provider offers that can be launched in the cluster's region now.",
	})

	UnregisteredTaintsRemoved = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: Namespace, Subsystem: Subsystem, Name: "node_unregistered_taints_removed_total",
		Help: "Times the provider removed the unregistered taint from a registered node: once when the node was registered, and each time VKE put the taint back.",
	})
)

func init() {
	crmetrics.Registry.MustRegister(
		APIRequests, APIRequestDuration, APIRetries,
		NodePoolNodeWait, NodePools, OldestPendingNodePool, OldestRefusedNodePoolDeletion, NodePoolsGarbageCollected,
		CatalogueRefresh, CataloguePlans, CataloguePlansAvailable,
		UnregisteredTaintsRemoved,
	)
}

// StatusLabel turns an HTTP status code into a label value. A code of zero
// or less means there was no response.
func StatusLabel(code int) string {
	switch {
	case code <= 0:
		return StatusError
	case code < 100 || code > 599:
		return StatusOther
	}
	return strconv.Itoa(code)
}

// PoolStatus turns a node pool's status, as the API reports it, into a label
// value. Statuses the provider does not know are counted together.
func PoolStatus(status string) string {
	switch status {
	case PoolActive, PoolPending:
		return status
	}
	return PoolOther
}

// ObserveAPIRequest records one attempt of a request to the Vultr API.
func ObserveAPIRequest(operation string, statusCode int, took time.Duration) {
	APIRequests.WithLabelValues(operation, StatusLabel(statusCode)).Inc()
	APIRequestDuration.WithLabelValues(operation).Observe(took.Seconds())
}

// PoolAge is what SetNodePools needs to know about a managed pool.
type PoolAge struct {
	Status string
	// Pending is how long the pool or a node of it has been seen not
	// active; zero if all of it is active.
	Pending time.Duration
}

// SetNodePools sets the gauges that describe the managed pools.
func SetNodePools(pools []PoolAge) {
	counts := map[string]int{}
	var oldest time.Duration
	for _, pool := range pools {
		status := PoolStatus(pool.Status)
		counts[status]++
		oldest = max(oldest, pool.Pending)
	}
	for _, status := range PoolStatuses {
		NodePools.WithLabelValues(status).Set(float64(counts[status]))
	}
	OldestPendingNodePool.Set(oldest.Seconds())
}
