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

package integration_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

// The manifests of the live upgrade test (run E in test/e2e/PLAN.md). What
// VKE does in an upgrade is not known, so nothing here stands for one.
var _ = Describe("The upgrade test's manifests", func() {
	const folder = "../e2e/upgrade/"

	It("are valid as the API server sees them", func() {
		for _, file := range []string{"nodepool.yaml", "workload.yaml", "budget-none.yaml"} {
			for _, obj := range manifestObjects(folder + file) {
				Expect(env.Client.Create(ctx, obj, client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))).To(Succeed(), "%s %s", obj.GetKind(), obj.GetName())
			}
		}
	})

	It("launch three nodes of one node pool and one of another", func() {
		ExpectDeleted(ctx, env.Client, nodePool)
		e2eClass := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "e2e"}}
		e2eClass.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
		np := &karpv1.NodePool{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(manifestObjects(folder + "nodepool.yaml")[0].Object, np)).To(Succeed())
		np.StatusConditions().SetTrue(karpv1.ConditionTypeValidationSucceeded)
		np.StatusConditions().SetTrue(karpv1.ConditionTypeNodeClassReady)
		ExpectApplied(ctx, env.Client, e2eClass, np)
		api.SetPlans(append([]vultr.Plan{
			plan("vc2-1c-2gb", "vc2", 1, 2048, 0.014),
			plan("vc2-2c-2gb", "vc2", 2, 2048, 0.021),
			plan("vhf-2c-2gb", "vhf", 2, 2048, 0.025),
		}, plans...))
		Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())

		var pods []*corev1.Pod
		for _, obj := range manifestObjects(folder + "workload.yaml") {
			if obj.GetKind() != "Deployment" {
				continue
			}
			raw, _, err := unstructured.NestedMap(obj.Object, "spec", "template")
			Expect(err).ToNot(HaveOccurred())
			template := corev1.PodTemplateSpec{}
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &template)).To(Succeed())
			replicas, _, err := unstructured.NestedInt64(obj.Object, "spec", "replicas")
			Expect(err).ToNot(HaveOccurred())
			pods = append(pods, workloadPods(obj.GetName(), template, int(replicas))...)
		}
		provision(pods...)
		Expect(scheduled(pods)).To(Equal(4))
		sizes := map[string]int{}
		for _, p := range api.Pools() {
			sizes[p.Plan] += p.NodeQuantity
		}
		Expect(sizes).To(Equal(map[string]int{"vc2-2c-2gb": 3, "vhf-2c-2gb": 1}))
		Expect(api.Pools()).To(HaveLen(2))
	})
})
