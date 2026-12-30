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
	"bytes"
	"net/http"
	"testing"
	"time"
)

func FuzzParseRetryAfter(f *testing.F) {
	for _, seed := range []string{"", "0", "1", "30", "999999", "99999999999999999999999999", "-5", "abc", "Wed, 21 Oct 2015 07:28:00 GMT", " 12 "} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, v string) {
		d := parseRetryAfter(v)
		if d < 0 || d > maxRetryAfter {
			t.Fatalf("parseRetryAfter(%q) = %v, outside [0, %v]", v, d, maxRetryAfter)
		}
		if d != parseRetryAfter(" "+v+" ") {
			t.Fatalf("parseRetryAfter(%q) changes with surrounding spaces", v)
		}
	})
}

func FuzzAPIErrorIs(f *testing.F) {
	f.Add(422, `{"error":"Invalid NodePool plan"}`)
	f.Add(422, `{"error":"Cannot add NodePool: cannot have duplicate node pool labels","status":422}`)
	f.Add(403, `{"error":"Cannot close Node Pool until it is active"}`)
	f.Add(403, `{"error":"VKE request error: Cannot close Node Pool until all nodes are active.","status":403}`)
	f.Add(403, `{"error":"VKE request error: Cannot close node until it is active.","status":403}`)
	f.Add(500, ``)
	f.Fuzz(func(t *testing.T, status int, body string) {
		err := &APIError{StatusCode: status, Body: body}
		if err.Is(ErrPlanUnavailable) && status != http.StatusUnprocessableEntity {
			t.Fatalf("ErrPlanUnavailable matched status %d", status)
		}
		if err.Is(ErrNameTaken) && status != http.StatusUnprocessableEntity {
			t.Fatalf("ErrNameTaken matched status %d", status)
		}
		if err.Is(ErrNotActive) && status != http.StatusForbidden {
			t.Fatalf("ErrNotActive matched status %d", status)
		}
	})
}

func FuzzDecodeNodePools(f *testing.F) {
	f.Add([]byte(`{"node_pools":[{"id":"p1","date_created":"2026-11-30T00:00:00Z","plan":"vc2-1c-2gb","status":"active","node_quantity":1,"nodes":[{"id":"n1"}]}],"meta":{"links":{"next":""}}}`))
	f.Add([]byte(`{"node_pools":[],"meta":{}}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		pools, next, err := decodeNodePoolsPage(bytes.NewReader(data))
		if err != nil {
			if pools != nil || next != "" {
				t.Fatalf("decode failed with %v but returned pools=%v next=%q", err, pools, next)
			}
			return
		}
	})
}

func TestParseRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"":                              0,
		"0":                             0,
		"-5":                            0,
		"abc":                           0,
		"Wed, 21 Oct 2015 07:28:00 GMT": 0,
		" 12 ":                          12 * time.Second,
		"30":                            maxRetryAfter,
		"999999":                        maxRetryAfter,
		// Too large for any integer type: still a long wait, not none.
		"99999999999999999999999999": maxRetryAfter,
	} {
		if got := parseRetryAfter(in); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}
