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
// workers only through node pools. NodeClaims that need the same kind of node
// share a pool: an existing pool is grown first, and a new one is created
// only when there is none that can grow.
//
// vke.go holds the provider and its reads, pool.go what makes pools alike,
// launch.go how a NodeClaim gets a node, undelivered.go what follows when none
// comes, and remove.go how nodes and pools go.
package vke

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"k8s.io/utils/clock"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	// statusDeleting was never seen on the live API, where a delete is
	// synchronous and the pool is gone when the call returns. The handling
	// stays as a guard in case a slow delete ever shows the pool again.
	statusDeleting = "deleting"
	// StatusPending is the status of a pool or node VKE is still setting
	// up. VKE refuses to delete a pool in this status.
	StatusPending = "pending"
	statusActive  = "active"
)

const (
	// StuckNodeAfter is how long a node may stay pending before its pool
	// is no longer grown. Nodes were seen active within a minute, and one
	// that never became active was still pending after 25 minutes (both on
	// 2026-12-22). It is also how long core gives a node to register.
	StuckNodeAfter = 15 * time.Minute
	// missingNodeAfter is how long a pool may list fewer nodes than its
	// size before the missing ones are given up on. It is less than the
	// five minutes core gives a launch, so that a launch can still go
	// elsewhere. Nodes were listed at once when observed (2026-12-26).
	missingNodeAfter = 4 * time.Minute
	// Undelivered is how long a plan is avoided after a node of it was given
	// up on: never listed, or pending for StuckNodeAfter. Vultr may be out of
	// stock then, so Karpenter is to try another plan and not another pool
	// of this one. VKE has not been seen to run out of a plan while a pool
	// grew, so the time is a choice and not a measurement.
	Undelivered = 10 * time.Minute
	// UndeliveredOften takes its place once a plan has manyDeadPools pools
	// without a working node that cannot be deleted. While VKE delivers
	// nothing, they would pile up with every attempt.
	UndeliveredOften = time.Hour
	manyDeadPools    = 3
	// settleTime is how long the reported size of a pool may trail a node's
	// deletion before the size is taken not to have changed.
	settleTime = 2 * time.Minute
	// refusedGrowth is how long a pool that VKE refused to grow is left.
	refusedGrowth = 10 * time.Minute
	// LeaveAlone is how long a pool is left alone when a request about it may
	// still take effect: after an answer that was not clear, and after the
	// start for every pool that an earlier controller may still be changing.
	// VKE took up to 17 seconds to delete a pool (2026-11-30), and the client
	// waits a minute for an answer. Whether, and for how long, VKE goes on
	// with a request after its error is not known. A launch waits meanwhile,
	// so this must stay well below the five minutes core gives it.
	LeaveAlone = 2 * time.Minute
)

// Options configures the VKE provider.
type Options struct {
	// ClusterID is the VKE cluster to manage pools in.
	ClusterID string
	// PoolQuota is the most node pools the cluster may hold, counting
	// pools the provider does not own. Zero disables the check.
	PoolQuota int
	// NodeWait is how long Create waits for a node to be listed before
	// returning ErrPending. NodePoll is the interval between looks.
	NodeWait time.Duration
	NodePoll time.Duration
	// Gather is how long a launch waits for others of the same kind before
	// anything is changed, so that the launches Karpenter makes together
	// become one resize or one new pool.
	Gather time.Duration
	// LeaveAlone is how long a pool is left alone after an answer that was
	// not clear, and after the start. The default is the constant of the same name.
	LeaveAlone time.Duration
}

func (o Options) withDefaults() Options {
	if o.NodeWait <= 0 {
		o.NodeWait = 20 * time.Second
	}
	if o.NodePoll <= 0 {
		o.NodePoll = 2 * time.Second
	}
	if o.Gather <= 0 {
		o.Gather = time.Second
	}
	if o.LeaveAlone <= 0 {
		o.LeaveAlone = LeaveAlone
	}
	return o
}

// Cluster is what the provider has to know from Kubernetes: which nodes are
// taken. It must answer from the API server and not from a cache, since a
// node that wrongly looks free would be given away twice or deleted.
type Cluster interface {
	Snapshot(ctx context.Context) (Snapshot, error)
}

// Snapshot is the state of the cluster's NodeClaims and Nodes.
type Snapshot struct {
	Claims []Claim
	// Registered holds the instance ids of the Nodes that Karpenter has
	// registered. Such a node has been in use, so it is never handed to
	// another NodeClaim.
	Registered map[string]bool
}

