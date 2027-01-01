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

package vke_test

import (
	"errors"
	"fmt"
	"testing"

	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

// watch makes f's provider run hook each time it has read the cluster and
// before it goes on, which is where other calls can overtake it.
func (f *fixture) watch(hook func()) *snapshotHookCluster {
	c := &snapshotHookCluster{cluster: f.cluster, afterSnapshot: hook}
	f.p = vke.NewProvider(f.api, c, f.clock, f.unavailable, vke.Options{ClusterID: fake.ClusterID, NodeWait: 1, NodePoll: 1, Gather: 1})
	return c
}

// want makes a NodeClaim that has no node.
func (f *fixture) want(uid string) {
	f.cluster.set(vke.Claim{Name: "claim-" + uid, UID: uid, NodePool: "default"})
}

func (f *fixture) mustCreate(t *testing.T, uid string) *instance.Instance {
	t.Helper()
	inst, err := f.p.Create(f.ctx, request(uid))
	if err != nil {
		t.Fatalf("Create(%s): %v", uid, err)
	}
	return inst
}

// b's launch reads the NodeClaims just before a's node is recorded. Garbage
// collection reads them just after, ends first, and forgets a's launch.
func TestANodeRecordedDuringALookIsTaken(t *testing.T) {
	f := newFixture()
	c := f.watch(nil)
	f.want("a")
	f.want("b")
	a := f.mustCreate(t, "a")
	c.afterSnapshot = func() {
		c.afterSnapshot = nil
		f.cluster.set(vke.Claim{Name: "claim-a", UID: "a", NodePool: "default", InstanceID: a.ID})
		if _, err := f.p.Machines(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if b := f.mustCreate(t, "b"); b.ID == a.ID {
		t.Fatalf("a and b were both given node %s", a.ID)
	}
}

// Garbage collection reads the NodeClaims before a is made, and ends after a
// has been given a node. It must not forget a's launch.
func TestALaunchDuringALookIsNotForgotten(t *testing.T) {
	f := newFixture()
	var a *instance.Instance
	c := f.watch(nil)
	c.afterSnapshot = func() {
		c.afterSnapshot = nil
		f.want("a")
		a = f.mustCreate(t, "a")
	}
	if _, err := f.p.Machines(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.want("b")
	if b := f.mustCreate(t, "b"); b.ID == a.ID {
		t.Fatalf("a and b were both given node %s", a.ID)
	}
}

// Property: however launches, the recording of their nodes and garbage
// collection overtake each other, no node is given to two NodeClaims, and none
// that was given out is collected.
func TestOverlappingLooks(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := newFixture()
		given := map[string]string{} // the NodeClaim of each node
		var unrecorded []*instance.Instance
		next, depth, creating := 0, 0, false

		create := func() {
			uid := fmt.Sprint("u", next)
			next++
			f.want(uid)
			creating = true
			inst, err := f.p.Create(f.ctx, request(uid))
			creating = false
			if errors.Is(err, instance.ErrPending) {
				return
			}
			if err != nil {
				t.Fatalf("Create(%s): %v", uid, err)
			}
			if other, taken := given[inst.ID]; taken {
				t.Fatalf("node %s was given to %s and %s", inst.ID, other, uid)
			}
			given[inst.ID] = uid
			unrecorded = append(unrecorded, inst)
		}
		record := func() {
			if len(unrecorded) == 0 {
				return
			}
			inst := unrecorded[0]
			unrecorded = unrecorded[1:]
			f.cluster.set(vke.Claim{Name: inst.NodeClaimName, UID: inst.NodeClaimUID, NodePool: inst.NodePoolName, InstanceID: inst.ID})
		}
		machines := func() {
			found, err := f.p.Machines(f.ctx)
			if err != nil {
				t.Fatalf("Machines: %v", err)
			}
			if creating {
				return // Collect would wait for the pool's lock
			}
			for _, m := range found {
				if m.NodeClaimUID != "" || m.Keep {
					continue
				}
				creating = true // it takes the lock as well
				_, err := f.p.Collect(f.ctx, m)
				creating = false
				if err != nil && !errors.Is(err, vke.ErrPending) {
					t.Fatalf("Collect: %v", err)
				}
			}
		}
		step := func() {
			switch rapid.SampledFrom([]string{"create", "record", "machines", "nothing"}).Draw(t, "step") {
			case "create":
				if !creating { // launches of one kind wait for each other
					create()
				}
			case "record":
				record()
			case "machines":
				machines()
			}
		}
		meanwhile := func() {
			if depth == 3 {
				return
			}
			depth++
			defer func() { depth-- }()
			for range rapid.IntRange(0, 3).Draw(t, "steps meanwhile") {
				step()
			}
		}
		f.watch(meanwhile).beforeSnapshot = meanwhile
		for range rapid.IntRange(1, 8).Draw(t, "steps") {
			step()
		}
		listed := map[string]bool{}
		for _, pool := range f.api.Pools() {
			for _, n := range pool.Nodes {
				listed[n.ID] = true
			}
		}
		for id, uid := range given {
			if !listed[id] {
				t.Fatalf("node %s of %s is gone", id, uid)
			}
		}
	})
}
