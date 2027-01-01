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
	"time"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

const never = 1 << 30

func (f *fixture) mustNotLaunch(t *testing.T, uid string, want error) {
	t.Helper()
	if inst, err := f.launch(request(uid)); !errors.Is(err, want) {
		t.Fatalf("launch of %s = %+v, %v, want %v", uid, inst, err, want)
	}
}

func (f *fixture) wantAvoided(t *testing.T, want bool) {
	t.Helper()
	if e, avoided := f.unavailable.Get(plan); avoided != want || avoided && e.Why != cache.Undelivered {
		t.Fatalf("avoided = %v (%+v), want %v", avoided, e, want)
	}
}

// look is what garbage collection does every minute.
func (f *fixture) look(t *testing.T) {
	t.Helper()
	if _, err := f.p.Machines(f.ctx); err != nil {
		t.Fatal(err)
	}
}

// Of a batch, the NodeClaims whose nodes came have them, and only the one
// whose node did not come goes elsewhere.
func TestABatchThatIsPartlyDelivered(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = never
	f.mustNotLaunch(t, "b", instance.ErrPending)
	f.api.NodeDelay = 0
	f.mustNotLaunch(t, "c", instance.ErrPending)
	b := f.mustLaunch(t, "b") // it has waited longer
	f.wantSizes(t, 3)
	f.clock.Step(4 * time.Minute)
	f.mustNotLaunch(t, "c", instance.ErrInsufficientCapacity)
	f.wantSizes(t, 3)
	if inst, err := f.p.Get(f.ctx, b.ID); err != nil || inst.Altered != "" {
		t.Errorf("the node that came: %+v, %v", inst, err)
	}
}

// A node on its way in one pool is waited for, although the plan is avoided
// because of another pool, and a second launch is told to go elsewhere.
func TestALaunchWhoseNodeIsOnItsWayIsNotRefused(t *testing.T) {
	f := newFixture()
	f.api.NodeDelay = 1
	f.mustNotLaunch(t, "a", instance.ErrPending)
	f.unavailable.MarkUndelivered(plan, vke.Undelivered)
	f.clock.Step(time.Second)
	f.cluster.set(vke.Claim{Name: "claim-b", UID: "b"})
	f.mustNotLaunch(t, "b", instance.ErrInsufficientCapacity)
	f.mustNotLaunch(t, "a", instance.ErrPending)
	f.api.Tick()
	f.mustLaunch(t, "a")
	f.wantSizes(t, 1)
}

// The same missing or stuck node does not make the plan avoided for longer, or
// once more.
func TestAMissingOrStuckNodeCountsOnce(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		t.Run(fmt.Sprintf("stuck=%v", stuck), func(t *testing.T) {
			f := newFixture()
			f.mustLaunch(t, "a")
			after := 4 * time.Minute
			if stuck {
				f.api.NeverActive, after = true, vke.StuckNodeAfter
				f.mustLaunch(t, "b")
			} else {
				f.api.NodeDelay = never
				f.mustNotLaunch(t, "b", instance.ErrPending)
			}
			f.look(t)
			f.clock.Step(after - time.Second)
			f.look(t)
			f.wantAvoided(t, false)
			f.clock.Step(time.Second)
			for range 10 {
				f.look(t)
				f.wantAvoided(t, true)
				f.clock.Step(vke.Undelivered / 10)
			}
			for range 120 {
				f.look(t)
				f.wantAvoided(t, false)
				f.clock.Step(time.Minute)
			}
		})
	}
}

// A node that comes late shows that VKE delivers the plan again. It goes to
// the next launch, and is collected if there is none. No pool is shrunk.
func TestALateNodeEndsThePause(t *testing.T) {
	for _, wanted := range []bool{true, false} {
		t.Run(fmt.Sprintf("wanted=%v", wanted), func(t *testing.T) {
			f := newFixture()
			f.mustLaunch(t, "a")
			f.api.NodeDelay = 1
			f.mustNotLaunch(t, "b", instance.ErrPending)
			f.clock.Step(4 * time.Minute)
			f.mustNotLaunch(t, "b", instance.ErrInsufficientCapacity)
			f.cluster.remove("b")
			f.api.Tick()
			f.look(t)
			f.wantAvoided(t, false)
			if wanted {
				f.mustLaunch(t, "c")
				f.wantSizes(t, 2)
			} else {
				f.collect(t)
				f.wantSizes(t, 1)
			}
			if f.api.Shrunk != 0 {
				t.Error("a pool was resized downwards")
			}
		})
	}
}

// So does a stuck node that becomes active.
func TestAStuckNodeThatBecomesActiveEndsThePause(t *testing.T) {
	f := newFixture()
	f.api.ActiveDelay = 1
	f.mustLaunch(t, "a")
	f.look(t)
	f.clock.Step(vke.StuckNodeAfter)
	f.look(t)
	f.wantAvoided(t, true)
	f.api.Tick()
	f.look(t)
	f.wantAvoided(t, false)
}

// A controller that starts again knows nothing of the pause. What was missing
// or stuck for long, and that no NodeClaim waits for, does not start another.
func TestOldTroubleDoesNotCountAfterARestart(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = never
	f.mustNotLaunch(t, "b", instance.ErrPending)
	f.cluster.remove("b")
	f.api.NodeDelay, f.api.NeverActive = 0, true
	other := request("c")
	other.Tag = "other" // another pool of the same plan
	if _, err := f.launch(other); err != nil {
		t.Fatal(err)
	}
	f.cluster.remove("c")
	f.restart()
	for range 40 {
		f.look(t)
		f.wantAvoided(t, false)
		f.clock.Step(time.Minute)
	}
}

