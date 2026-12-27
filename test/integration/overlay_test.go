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
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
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
)

// The provider is wired up as cmd/controller does it, with the NodeOverlay
// feature gate on.
var _ = Describe("Node overlays", func() {
	var (
		decorated corecloudprovider.CloudProvider
		overlays  *nodeoverlay.Controller
	)

	BeforeEach(func() {
		ctx = coreoptions.ToContext(ctx, coretest.Options(coretest.OptionsFields{
			FeatureGates: coretest.FeatureGates{NodeOverlay: lo.ToPtr(true)},
		}))
		store := nodeoverlay.NewInstanceTypeStore()
		cloudProvider.WithOverlays(store)
		decorated = cloudprovider.ShowReusePrices(overlay.Decorate(cloudProvider, env.Client, store), cloudProvider)
		cluster = state.NewCluster(env.Clock, env.Client, decorated)
		prov = provisioning.NewProvisioner(env.Client, events.NewRecorder(&record.FakeRecorder{}), decorated, cluster, env.Clock,
			deviceallocation.NewController(env.Client), virtualpods.NewVirtualPodCache(env.Client), prediction.NewStore(env.Client))
		overlays = nodeoverlay.NewController(env.Clock, env.Client, cloudProvider, store, cluster)
	})

	apply := func(spec corev1alpha1.NodeOverlaySpec) {
		GinkgoHelper()
		o := coretest.NodeOverlay(corev1alpha1.NodeOverlay{Spec: spec})
		ExpectApplied(ctx, env.Client, o)
		_, err := overlays.Reconcile(ctx, reconcile.Request{})
		Expect(err).ToNot(HaveOccurred())
		Expect(ExpectExists(ctx, env.Client, o).StatusConditions().Root().IsTrue()).To(BeTrue())
	}
	vhp := []corev1alpha1.NodeSelectorRequirement{{
		Key: v1alpha1.InstanceFamilyLabelKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"vhp"},
	}}

	It("launches the plan that an overlay's price makes the cheapest", func() {
		apply(corev1alpha1.NodeOverlaySpec{Requirements: vhp, PriceAdjustment: lo.ToPtr("-50%")})
		p := pod("1", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, decorated, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		Expect(poolPlans()).To(Equal([]string{"vhp-2c-4gb-amd"}))
	})

	It("grows the pool of the plan an overlay makes the cheapest, not the one of the plan used before", func() {
		sizes := func() map[string]int {
			out := map[string]int{}
			for _, p := range api.Pools() {
				out[p.Plan] += p.NodeQuantity
			}
			return out
		}
		// Each pod fills a node, so that the next one needs another.
		launch := func() {
			GinkgoHelper()
			p := pod("1500m", "1Gi", nil)
			ExpectApplied(ctx, env.Client, p)
			ExpectProvisioned(ctx, env.Client, cluster, decorated, prov, p)
			ExpectScheduled(ctx, env.Client, p)
		}
		_, err := overlays.Reconcile(ctx, reconcile.Request{})
		Expect(err).ToNot(HaveOccurred())
		launch()
		Expect(sizes()).To(Equal(map[string]int{"vc2-2c-4gb": 1}))

		apply(corev1alpha1.NodeOverlaySpec{Requirements: vhp, PriceAdjustment: lo.ToPtr("-50%")})
		launch()
		Expect(sizes()).To(Equal(map[string]int{"vc2-2c-4gb": 1, "vhp-2c-4gb-amd": 1}))
		launch()
		Expect(sizes()).To(Equal(map[string]int{"vc2-2c-4gb": 1, "vhp-2c-4gb-amd": 2}))
		Expect(api.Pools()).To(HaveLen(2))
	})

	It("accepts the NodeOverlay in the documentation, and launches by it", func() {
		o := guideObject("../resources.md", "NodeOverlay", "vhp-discount", &corev1alpha1.NodeOverlay{})
		apply(o.Spec)
		p := pod("1", "1Gi", nil)
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, decorated, prov, p)
		ExpectScheduled(ctx, env.Client, p)
		// $0.036 less 20% is below vc2's $0.030.
		Expect(poolPlans()).To(Equal([]string{"vhp-2c-4gb-amd"}))
	})

	It("launches a plan to which an overlay adds the resource a pod asks for", func() {
		apply(corev1alpha1.NodeOverlaySpec{Requirements: vhp, Capacity: corev1.ResourceList{"example.com/device": resource.MustParse("1")}})
		p := pod("1", "1Gi", nil)
		p.Spec.Containers[0].Resources.Requests["example.com/device"] = resource.MustParse("1")
		p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"example.com/device": resource.MustParse("1")}
		ExpectApplied(ctx, env.Client, p)
		ExpectProvisioned(ctx, env.Client, cluster, decorated, prov, p)
		Expect(poolPlans()).To(Equal([]string{"vhp-2c-4gb-amd"}))
		// Until the node reports the resource itself, Karpenter counts what
		// the NodeClaim says when it schedules further pods.
		nodeClaims := ExpectNodeClaims(ctx, env.Client)
		Expect(nodeClaims).To(HaveLen(1))
		Expect(nodeClaims[0].Status.Allocatable).To(HaveKey(corev1.ResourceName("example.com/device")))
	})
})
