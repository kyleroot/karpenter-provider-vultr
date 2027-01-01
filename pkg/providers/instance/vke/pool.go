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

package vke

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// Labels the provider puts on the node pools it creates. They are how it
// recognises its own pools; VKE also copies them onto the pools' nodes.
const (
	LabelManaged       = apis.Group + "/managed"
	LabelPoolStrategy  = apis.Group + "/pool-strategy"
	LabelNodeClassHash = apis.Group + "/vultrnodeclass-hash"
	// LabelPoolKey says which NodeClaims a shared pool is for: those whose
	// poolKey it is.
	LabelPoolKey = apis.Group + "/pool-key"

	// These are only on the pools of earlier versions, which had one for
	// each NodeClaim.
	LabelNodeClaim    = apis.Group + "/nodeclaim"
	LabelNodeClaimUID = apis.Group + "/nodeclaim-uid"
	LabelNodePool     = apis.Group + "/nodepool"

	// ManagedShared is the value of LabelManaged on a shared pool, and
	// ManagedPerClaim on a pool of an earlier version. They differ so that
	// an earlier version, after a rollback, leaves shared pools alone: it
	// would find no NodeClaim named on them and delete them all.
	ManagedShared   = "shared"
	ManagedPerClaim = "true"

	// StrategyShared and StrategyPerClaim are the values of
	// LabelPoolStrategy.
	StrategyShared   = "shared"
	StrategyPerClaim = "per-claim"

	maxPoolLabel = 40
	keyLength    = 16
)

// Owned reports whether the provider created the pool. No other pool is ever
// changed or deleted.
func Owned(pool vultr.NodePool) bool {
	return OwnedValue(pool.Labels[LabelManaged])
}

// OwnedValue reports whether a value of LabelManaged marks a pool, or a node
// of a pool, as the provider's.
func OwnedValue(managed string) bool {
	return managed == ManagedShared || managed == ManagedPerClaim
}

// Shared reports whether an owned pool serves any NodeClaim that needs its
// kind of node.
func Shared(pool vultr.NodePool) bool {
	return pool.Labels[LabelManaged] == ManagedShared
}

// poolKey stands for everything about a node that its pool decides. Two
// NodeClaims may share a pool exactly when their keys are equal. The Karpenter
// NodePool is not part of it: core labels each node with its own.
func poolKey(req instance.CreateRequest) string {
	taints := make([][3]string, 0, len(req.Taints))
	for _, t := range req.Taints {
		taints = append(taints, [3]string{t.Key, t.Value, string(t.Effect)})
	}
	slices.SortFunc(taints, func(a, b [3]string) int { return slices.Compare(a[:], b[:]) })
	// Marshalling strings and booleans cannot fail.
	data, _ := json.Marshal(struct {
		Plan, Tag, UserData, NodeClassHash string
		VPCOnly                            bool
		Taints                             [][3]string
	}{req.Plan, req.Tag, req.UserData, req.NodeClassHash, req.VPCOnly, taints})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:keyLength]
}

// lockKey is what operations on a pool are serialised by.
func lockKey(pool vultr.NodePool) string {
	if Shared(pool) {
		return pool.Labels[LabelPoolKey]
	}
	return pool.ID
}

