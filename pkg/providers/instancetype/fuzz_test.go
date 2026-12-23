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

package instancetype

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

func FuzzEvictionQuantity(f *testing.F) {
	for _, seed := range []string{"", "0", "100Mi", "5%", "100%", "101%", "-1%", "-5Mi", "1Ti", "banana", "NaN%", "Inf%"} {
		f.Add(seed)
	}
	cap := resource.MustParse("4Gi")
	f.Fuzz(func(_ *testing.T, val string) {
		_, _ = evictionQuantity(val, cap)
		_ = ValidateKubelet(&v1alpha1.KubeletConfiguration{
			EvictionHard: map[string]string{"memory.available": val},
		})
	})
}
