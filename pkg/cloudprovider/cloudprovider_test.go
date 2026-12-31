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

package cloudprovider_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/clock"
	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/utils/resources"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const region = "ewr"

func plan(id string, vcpu, ramMiB int, hourly float64) vultr.Plan {
	return vultr.Plan{ID: id, VCPUCount: vcpu, RAM: ramMiB, Disk: 80, Type: "vc2", HourlyCost: hourly,
		DeployOnDemand: true, StorageType: "local_storage", Locations: []string{region}, CPUVendor: "Intel"}
}

var defaultPlans = []vultr.Plan{
	plan("vc2-2c-4gb", 2, 4096, 0.03),
	plan("vc2-4c-8gb", 4, 8192, 0.06),
	plan("vc2-8c-32gb", 8, 32768, 0.24),
	plan("vhp-2c-4gb-pricey", 2, 4096, 0.05),
}

type env struct {
	ctx         context.Context
	api         *fake.API
	kube        client.Client
	clock       *clocktesting.FakeClock
	types       *instancetype.Provider
	cp          *cloudprovider.CloudProvider
	nodeClass   *v1alpha1.VultrNodeClass
	nextClaim   int
	unavailable *cache.UnavailableOfferings
	failTestFn  func(string, ...any)
}

func readyNodeClass(name string) *v1alpha1.VultrNodeClass {
	nc := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
	nc.StatusConditions().SetTrue(v1alpha1.ConditionTypeValidationSucceeded)
	return nc
}

func newEnv(fatalf func(string, ...any), plans []vultr.Plan) *env {
	ctx := context.Background()
	api := fake.NewAPI()
	api.SetPlans(plans)
	nodeClass := readyNodeClass("default")
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(nodeClass).Build()
	types := instancetype.NewProvider(api, instancetype.Options{Region: region})
	if err := types.RefreshPlans(ctx); err != nil {
		fatalf("refreshing plans: %v", err)
	}
	fakeClock := clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
	unavailable := cache.NewUnavailableOfferings(fakeClock, cache.UnavailableOfferingsTTL)
	instances := vke.NewProvider(api, vke.NewCluster(kube), clock.RealClock{}, unavailable, vke.Options{
		ClusterID: fake.ClusterID, NodeWait: time.Nanosecond, NodePoll: time.Nanosecond, Gather: time.Nanosecond, LeaveAlone: time.Nanosecond,
	})
	return &env{
		unavailable: unavailable,
		ctx:         ctx, api: api, kube: kube, clock: fakeClock, types: types, nodeClass: nodeClass, failTestFn: fatalf,
		cp: cloudprovider.New(kube, types, instances, unavailable, region),
	}
}

func (e *env) nodePool() *karpv1.NodePool {
	np := &karpv1.NodePool{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	np.Spec.Template.Spec.NodeClassRef = &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: "default"}
	return np
}

// claim returns a NodeClaim asking for the given CPU and memory, as it is in
// the cluster before it is launched.
func (e *env) claim(cpu, memory string, reqs ...karpv1.NodeSelectorRequirementWithMinValues) *karpv1.NodeClaim {
	e.nextClaim++
	nc := &karpv1.NodeClaim{ObjectMeta: metav1.ObjectMeta{
		Name:   fmt.Sprintf("default-%d", e.nextClaim),
		UID:    types.UID(fmt.Sprintf("uid-%d", e.nextClaim)),
		Labels: map[string]string{karpv1.NodePoolLabelKey: "default"},
	}}
	nc.Spec.NodeClassRef = &karpv1.NodeClassReference{Group: apis.Group, Kind: "VultrNodeClass", Name: "default"}
	nc.Spec.Requirements = reqs
	nc.Spec.Resources.Requests = corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse(cpu),
		corev1.ResourceMemory: resource.MustParse(memory),
	}
	if err := e.kube.Create(e.ctx, nc); err != nil {
		e.failTestFn("creating the NodeClaim: %v", err)
	}
	return nc
}

