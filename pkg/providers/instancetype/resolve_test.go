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

package instancetype_test

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"pgregory.net/rapid"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

func genOptions() *rapid.Generator[instancetype.Options] {
	return rapid.Custom(func(t *rapid.T) instancetype.Options {
		var overhead *float64
		if rapid.Bool().Draw(t, "set vm overhead") {
			v := rapid.SampledFrom([]float64{0, 0.01, 0.075, 0.2, 0.5}).Draw(t, "vm overhead")
			overhead = &v
		}
		return instancetype.Options{
			Region:                  rapid.SampledFrom(fake.Regions).Draw(t, "region"),
			VMMemoryOverheadPercent: overhead,
		}.WithDefaults()
	})
}

func genQuantity() *rapid.Generator[resource.Quantity] {
	return rapid.Custom(func(t *rapid.T) resource.Quantity {
		// Includes negative and absurdly large values on purpose.
		return *resource.NewMilliQuantity(rapid.Int64Range(-1_000_000, 1<<50).Draw(t, "milli"), resource.DecimalSI)
	})
}

func genResourceList() *rapid.Generator[corev1.ResourceList] {
	names := []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage, "example.com/widget"}
	return rapid.Custom(func(t *rapid.T) corev1.ResourceList {
		out := corev1.ResourceList{}
		for _, name := range rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID[corev1.ResourceName]).Draw(t, "names") {
			out[name] = genQuantity().Draw(t, string(name))
		}
		return out
	})
}

// genKubelet generates nil, sensible and nonsensical kubelet configurations.
func genKubelet() *rapid.Generator[*v1alpha1.KubeletConfiguration] {
	return rapid.Custom(func(t *rapid.T) *v1alpha1.KubeletConfiguration {
		if rapid.Bool().Draw(t, "nil kubelet") {
			return nil
		}
		k := &v1alpha1.KubeletConfiguration{
			KubeReserved:   genResourceList().Draw(t, "kubeReserved"),
			SystemReserved: genResourceList().Draw(t, "systemReserved"),
			EvictionHard:   map[string]string{},
		}
		if rapid.Bool().Draw(t, "set maxPods") {
			k.MaxPods = new(int32)
			*k.MaxPods = rapid.Int32Range(1, 1000).Draw(t, "maxPods")
		}
		thresholds := []string{"", "100Mi", "5%", "150%", "-3%", "banana", "1Ti", "0"}
		for _, signal := range []string{"memory.available", "nodefs.available"} {
			if v := rapid.SampledFrom(thresholds).Draw(t, signal); v != "" {
				k.EvictionHard[signal] = v
			}
		}
		return k
	})
}

func genEligiblePlan(o instancetype.Options) *rapid.Generator[vultr.Plan] {
	return fake.GenPlan().Filter(func(p vultr.Plan) bool { return instancetype.Eligible(p, o) })
}

// Property: for every eligible plan and any kubelet configuration, however
// odd, allocatable stays between zero and capacity for every resource, and
// overhead only names resources the node has.
func TestAllocatableWithinCapacity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := genEligiblePlan(o).Draw(t, "plan")
		it := instancetype.NewInstanceType(p, true, genKubelet().Draw(t, "kubelet"), o)

		allocatable := it.Allocatable()
		for name, capacity := range it.Capacity {
			if capacity.Sign() < 0 {
				t.Fatalf("%s capacity %s is negative", name, capacity.String())
			}
			got := allocatable[name]
			if got.Sign() < 0 {
				t.Fatalf("%s allocatable %s is negative (capacity %s)", name, got.String(), capacity.String())
			}
			if got.Cmp(capacity) > 0 {
				t.Fatalf("%s allocatable %s exceeds capacity %s", name, got.String(), capacity.String())
			}
		}
		for name := range it.Overhead.Total() {
			if _, ok := it.Capacity[name]; !ok {
				t.Fatalf("overhead names %s, which the node does not have", name)
			}
		}
		for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourcePods, corev1.ResourceEphemeralStorage} {
			if q := it.Capacity[name]; q.Sign() <= 0 {
				t.Fatalf("%s capacity must be positive, got %s", name, q.String())
			}
		}
	})
}

