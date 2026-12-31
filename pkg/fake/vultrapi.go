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
	OpResizeNodePool Op = "ResizeNodePool"
	OpDeleteNodePool Op = "DeleteNodePool"
	OpDeleteNode     Op = "DeleteNode"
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

// machine is one node of a pool, from when it is asked for.
type machine struct {
	// listIn is how many ticks remain until the pool lists the node, and
	// activeIn how many after that until it is active; -1 for never.
	listIn, activeIn int
	node             vultr.Node
	// goneIn is how many ticks a deleted node stays listed; -1 while the
	// node is not being deleted.
	goneIn int
}

func (m *machine) listed() bool { return m.listIn == 0 }

type pool struct {
	vultr.NodePool
	machines []*machine
	// shownQuantity is the node count the API reports, which trails
	// NodeQuantity by countLag ticks after a node was deleted.
	shownQuantity int
	countLag      int
	// goneIn is how many ticks remain until a deleting pool disappears;
	// -1 while the pool is not being deleted.
	goneIn int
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

	// NodeDelay is how many ticks pass before a pool lists a node it was
	// asked for. Zero means the node is in the response, as on the real API
	// (seen on 2026-12-26).
	NodeDelay int
	// ActiveDelay is how many ticks a node stays pending after it is
	// listed. A new pool stays pending until all its nodes are active; one
	// that has been active stays so while it grows. A pending pool cannot be
	// deleted, as on the real API.
	ActiveDelay int
	// NeverActive makes nodes asked for while it is set stay pending for
	// ever, as one did on VKE on 2026-12-22. A pool with such a node can
	// never be deleted.
	NeverActive bool
	// PendingRefusesChange makes a pool that is pending refuse to be resized.
	PendingRefusesChange bool
	// NodeDeleteDelay is how many ticks a deleted node stays listed, and
	// CountLag how many the reported node count stays as it was.
	NodeDeleteDelay int
	CountLag        int
	// DeleteReplaces makes deleting a node leave the node count alone, so
	// that VKE puts a new node in its place. The real API lowers the count;
	// this models one that does not.
	DeleteReplaces bool
	// WrongPool makes the next successful create answer with another pool of
	// the cluster, if there is one, as Vultr's Terraform provider has seen
	// when pools are created at the same time.
	WrongPool bool
	// DeleteDelay is how many ticks a deleted pool stays listed. The real
	// API deletes at once; this models a slow or eventually consistent one.
	DeleteDelay int
	// PoolCap is the most pools the cluster may hold; zero means no cap.
	PoolCap int

	// Shrunk counts the resizes that lowered a pool's count, which leaves
	// the choice of the node to VKE. The provider must never do that.
	Shrunk int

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
		machines := p.machines[:0]
		for _, m := range p.machines {
			switch {
			case m.goneIn >= 0:
				if m.goneIn--; m.goneIn <= 0 {
					continue
				}
			case m.listIn > 0:
				if m.listIn--; m.listIn == 0 {
					a.list(p, m)
				}
			case m.activeIn > 0:
				if m.activeIn--; m.activeIn == 0 {
					m.node.Status = StatusActive
				}
			}
			machines = append(machines, m)
		}
		p.machines = machines
		if p.countLag > 0 {
			p.countLag--
		}
		p.refresh()
		kept = append(kept, p)
	}
	a.pools = kept
}

// add asks for one more node in a pool. The caller holds the lock.
func (a *API) add(p *pool) {
	m := &machine{listIn: a.NodeDelay, activeIn: a.ActiveDelay, goneIn: -1}
	if a.NeverActive {
		m.activeIn = -1
	}
	if m.listed() {
		a.list(p, m)
	}
	p.machines = append(p.machines, m)
}