// record stores in the cluster what Create returned, as core does.
func (e *env) record(claim, created *karpv1.NodeClaim) {
	claim.Status.ProviderID = created.Status.ProviderID
	claim.Annotations, claim.Labels = created.Annotations, created.Labels
	if err := e.kube.Update(e.ctx, claim); err != nil {
		e.failTestFn("updating the NodeClaim: %v", err)
	}
}

func instanceTypeIn(names ...string) karpv1.NodeSelectorRequirementWithMinValues {
	return karpv1.NodeSelectorRequirementWithMinValues{Key: corev1.LabelInstanceTypeStable, Operator: corev1.NodeSelectorOpIn, Values: names}
}

func TestCreateLaunchesTheCheapestPlanThatFits(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	got, err := e.cp.Create(e.ctx, e.claim("3", "4Gi"))
	if err != nil {
		t.Fatal(err)
	}
	pools := e.api.Pools()
	if len(pools) != 1 || pools[0].Plan != "vc2-4c-8gb" {
		t.Fatalf("pools = %+v, want one vc2-4c-8gb pool", pools)
	}
	if got.Status.ProviderID != "vultr://"+pools[0].Nodes[0].ID {
		t.Errorf("provider id = %q", got.Status.ProviderID)
	}
	for key, want := range map[string]string{
		corev1.LabelInstanceTypeStable:  "vc2-4c-8gb",
		corev1.LabelTopologyZone:        region,
		corev1.LabelTopologyRegion:      region,
		karpv1.CapacityTypeLabelKey:     karpv1.CapacityTypeOnDemand,
		corev1.LabelArchStable:          "amd64",
		corev1.LabelOSStable:            "linux",
		karpv1.NodePoolLabelKey:         "default",
		v1alpha1.InstanceFamilyLabelKey: "vc2",
	} {
		if got.Labels[key] != want {
			t.Errorf("label %s = %q, want %q", key, got.Labels[key], want)
		}
	}
	if got.Annotations[v1alpha1.AnnotationNodeClassHash] != e.nodeClass.Hash() {
		t.Errorf("node class hash annotation = %q", got.Annotations[v1alpha1.AnnotationNodeClassHash])
	}
	if got.Status.Capacity.Cpu().Value() != 4 || got.Status.Allocatable.Cpu().MilliValue() >= 4000 {
		t.Errorf("capacity %v, allocatable %v", got.Status.Capacity, got.Status.Allocatable)
	}
	if !vke.Shared(pools[0]) || pools[0].Labels[vke.LabelNodePool] != "" || pools[0].Labels[vke.LabelNodeClaim] != "" {
		t.Errorf("pool labels = %v, want a shared pool that names no NodePool and no NodeClaim", pools[0].Labels)
	}
}

func TestCreateHonoursRequirements(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	if _, err := e.cp.Create(e.ctx, e.claim("1", "1Gi", instanceTypeIn("vc2-8c-32gb", "vhp-2c-4gb-pricey"))); err != nil {
		t.Fatal(err)
	}
	if got := e.api.Pools()[0].Plan; got != "vhp-2c-4gb-pricey" {
		t.Errorf("launched %s, want the cheaper of the two allowed plans", got)
	}
}

func TestCreatePassesNodeClassSettingsAndTaints(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	tag := "team-a"
	e.nodeClass.Spec.Tag = &tag
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		t.Fatal(err)
	}
	claim := e.claim("1", "1Gi")
	claim.Spec.Taints = []corev1.Taint{{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule}}
	claim.Spec.StartupTaints = []corev1.Taint{{Key: "starting", Effect: corev1.TaintEffectNoSchedule}}
	if _, err := e.cp.Create(e.ctx, claim); err != nil {
		t.Fatal(err)
	}
	pool := e.api.Pools()[0]
	if pool.Tag != "team-a" {
		t.Errorf("tag = %q", pool.Tag)
	}
	want := []vultr.Taint{
		{Key: "dedicated", Value: "db", Effect: "NoSchedule"},
		{Key: vke.UnregisteredTaint.Key, Effect: "NoSchedule"},
	}
	if !slices.Equal(pool.Taints, want) {
		t.Errorf("taints = %+v, want %+v", pool.Taints, want)
	}
}

