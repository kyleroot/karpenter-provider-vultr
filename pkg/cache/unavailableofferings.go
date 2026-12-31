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

// Package cache holds the provider's short-lived caches.
package cache

import (
	"maps"
	"sync"
	"time"

	"k8s.io/utils/clock"
)

// UnavailableOfferingsTTL is how long a plan is avoided after VKE has refused
// it.
const UnavailableOfferingsTTL = 3 * time.Minute

// Why says why a plan is avoided.
type Why int

const (
	// Refused: VKE answered that the plan is not available.
	Refused Why = iota
	// Undelivered: VKE accepted the request, and no working node came.
	Undelivered
)

// Unavailable says why, since when and until when a plan is avoided.
type Unavailable struct {
	Why          Why
	Since, Until time.Time
}

// UnavailableOfferings remembers the plans that recently failed to give a
// node, so that Karpenter tries others meanwhile. Vultr has one zone per
// region and one capacity type, so the plan id is the whole key.
type UnavailableOfferings struct {
	mu    sync.Mutex
	clock clock.Clock
	ttl   time.Duration
	plans map[string]Unavailable
}

func NewUnavailableOfferings(clk clock.Clock, ttl time.Duration) *UnavailableOfferings {
	return &UnavailableOfferings{clock: clk, ttl: ttl, plans: map[string]Unavailable{}}
}

// MarkUnavailable marks a plan that VKE refused for the TTL, starting now.
func (u *UnavailableOfferings) MarkUnavailable(plan string) {
	u.mark(plan, Refused, u.ttl)
}

// MarkUndelivered marks a plan of which a node was asked for and did not come,
// starting now, and returns until when.
func (u *UnavailableOfferings) MarkUndelivered(plan string, ttl time.Duration) time.Time {
	return u.mark(plan, Undelivered, ttl)
}

// mark also drops the entries that have expired. Of two marks, the one that
// lasts longer counts.
func (u *UnavailableOfferings) mark(plan string, why Why, ttl time.Duration) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.clock.Now()
	maps.DeleteFunc(u.plans, func(_ string, e Unavailable) bool { return !now.Before(e.Until) })
	entry := Unavailable{Why: why, Since: now, Until: now.Add(ttl)}
	if have, ok := u.plans[plan]; ok {
		if have.Until.After(entry.Until) {
			return have.Until
		}
		if have.Why == why {
			entry.Since = have.Since
		}
	}
	u.plans[plan] = entry
	return entry.Until
}

// Delivered ends the mark of a plan of which a node did not come, since one
// has come after all. A refusal stays. It reports whether there was a mark.
func (u *UnavailableOfferings) Delivered(plan string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	entry, ok := u.plans[plan]
	if !ok || entry.Why != Undelivered || !u.clock.Now().Before(entry.Until) {
		return false
	}
	delete(u.plans, plan)
	return true
}

// Get returns why a plan is avoided now, if it is.
func (u *UnavailableOfferings) Get(plan string) (Unavailable, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	entry, ok := u.plans[plan]
	if !ok || !u.clock.Now().Before(entry.Until) {
		return Unavailable{}, false
	}
	return entry, true
}

// IsUnavailable reports whether the plan is avoided now.
func (u *UnavailableOfferings) IsUnavailable(plan string) bool {
	_, ok := u.Get(plan)
	return ok
}
