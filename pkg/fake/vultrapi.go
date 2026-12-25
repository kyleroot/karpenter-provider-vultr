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

// Package fake provides an in-memory Vultr API for tests.
package fake

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// Op names an API operation for fault injection.
type Op string

const (
	OpListPlans      Op = "ListPlans"
	OpListAvailable  Op = "ListAvailablePlans"
	OpGetCluster     Op = "GetCluster"
	OpListNodePools  Op = "ListNodePools"
	OpGetNodePool    Op = "GetNodePool"
	OpCreateNodePool Op = "CreateNodePool"
	OpDeleteNodePool Op = "DeleteNodePool"
)

// When says at which point of an operation an injected fault strikes.
type When int

const (
	// Before fails the call without it taking effect.
	Before When = iota
	// After lets the call take effect and then fails it, as when the
	// response is lost or the caller crashes before reading it.
	After
)

type fault struct {
	when When
	err  error
}

// PoolStatus values the fake reports.
const (
	StatusActive   = "active"
	StatusPending  = "pending"
	StatusDeleting = "deleting"
)

type pool struct {
	vultr.NodePool
	// nodeIn is how many ticks remain until the pool's node appears.
	nodeIn int
	// goneIn is how many ticks remain until a deleting pool disappears;
	// -1 while the pool is not being deleted.
	goneIn int
	// activeIn is how many ticks remain, once the node is listed, until
	// the pool turns active; -1 for a pool that never does.
	activeIn int
	// refusesDelete is set by SetRefusesDelete.
	refusesDelete bool
}

// API is an in-memory vultr.API. It is safe for concurrent use.
//
// Time in the fake moves only when Tick is called: nodes appear in new
// pools, and deleted pools disappear, a configurable number of ticks later.
type API struct {
	mu sync.Mutex

	plans        []vultr.Plan
	available    map[string][]string
	plansErr     error
	availableErr error

	cluster vultr.Cluster
	pools   []*pool
	nextID  int
	now     time.Time

	// NodeDelay is how many ticks pass before a new pool lists its node.
	// Zero means the node is in the create response.
	NodeDelay int
	// ActiveDelay is how many ticks a new pool stays pending after its
	// node is listed. A pending pool cannot be deleted, as on the real API.
	ActiveDelay int
	// NeverActive makes pools created while it is set list their node as
	// usual but stay pending for ever, as one pool did on VKE on
	// 2026-12-22. Such a pool can never be deleted.
	NeverActive bool
	// DeleteDelay is how many ticks a deleted pool stays listed. The real
	// API deletes at once; this models a slow or eventually consistent one.
	DeleteDelay int
	// PoolCap is the most pools the cluster may hold; zero means no cap.
	PoolCap int

	outOfStock map[string]bool
	faults     map[Op][]fault
	calls      map[Op]int
}

var _ vultr.API = (*API)(nil)

// ClusterID is the id of the fake's only cluster.
const ClusterID = "cluster-1"

func NewAPI() *API {
	return &API{
		available:  map[string][]string{},
		cluster:    vultr.Cluster{ID: ClusterID, Label: "test", Region: "ewr", Version: "v1.36.6+1", Status: StatusActive},
		now:        time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		outOfStock: map[string]bool{},
		faults:     map[Op][]fault{},
		calls:      map[Op]int{},
	}
}

// SetPlans replaces the plan catalogue.
func (a *API) SetPlans(plans []vultr.Plan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plans = slices.Clone(plans)
}

// SetAvailable replaces the ids of the plans deployable in a region.
func (a *API) SetAvailable(region string, planIDs []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.available[region] = slices.Clone(planIDs)
}

// SetRegion sets the region of the fake's cluster.
func (a *API) SetRegion(region string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cluster.Region = region
}

// FailPlans makes ListPlans return err until it is called again with nil.
func (a *API) FailPlans(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plansErr = err
}

// FailAvailability makes ListAvailablePlans return err until it is called
// again with nil.
func (a *API) FailAvailability(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.availableErr = err
}

// FailNext makes the next call of op fail with err, before or after the
// call takes effect. Faults queue up in the order they are added.
func (a *API) FailNext(op Op, when When, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.faults[op] = append(a.faults[op], fault{when: when, err: err})
}