// Property: the pool carries every taint of the NodeClaim and the
// unregistered taint, each key and effect once, and nothing else. Startup
// taints are not among them: VKE would put them back after their owner had
// removed them.
func TestPoolCarriesRegistrationTaints(t *testing.T) {
	genTaint := rapid.Custom(func(t *rapid.T) corev1.Taint {
		return corev1.Taint{
			Key:    rapid.SampledFrom([]string{"a", "b", "example.com/c", vke.UnregisteredTaint.Key}).Draw(t, "key"),
			Value:  rapid.SampledFrom([]string{"", "x"}).Draw(t, "value"),
			Effect: rapid.SampledFrom([]corev1.TaintEffect{corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute, corev1.TaintEffectPreferNoSchedule}).Draw(t, "effect"),
		}
	})
	rapid.Check(t, func(t *rapid.T) {
		e := newEnv(t.Fatalf, defaultPlans)
		claim := e.claim("1", "1Gi")
		claim.Spec.Taints = rapid.SliceOfN(genTaint, 0, 4).Draw(t, "taints")
		claim.Spec.StartupTaints = rapid.SliceOfN(genTaint, 0, 4).Draw(t, "startup taints")
		if _, err := e.cp.Create(e.ctx, claim); err != nil {
			t.Fatal(err)
		}
		type keyEffect struct{ key, effect string }
		got := map[keyEffect]int{}
		for _, taint := range e.api.Pools()[0].Taints {
			got[keyEffect{taint.Key, taint.Effect}]++
		}
		want := map[keyEffect]bool{{vke.UnregisteredTaint.Key, "NoSchedule"}: true}
		for _, taint := range claim.Spec.Taints {
			want[keyEffect{taint.Key, string(taint.Effect)}] = true
		}
		for ke, n := range got {
			if n != 1 || !want[ke] {
				t.Fatalf("pool has taint %+v %d times; wanted set %v", ke, n, want)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("pool taints %v, want %v", got, want)
		}
	})
}

func TestCreateWithoutAReadyNodeClass(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	missing := e.claim("1", "1Gi")
	missing.Spec.NodeClassRef.Name = "nope"
	if _, err := e.cp.Create(e.ctx, missing); !corecloudprovider.IsNodeClassNotReadyError(err) {
		t.Errorf("missing node class: err = %v, want NodeClassNotReadyError", err)
	}

	e.nodeClass.StatusConditions().SetFalse(v1alpha1.ConditionTypeValidationSucceeded, "Invalid", "bad")
	if err := e.kube.Status().Update(e.ctx, e.nodeClass); err != nil {
		if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.cp.Create(e.ctx, e.claim("1", "1Gi")); !corecloudprovider.IsNodeClassNotReadyError(err) {
		t.Errorf("unready node class: err = %v, want NodeClassNotReadyError", err)
	}
	if len(e.api.Pools()) != 0 {
		t.Error("a pool was created without a ready node class")
	}
}

func TestCreateWhenNothingFits(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	if _, err := e.cp.Create(e.ctx, e.claim("64", "1Gi")); !corecloudprovider.IsInsufficientCapacityError(err) {
		t.Errorf("err = %v, want InsufficientCapacityError", err)
	}
	if len(e.api.Pools()) != 0 {
		t.Error("a pool was created although nothing fits")
	}
}

func available(t rapid.TB, types []*corecloudprovider.InstanceType) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, it := range types {
		out[it.Name] = len(it.Offerings.Available()) > 0
		for _, o := range it.Offerings {
			// Karpenter takes a plan that is not Compatible for one that the
			// NodeClass rules out, which is not why a plan is unavailable.
			if !o.Compatible {
				t.Errorf("the offering of %s is not marked compatible", it.Name)
			}
		}
	}
	return out
}

func TestOutOfStockPlanIsAvoidedForAWhile(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.api.SetOutOfStock("vc2-2c-4gb", true)

	if _, err := e.cp.Create(e.ctx, e.claim("1", "1Gi")); !corecloudprovider.IsInsufficientCapacityError(err) {
		t.Fatalf("err = %v, want InsufficientCapacityError", err)
	}
	types, err := e.cp.GetInstanceTypes(e.ctx, e.nodePool())
	if err != nil {
		t.Fatal(err)
	}
	if got := available(t, types); got["vc2-2c-4gb"] || !got["vc2-4c-8gb"] || len(got) != len(defaultPlans) {
		t.Fatalf("availability after the failure = %v", got)
	}
	// The shared catalogue itself must not have been modified.
	base, _ := e.types.List(nil)
	if !available(t, base)["vc2-2c-4gb"] {
		t.Fatal("marking a plan unavailable modified the shared catalogue")
	}

	// The next NodeClaim goes to the next cheapest plan.
	if _, err := e.cp.Create(e.ctx, e.claim("1", "1Gi")); err != nil {
		t.Fatal(err)
	}
	if got := e.api.Pools()[0].Plan; got != "vhp-2c-4gb-pricey" {
		t.Errorf("launched %s, want vhp-2c-4gb-pricey", got)
	}

	e.clock.Step(cache.UnavailableOfferingsTTL + time.Second)
	types, _ = e.cp.GetInstanceTypes(e.ctx, e.nodePool())
	if !available(t, types)["vc2-2c-4gb"] {
		t.Error("the plan is still marked unavailable after the TTL")
	}
}

// What Vultr answers when an account or cluster limit is reached has not been
// observed. So, for any refusal the provider does not recognise: nothing is
// left behind, no plan is taken for sold out, one request is made for each
// attempt, and the same NodeClaim gets its one node once Vultr accepts.
func TestPropertyAnUnknownRefusalLeavesNothingAndCanBeRetried(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		e := newEnv(t.Fatalf, defaultPlans)
		claim := e.claim("1", "1Gi")
		refusal := &vultr.APIError{StatusCode: rapid.IntRange(400, 599).Draw(t, "status"), Body: rapid.String().Draw(t, "body")}
		attempts := rapid.IntRange(1, 5).Draw(t, "refusals")
		for i := range attempts {
			e.api.FailNext(fake.OpCreateNodePool, fake.Before, refusal)
			_, err := e.cp.Create(e.ctx, claim)
			var createErr *corecloudprovider.CreateError
			if !errors.As(err, &createErr) || createErr.ConditionReason != "NodePoolCreationFailed" || corecloudprovider.IsInsufficientCapacityError(err) {
				t.Fatalf("err = %v, want a CreateError with the reason NodePoolCreationFailed", err)
			}
			if !errors.Is(err, refusal) {
				t.Fatalf("err = %v, which does not hold Vultr's answer", err)
			}
			if pools, calls := len(e.api.Pools()), e.api.Calls(fake.OpCreateNodePool); pools != 0 || calls != i+1 {
				t.Fatalf("after %d refusals: %d pools, %d requests", i+1, pools, calls)
			}
		}
		types, err := e.cp.GetInstanceTypes(e.ctx, e.nodePool())
		if err != nil || !available(t, types)["vc2-2c-4gb"] {
			t.Fatalf("the plan is taken for unavailable (%v)", err)
		}
		if _, err := e.cp.Create(e.ctx, claim); err != nil || len(e.api.Pools()) != 1 {
			t.Fatalf("once accepted: %v, %d pools", err, len(e.api.Pools()))
		}
	})
}

