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
	"sync"
	"time"

	"k8s.io/utils/clock"
)

// UnavailableOfferingsTTL is how long a plan stays marked out of stock after
// a launch failed for lack of capacity.
const UnavailableOfferingsTTL = 3 * time.Minute

// UnavailableOfferings remembers the plans that recently failed to launch
// for lack of capacity, so that Karpenter tries others meanwhile. Vultr has
// one zone per region and one capacity type, so the plan id is the whole key.
type UnavailableOfferings struct {
	mu      sync.Mutex
	clock   clock.Clock
	ttl     time.Duration
	expires map[string]time.Time
}

func NewUnavailableOfferings(clk clock.Clock, ttl time.Duration) *UnavailableOfferings {
	return &UnavailableOfferings{clock: clk, ttl: ttl, expires: map[string]time.Time{}}
}

// MarkUnavailable marks the plan out of stock for the TTL, starting now,
// and drops any entries that have already expired.
func (u *UnavailableOfferings) MarkUnavailable(plan string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.clock.Now()
	for k, expiry := range u.expires {
		if !now.Before(expiry) {
			delete(u.expires, k)
		}
	}
	u.expires[plan] = now.Add(u.ttl)
}

// IsUnavailable reports whether the plan is currently marked out of stock.
func (u *UnavailableOfferings) IsUnavailable(plan string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	expiry, ok := u.expires[plan]
	if !ok {
		return false
	}
	if !u.clock.Now().Before(expiry) {
		delete(u.expires, plan)
		return false
	}
	return true
}