// list gives a node its id. The caller holds the lock.
func (a *API) list(p *pool, m *machine) {
	a.nextID++
	m.node = vultr.Node{
		ID:          fmt.Sprintf("node-%d", a.nextID),
		DateCreated: a.now.Format(time.RFC3339),
		Label:       fmt.Sprintf("%s-%d", p.Label, a.nextID),
		Status:      StatusPending,
	}
	if m.activeIn == 0 {
		m.node.Status = StatusActive
	}
}

// refresh brings what the API shows of a pool in line with its nodes.
func (p *pool) refresh() {
	p.Nodes = nil
	ready := len(p.machines) > 0
	for _, m := range p.machines {
		if m.listed() {
			p.Nodes = append(p.Nodes, m.node)
		}
		ready = ready && m.listed() && m.node.Status == StatusActive
	}
	if p.Status == StatusPending && ready {
		p.Status = StatusActive
	}
	if p.countLag == 0 {
		p.shownQuantity = p.NodeQuantity
	}
}

func (a *API) find(poolID string) *pool {
	for _, p := range a.pools {
		if p.ID == poolID {
			return p
		}
	}
	return nil
}

// ReplaceNode gives the pool a new node with a new id in place of its first,
// as VKE does when a node's instance is destroyed behind its back. It reports
// whether the pool exists, is not being deleted, and had a node.
func (a *API) ReplaceNode(poolID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.find(poolID)
	if p == nil || p.goneIn >= 0 || len(p.Nodes) == 0 {
		return false
	}
	return a.replace(p, p.Nodes[0].ID)
}

// ReplaceNodeByID does the same to a chosen node. It reports whether there is
// one with that id.
func (a *API) ReplaceNodeByID(nodeID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.ContainsFunc(a.pools, func(p *pool) bool { return p.goneIn < 0 && a.replace(p, nodeID) })
}

// replace puts a new, active node in the place of a listed one.
func (a *API) replace(p *pool, nodeID string) bool {
	for _, m := range p.machines {
		if m.listed() && m.goneIn < 0 && m.node.ID == nodeID {
			m.activeIn, m.goneIn = 0, -1
			a.list(p, m)
			p.refresh()
			return true
		}
	}
	return false
}

// StartRecycle adds a replacement for a node beside it, as Vultr documents
// for recycling a node: until FinishRecycle the pool lists one node more than
// its size. It returns the new node's id, or "" if there is no such node.
func (a *API) StartRecycle(poolID, nodeID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.find(poolID)
	if p == nil || !slices.ContainsFunc(p.Nodes, func(n vultr.Node) bool { return n.ID == nodeID }) {
		return ""
	}
	m := &machine{goneIn: -1}
	a.list(p, m)
	p.machines = append(p.machines, m)
	p.refresh()
	return m.node.ID
}

// FinishRecycle removes the node that was recycled.
func (a *API) FinishRecycle(poolID, nodeID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.find(poolID); p != nil {
		p.machines = slices.DeleteFunc(p.machines, func(m *machine) bool { return m.node.ID == nodeID })
		p.refresh()
	}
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
		out = append(out, p.shown())
	}
	return out
}

// shown is the pool as the API reports it.
func (p *pool) shown() vultr.NodePool {
	out := clonePool(p.NodePool)
	out.NodeQuantity = p.shownQuantity
	return out
}

func clonePool(p vultr.NodePool) vultr.NodePool {
	p.Labels = maps.Clone(p.Labels)
	p.Taints = slices.Clone(p.Taints)
	p.Nodes = slices.Clone(p.Nodes)
	return p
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
	if p := a.find(poolID); p != nil {
		out := p.shown()
		return &out, nil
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
	// Labels are unique in a cluster (seen on the real API on 2026-12-30).
	// That a pool still being deleted counts too is a guess.
	if slices.ContainsFunc(a.pools, func(p *pool) bool { return p.Label == req.Label }) {
		return nil, &vultr.APIError{StatusCode: http.StatusUnprocessableEntity, Body: `{"error":"Cannot add NodePool: cannot have duplicate node pool labels","status":422}`}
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
			VPCOnly:      req.VPCOnly,
			Labels:       maps.Clone(req.Labels),
			Taints:       slices.Clone(req.Taints),
		},
		goneIn: -1,
	}
	for range req.NodeQuantity {
		a.add(p)
	}
	p.refresh()
	a.pools = append(a.pools, p)
	if late != nil {
		return nil, late
	}
	if a.WrongPool && len(a.pools) > 1 {
		a.WrongPool = false
		p = a.pools[0]
	}
	out := p.shown()
	return &out, nil
}