func TestCreateIsRetriedUntilTheNodeAppears(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.api.NodeDelay = 1
	claim := e.claim("1", "1Gi")

	_, err := e.cp.Create(e.ctx, claim)
	var createErr *corecloudprovider.CreateError
	if !errors.As(err, &createErr) || corecloudprovider.IsInsufficientCapacityError(err) || corecloudprovider.IsNodeClassNotReadyError(err) {
		t.Fatalf("err = %v, want a plain retryable CreateError", err)
	}
	e.api.Tick()
	got, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.ProviderID == "" || e.api.Calls(fake.OpCreateNodePool) != 1 || len(e.api.Pools()) != 1 {
		t.Errorf("provider id %q after %d pool creations and %d pools; want one pool", got.Status.ProviderID, e.api.Calls(fake.OpCreateNodePool), len(e.api.Pools()))
	}
}

func TestRetryDescribesTheInstanceThatExists(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	claim := e.claim("1", "1Gi")
	e.api.FailNext(fake.OpCreateNodePool, fake.After, errors.New("response lost"))
	if _, err := e.cp.Create(e.ctx, claim); err == nil {
		t.Fatal("expected the lost response to surface as an error")
	}
	// The catalogue changes so that another plan is now the cheapest.
	e.api.SetPlans(append([]vultr.Plan{plan("vc2-2c-4gb-sale", 2, 4096, 0.01)}, defaultPlans...))
	if err := e.types.RefreshPlans(e.ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.api.Pools()) != 1 {
		t.Fatalf("%d pools after the retry, want 1", len(e.api.Pools()))
	}
	if got.Labels[corev1.LabelInstanceTypeStable] != "vc2-2c-4gb" {
		t.Errorf("retry reported instance type %q, want the one launched first", got.Labels[corev1.LabelInstanceTypeStable])
	}
}

