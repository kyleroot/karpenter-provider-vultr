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

package instance_test

import (
	"strings"
	"testing"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
)

func FuzzParseProviderID(f *testing.F) {
	for _, seed := range []string{"", "vultr://", "vultr://abc-123", "vultr://a/b", "vultr://a b", "aws:///us-east-1/i-123"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		id, err := instance.ParseProviderID(raw)
		if err != nil {
			return
		}
		if id == "" || strings.ContainsAny(id, "/ ") {
			t.Fatalf("ParseProviderID(%q) returned invalid id %q", raw, id)
		}
		if got := instance.ProviderID(id); got != raw {
			t.Fatalf("round-trip failed: ProviderID(ParseProviderID(%q)) = %q", raw, got)
		}
	})
}