// ResizeNodePool sets a pool's node count. Nodes beyond a lower count go,
// the newest first; which ones the real API takes is not known.
func (a *API) ResizeNodePool(_ context.Context, clusterID, poolID string, quantity int) (*vultr.NodePool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	late, err := a.begin(OpResizeNodePool)
	if err != nil {
		return nil, err
	}
	p := a.find(poolID)
	if clusterID != a.cluster.ID || p == nil {
		return nil, notFound("node pool")
	}
	if quantity < 1 {
		return nil, &vultr.APIError{StatusCode: http.StatusBadRequest, Body: `{"error":"` + "`node_quantity` must be a positive integer." + `","status":400}`}
	}
	if p.goneIn >= 0 || a.PendingRefusesChange && p.Status == StatusPending {
		return nil, &vultr.APIError{StatusCode: http.StatusForbidden, Body: `{"error":"VKE request error: Cannot change Node Pool until it is active.","status":403}`}
	}
	if quantity > p.NodeQuantity && a.outOfStock[p.Plan] {
		return nil, fmt.Errorf("resizing node pool with plan %s: %w", p.Plan, vultr.ErrPlanUnavailable)
	}
	for range quantity - p.NodeQuantity {
		a.add(p)
	}
	if quantity < p.NodeQuantity {
		a.Shrunk++
		p.machines = p.machines[:min(quantity, len(p.machines))]
	}
	p.NodeQuantity, p.countLag = quantity, 0
	p.refresh()
	if late != nil {
		return nil, late
	}
	out := p.shown()
	return &out, nil
}

// DeleteNode deletes one node and lowers the pool's count.
func (a *API) DeleteNode(_ context.Context, clusterID, poolID, nodeID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	late, err := a.begin(OpDeleteNode)
	if err != nil {
		return err
	}
	p := a.find(poolID)
	if clusterID != a.cluster.ID || p == nil {
		return notFound("node pool")
	}
	for i, m := range p.machines {
		if !m.listed() || m.node.ID != nodeID {
			continue
		}
		if m.goneIn >= 0 {
			return late
		}
		if p.goneIn >= 0 || p.refusesDelete || p.Status == StatusPending || m.node.Status == StatusPending {
			return &vultr.APIError{StatusCode: http.StatusForbidden, Body: `{"error":"VKE request error: Cannot close node until it is active.","status":403}`}
		}
		if a.DeleteReplaces {
			a.replace(p, nodeID)
			return late
		}
		// The size of a pool stays at 1 when its last node is deleted
		// (seen on the real API on 2026-12-26).
		if p.NodeQuantity > 1 {
			p.NodeQuantity--
			p.countLag = a.CountLag
		}
		if a.NodeDeleteDelay == 0 {
			p.machines = slices.Delete(p.machines, i, i+1)
		} else {
			m.goneIn = a.NodeDeleteDelay
		}
		p.refresh()
		return late
	}
	return notFound("node")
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
		if p.goneIn < 0 && (p.refusesDelete || slices.ContainsFunc(p.Nodes, func(n vultr.Node) bool { return n.Status != StatusActive })) {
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
			// Machines keep their places: only a change of the count or of
			// the settings is meant here.
			change(&p.NodePool)
			p.shownQuantity = p.NodeQuantity
			return true
		}
	}
	return false
}