func TestDeleteGetAndList(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	e.api.DeleteDelay = 1
	claim := e.claim("1", "1Gi")
	created, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	e.record(claim, created)

	got, err := e.cp.Get(e.ctx, created.Status.ProviderID)
	if err != nil || got.Status.ProviderID != created.Status.ProviderID || got.Labels[corev1.LabelInstanceTypeStable] != "vc2-2c-4gb" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	listed, err := e.cp.List(e.ctx)
	if err != nil || len(listed) != 1 || listed[0].Status.ProviderID != created.Status.ProviderID {
		t.Fatalf("List = %+v, %v", listed, err)
	}
	for _, id := range []string{"vultr://unknown", "garbage", ""} {
		if _, err := e.cp.Get(e.ctx, id); !corecloudprovider.IsNodeClaimNotFoundError(err) {
			t.Errorf("Get(%q) = %v, want NodeClaimNotFoundError", id, err)
		}
	}

	if err := e.cp.Delete(e.ctx, claim); err != nil {
		t.Fatalf("first Delete = %v, want nil while the pool is going", err)
	}
	if got, err := e.cp.Get(e.ctx, created.Status.ProviderID); err != nil || got.DeletionTimestamp == nil {
		t.Errorf("Get while deleting = %+v, %v; want a deletion timestamp", got, err)
	}
	if err := e.cp.Delete(e.ctx, claim); err != nil {
		t.Fatalf("second Delete = %v, want nil while the pool is going", err)
	}
	e.api.Tick()
	if err := e.cp.Delete(e.ctx, claim); !corecloudprovider.IsNodeClaimNotFoundError(err) {
		t.Fatalf("Delete after the pool is gone = %v, want NodeClaimNotFoundError", err)
	}
	if err := e.cp.Delete(e.ctx, e.claim("1", "1Gi")); !corecloudprovider.IsNodeClaimNotFoundError(err) {
		t.Errorf("Delete of a never-launched NodeClaim = %v, want NodeClaimNotFoundError", err)
	}
}

// A NodeClass may change between a launch whose answer was lost and the retry.
// What is said of the node is what its pool is, not what the NodeClass is now.
func TestRetrySaysWhetherTheNodeThatExistsIsPrivate(t *testing.T) {
	for _, launchedPrivate := range []bool{false, true} {
		e := newEnv(t.Fatalf, defaultPlans)
		setVPCOnly := func(v bool) {
			e.nodeClass.Spec.VPCOnly = &v
			if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
				t.Fatal(err)
			}
		}
		setVPCOnly(launchedPrivate)
		claim := e.claim("1", "1Gi")
		e.api.FailNext(fake.OpCreateNodePool, fake.After, errors.New("response lost"))
		if _, err := e.cp.Create(e.ctx, claim); err == nil {
			t.Fatal("expected the lost response to surface as an error")
		}
		setVPCOnly(!launchedPrivate)
		got, err := e.cp.Create(e.ctx, claim)
		if err != nil {
			t.Fatal(err)
		}
		pools := e.api.Pools()
		if len(pools) != 1 || pools[0].VPCOnly != launchedPrivate {
			t.Fatalf("pools after the retry: %+v, want the one launched first", pools)
		}
		if label, want := got.Labels[v1alpha1.VKEPrivateOnlyLabelKey], strconv.FormatBool(launchedPrivate); label != want {
			t.Errorf("private-only is %q, want %q", label, want)
		}
	}
}