// Property: with default kubelet settings a usable amount of CPU and memory
// is left for pods on every eligible plan.
func TestDefaultsLeaveRoomForPods(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := genEligiblePlan(o).Draw(t, "plan")
		it := instancetype.NewInstanceType(p, true, nil, o)
		allocatable := it.Allocatable()
		if cpu := allocatable.Cpu().MilliValue(); cpu < int64(p.VCPUCount)*1000-200 {
			t.Fatalf("only %dm CPU allocatable on %d vCPUs", cpu, p.VCPUCount)
		}
		capacity := it.Capacity.Memory().Value()
		if mem := allocatable.Memory().Value(); mem < capacity/2 {
			t.Fatalf("only %d of %d bytes of memory allocatable", mem, capacity)
		}
	})
}

// Property: every instance type has exactly one offering, on-demand, zoned
// to the region, priced at the region's price, and compatible with the
// instance type's own requirements.
func TestOfferingShape(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := genEligiblePlan(o).Draw(t, "plan")
		available := rapid.Bool().Draw(t, "available")
		it := instancetype.NewInstanceType(p, available, nil, o)

		if it.Name != p.ID {
			t.Fatalf("name %q, want %q", it.Name, p.ID)
		}
		if len(it.Offerings) != 1 {
			t.Fatalf("%d offerings, want 1", len(it.Offerings))
		}
		off := it.Offerings[0]
		if !off.Requirements.Has(corev1.LabelTopologyZone) || !off.Requirements.Has(karpv1.CapacityTypeLabelKey) {
			t.Fatalf("offering lacks zone or capacity type: %s", off.Requirements)
		}
		if off.Zone() != o.Region || off.CapacityType() != karpv1.CapacityTypeOnDemand {
			t.Fatalf("offering is %s/%s, want %s/on-demand", off.Zone(), off.CapacityType(), o.Region)
		}
		if off.Available != available {
			t.Fatalf("offering available = %v, want %v", off.Available, available)
		}
		if !off.Compatible || off.Launchable() != available {
			t.Fatalf("offering compatible = %v, launchable = %v; want compatible, and launchable = %v", off.Compatible, off.Launchable(), available)
		}
		if off.Price != p.HourlyCostIn(o.Region) || off.Price <= 0 {
			t.Fatalf("offering price %v, want the positive regional price %v", off.Price, p.HourlyCostIn(o.Region))
		}
		if err := it.Requirements.Compatible(off.Requirements); err != nil {
			t.Fatalf("offering incompatible with its instance type: %v", err)
		}
		for key, want := range map[string]string{
			corev1.LabelInstanceTypeStable:  p.ID,
			corev1.LabelTopologyZone:        o.Region,
			corev1.LabelTopologyRegion:      o.Region,
			corev1.LabelArchStable:          "amd64",
			corev1.LabelOSStable:            "linux",
			karpv1.CapacityTypeLabelKey:     "on-demand",
			v1alpha1.InstanceFamilyLabelKey: p.Type,
			v1alpha1.InstanceCPULabelKey:    fmt.Sprint(p.VCPUCount),
			v1alpha1.InstanceMemoryLabelKey: fmt.Sprint(p.RAM),
			v1alpha1.KubeProxyReadyLabelKey: "true",
			v1alpha1.VultrBareMetalLabelKey: "false",
			v1alpha1.VKEPrivateOnlyLabelKey: "false",
		} {
			req := it.Requirements.Get(key)
			if req.Len() != 1 || !req.Has(want) {
				t.Fatalf("requirement %s = %s, want exactly %q", key, req, want)
			}
		}
		// The GPU label is "false" exactly on the plans without a GPU, and
		// declared absent on the others, whose value was never observed.
		gpu := it.Requirements.Get(v1alpha1.VKEGPULabelKey)
		if instancetype.HasGPU(p) {
			if gpu.Operator() != corev1.NodeSelectorOpDoesNotExist {
				t.Fatalf("gpu requirement on a GPU plan = %s, want it declared absent", gpu)
			}
		} else if gpu.Len() != 1 || !gpu.Has("false") {
			t.Fatalf("gpu requirement on a plan without a GPU = %s, want exactly \"false\"", gpu)
		}
		if !it.Requirements.Has(v1alpha1.InstanceCPUVendorLabelKey) {
			t.Fatal("cpu vendor requirement must always be defined")
		}
	})
}

