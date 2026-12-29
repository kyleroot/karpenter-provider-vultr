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

package vultr

import (
	"testing"
	"time"
)

// The jitter is random, so check the interval for each retry rather than
// comparing individual samples. Retries after the fifth stay capped.
func TestDefaultBackoffBounds(t *testing.T) {
	tests := []struct {
		retry    int
		min, max time.Duration
	}{
		{retry: -1, min: 250 * time.Millisecond, max: 500 * time.Millisecond},
		{retry: 0, min: 250 * time.Millisecond, max: 500 * time.Millisecond},
		{retry: 1, min: 250 * time.Millisecond, max: 500 * time.Millisecond},
		{retry: 2, min: 500 * time.Millisecond, max: time.Second},
		{retry: 3, min: time.Second, max: 2 * time.Second},
		{retry: 4, min: 2 * time.Second, max: 4 * time.Second},
		{retry: 5, min: 4 * time.Second, max: 8 * time.Second},
		{retry: 6, min: 4 * time.Second, max: 8 * time.Second},
		{retry: 100, min: 4 * time.Second, max: 8 * time.Second},
	}
	for _, tt := range tests {
		for range 100 {
			got := defaultBackoff(tt.retry)
			if got < tt.min || got >= tt.max {
				t.Errorf("defaultBackoff(%d) = %v, want [%v, %v)", tt.retry, got, tt.min, tt.max)
			}
		}
	}
}