// Get and List say of a node what Create said of it, also for a VPC-only pool.
func TestGetAndListKnowAPrivateNode(t *testing.T) {
	for _, vpcOnly := range []bool{false, true} {
		e := newEnv(t.Fatalf, defaultPlans)
		e.nodeClass.Spec.VPCOnly = &vpcOnly
		if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
			t.Fatal(err)
		}
		claim := e.claim("1", "1Gi")
		created, err := e.cp.Create(e.ctx, claim)
		if err != nil {
			t.Fatal(err)
		}
		e.record(claim, created)
		got, err := e.cp.Get(e.ctx, created.Status.ProviderID)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := e.cp.List(e.ctx)
		if err != nil || len(listed) != 1 {
			t.Fatalf("List = %+v, %v", listed, err)
		}
		want := strconv.FormatBool(vpcOnly)
		for from, nodeClaim := range map[string]*karpv1.NodeClaim{"Create": created, "Get": got, "List": listed[0]} {
			if label := nodeClaim.Labels[v1alpha1.VKEPrivateOnlyLabelKey]; label != want {
				t.Errorf("vpcOnly %v: %s says private-only is %q, want %q", vpcOnly, from, label, want)
			}
		}
	}
}

// replaceOr is the status for a drift reason, or for none.
func replaceOr(reason corecloudprovider.DriftReason) corecloudprovider.DriftStatus {
	if reason == "" {
		return corecloudprovider.NotDrifted
	}
	return corecloudprovider.DriftStatus{Action: corecloudprovider.ReplaceNode, Reason: reason}
}

func TestDrift(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	claim := e.claim("1", "1Gi")
	created, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	e.record(claim, created)

	expect := func(want corecloudprovider.DriftReason, why string) {
		t.Helper()
		got, err := e.cp.GetDriftStatus(e.ctx, claim)
		if err != nil || got != replaceOr(want) {
			t.Fatalf("%s: GetDriftStatus = %+v, %v; want %+v", why, got, err, replaceOr(want))
		}
	}
	expect("", "fresh NodeClaim")

	pods := int32(50)
	e.nodeClass.Spec.Kubelet = &v1alpha1.KubeletConfiguration{MaxPods: &pods}
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		t.Fatal(err)
	}
	expect("", "kubelet estimates changed")

	poolID := e.api.Pools()[0].ID
	e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.NodeQuantity = 3 })
	expect("", "pool grown")
	e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.NodeQuantity, p.AutoScaler = 1, true })
	expect(cloudprovider.NodePoolAlteredDrift, "autoscaler turned on by hand")
	e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.AutoScaler = false })
	expect("", "pool restored")

	origPlan := e.api.Pools()[0].Plan
	e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.Plan = "vc2-99c-99gb" })
	expect(cloudprovider.NodePoolAlteredDrift, "pool plan changed by hand")
	e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.Plan = origPlan })
	expect("", "pool plan restored")

	tag := "new"
	e.nodeClass.Spec.Tag = &tag
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		t.Fatal(err)
	}
	expect(cloudprovider.NodeClassDrift, "tag changed")
}

func TestCreateRetryPreservesOriginalNodeClassHash(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	before := "before"
	e.nodeClass.Spec.Tag = &before
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		t.Fatal(err)
	}
	oldHash := e.nodeClass.Hash()

	claim := e.claim("100m", "128Mi")
	e.api.FailNext(fake.OpCreateNodePool, fake.After, errors.New("response lost"))
	if _, err := e.cp.Create(e.ctx, claim); err == nil {
		t.Fatal("expected first Create to fail")
	}

	after := "after"
	e.nodeClass.Spec.Tag = &after
	if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
		t.Fatal(err)
	}

	got, err := e.cp.Create(e.ctx, claim)
	if err != nil {
		t.Fatalf("retry Create: %v", err)
	}
	if got.Annotations[v1alpha1.AnnotationNodeClassHash] != oldHash {
		t.Fatalf("NodeClassHash = %q, want original %q", got.Annotations[v1alpha1.AnnotationNodeClassHash], oldHash)
	}
	e.record(claim, got)
	status, err := e.cp.GetDriftStatus(e.ctx, claim)
	if err != nil || status != replaceOr(cloudprovider.NodeClassDrift) {
		t.Fatalf("GetDriftStatus = %+v, %v; want %q", status, err, cloudprovider.NodeClassDrift)
	}
}

