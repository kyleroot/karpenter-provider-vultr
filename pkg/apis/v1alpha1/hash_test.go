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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"pgregory.net/rapid"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

func genSpec() *rapid.Generator[v1alpha1.VultrNodeClassSpec] {
	optional := func(t *rapid.T, label string, values []string) *string {
		v := rapid.SampledFrom(append([]string{"<nil>"}, values...)).Draw(t, label)
		if v == "<nil>" {
			return nil
		}
		return &v
	}
	return rapid.Custom(func(t *rapid.T) v1alpha1.VultrNodeClassSpec {
		spec := v1alpha1.VultrNodeClassSpec{
			Tag:      optional(t, "tag", []string{"", "a", "b"}),
			UserData: optional(t, "userData", []string{"", "#cloud-config\n", "x"}),
		}
		switch rapid.IntRange(0, 2).Draw(t, "vpcOnly") {
		case 1:
			spec.VPCOnly = new(bool)
		case 2:
			spec.VPCOnly = new(bool)
			*spec.VPCOnly = true
		}
		if rapid.Bool().Draw(t, "kubelet") {
			pods := rapid.Int32Range(1, 200).Draw(t, "maxPods")
			spec.Kubelet = &v1alpha1.KubeletConfiguration{
				MaxPods:      &pods,
				KubeReserved: corev1.ResourceList{corev1.ResourceCPU: *resource.NewMilliQuantity(rapid.Int64Range(0, 500).Draw(t, "cpu"), resource.DecimalSI)},
			}
		}
		if rapid.Bool().Draw(t, "premium") {
			percent := rapid.Int32Range(0, 100).Draw(t, "premium percent")
			spec.PoolReusePremiumPercent = &percent
		}
		return spec
	})
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// Property: two NodeClasses hash the same exactly when they launch the same
// node. Kubelet estimates, the pool reuse premium, and the difference between unset and zero, do not
// count; tag, user data and vpcOnly do.
func TestHashTracksLaunchSettings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := &v1alpha1.VultrNodeClass{Spec: genSpec().Draw(t, "a")}
		b := &v1alpha1.VultrNodeClass{Spec: genSpec().Draw(t, "b")}
		same := deref(a.Spec.Tag) == deref(b.Spec.Tag) &&
			deref(a.Spec.UserData) == deref(b.Spec.UserData) &&
			deref(a.Spec.VPCOnly) == deref(b.Spec.VPCOnly)
		if got := a.Hash() == b.Hash(); got != same {
			t.Fatalf("hashes equal = %v, launch settings equal = %v\na: %+v\nb: %+v", got, same, a.Spec, b.Spec)
		}
	})
}