// Property: Eligible is exactly the documented rule.
func TestEligibleRule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := fake.GenPlan().Draw(t, "plan")
		want := p.ID != "" && p.VCPUCount >= 1 && p.RAM >= 2048 && p.Disk > 0 && p.DeployOnDemand &&
			p.StorageType == "local_storage" && o.AllowedPlanTypes.Has(p.Type) && p.HourlyCostIn(o.Region) > 0
		if got := instancetype.Eligible(p, o); got != want {
			t.Fatalf("Eligible(%+v) = %v, want %v", p, got, want)
		}
	})
}

func TestDefaultPlanTypesExcludeUnverifiedFamilies(t *testing.T) {
	allowed := instancetype.DefaultAllowedPlanTypes()
	for _, family := range []string{"vcg", "vx1", "vdm", "vbm"} {
		if allowed.Has(family) {
			t.Errorf("%s must not be offered by default", family)
		}
	}
}

// Property: with default settings every plan holds back exactly what VKE's
// kubelet does: 200m CPU and 200Mi memory, and nothing else.
func TestDefaultReservationsAreFlat(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := genEligiblePlan(o).Draw(t, "plan")
		it := instancetype.NewInstanceType(p, true, nil, o)
		allocatable := it.Allocatable()
		if got, want := allocatable.Cpu().MilliValue(), int64(p.VCPUCount)*1000-200; got != want {
			t.Fatalf("allocatable cpu = %dm, want %dm", got, want)
		}
		if got, want := allocatable.Memory().Value(), it.Capacity.Memory().Value()-200<<20; got != want {
			t.Fatalf("allocatable memory = %d, want %d", got, want)
		}
		for _, name := range []corev1.ResourceName{corev1.ResourceEphemeralStorage, corev1.ResourcePods} {
			if a, c := allocatable[name], it.Capacity[name]; a.Cmp(c) != 0 {
				t.Fatalf("allocatable %s = %s, want capacity %s", name, a.String(), c.String())
			}
		}
	})
}

// The estimates must never promise more than real nodes offer: a pod that
// Karpenter believes fits would stay pending and trigger another node. The
// figures are what nodes reported on VKE v1.36.6 in ewr on 2026-11-30.
func TestEstimatesDoNotExceedMeasuredNodes(t *testing.T) {
	o := instancetype.Options{Region: "ewr"}.WithDefaults()
	for _, m := range []struct {
		plan                   vultr.Plan
		cpuMillis, memKi, stKi int64
	}{
		{vultr.Plan{ID: "vc2-1c-2gb", VCPUCount: 1, RAM: 2048, Disk: 55}, 800, 1804244, 53486060},
		{vultr.Plan{ID: "vhf-1c-2gb", VCPUCount: 1, RAM: 2048, Disk: 64}, 800, 1804244, 62336588},
		{vultr.Plan{ID: "vc2-2c-4gb", VCPUCount: 2, RAM: 4096, Disk: 80}, 1800, 3798852, 78067612},
		{vultr.Plan{ID: "vhp-2c-4gb-amd", VCPUCount: 2, RAM: 4096, Disk: 100}, 1800, 3798860, 97732204},
	} {
		allocatable := instancetype.NewInstanceType(m.plan, true, nil, o).Allocatable()
		if got := allocatable.Cpu().MilliValue(); got != m.cpuMillis {
			t.Errorf("%s: cpu %dm, measured %dm", m.plan.ID, got, m.cpuMillis)
		}
		mem, measured := allocatable.Memory().Value(), m.memKi<<10
		if mem > measured || mem < measured*95/100 {
			t.Errorf("%s: memory %d, want within 5%% below the measured %d", m.plan.ID, mem, measured)
		}
		st, measuredSt := allocatable.StorageEphemeral().Value(), m.stKi<<10
		if st > measuredSt || st < measuredSt*95/100 {
			t.Errorf("%s: storage %d, want within 5%% below the measured %d", m.plan.ID, st, measuredSt)
		}
	}
}

