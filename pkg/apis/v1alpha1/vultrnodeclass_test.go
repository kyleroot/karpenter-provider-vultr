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

package v1alpha1_test

import (
	"testing"

	"github.com/awslabs/operatorpkg/status"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

func TestCRDMatchesTypes(t *testing.T) {
	if len(apis.CRDs) != 1 {
		t.Fatalf("expected 1 CRD, got %d", len(apis.CRDs))
	}
	crd := apis.CRDs[0]
	if crd.Spec.Group != apis.Group {
		t.Errorf("CRD group = %q, want %q", crd.Spec.Group, apis.Group)
	}
	if crd.Spec.Names.Kind != "VultrNodeClass" {
		t.Errorf("CRD kind = %q, want VultrNodeClass", crd.Spec.Names.Kind)
	}
	if len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Name != v1alpha1.GroupVersion.Version {
		t.Errorf("CRD versions = %v, want only %q", crd.Spec.Versions, v1alpha1.GroupVersion.Version)
	}
}

// Property: whatever sequence of validation results a NodeClass sees, it is
// Ready exactly when the last result was a success, and never Ready before
// any result arrives.
func TestReadyTracksValidation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		nc := &v1alpha1.VultrNodeClass{}
		if nc.StatusConditions().Root().IsTrue() {
			t.Fatalf("a new NodeClass must not be Ready")
		}
		steps := rapid.SliceOfN(rapid.SampledFrom([]string{"true", "false", "unknown"}), 1, 20).Draw(t, "steps")
		for _, step := range steps {
			switch step {
			case "true":
				nc.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
			case "false":
				nc.StatusConditions().SetFalse(v1alpha1.ConditionTypeValidationSucceeded, "Invalid", "invalid")
			case "unknown":
				nc.StatusConditions().SetUnknown(v1alpha1.ConditionTypeValidationSucceeded)
			}
		}
		last := steps[len(steps)-1]
		ready := nc.StatusConditions().Get(status.ConditionReady)
		if got, want := ready.IsTrue(), last == "true"; got != want {
			t.Fatalf("after %v: Ready=%v, want %v", steps, got, want)
		}
		if got, want := ready.IsFalse(), last == "false"; got != want {
			t.Fatalf("after %v: Ready false=%v, want %v", steps, got, want)
		}
	})
}