// Claim is a NodeClaim. InstanceID is empty until it has an instance.
type Claim struct {
	Name, UID, NodePool, InstanceID string
	Deleting                        bool
}

// Provider implements instance.Provider on VKE node pools.
//
// Which node belongs to which NodeClaim is read from the NodeClaims, and how
// many nodes there are from VKE. What the provider remembers beside that only
// covers the seconds until those two have caught up, or makes it more
// careful: a restarted controller may delete and launch a node too many, but
// never gives one node to two NodeClaims or deletes one that is in use.
type Provider struct {
	api     vultr.API
	cluster Cluster
	opts    Options
	clock   clock.Clock
	// unavailable are the plans to avoid for now. The provider marks them;
	// they are read to offer Karpenter only the others.
	unavailable *cache.UnavailableOfferings

	// creating is held while a pool is created, so that the quota holds.
	creating sync.Mutex

	// growable is the last look taken for Growable, and what poolChanges
	// was before it.
	growable struct {
		sync.Mutex
		view    *view
		at      time.Time
		changes int
	}

	// mu guards everything below, and is never held during a request.
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// poolChanges counts the pools created and deleted.
	poolChanges int
	// launches are the NodeClaims being launched, by uid, each until the
	// NodeClaim records its instance or is gone.
	launches map[string]*launch
	// memory is what is remembered of each pool, by pool id.
	memory map[string]*poolMemory
	// unclear are the pools with a request that may still take effect, by
	// id. Only time ends that, and not a listing without the pool: another
	// look may be going by an older one.
	unclear map[string]unclear
	// startedAt is when the pools were first looked at. A replica that is
	// not the leader does not look at them.
	startedAt time.Time
	// pendingSince is when each node or pool was first seen not active, by
	// id. VKE's own dates are not used for this: its pool listing gave them
	// five hours early on 2026-12-26.
	pendingSince map[string]time.Time
	// stuckKnown are the nodes in pendingSince that were given up on.
	stuckKnown map[string]bool
	// unlisted is when VKE answered the creation of a pool with another
	// one, by the key of the pool that is still to be listed.
	unlisted map[string]time.Time
	// refusals holds VKE's last answer about each pool or node it refused
	// to delete because it is not active, by id. It is only for reporting.
	refusals map[string]string
}

var _ instance.Provider = (*Provider)(nil)

func NewProvider(api vultr.API, cluster Cluster, clk clock.Clock, unavailable *cache.UnavailableOfferings, opts Options) *Provider {
	return &Provider{
		api: api, cluster: cluster, opts: opts.withDefaults(), clock: clk, unavailable: unavailable, stuckKnown: map[string]bool{},
		locks: map[string]*sync.Mutex{}, launches: map[string]*launch{}, memory: map[string]*poolMemory{},
		pendingSince: map[string]time.Time{}, refusals: map[string]string{}, unlisted: map[string]time.Time{}, unclear: map[string]unclear{},
	}
}