// poolRequest describes a new pool for a cluster that has the given ones.
func poolRequest(req instance.CreateRequest, quantity int, existing []vultr.NodePool) vultr.NodePoolCreate {
	key := poolKey(req)
	out := vultr.NodePoolCreate{
		NodeQuantity: quantity,
		// With the autoscaler off, neither limit keeps VKE from growing
		// the pool past it (seen live, 2026-12-26).
		MinNodes:   1,
		MaxNodes:   quantity,
		AutoScaler: false,
		Label:      poolLabel(req.Plan, key, existing),
		Plan:       req.Plan,
		Tag:        req.Tag,
		VPCOnly:    req.VPCOnly,
		Labels: map[string]string{
			LabelManaged:      ManagedShared,
			LabelPoolStrategy: StrategyShared,
			LabelPoolKey:      key,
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
//
// VKE refuses a pool whose name another pool of the cluster has (422 "cannot
// have duplicate node pool labels", seen live on 2026-12-30), so the second
// pool of a kind gets the number 2, and so on. The lowest number that is free
// is taken, and not a random one: when the answer to a creation was lost and
// the pool is not listed yet, trying again asks for the same name, and VKE
// does not create a second pool.
func poolLabel(plan, key string, existing []vultr.NodePool) string {
	for n := 1; ; n++ {
		suffix := "-" + key[:8]
		if n > 1 {
			suffix += "-" + strconv.Itoa(n)
		}
		label := plan[:min(len(plan), maxPoolLabel-len(suffix))] + suffix
		if !slices.ContainsFunc(existing, func(pool vultr.NodePool) bool { return pool.Label == label }) {
			return label
		}
	}
}

// altered says how a pool no longer has the shape the provider gives its
// pools, or "" if it does. The size is not part of that: it changes with
// every launch, and nodes nobody uses are garbage collected.
func altered(pool vultr.NodePool) string {
	if pool.AutoScaler {
		return "node pool has the VKE autoscaler turned on"
	}
	return ""
}

func hasNode(pool vultr.NodePool, instanceID string) bool {
	return slices.ContainsFunc(pool.Nodes, func(n vultr.Node) bool { return n.ID == instanceID })
}

// unclear says until when a pool is left alone because a request about it had
// no clear answer and may still take effect.
type unclear struct {
	// size is after a resize. It names the size wanted, not a difference, so
	// growing the pool further meanwhile would be undone by it, and VKE would
	// choose which nodes go.
	size time.Time
	// deletion is after the deletion of the pool. Its nodes are not handed
	// out either, since they would go with it.
	deletion time.Time
}

// isClear reports whether an answer of VKE says what became of the request.
// After any other error, the request may have been carried out or may be yet.
func isClear(err error) bool {
	var apiErr *vultr.APIError
	return err == nil || errors.As(err, &apiErr) && apiErr.StatusCode < 500
}

// untouched says what must not be done with a pool for now: to grow it, or to
// hand out its nodes. What held when the view was begun counts too, since the
// view may show the pool as it was before the request took effect. The caller
// holds mu.
func (p *Provider) untouched(poolID string, v *view) (size, nodes bool) {
	// An earlier controller may have asked for a change just before this one
	// started, or may have given a node to a NodeClaim that does not say so
	// yet. Neither can be so for a pool this one has created.
	if v.before.starting && !p.memoryOf(poolID).created {
		return true, true
	}
	for _, u := range []unclear{p.unclear[poolID], v.before.unclear[poolID]} {
		nodes = nodes || u.deletion.After(v.before.at)
		size = size || nodes || u.size.After(v.before.at)
	}
	return size, nodes
}

// poolMemory is what the provider remembers of a pool it has changed.
type poolMemory struct {
	// created says that this provider has created the pool since it started.
	created bool
	// expect is the size the pool has after the provider's last change, and
	// expectAt when that was. It counts until VKE reports the same, or for
	// settleTime. Zero means that nothing is expected.
	expect   int
	expectAt time.Time
	// tried is when the deletion of each node was first asked for, unless
	// VKE refused it. Such a node is never handed out. deleted are those of
	// them for which VKE has accepted it.
	tried   map[string]time.Time
	deleted map[string]time.Time
	// doubtful is when each node was last seen while the pool listed more
	// nodes than its size. One of them is about to go: a node whose deletion
	// was asked for before a restart, or one that VKE is recycling and has
	// put a replacement beside.
	doubtful map[string]time.Time
	// shortSince is since when the pool lists fewer nodes than its size.
	shortSince time.Time
	// shortKnown says that the missing nodes were given up on, and listedThen
	// are the nodes that were listed by then or have come since.
	shortKnown bool
	listedThen map[string]bool
	// crowdedSince is since when the pool lists more nodes than its size.
	crowdedSince time.Time
	// refusedAt is when VKE last refused to grow the pool.
	refusedAt time.Time
	// kept is how many times in a row the pool's size did not go down with
	// a node's deletion.
	kept int
}

// keepsSize reports whether VKE seems to put a new node in the place of each
// one that is deleted. Once may have another reason, such as somebody
// resizing the pool at that moment.
func (m *poolMemory) keepsSize() bool { return m.kept >= 2 }

func (p *Provider) memoryOf(poolID string) *poolMemory {
	m, ok := p.memory[poolID]
	if !ok {
		m = &poolMemory{tried: map[string]time.Time{}, deleted: map[string]time.Time{}, doubtful: map[string]time.Time{}}
		p.memory[poolID] = m
	}
	return m
}

// remember brings the provider's memory in line with a listing of all pools,
// made after the look had noted what was remembered by then. The caller holds
// mu.
func (p *Provider) remember(pools []vultr.NodePool, before before) {
	now := p.clock.Now()
	memory, pending, listed := map[string]*poolMemory{}, map[string]time.Time{}, map[string]bool{}
	notActive := func(id, status string) {
		listed[id] = true
		if status == statusActive || status == statusDeleting || status == "" {
			return
		}
		pending[id] = now
		if since, ok := p.pendingSince[id]; ok {
			pending[id] = since
		}
	}
	for _, pool := range pools {
		if !Owned(pool) {
			continue
		}
		notActive(pool.ID, pool.Status)
		for _, node := range pool.Nodes {
			notActive(node.ID, node.Status)
		}
		m := p.memoryOf(pool.ID)
		memory[pool.ID] = m
		m.settle(pool, now, before.tried[pool.ID])
	}
	for id, m := range p.memory {
		// Created since the listing, and not gone.
		if _, known := before.tried[id]; !known {
			memory[id] = m
		}
	}
	maps.DeleteFunc(p.unclear, func(_ string, u unclear) bool { return !u.size.After(now) && !u.deletion.After(now) })
	refusals := map[string]string{}
	for id, refusal := range p.refusals {
		if listed[id] {
			refusals[id] = refusal
		}
	}
	p.memory, p.pendingSince, p.refusals = memory, pending, refusals
}

func (m *poolMemory) settle(pool vultr.NodePool, now time.Time, triedBefore map[string]time.Time) {
	switch {
	case m.expect == 0:
	case pool.NodeQuantity == m.expect:
		m.expect, m.kept = 0, 0
	case now.Sub(m.expectAt) >= settleTime:
		if pool.NodeQuantity > m.expect {
			m.kept++
		}
		m.expect = 0
	}
	for id, at := range m.deleted {
		// A node still there after so long was not deleted after all.
		if !hasNode(pool, id) || now.Sub(at) >= settleTime {
			delete(m.deleted, id)
		}
	}
	maps.DeleteFunc(m.tried, func(id string, _ time.Time) bool {
		_, before := triedBefore[id]
		return before && !hasNode(pool, id)
	})
	present := m.present(pool)
	maps.DeleteFunc(m.doubtful, func(_ string, at time.Time) bool { return now.Sub(at) >= settleTime })
	if len(present) > m.size(pool) {
		for _, node := range present {
			m.doubtful[node.ID] = now
		}
		if m.crowdedSince.IsZero() {
			m.crowdedSince = now
		}
	} else {
		m.crowdedSince = time.Time{}
	}
	if len(present) >= m.size(pool) {
		m.shortSince = time.Time{}
	} else if m.shortSince.IsZero() {
		m.shortSince = now
	}
}

// size is how many nodes the pool has or is getting.
func (m *poolMemory) size(pool vultr.NodePool) int {
	if m.expect > 0 {
		return m.expect
	}
	return pool.NodeQuantity
}

// present are the pool's listed nodes without those that are being deleted.
func (m *poolMemory) present(pool vultr.NodePool) []vultr.Node {
	return slices.DeleteFunc(slices.Clone(pool.Nodes), func(n vultr.Node) bool {
		_, ok := m.deleted[n.ID]
		return ok
	})
}

// missing reports whether the pool has listed fewer nodes than its size for so
// long that the others will probably never come.
func (m *poolMemory) missing(now time.Time) bool {
	return !m.shortSince.IsZero() && now.Sub(m.shortSince) >= missingNodeAfter
}

// room is what a shared pool has to offer to NodeClaims that need a node.
type room struct {
	size int
	// free are nodes to hand out, and coming how many more are on their
	// way without being listed yet.
	free   []vultr.Node
	coming int
	// canGrow says that the pool may be given more nodes, and wait that it
	// may not now but probably soon.
	canGrow, wait bool
}

// room works out what a pool has to offer. The caller holds mu.
func (p *Provider) room(pool vultr.NodePool, v *view) room {
	now, m := p.clock.Now(), p.memoryOf(pool.ID)
	out := room{size: m.size(pool)}
	if pool.Status == statusDeleting {
		return out
	}
	present := m.present(pool)
	stuck, doubtful := p.stuck(pool.ID, now), 0
	keepSize, keepNodes := p.untouched(pool.ID, v)
	for _, node := range present {
		_, held := v.holder[node.ID]
		_, doubt := m.doubtful[node.ID]
		_, triedBefore := v.before.tried[pool.ID][node.ID]
		switch {
		case p.stuck(node.ID, now):
			stuck = true
		case held, v.Registered[node.ID], triedBefore, !m.tried[node.ID].IsZero():
		case doubt:
			doubtful++
		case keepNodes:
		default:
			out.free = append(out.free, node)
		}
	}
	// Active nodes first: they join sooner.
	slices.SortStableFunc(out.free, func(a, b vultr.Node) int {
		return cmp.Compare(rank(a), rank(b))
	})

	missing := m.missing(now)
	if !missing {
		out.coming = max(0, out.size-(len(present)-doubtful))
	}
	switch {
	case pool.AutoScaler, stuck, missing, m.keepsSize():
	case keepSize:
		out.wait = true
	case !m.refusedAt.IsZero() && now.Sub(m.refusedAt) < refusedGrowth:
	case pool.NodeQuantity > out.size:
		// VKE still reports the size from before a deletion. Growing the
		// pool now could mean asking for a size below that, and then VKE
		// might choose a node to remove.
		out.wait = true
	default:
		out.canGrow = true
	}
	return out
}

func rank(n vultr.Node) int {
	if n.Status == StatusPending {
		return 1
	}
	return 0
}

// stuck reports whether a node or pool has been pending for so long that it
// will probably never become active. The caller holds mu.
func (p *Provider) stuck(id string, now time.Time) bool {
	since, ok := p.pendingSince[id]
	return ok && now.Sub(since) >= StuckNodeAfter
}

// UnregisteredTaint keeps pods off a node of a shared pool until Karpenter
// has taken the node on. The node controller lifts it from then on.
//
// Karpenter's own taint for this, karpenter.sh/unregistered, has the effect
// NoExecute and cannot be used. When a pool grows, VKE applies the pool's
// taints again to every node of it, about once a minute until the new node
// has joined (seen live, 2026-12-26). A taint with NoExecute evicts every pod
// from every node of the pool. One with NoSchedule leaves them running, and
// only keeps new pods off for the moment until it is lifted again.
var UnregisteredTaint = corev1.Taint{Key: apis.Group + "/unregistered", Effect: corev1.TaintEffectNoSchedule}
