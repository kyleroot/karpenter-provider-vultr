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
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corev1alpha1 "sigs.k8s.io/karpenter/pkg/apis/v1alpha1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/cloudprovider/overlay"
	"sigs.k8s.io/karpenter/pkg/controllers/dynamicresources/deviceallocation"
	"sigs.k8s.io/karpenter/pkg/controllers/nodeoverlay"
	"sigs.k8s.io/karpenter/pkg/controllers/provisioning"
	"sigs.k8s.io/karpenter/pkg/controllers/state"
	"sigs.k8s.io/karpenter/pkg/events"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"
	"sigs.k8s.io/karpenter/pkg/state/prediction"
	"sigs.k8s.io/karpenter/pkg/state/virtualpods"
	coretest "sigs.k8s.io/karpenter/pkg/test"
	. "sigs.k8s.io/karpenter/pkg/test/expectations"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	priceScenario    = "../e2e/overlay-price"
	resourceScenario = "../e2e/overlay-resource"
)

// The live overlay scenarios, with Karpenter's scheduler and a fake of the
// Vultr API in place of a cluster: what they assert holds with the overlay,
// and not without it.
var _ = Describe("Live overlay scenarios", func() {
	var decorated corecloudprovider.CloudProvider
	var overlays *nodeoverlay.Controller

	wire := func(gate bool) {
		GinkgoHelper()
		ctx = coreoptions.ToContext(ctx, coretest.Options(coretest.OptionsFields{
			FeatureGates: coretest.FeatureGates{NodeOverlay: lo.ToPtr(gate)},
		}))
		store := nodeoverlay.NewInstanceTypeStore()
		cloudProvider.WithOverlays(store)
		decorated = cloudprovider.ShowReusePrices(overlay.Decorate(cloudProvider, env.Client, store), cloudProvider)
		cluster = state.NewCluster(env.Clock, env.Client, decorated)
		prov = provisioning.NewProvisioner(env.Client, events.NewRecorder(&record.FakeRecorder{}), decorated, cluster, env.Clock,
			deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), prediction.NewStore(env.Client))
		overlays = nodeoverlay.NewController(env.Clock, env.Client, cloudProvider, store, cluster)
	}

	BeforeEach(func() {
		ExpectDeleted(ctx, env.Client, nodePool)
		e2eClass := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "e2e"}}
		e2eClass.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
		ExpectApplied(ctx, env.Client, e2eClass)
		// Vultr's prices on 2026-12-30.
		api.SetPlans([]vultr.Plan{
			plan("vc2-1c-2gb", "vc2", 1, 2048, 0.014),
			plan("vc2-2c-2gb", "vc2", 2, 2048, 0.021),
			plan("vhf-2c-2gb", "vhf", 2, 2048, 0.025),
			plan("vhp-2c-2gb-amd", "vhp", 2, 2048, 0.025),
		})
		Expect(instanceTypes.RefreshPlans(ctx)).To(Succeed())
		wire(true)
	})

	applyNodePools := func(path string) {
		GinkgoHelper()
		for _, obj := range manifestObjects(path) {
			np := &karpv1.NodePool{}
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, np)).To(Succeed())
			np.StatusConditions().SetTrue(karpv1.ConditionTypeValidationSucceeded)
			np.StatusConditions().SetTrue(karpv1.ConditionTypeNodeClassReady)
			ExpectApplied(ctx, env.Client, np)
		}
	}
	evaluate := func() {
		GinkgoHelper()
		_, err := overlays.Reconcile(ctx, reconcile.Request{})
		Expect(err).ToNot(HaveOccurred())
	}
	applyOverlay := func(scenario string) {
		GinkgoHelper()
		o := &corev1alpha1.NodeOverlay{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(manifestObjects(filepath.Join(scenario, "overlay.yaml"))[0].Object, o)).To(Succeed())
		ExpectApplied(ctx, env.Client, o)
		evaluate()
		Expect(ExpectExists(ctx, env.Client, o).StatusConditions().Root().IsTrue()).To(BeTrue())
	}
	launch := func(scenario, file string) {
		GinkgoHelper()
		var pods []*corev1.Pod
		for _, obj := range manifestObjects(filepath.Join(scenario, file)) {
			p := workloadPod(obj, obj.GetName())
			ExpectApplied(ctx, env.Client, p)
			pods = append(pods, p)
		}
		ExpectProvisioned(ctx, env.Client, cluster, decorated, prov, pods...)
	}
	// planAsserted reads the plan that a scenario's assertion wants for each
	// NodePool, and launched the plan each NodePool got.
	planAsserted := func(path string) map[string]string {
		GinkgoHelper()
		out := map[string]string{}
		for _, obj := range manifestObjects(path) {
			labels := obj.GetLabels()
			out[labels[karpv1.NodePoolLabelKey]] = labels[corev1.LabelInstanceTypeStable]
		}
		return out
	}
	launched := func() map[string]string {
		GinkgoHelper()
		out := map[string]string{}
		for _, claim := range ExpectNodeClaims(ctx, env.Client) {
			name := claim.Labels[karpv1.NodePoolLabelKey]
			Expect(out).ToNot(HaveKey(name), "more than one node for %s", name)
			out[name] = claim.Labels[corev1.LabelInstanceTypeStable]
		}
		return out
	}

	It("have manifests the API server accepts, with no unknown field", func() {
		for _, scenario := range []string{priceScenario, resourceScenario} {
			for _, file := range []string{"nodepool*.yaml", "workload*.yaml", "overlay.yaml", "device-plugin.yaml"} {
				paths, err := filepath.Glob(filepath.Join(scenario, file))
				Expect(err).ToNot(HaveOccurred())
				for _, path := range paths {
					for _, obj := range manifestObjects(path) {
						Expect(env.Client.Create(ctx, obj, client.DryRunAll, client.FieldValidation(metav1.FieldValidationStrict))).
							To(Succeed(), "%s: %s", path, obj.GetName())
					}
				}
			}
		}
	})

	It("price: launches what the scenario asserts", func() {
		applyNodePools(filepath.Join(priceScenario, "nodepools.yaml"))
		applyOverlay(priceScenario)
		launch(priceScenario, "workloads.yaml")
		Expect(launched()).To(Equal(planAsserted(filepath.Join(priceScenario, "assert-nodes.yaml"))))
	})

	DescribeTable("price: launches something else if the overlay is ignored", func(gate, apply bool) {
		wire(gate)
		applyNodePools(filepath.Join(priceScenario, "nodepools.yaml"))
		if apply {
			for _, obj := range manifestObjects(filepath.Join(priceScenario, "overlay.yaml")) {
				ExpectApplied(ctx, env.Client, obj)
			}
		} else {
			evaluate()
		}
		launch(priceScenario, "workloads.yaml")
		want := planAsserted(filepath.Join(priceScenario, "assert-nodes.yaml"))
		got := launched()
		Expect(got).To(HaveLen(len(want)))
		Expect(got["e2e-overlay-control"]).To(Equal(want["e2e-overlay-control"]))
		Expect(got["e2e-overlay-price"]).ToNot(Equal(want["e2e-overlay-price"]))
	},
		Entry("because the gate is off", false, true),
		Entry("because there is none", true, false),
	)

	It("resource: launches nothing without the overlay, and with it what the scenario asserts", func() {
		applyNodePools(filepath.Join(resourceScenario, "nodepool.yaml"))
		evaluate()
		launch(resourceScenario, "workload.yaml")
		Expect(launched()).To(BeEmpty())
		Expect(api.Pools()).To(BeEmpty())

		applyOverlay(resourceScenario)
		launch(resourceScenario, "workload.yaml")
		assertion := manifestObjects(filepath.Join(resourceScenario, "assert-nodeclaim.yaml"))[0]
		Expect(launched()).To(Equal(planAsserted(filepath.Join(resourceScenario, "assert-node.yaml"))))
		Expect(launched()).To(Equal(planAsserted(filepath.Join(resourceScenario, "assert-nodeclaim.yaml"))))
		want, _, err := unstructured.NestedStringMap(assertion.Object, "status", "capacity")
		Expect(err).ToNot(HaveOccurred())
		Expect(want).To(HaveLen(1))
		for name, quantity := range want {
			got := ExpectNodeClaims(ctx, env.Client)[0].Status.Capacity[corev1.ResourceName(name)]
			Expect(got.String()).To(Equal(quantity))
		}
	})

	It("resource: the device plugin runs on the nodes of that NodePool", func() {
		np, plugin := &karpv1.NodePool{}, &appsv1.DaemonSet{}
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(manifestObjects(filepath.Join(resourceScenario, "nodepool.yaml"))[0].Object, np)).To(Succeed())
		Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(manifestObjects(filepath.Join(resourceScenario, "device-plugin.yaml"))[0].Object, plugin)).To(Succeed())
		spec := plugin.Spec.Template.Spec
		Expect(spec.NodeSelector).To(Equal(map[string]string{karpv1.NodePoolLabelKey: np.Name}))
		for _, taint := range np.Spec.Template.Spec.Taints {
			Expect(spec.Tolerations).To(ContainElement(HaveField("Key", taint.Key)))
		}
	})
})
