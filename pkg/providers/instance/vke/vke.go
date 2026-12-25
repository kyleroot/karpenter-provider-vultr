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

// Package vke launches instances on Vultr Kubernetes Engine. VKE accepts
// workers only through node pools, so each NodeClaim gets a node pool of its
// own holding exactly one node.
package vke

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// Labels the provider puts on the node pools it creates. They are how it
// recognises its own pools; VKE also copies them onto the pools' nodes.
const (
	LabelManaged       = apis.Group + "/managed"
	LabelNodeClaim     = apis.Group + "/nodeclaim"
	LabelNodeClaimUID  = apis.Group + "/nodeclaim-uid"
	LabelNodePool      = apis.Group + "/nodepool"
	LabelPoolStrategy  = apis.Group + "/pool-strategy"
	LabelNodeClassHash = apis.Group + "/vultrnodeclass-hash"

	// StrategyPerClaim marks a pool that serves a single NodeClaim.
	StrategyPerClaim = "per-claim"

	// statusDeleting was never seen on the live API, where a delete is
	// synchronous and the pool is gone when the call returns. The handling
	// stays as a guard in case a slow delete ever shows the pool again.
	statusDeleting = "deleting"
	// StatusPending is the status of a pool VKE is still setting up. VKE
	// refuses to delete a pool in this status.
	StatusPending = "pending"
	maxPoolLabel  = 40
)

// Options configures the VKE provider.
type Options struct {
	// ClusterID is the VKE cluster to manage pools in.
	ClusterID string
	// PoolQuota is the most node pools the cluster may hold, counting
	// pools the provider does not own. Zero disables the check.
	PoolQuota int
	// NodeWait is how long Create waits for a new pool to list its node
	// before returning ErrPending. NodePoll is the interval between looks.
	NodeWait time.Duration
	NodePoll time.Duration
}

func (o Options) withDefaults() Options {
	if o.NodeWait <= 0 {
		o.NodeWait = 20 * time.Second
	}
	if o.NodePoll <= 0 {
		o.NodePoll = 2 * time.Second
	}
	return o
}

// Provider implements instance.Provider on VKE node pools. Nothing it does
// depends on state of its own: everything it acts on it reads back from the
// API, so a restarted controller picks up exactly where the last one stopped.
type Provider struct {
	api   vultr.API
	opts  Options
	clock clock.Clock

	// refusals holds VKE's last answer about each pool it refused to
	// delete because the pool or a node of it is not active, by pool id.
	// It is only for reporting, and is lost in a restart.
	mu       sync.Mutex
	refusals map[string]string
}

var _ instance.Provider = (*Provider)(nil)

func NewProvider(api vultr.API, clk clock.Clock, opts Options) *Provider {
	return &Provider{api: api, opts: opts.withDefaults(), clock: clk, refusals: map[string]string{}}
}

// Owned reports whether the provider created the pool.
func Owned(pool vultr.NodePool) bool {
	return pool.Labels[LabelManaged] == "true"
}

func (p *Provider) Create(ctx context.Context, req instance.CreateRequest) (*instance.Instance, error) {
	if req.NodeClaimUID == "" {
		return nil, fmt.Errorf("creating instance for nodeclaim %q: the nodeclaim has no uid", req.NodeClaimName)
	}
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}

	// A pool for this NodeClaim may exist already, from a call whose
	// result was lost. Reuse it rather than launch a second node.
	var pool *vultr.NodePool
	for i := range pools {
		if Owned(pools[i]) && pools[i].Labels[LabelNodeClaimUID] == req.NodeClaimUID && pools[i].Status != statusDeleting {
			pool = &pools[i]
			break
		}
	}
	if pool == nil {
		if p.opts.PoolQuota > 0 && len(pools) >= p.opts.PoolQuota {
			return nil, fmt.Errorf("cluster has %d node pools of an allowed %d: %w", len(pools), p.opts.PoolQuota, instance.ErrQuotaExceeded)
		}
		pool, err = p.api.CreateNodePool(ctx, p.opts.ClusterID, poolRequest(req))
		if err != nil {
			if vultr.IsPlanUnavailable(err) {
				return nil, fmt.Errorf("%w: %w", instance.ErrInsufficientCapacity, err)
			}
			return nil, fmt.Errorf("creating node pool: %w", err)
		}
	}

	pool, err = p.awaitNode(ctx, pool)
	if err != nil {
		return nil, err
	}
	if created := pool.CreatedAt(); !created.IsZero() {
		if wait := p.clock.Since(created); wait >= 0 {
			metrics.NodePoolNodeWait.Observe(wait.Seconds())
		}
	}
	return toInstance(*pool), nil
}