// Property: a plan with more memory never has less allocatable memory.
// Consolidation relies on bigger plans actually fitting more.
func TestAllocatableMemoryMonotone(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		small := vultr.Plan{ID: "a", VCPUCount: 2, Disk: 50, RAM: rapid.IntRange(2048, 1<<20).Draw(t, "small ram")}
		big := small
		big.RAM = rapid.IntRange(small.RAM, 1<<20).Draw(t, "big ram")
		allocA := instancetype.NewInstanceType(small, true, nil, o).Allocatable()
		allocB := instancetype.NewInstanceType(big, true, nil, o).Allocatable()
		ma, mb := allocA.Memory().Value(), allocB.Memory().Value()
		if ma > mb {
			t.Fatalf("%d MiB allocates %d bytes but %d MiB allocates only %d", small.RAM, ma, big.RAM, mb)
		}
	})
}

// Property: whatever is added to the default system-reserved comes off what
// Karpenter expects a node to have for pods, exactly, until nothing is left.
// The documentation relies on this to leave room for VKE's own pods.
func TestReservingMoreLeavesThatMuchLess(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		o := genOptions().Draw(t, "options")
		p := genEligiblePlan(o).Draw(t, "plan")
		extraCPU := rapid.Int64Range(0, 4000).Draw(t, "extra CPU, in thousandths")
		extraMemory := rapid.Int64Range(0, 8<<30).Draw(t, "extra memory, in bytes")

		usual := instancetype.NewInstanceType(p, true, nil, o)
		reserved := usual.Overhead.SystemReserved
		roomier := instancetype.NewInstanceType(p, true, &v1alpha1.KubeletConfiguration{SystemReserved: corev1.ResourceList{
			corev1.ResourceCPU:    *resource.NewMilliQuantity(reserved.Cpu().MilliValue()+extraCPU, resource.DecimalSI),
			corev1.ResourceMemory: *resource.NewQuantity(reserved.Memory().Value()+extraMemory, resource.BinarySI),
		}}, o)

		before, after := usual.Allocatable(), roomier.Allocatable()
		if got, want := after.Cpu().MilliValue(), max(0, before.Cpu().MilliValue()-extraCPU); got != want {
			t.Fatalf("%dm CPU left with %dm more reserved, want %dm", got, extraCPU, want)
		}
		if got, want := after.Memory().Value(), max(0, before.Memory().Value()-extraMemory); got != want {
			t.Fatalf("%d bytes left with %d more reserved, want %d", got, extraMemory, want)
		}
	})
}

func TestExplicitKubeletSettingsWin(t *testing.T) {
	o := instancetype.Options{Region: "ewr"}.WithDefaults()
	p := vultr.Plan{ID: "vc2-2c-4gb", VCPUCount: 2, RAM: 4096, Disk: 80, Type: "vc2", HourlyCost: 0.03}
	maxPods := int32(30)
	it := instancetype.NewInstanceType(p, true, &v1alpha1.KubeletConfiguration{
		MaxPods:        &maxPods,
		KubeReserved:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m")},
		SystemReserved: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("300Mi")},
		EvictionHard:   map[string]string{"memory.available": "200Mi"},
	}, o)
	if got := it.Capacity.Pods().Value(); got != 30 {
		t.Errorf("pods = %d, want 30", got)
	}
	if got := it.Overhead.KubeReserved.Cpu().MilliValue(); got != 200 {
		t.Errorf("kube-reserved cpu = %dm, want 200m", got)
	}
	if got := it.Overhead.SystemReserved.Memory().Value(); got != 300<<20 {
		t.Errorf("system-reserved memory = %d, want 300Mi", got)
	}
	if got := it.Overhead.EvictionThreshold.Memory().Value(); got != 200<<20 {
		t.Errorf("eviction memory = %d, want 200Mi", got)
	}
}

func TestZeroVMMemoryOverheadIsPreserved(t *testing.T) {
	zero := 0.0
	o := instancetype.Options{Region: "ewr", VMMemoryOverheadPercent: &zero}.WithDefaults()
	p := vultr.Plan{ID: "vc2-2c-4gb", VCPUCount: 2, RAM: 4096, Disk: 80, Type: "vc2", HourlyCost: 0.03}
	cap := instancetype.Capacity(p, nil, o)
	want := int64(4096) << 20
	if got := cap.Memory().Value(); got != want {
		t.Errorf("memory capacity = %d, want full plan RAM %d", got, want)
	}
}