// ClearFaults removes every queued fault.
func (a *API) ClearFaults() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.faults = map[Op][]fault{}
}

// SetOutOfStock makes pool creation with the plan fail, or succeed again.
func (a *API) SetOutOfStock(plan string, out bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.outOfStock[plan] = out
}

// Calls returns how many times op has been called.
func (a *API) Calls(op Op) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[op]
}

// Tick advances the fake's clock one step: pending nodes get closer to
// appearing and deleting pools closer to disappearing.
func (a *API) Tick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.now = a.now.Add(time.Minute)
	kept := a.pools[:0]
	for _, p := range a.pools {
		if p.goneIn >= 0 {
			p.goneIn--
			if p.goneIn > 0 {
				kept = append(kept, p)
			}
			continue
		}
		if len(p.Nodes) == 0 {
			if p.nodeIn > 0 {
				p.nodeIn--
			}
			if p.nodeIn == 0 {
				a.addNode(p)
			}
		} else if p.activeIn > 0 {
			p.activeIn--
			if p.activeIn == 0 {
				p.Status = StatusActive
			}
		}
		kept = append(kept, p)
	}
	a.pools = kept
}

// ReplaceNode gives the pool a new node with a new id, as VKE does when a
// node's instance is destroyed behind its back. It reports whether the pool
// exists, is not being deleted, and had a node.
func (a *API) ReplaceNode(poolID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.pools {
		if p.ID == poolID && p.goneIn < 0 && len(p.Nodes) > 0 {
			p.Nodes = nil
			a.addNode(p)
			return true
		}
	}
	return false
}

// Pools returns a snapshot of every pool, including those being deleted.
func (a *API) Pools() []vultr.NodePool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshot()
}

func (a *API) snapshot() []vultr.NodePool {
	out := make([]vultr.NodePool, 0, len(a.pools))
	for _, p := range a.pools {
		out = append(out, clonePool(p.NodePool))
	}
	return out
}

func clonePool(p vultr.NodePool) vultr.NodePool {
	p.Labels = maps.Clone(p.Labels)
	p.Taints = slices.Clone(p.Taints)
	p.Nodes = slices.Clone(p.Nodes)
	return p
}

// addNode gives the pool its node. The caller holds the lock.
func (a *API) addNode(p *pool) {
	a.nextID++
	p.Nodes = []vultr.Node{{
		ID:          fmt.Sprintf("node-%d", a.nextID),
		DateCreated: a.now.Format(time.RFC3339),
		Label:       fmt.Sprintf("%s-%d", p.Label, a.nextID),
		Status:      StatusActive,
	}}
	if p.activeIn == 0 {
		p.Status = StatusActive
	}
}

// begin counts a call and pops its next fault. If the fault strikes before
// the call it is returned as err; if after, as late. The caller holds the
// lock.
func (a *API) begin(op Op) (late, err error) {
	a.calls[op]++
	queue := a.faults[op]
	if len(queue) == 0 {
		return nil, nil
	}
	f := queue[0]
	a.faults[op] = queue[1:]
	if f.when == Before {
		return nil, f.err
	}
	return f.err, nil
}

func notFound(what string) error {
	return &vultr.APIError{StatusCode: http.StatusNotFound, Body: fmt.Sprintf(`{"error":"%s not found"}`, what)}
}

func (a *API) ListPlans(_ context.Context) ([]vultr.Plan, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.begin(OpListPlans); err != nil {
		return nil, err
	}
	if a.plansErr != nil {
		return nil, a.plansErr
	}
	return slices.Clone(a.plans), nil
}

func (a *API) ListAvailablePlans(_ context.Context, region string) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.begin(OpListAvailable); err != nil {
		return nil, err
	}
	if a.availableErr != nil {
		return nil, a.availableErr
	}
	return slices.Clone(a.available[region]), nil
}

func (a *API) GetCluster(_ context.Context, clusterID string) (*vultr.Cluster, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.begin(OpGetCluster); err != nil {
		return nil, err
	}
	if clusterID != a.cluster.ID {
		return nil, notFound("cluster")
	}
	c := a.cluster
	return &c, nil
}

func (a *API) ListNodePools(_ context.Context, clusterID string) ([]vultr.NodePool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.begin(OpListNodePools); err != nil {
		return nil, err
	}
	if clusterID != a.cluster.ID {
		return nil, notFound("cluster")
	}
	return a.snapshot(), nil
}