// awaitNode waits, up to the configured time, for the pool to list its node.
func (p *Provider) awaitNode(ctx context.Context, pool *vultr.NodePool) (*vultr.NodePool, error) {
	deadline := p.clock.Now().Add(p.opts.NodeWait)
	for len(pool.Nodes) == 0 {
		if !p.clock.Now().Before(deadline) {
			return nil, fmt.Errorf("node pool %s has no node yet: %w", pool.ID, instance.ErrPending)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.clock.After(p.opts.NodePoll):
		}
		fresh, err := p.api.GetNodePool(ctx, p.opts.ClusterID, pool.ID)
		if err != nil {
			return nil, fmt.Errorf("getting node pool %s: %w", pool.ID, err)
		}
		pool = fresh
	}
	return pool, nil
}

func (p *Provider) Get(ctx context.Context, instanceID string) (*instance.Instance, error) {
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}
	for _, pool := range pools {
		if Owned(pool) && hasNode(pool, instanceID) {
			return toInstance(pool), nil
		}
	}
	return nil, fmt.Errorf("instance %s: %w", instanceID, instance.ErrNotFound)
}

func (p *Provider) List(ctx context.Context) ([]*instance.Instance, error) {
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}
	var out []*instance.Instance
	for _, pool := range pools {
		if Owned(pool) && len(pool.Nodes) > 0 {
			out = append(out, toInstance(pool))
		}
	}
	return out, nil
}

func (p *Provider) Delete(ctx context.Context, nodeClaimUID, instanceID string) error {
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return fmt.Errorf("listing node pools: %w", err)
	}
	found := false
	for _, pool := range pools {
		// Never touch a pool the provider did not create, even if it
		// happens to hold the instance.
		if !Owned(pool) {
			continue
		}
		byUID := nodeClaimUID != "" && pool.Labels[LabelNodeClaimUID] == nodeClaimUID
		byID := instanceID != "" && hasNode(pool, instanceID)
		if !byUID && !byID {
			continue
		}
		found = true
		if pool.Status == statusDeleting {
			continue
		}
		// A pool VKE refuses to delete yet stays until a later call: the
		// caller keeps calling until the pool is reported gone. Garbage
		// collection reports a refusal that lasts.
		if err := p.deletePool(ctx, pool.ID); errors.Is(err, ErrPoolPending) {
			log.FromContext(ctx).V(1).Info("node pool cannot be deleted yet; trying again later", "node-pool", pool.ID, "status", pool.Status)
		} else if err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("nodeclaim uid %q, instance %q: %w", nodeClaimUID, instanceID, instance.ErrNotFound)
	}
	return nil
}

// OrphanCandidate is an owned pool, for garbage collection.
type OrphanCandidate struct {
	PoolID       string
	NodeClaimUID string
	CreatedAt    time.Time
	Deleting     bool
	// Status is the pool's status as the API reports it.
	Status string
	// Refusal is VKE's answer to the last attempt to delete the pool, if it
	// refused because the pool or a node of it is not active; else empty.
	Refusal string
}

// OwnedPools returns every pool the provider created, with or without a
// node, so that pools whose NodeClaim is gone can be found and removed.
func (p *Provider) OwnedPools(ctx context.Context) ([]OrphanCandidate, error) {
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	listed := map[string]string{}
	var out []OrphanCandidate
	for _, pool := range pools {
		if refusal, ok := p.refusals[pool.ID]; ok {
			listed[pool.ID] = refusal
		}
		if Owned(pool) {
			out = append(out, OrphanCandidate{
				PoolID:       pool.ID,
				NodeClaimUID: pool.Labels[LabelNodeClaimUID],
				CreatedAt:    pool.CreatedAt(),
				Deleting:     pool.Status == statusDeleting,
				Status:       pool.Status,
				Refusal:      p.refusals[pool.ID],
			})
		}
	}
	p.refusals = listed // forgets the pools that are gone
	return out, nil
}

// DeletePool deletes an owned pool by id. It refuses pools the provider did
// not create, and returns ErrPoolPending for a pool VKE does not let go yet.
func (p *Provider) DeletePool(ctx context.Context, poolID string) error {
	pool, err := p.api.GetNodePool(ctx, p.opts.ClusterID, poolID)
	if vultr.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting node pool %s: %w", poolID, err)
	}
	if !Owned(*pool) {
		return fmt.Errorf("refusing to delete node pool %s: it is not managed by Karpenter", poolID)
	}
	return p.deletePool(ctx, poolID)
}

// ErrPoolPending reports that VKE refuses to delete a pool for now, because
// the pool or a node of it is not active.
var ErrPoolPending = errors.New("node pool is not fully active and cannot be deleted yet")

