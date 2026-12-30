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
	_, oldExists := u.expires["old-plan"]
	_, newExists := u.expires["new-plan"]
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