// Property: GetDriftStatus reports NodePoolAlteredDrift iff a pool's plan differs
// from the NodeClaim's instance-type label (given matching hash and shape).
func TestDriftOnAlteredPlanProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		e := newEnv(t.Fatalf, defaultPlans)
		claim := e.claim("100m", "128Mi")
		created, err := e.cp.Create(e.ctx, claim)
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		e.record(claim, created)
		origPlan := created.Labels[corev1.LabelInstanceTypeStable]
		actualPlan := rapid.SampledFrom([]string{origPlan, "vc2-4c-8gb", "vhp-2c-4gb-amd", "other-plan"}).Draw(t, "actualPlan")

		poolID := e.api.Pools()[0].ID
		e.api.UpdatePool(poolID, func(p *vultr.NodePool) { p.Plan = actualPlan })

		got, err := e.cp.GetDriftStatus(e.ctx, claim)
		if err != nil {
			t.Fatalf("GetDriftStatus: %v", err)
		}
		var want corecloudprovider.DriftReason
		if actualPlan != origPlan {
			want = cloudprovider.NodePoolAlteredDrift
		}
		if err := got.Validate(); err != nil || got != replaceOr(want) {
			t.Fatalf("origPlan=%q actualPlan=%q: GetDriftStatus=%+v (valid: %v), want %+v", origPlan, actualPlan, got, err, replaceOr(want))
		}
	})
}

func TestGetInstanceTypesWithoutNodeClass(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	np := e.nodePool()
	np.Spec.Template.Spec.NodeClassRef.Name = "nope"
	types, err := e.cp.GetInstanceTypes(e.ctx, np)
	if err != nil || len(types) != 0 {
		t.Errorf("GetInstanceTypes = %d types, %v; want none and no error", len(types), err)
	}
	types, err = e.cp.GetInstanceTypes(e.ctx, e.nodePool())
	if err != nil || len(types) != len(defaultPlans) {
		t.Errorf("GetInstanceTypes = %d types, %v; want %d", len(types), err, len(defaultPlans))
	}
}

func TestStaticAnswers(t *testing.T) {
	e := newEnv(t.Fatalf, defaultPlans)
	if err := e.cp.Reboot(e.ctx, &karpv1.NodeClaim{}, "op", karpv1.DisruptionReasonDrifted); !corecloudprovider.IsNodeRebootNotImplementedError(err) {
		t.Errorf("Reboot = %v, want NodeRebootNotImplementedError", err)
	}
	classes := e.cp.GetSupportedNodeClasses()
	if len(classes) != 1 {
		t.Fatalf("GetSupportedNodeClasses returned %d classes, want 1", len(classes))
	}
	if _, ok := classes[0].(*v1alpha1.VultrNodeClass); !ok {
		t.Errorf("default node class is %T, want *VultrNodeClass", classes[0])
	}
	if e.cp.Name() != "vultr" {
		t.Errorf("Name = %q", e.cp.Name())
	}
}

