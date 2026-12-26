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

package vultr

import "context"

// API is the part of the Vultr API the provider uses. The real
// implementation is Client; tests use the fake in pkg/fake.
type API interface {
	// ListPlans returns every compute plan, across all pages.
	ListPlans(ctx context.Context) ([]Plan, error)
	// ListAvailablePlans returns the ids of the plans that can currently be
	// deployed in the region.
	ListAvailablePlans(ctx context.Context, region string) ([]string, error)

	// GetCluster returns a VKE cluster.
	GetCluster(ctx context.Context, clusterID string) (*Cluster, error)
	// ListNodePools returns every node pool of a cluster, across all pages.
	ListNodePools(ctx context.Context, clusterID string) ([]NodePool, error)
	// GetNodePool returns one node pool; IsNotFound reports a missing one.
	GetNodePool(ctx context.Context, clusterID, poolID string) (*NodePool, error)
	// CreateNodePool creates a node pool. The returned pool may not list
	// its nodes yet. It is not retried after an ambiguous failure, because
	// a retry could create a second pool.
	CreateNodePool(ctx context.Context, clusterID string, req NodePoolCreate) (*NodePool, error)
	// ResizeNodePool sets how many nodes a pool has and returns the pool,
	// which then lists the nodes added. The quantity is the pool's whole
	// size, not a change to it, so sending it again adds nothing. It is only
	// for growing: which node VKE takes when the number goes down is not
	// known. DeleteNode takes a chosen one.
	ResizeNodePool(ctx context.Context, clusterID, poolID string, quantity int) (*NodePool, error)
	// DeleteNode deletes one node of a pool and its instance; IsNotFound
	// reports one that is already gone.
	DeleteNode(ctx context.Context, clusterID, poolID, nodeID string) error
	// DeleteNodePool deletes a node pool and its nodes; IsNotFound reports
	// a pool that is already gone.
	DeleteNodePool(ctx context.Context, clusterID, poolID string) error
}