// deletePool asks VKE to delete a pool. A pool that is already gone is not
// an error. One that VKE is still setting up yields ErrPoolPending: it has
// to be deleted again later.
func (p *Provider) deletePool(ctx context.Context, poolID string) error {
	err := p.api.DeleteNodePool(ctx, p.opts.ClusterID, poolID)
	switch {
	case err == nil, vultr.IsNotFound(err):
		p.setRefusal(poolID, "")
		return nil
	case vultr.IsPoolNotActive(err):
		p.setRefusal(poolID, answer(err))
		return fmt.Errorf("node pool %s: %w", poolID, ErrPoolPending)
	}
	return fmt.Errorf("deleting node pool %s: %w", poolID, err)
}

// setRefusal records why VKE refused to delete a pool; "" forgets it.
func (p *Provider) setRefusal(poolID, refusal string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if refusal == "" {
		delete(p.refusals, poolID)
		return
	}
	p.refusals[poolID] = refusal
}

// maxAnswer is how many characters of an API answer are kept: enough for
// VKE's messages, and well inside what a Kubernetes event may hold.
const maxAnswer = 256

// answer is what the API said in an error, on one line and cut to maxAnswer.
func answer(err error) string {
	said := err.Error()
	var apiErr *vultr.APIError
	if errors.As(err, &apiErr) {
		said = fmt.Sprintf("HTTP %d: %s", apiErr.StatusCode, apiErr.Body)
	}
	runes := []rune(strings.Join(strings.Fields(said), " "))
	if len(runes) > maxAnswer {
		runes = append(runes[:maxAnswer-1], '…')
	}
	return string(runes)
}

func poolRequest(req instance.CreateRequest) vultr.NodePoolCreate {
	out := vultr.NodePoolCreate{
		NodeQuantity: 1,
		MinNodes:     1,
		MaxNodes:     1,
		AutoScaler:   false,
		Label:        poolLabel(req.NodeClaimName),
		Plan:         req.Plan,
		Tag:          req.Tag,
		VPCOnly:      req.VPCOnly,
		Labels: map[string]string{
			LabelManaged:      "true",
			LabelNodeClaim:    req.NodeClaimName,
			LabelNodeClaimUID: req.NodeClaimUID,
			LabelNodePool:     req.NodePoolName,
			LabelPoolStrategy: StrategyPerClaim,
		},
	}
	if req.NodeClassHash != "" {
		out.Labels[LabelNodeClassHash] = req.NodeClassHash
	}
	if req.UserData != "" {
		out.UserData = base64.StdEncoding.EncodeToString([]byte(req.UserData))
	}
	for _, t := range req.Taints {
		out.Taints = append(out.Taints, vultr.Taint{Key: t.Key, Value: t.Value, Effect: string(t.Effect)})
	}
	return out
}

// poolLabel is the pool's display name, which VKE also uses as the prefix
// of its nodes' names. Pools are recognised by their labels, never by this.
func poolLabel(nodeClaimName string) string {
	if len(nodeClaimName) > maxPoolLabel {
		return nodeClaimName[:maxPoolLabel]
	}
	return nodeClaimName
}

func hasNode(pool vultr.NodePool, instanceID string) bool {
	for _, n := range pool.Nodes {
		if n.ID == instanceID {
			return true
		}
	}
	return false
}

func toInstance(pool vultr.NodePool) *instance.Instance {
	inst := &instance.Instance{
		PoolID:        pool.ID,
		Plan:          pool.Plan,
		NodeClaimName: pool.Labels[LabelNodeClaim],
		NodeClaimUID:  pool.Labels[LabelNodeClaimUID],
		NodePoolName:  pool.Labels[LabelNodePool],
		NodeClassHash: pool.Labels[LabelNodeClassHash],
		CreatedAt:     pool.CreatedAt(),
		Deleting:      pool.Status == statusDeleting,
		Altered:       altered(pool),
	}
	if len(pool.Nodes) > 0 {
		inst.ID = pool.Nodes[0].ID
	}
	return inst
}

// altered says how a per-claim pool differs from the shape it was created
// with, or "" if it does not.
func altered(pool vultr.NodePool) string {
	switch {
	case pool.NodeQuantity != 1:
		return fmt.Sprintf("node pool has %d nodes, want 1", pool.NodeQuantity)
	case pool.AutoScaler:
		return "node pool has the VKE autoscaler turned on"
	case len(pool.Nodes) > 1:
		return fmt.Sprintf("node pool lists %d nodes, want 1", len(pool.Nodes))
	}
	return ""
}