// Property: for any catalogue, stock and request, Create launches a plan
// that is in stock, fits the request, and is no dearer than any other such
// plan; when no plan qualifies it launches nothing and reports insufficient
// capacity.
func TestCreateChoosesACheapestFittingPlan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		opts := instancetype.Options{Region: region}.WithDefaults()
		plans := rapid.SliceOfN(fake.GenPlan().Filter(func(p vultr.Plan) bool { return instancetype.Eligible(p, opts) }), 0, 8).Draw(t, "plans")
		e := newEnv(t.Fatalf, plans)
		if rapid.Bool().Draw(t, "stock known") {
			ids := []string{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9"}
			e.api.SetAvailable(region, rapid.SliceOfDistinct(rapid.SampledFrom(ids), rapid.ID[string]).Draw(t, "stock"))
			if err := e.types.RefreshAvailability(e.ctx); err != nil {
				t.Fatalf("refreshing availability: %v", err)
			}
		}
		claim := e.claim(
			fmt.Sprintf("%dm", rapid.IntRange(0, 100_000).Draw(t, "cpu millis")),
			fmt.Sprintf("%dMi", rapid.IntRange(0, 600_000).Draw(t, "memory MiB")),
		)

		// The oracle: every plan that is in stock and fits, with its price.
		catalogue, err := e.types.List(nil)
		if err != nil {
			t.Fatalf("listing: %v", err)
		}
		qualifying := map[string]float64{}
		for _, it := range catalogue {
			if it.Offerings[0].Available && resources.Fits(claim.Spec.Resources.Requests, it.Allocatable()) {
				qualifying[it.Name] = it.Offerings[0].Price
			}
		}

		got, err := e.cp.Create(e.ctx, claim)
		if len(qualifying) == 0 {
			if !corecloudprovider.IsInsufficientCapacityError(err) {
				t.Fatalf("no plan qualifies but Create returned %v, %v", got, err)
			}
			if len(e.api.Pools()) != 0 {
				t.Fatalf("a pool was created although no plan qualifies")
			}
			return
		}
		if err != nil {
			t.Fatalf("Create: %v (qualifying plans: %v)", err, qualifying)
		}
		chosen := got.Labels[corev1.LabelInstanceTypeStable]
		price, ok := qualifying[chosen]
		if !ok {
			t.Fatalf("Create launched %s, which is out of stock or too small (qualifying: %v)", chosen, qualifying)
		}
		for name, other := range qualifying {
			if other < price {
				t.Fatalf("Create launched %s at %v although %s costs %v", chosen, price, name, other)
			}
		}
		if pools := e.api.Pools(); len(pools) != 1 || pools[0].Plan != chosen {
			t.Fatalf("pools = %+v, want one pool of %s", pools, chosen)
		}
	})
}

// Property: a VPC-only NodeClass offers the same instance types as any
// other, differing in one thing only: the private-only label, which VKE sets
// to "true" on a VPC-only node and to "false" on others (seen 2026-12-31). The
// shared catalogue is not changed by it.
func TestVPCOnlyChangesOnlyThePrivateOnlyLabel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		plans := rapid.SliceOfN(fake.GenPlan(), 1, 10).Draw(t, "plans")
		e := newEnv(t.Fatalf, plans)
		public, err := e.cp.GetInstanceTypes(e.ctx, e.nodePool())
		if err != nil {
			t.Fatal(err)
		}
		vpcOnly := true
		e.nodeClass.Spec.VPCOnly = &vpcOnly
		if err := e.kube.Update(e.ctx, e.nodeClass); err != nil {
			t.Fatal(err)
		}
		private, err := e.cp.GetInstanceTypes(e.ctx, e.nodePool())
		if err != nil {
			t.Fatal(err)
		}
		if len(private) != len(public) {
			t.Fatalf("%d instance types when VPC-only, %d otherwise", len(private), len(public))
		}
		for i := range public {
			a, b := public[i], private[i]
			if a.Name != b.Name || len(a.Requirements) != len(b.Requirements) {
				t.Fatalf("instance type %d differs: %s with %d requirements, %s with %d", i, a.Name, len(a.Requirements), b.Name, len(b.Requirements))
			}
			for key, req := range a.Requirements {
				other := b.Requirements.Get(key)
				if key == v1alpha1.VKEPrivateOnlyLabelKey {
					if req.Len() != 1 || !req.Has("false") {
						t.Fatalf("%s: private-only = %s when not VPC-only, want exactly \"false\"", a.Name, req)
					}
					if other.Len() != 1 || !other.Has("true") {
						t.Fatalf("%s: private-only = %s when VPC-only, want exactly \"true\"", a.Name, other)
					}
					continue
				}
				if req.String() != other.String() {
					t.Fatalf("%s: requirement %s differs: %s and %s", a.Name, key, req, other)
				}
			}
		}
	})
}