// lock returns once the caller alone may change pools of the given key.
func (p *Provider) lock(key string) (unlock func()) {
	p.mu.Lock()
	l, ok := p.locks[key]
	if !ok {
		l = &sync.Mutex{}
		p.locks[key] = l
	}
	p.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// view is VKE's pools and the cluster's NodeClaims, read together.
type view struct {
	pools []vultr.NodePool
	Snapshot
	// holder is the NodeClaim that has each node, by instance id: from the
	// NodeClaims, and from launches whose NodeClaim does not say so yet.
	holder map[string]Claim
	// wanting are the uids of the NodeClaims that have no instance and are
	// not being deleted.
	wanting map[string]bool
	// before is what the provider remembered before the pools were listed.
	before before
}

// before is what the provider remembered at the start of a look. The listing
// is no older than that, so it shows whether a pool or node known by then is
// gone; about one that has become known since it says nothing.
type before struct {
	at time.Time
	// starting says that the provider had started less than LeaveAlone ago.
	starting bool
	// first says that this is the provider's first look.
	first   bool
	unclear map[string]unclear
	// tried are the nodes whose deletion had been asked for, by the ids of
	// all the pools known.
	tried map[string]map[string]time.Time
}

func (p *Provider) rememberedNow() before {
	p.mu.Lock()
	defer p.mu.Unlock()
	now, first := p.clock.Now(), p.startedAt.IsZero()
	if first {
		p.startedAt = now
	}
	b := before{
		at: now, first: first, starting: now.Sub(p.startedAt) < p.opts.LeaveAlone,
		unclear: maps.Clone(p.unclear), tried: make(map[string]map[string]time.Time, len(p.memory)),
	}
	for id, m := range p.memory {
		b.tried[id] = maps.Clone(m.tried)
	}
	return b
}

// look reads the pools and then the cluster. In that order, a node that is in
// the listing and was given to a NodeClaim before is known to be taken.
//
// Looks overlap, and one that started later may end first. So each goes by
// the launches there were before it read the cluster. A node that was given
// out by then is taken, although another look may since have seen it recorded
// and forgotten the launch. And a launch that has come or been given a node
// since is not forgotten because the NodeClaims, read before, do not show it.
// The same goes for what is remembered of the pools: see before.
func (p *Provider) look(ctx context.Context) (*view, error) {
	remembered := p.rememberedNow()
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}
	launches := p.launchesNow()
	snapshot, err := p.cluster.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing nodeclaims and nodes: %w", err)
	}
	v := &view{pools: pools, Snapshot: snapshot, holder: map[string]Claim{}, wanting: map[string]bool{}, before: remembered}
	exists := map[string]Claim{}
	for _, c := range snapshot.Claims {
		exists[c.UID] = c
		if c.InstanceID != "" {
			v.holder[c.InstanceID] = c
		} else if !c.Deleting {
			v.wanting[c.UID] = true
		}
	}
	hold := func(claim Claim, nodeID string, deleting bool) {
		claim.InstanceID, claim.Deleting = nodeID, deleting
		v.holder[nodeID] = claim
	}
	for uid, b := range launches {
		if c, ok := exists[uid]; ok && c.InstanceID == "" && b.nodeID != "" {
			hold(b.claim, b.nodeID, c.Deleting)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for uid, l := range p.launches {
		c, ok := exists[uid]
		// Done, no longer wanted, or gone.
		over := c.InstanceID != "" || c.Deleting && l.nodeID == "" || !ok
		b, known := launches[uid]
		unchanged := known && b.launch == l && b.nodeID == l.nodeID
		if over && unchanged && l.active == 0 {
			delete(p.launches, uid)
			continue
		}
		if l.nodeID != "" && c.InstanceID == "" {
			hold(l.claim, l.nodeID, c.Deleting)
		}
	}
	p.remember(pools, remembered)
	p.judge(ctx, v)
	return v, nil
}

// launched is what was known of a launch at some moment.
type launched struct {
	launch *launch
	claim  Claim
	nodeID string
}

// launchesNow returns the launches there are, by the uid of their NodeClaim.
func (p *Provider) launchesNow() map[string]launched {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]launched, len(p.launches))
	for uid, l := range p.launches {
		out[uid] = launched{launch: l, claim: l.claim, nodeID: l.nodeID}
	}
	return out
}

func (p *Provider) Get(ctx context.Context, instanceID string) (*instance.Instance, error) {
	instances, err := p.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, inst := range instances {
		if inst.ID == instanceID {
			return inst, nil
		}
	}
	return nil, fmt.Errorf("instance %s: %w", instanceID, instance.ErrNotFound)
}

// List returns the nodes of the owned pools. Which NodeClaim has a node of a
// shared pool is in the NodeClaims, not in VKE, so it is left out here.
func (p *Provider) List(ctx context.Context) ([]*instance.Instance, error) {
	pools, err := p.api.ListNodePools(ctx, p.opts.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("listing node pools: %w", err)
	}
	var out []*instance.Instance
	for _, pool := range pools {
		if !Owned(pool) {
			continue
		}
		for _, node := range pool.Nodes {
			out = append(out, toInstance(pool, node, Claim{}))
		}
	}
	return out, nil
}

// toInstance describes a node and the NodeClaim that has it, if any.
func toInstance(pool vultr.NodePool, node vultr.Node, holder Claim) *instance.Instance {
	inst := &instance.Instance{
		ID:            node.ID,
		PoolID:        pool.ID,
		Plan:          pool.Plan,
		NodeClaimName: holder.Name,
		NodeClaimUID:  holder.UID,
		NodePoolName:  holder.NodePool,
		NodeClassHash: pool.Labels[LabelNodeClassHash],
		VPCOnly:       pool.VPCOnly,
		Deleting:      pool.Status == statusDeleting,
		Altered:       altered(pool),
	}
	if !Shared(pool) {
		inst.NodeClaimName = pool.Labels[LabelNodeClaim]
		inst.NodeClaimUID = pool.Labels[LabelNodeClaimUID]
		inst.NodePoolName = pool.Labels[LabelNodePool]
	}
	return inst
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
