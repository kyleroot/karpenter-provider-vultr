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

package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"
)

func TestUnavailableOfferingsLifecycle(t *testing.T) {
	clk := clocktesting.NewFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	u := NewUnavailableOfferings(clk, UnavailableOfferingsTTL)

	if u.IsUnavailable("vc2-1c-2gb") {
		t.Fatal("unmarked plan reported unavailable")
	}

	u.MarkUnavailable("vc2-1c-2gb")
	if !u.IsUnavailable("vc2-1c-2gb") {
		t.Fatal("marked plan reported available")
	}

	clk.Step(UnavailableOfferingsTTL - time.Second)
	if !u.IsUnavailable("vc2-1c-2gb") {
		t.Fatal("plan expired before TTL")
	}

	// Re-marking extends the TTL from now.
	u.MarkUnavailable("vc2-1c-2gb")
	clk.Step(UnavailableOfferingsTTL - time.Second)
	if !u.IsUnavailable("vc2-1c-2gb") {
		t.Fatal("re-marked plan expired too early")
	}

	clk.Step(time.Second)
	if u.IsUnavailable("vc2-1c-2gb") {
		t.Fatal("plan still unavailable at TTL")
	}
}

func TestUnavailableOfferingsSweepsExpiredOnMark(t *testing.T) {
	clk := clocktesting.NewFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	u := NewUnavailableOfferings(clk, time.Minute)

	u.MarkUnavailable("old-plan")
	clk.Step(time.Minute)
	u.MarkUnavailable("new-plan")

	u.mu.Lock()
	_, oldExists := u.plans["old-plan"]
	_, newExists := u.plans["new-plan"]
	u.mu.Unlock()

	if oldExists {
		t.Fatal("expired entry was not swept on MarkUnavailable")
	}
	if !newExists {
		t.Fatal("fresh entry missing after MarkUnavailable")
	}
}

func TestUnavailableOfferingsConcurrentAccess(t *testing.T) {
	clk := clocktesting.NewFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	u := NewUnavailableOfferings(clk, time.Minute)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			plan := fmt.Sprintf("plan-%d", id%4)
			for range 100 {
				u.MarkUnavailable(plan)
				_ = u.IsUnavailable(plan)
			}
		}(i)
	}
	wg.Wait()
}

// Property: whatever is marked and in whatever order, a plan is avoided until
// the latest time any mark gave it, a later mark never shortens that, and
// Delivered ends it only when the last to end is that of a node that did not
// come.
func TestMarksOfAPlan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clk := clocktesting.NewFakeClock(time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
		u := NewUnavailableOfferings(clk, UnavailableOfferingsTTL)
		var until time.Time
		var why Why
		mark := func(w Why, ttl time.Duration) {
			if end := clk.Now().Add(ttl); !until.After(end) || !clk.Now().Before(until) {
				until, why = end, w
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"refused": func(*rapid.T) {
				u.MarkUnavailable("p")
				mark(Refused, UnavailableOfferingsTTL)
			},
			"undelivered": func(t *rapid.T) {
				ttl := time.Duration(rapid.IntRange(1, 60).Draw(t, "minutes")) * time.Minute
				mark(Undelivered, ttl)
				if got := u.MarkUndelivered("p", ttl); !got.Equal(until) {
					t.Fatalf("MarkUndelivered = %s, want %s", got, until)
				}
			},
			"delivered": func(t *rapid.T) {
				want := clk.Now().Before(until) && why == Undelivered
				if got := u.Delivered("p"); got != want {
					t.Fatalf("Delivered = %v, want %v", got, want)
				}
				if want {
					until = time.Time{}
				}
			},
			"time passes": func(t *rapid.T) {
				clk.Step(time.Duration(rapid.IntRange(1, 600).Draw(t, "seconds")) * time.Second)
			},
			"": func(t *rapid.T) {
				got, ok := u.Get("p")
				if ok != clk.Now().Before(until) || ok != u.IsUnavailable("p") {
					t.Fatalf("avoided = %v at %s, want until %s", ok, clk.Now(), until)
				}
				if ok && (!got.Until.Equal(until) || got.Why != why || got.Since.After(clk.Now())) {
					t.Fatalf("Get = %+v, want %v until %s", got, why, until)
				}
				if u.IsUnavailable("other") {
					t.Fatal("another plan is avoided")
				}
			},
		})
	})
}