// While a NodeClaim still waits, the times start again with the controller,
// and the plan is avoided when they have passed.
func TestTroubleThatGoesOnCountsAfterARestart(t *testing.T) {
	f := newFixture()
	f.mustLaunch(t, "a")
	f.api.NodeDelay = never
	f.mustNotLaunch(t, "b", instance.ErrPending)
	f.restart()
	f.look(t)
	f.clock.Step(4 * time.Minute)
	f.mustNotLaunch(t, "b", instance.ErrInsufficientCapacity)
	f.wantAvoided(t, true)
}

// VKE delivers nothing for a day, and refuses to delete the pools, which stay
// pending. With one plan allowed, each attempt makes another pool.
func TestPoolsDoNotPileUpWhileNothingIsDelivered(t *testing.T) {
	f := newFixture()
	f.api.NodeDelay = never
	launch, since := 0, f.clock.Now()
	for range 24 * 60 {
		uid := fmt.Sprint("u", launch)
		if _, exists := f.cluster.claims[uid]; exists || !f.unavailable.IsUnavailable(plan) {
			if !exists {
				since = f.clock.Now()
			}
			_, err := f.launch(request(uid))
			if errors.Is(err, instance.ErrInsufficientCapacity) || f.clock.Since(since) >= 5*time.Minute { // core gives it up
				f.cluster.remove(uid)
				launch++
			}
		}
		f.collect(t)
		f.clock.Step(time.Minute)
	}
	// Three, ten minutes apart, and then one an hour. It was one in every
	// four or five minutes.
	if n := len(f.api.Pools()); n < 3 || n > 3+24 {
		t.Errorf("%d pools after a day", n)
	}
	// It recovers by itself.
	f.api.NodeDelay = 0
	for range 2 { // the last request may still have to be given up on
		f.clock.Step(vke.UndeliveredOften)
		f.look(t)
	}
	f.mustLaunch(t, "last")
}

// Old trouble in a pool counts from the moment that a launch relies on that
// pool again, whether it waits for the missing node or makes the pool grow.
func TestOldTroubleCountsOnceALaunchReliesOnIt(t *testing.T) {
	for _, launches := range []int{1, 2} {
		t.Run(fmt.Sprintf("launches=%d", launches), func(t *testing.T) {
			f := newFixture()
			f.mustLaunch(t, "a")
			f.api.NodeDelay = never
			f.mustNotLaunch(t, "b", instance.ErrPending)
			f.cluster.remove("b")
			f.restart()
			f.look(t)
			f.clock.Step(3 * time.Minute) // the pool may be changed again
			for i := range launches {
				f.mustNotLaunch(t, fmt.Sprint("c", i), instance.ErrPending)
			}
			f.wantSizes(t, 1+launches)
			f.clock.Step(time.Minute)
			f.mustNotLaunch(t, "c0", instance.ErrInsufficientCapacity)
			f.wantAvoided(t, true)
			f.wantSizes(t, 1+launches)
		})
	}
}

// In one look, a node comes late in one pool, and a node of the same plan is
// given up on in another. The plan is avoided, in whatever order the pools are
// listed.
func TestANodeThatComesDoesNotHideOneThatDoesNot(t *testing.T) {
	for _, first := range []string{"", "other"} {
		t.Run("first="+first, func(t *testing.T) {
			f := newFixture()
			launch := func(uid, tag string, want error) {
				t.Helper()
				req := request(uid)
				req.Tag = tag
				if _, err := f.launch(req); !errors.Is(err, want) {
					t.Fatalf("launch of %s: %v, want %v", uid, err, want)
				}
			}
			launch("a", "", nil)
			launch("b", "other", nil)
			second := map[string]string{"": "other", "other": ""}[first]
			f.api.NodeDelay = 1
			launch("c", first, instance.ErrPending)
			f.clock.Step(time.Minute)
			f.api.NodeDelay = never
			launch("d", second, instance.ErrPending)
			f.clock.Step(3 * time.Minute)
			f.look(t)
			f.wantAvoided(t, true) // for c
			f.clock.Step(time.Minute)
			f.api.Tick()
			f.look(t)
			f.wantAvoided(t, true) // for d
			f.clock.Step(vke.Undelivered - time.Second)
			f.wantAvoided(t, true)
		})
	}
}

// The same goes for an old node that is still pending, once a launch has been
// given it.
func TestAnOldPendingNodeCountsOnceALaunchHasIt(t *testing.T) {
	f := newFixture()
	f.api.NeverActive = true
	old := f.mustLaunch(t, "a")
	f.cluster.remove("a")
	f.restart()
	f.look(t)
	f.clock.Step(3 * time.Minute)
	if inst := f.mustLaunch(t, "b"); inst.ID != old.ID {
		t.Fatalf("b got %s, want the old node %s", inst.ID, old.ID)
	}
	f.look(t)
	f.wantAvoided(t, false)
	f.clock.Step(vke.StuckNodeAfter - 3*time.Minute)
	f.look(t)
	f.wantAvoided(t, true)
	f.clock.Step(vke.Undelivered)
	f.look(t)
	f.wantAvoided(t, false)
}