func (a *API) GetNodePool(_ context.Context, clusterID, poolID string) (*vultr.NodePool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.begin(OpGetNodePool); err != nil {
		return nil, err
	}
	if clusterID != a.cluster.ID {
		return nil, notFound("cluster")
	}
	for _, p := range a.pools {
		if p.ID == poolID {
			out := clonePool(p.NodePool)
			return &out, nil
		}
	}
	return nil, notFound("node pool")
}

func (a *API) CreateNodePool(_ context.Context, clusterID string, req vultr.NodePoolCreate) (*vultr.NodePool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	late, err := a.begin(OpCreateNodePool)
	if err != nil {
		return nil, err
	}
	if clusterID != a.cluster.ID {
		return nil, notFound("cluster")
	}
	if req.NodeQuantity < 1 {
		return nil, &vultr.APIError{StatusCode: http.StatusBadRequest, Body: `{"error":"at least one node is required for a node pool"}`}
	}
	if a.PoolCap > 0 && len(a.pools) >= a.PoolCap {
		return nil, &vultr.APIError{StatusCode: http.StatusBadRequest, Body: `{"error":"node pool limit reached"}`}
	}
	if a.outOfStock[req.Plan] {
		return nil, fmt.Errorf("creating node pool with plan %s: %w", req.Plan, vultr.ErrPlanUnavailable)
	}
	a.nextID++
	p := &pool{
		NodePool: vultr.NodePool{
			ID:           fmt.Sprintf("pool-%d", a.nextID),
			DateCreated:  a.now.Format(time.RFC3339),
			Label:        req.Label,
			Plan:         req.Plan,
			Status:       StatusPending,
			NodeQuantity: req.NodeQuantity,
			MinNodes:     req.MinNodes,
			MaxNodes:     req.MaxNodes,
			AutoScaler:   req.AutoScaler,
			Tag:          req.Tag,
			Labels:       maps.Clone(req.Labels),
			Taints:       slices.Clone(req.Taints),
		},
		nodeIn:   a.NodeDelay,
		activeIn: a.ActiveDelay,
		goneIn:   -1,
	}
	if a.NeverActive {
		p.activeIn = -1
	}
	if p.nodeIn == 0 {
		a.addNode(p)
	}
	a.pools = append(a.pools, p)
	if late != nil {
		return nil, late
	}
	out := clonePool(p.NodePool)
	return &out, nil
}

func (a *API) DeleteNodePool(_ context.Context, clusterID, poolID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	late, err := a.begin(OpDeleteNodePool)
	if err != nil {
		return err
	}
	if clusterID != a.cluster.ID {
		return notFound("cluster")
	}
	for i, p := range a.pools {
		if p.ID != poolID {
			continue
		}
		if p.goneIn < 0 && p.Status == StatusPending {
			return &vultr.APIError{StatusCode: http.StatusForbidden, Body: `{"error":"VKE request error: Cannot close Node Pool until it is active.","status":403}`}
		}
		if p.goneIn < 0 && p.refusesDelete {
			return &vultr.APIError{StatusCode: http.StatusForbidden, Body: `{"error":"VKE request error: Cannot close Node Pool until all nodes are active.","status":403}`}
		}
		if p.goneIn < 0 {
			if a.DeleteDelay == 0 {
				a.pools = slices.Delete(a.pools, i, i+1)
			} else {
				p.goneIn = a.DeleteDelay
				p.Status = StatusDeleting
			}
		}
		return late
	}
	return notFound("node pool")
}

// SetRefusesDelete makes the API refuse to delete a pool although its status
// is active, as VKE did on 2026-12-22, or accept it again. It reports
// whether the pool exists.
func (a *API) SetRefusesDelete(poolID string, refuses bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.pools {
		if p.ID == poolID {
			p.refusesDelete = refuses
			return true
		}
	}
	return false
}

// UpdatePool changes a pool in place, as an operator editing it by hand
// would. It reports whether the pool exists.
func (a *API) UpdatePool(poolID string, change func(*vultr.NodePool)) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.pools {
		if p.ID == poolID {
			change(&p.NodePool)
			return true
		}
	}
	return false
}
