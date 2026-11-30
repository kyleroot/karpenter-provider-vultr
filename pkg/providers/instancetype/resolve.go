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

// Package instancetype turns Vultr plans into the instance types Karpenter
// schedules against.
package instancetype

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/sets"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/scheduling"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/vultr"
)

const (
	mebibyte = int64(1) << 20
	gibibyte = int64(1) << 30

	// MinVCPU and MinRAMMiB are the smallest plan VKE accepts as a worker.
	MinVCPU   = 1
	MinRAMMiB = 2048

	// DefaultMaxPods is the kubelet's default pod limit.
	DefaultMaxPods = 110
	// DefaultVMMemoryOverheadPercent is the share of a plan's advertised
	// memory assumed to be unavailable to the operating system. It is an
	// estimate until measured on real VKE nodes.
	DefaultVMMemoryOverheadPercent = 0.075

	defaultMemoryEvictionBytes  = 100 * mebibyte
	defaultStorageEvictionRatio = 0.10

	localStorage = "local_storage"

	// ResourceNvidiaGPU is the extended resource name for NVIDIA GPUs.
	ResourceNvidiaGPU corev1.ResourceName = "nvidia.com/gpu"
)

// DefaultAllowedPlanTypes are the plan families offered as VKE workers by
// default. GPU plans ("vcg") are opt-in; "vx1" and "vdm" stay out until they
// have been checked on VKE.
func DefaultAllowedPlanTypes() sets.Set[string] {
	return sets.New("vc2", "vhf", "vhp", "voc")
}

// Options configures how plans become instance types.
type Options struct {
	// Region is the id of the VKE cluster's region, for example "ewr".
	Region string
	// AllowedPlanTypes are the plan families to offer.
	AllowedPlanTypes sets.Set[string]
	// VMMemoryOverheadPercent is the share of advertised memory, between 0
	// and 1, to subtract when estimating a node's memory capacity.
	VMMemoryOverheadPercent float64
}

// WithDefaults fills the unset fields of o.
func (o Options) WithDefaults() Options {
	if o.AllowedPlanTypes == nil {
		o.AllowedPlanTypes = DefaultAllowedPlanTypes()
	}
	if o.VMMemoryOverheadPercent <= 0 || o.VMMemoryOverheadPercent >= 1 {
		o.VMMemoryOverheadPercent = DefaultVMMemoryOverheadPercent
	}
	return o
}

// Eligible reports whether a plan could ever be a VKE worker under these
// options. It ignores where the plan is offered and whether it is currently
// in stock: that is availability, reported on the offering.
func Eligible(p vultr.Plan, o Options) bool {
	return p.ID != "" &&
		p.VCPUCount >= MinVCPU &&
		p.RAM >= MinRAMMiB &&
		p.Disk > 0 &&
		p.DeployOnDemand &&
		p.StorageType == localStorage &&
		o.AllowedPlanTypes.Has(p.Type) &&
		// Karpenter compares prices; a free or unpriced plan would always win.
		p.HourlyCostIn(o.Region) > 0 && !math.IsInf(p.HourlyCostIn(o.Region), 0)
}

// NewInstanceType builds the Karpenter instance type for a plan in the
// options' region. available says whether the plan can be launched there now.
func NewInstanceType(p vultr.Plan, available bool, kubelet *v1alpha1.KubeletConfiguration, o Options) *cloudprovider.InstanceType {
	capacity := Capacity(p, kubelet, o)
	return &cloudprovider.InstanceType{
		Name:         p.ID,
		Requirements: requirements(p, o.Region),
		Offerings: cloudprovider.Offerings{{
			// Vultr has no zones, so the region doubles as the zone.
			Requirements: scheduling.NewRequirements(
				scheduling.NewRequirement(corev1.LabelTopologyZone, corev1.NodeSelectorOpIn, o.Region),
				scheduling.NewRequirement(karpv1.CapacityTypeLabelKey, corev1.NodeSelectorOpIn, karpv1.CapacityTypeOnDemand),
			),
			Price:     p.HourlyCostIn(o.Region),
			Available: available,
		}},
		Capacity: capacity,
		Overhead: Overhead(capacity, kubelet),
	}
}

func requirements(p vultr.Plan, region string) scheduling.Requirements {
	reqs := scheduling.NewRequirements(
		scheduling.NewRequirement(corev1.LabelInstanceTypeStable, corev1.NodeSelectorOpIn, p.ID),
		scheduling.NewRequirement(corev1.LabelArchStable, corev1.NodeSelectorOpIn, karpv1.ArchitectureAmd64),
		scheduling.NewRequirement(corev1.LabelOSStable, corev1.NodeSelectorOpIn, string(corev1.Linux)),
		scheduling.NewRequirement(corev1.LabelTopologyZone, corev1.NodeSelectorOpIn, region),
		scheduling.NewRequirement(corev1.LabelTopologyRegion, corev1.NodeSelectorOpIn, region),
		scheduling.NewRequirement(karpv1.CapacityTypeLabelKey, corev1.NodeSelectorOpIn, karpv1.CapacityTypeOnDemand),
		scheduling.NewRequirement(v1alpha1.InstanceFamilyLabelKey, corev1.NodeSelectorOpIn, p.Type),
		scheduling.NewRequirement(v1alpha1.InstanceCPULabelKey, corev1.NodeSelectorOpIn, strconv.Itoa(p.VCPUCount)),
		scheduling.NewRequirement(v1alpha1.InstanceMemoryLabelKey, corev1.NodeSelectorOpIn, strconv.Itoa(p.RAM)),
	)
	if vendor := strings.ToLower(strings.TrimSpace(p.CPUVendor)); vendor != "" {
		reqs.Add(scheduling.NewRequirement(v1alpha1.InstanceCPUVendorLabelKey, corev1.NodeSelectorOpIn, vendor))
	} else {
		reqs.Add(scheduling.NewRequirement(v1alpha1.InstanceCPUVendorLabelKey, corev1.NodeSelectorOpDoesNotExist))
	}
	return reqs
}

// Capacity estimates the resources a node of this plan reports.
func Capacity(p vultr.Plan, kubelet *v1alpha1.KubeletConfiguration, o Options) corev1.ResourceList {
	ramBytes := int64(p.RAM) * mebibyte
	vmOverhead := int64(math.Ceil(float64(ramBytes) * o.VMMemoryOverheadPercent))
	maxPods := int64(DefaultMaxPods)
	if kubelet != nil && kubelet.MaxPods != nil {
		maxPods = int64(*kubelet.MaxPods)
	}
	capacity := corev1.ResourceList{
		corev1.ResourceCPU:              *resource.NewQuantity(int64(p.VCPUCount), resource.DecimalSI),
		corev1.ResourceMemory:           *resource.NewQuantity(ramBytes-vmOverhead, resource.BinarySI),
		corev1.ResourceEphemeralStorage: *resource.NewScaledQuantity(int64(p.Disk), resource.Giga),
		corev1.ResourcePods:             *resource.NewQuantity(maxPods, resource.DecimalSI),
	}
	if p.GPUCount > 0 && strings.EqualFold(p.GPUBrand, "nvidia") {
		capacity[ResourceNvidiaGPU] = *resource.NewQuantity(int64(p.GPUCount), resource.DecimalSI)
	}
	return capacity
}

// Overhead estimates what the kubelet holds back from pods. Explicit values
// in the NodeClass win over the defaults. Each part is capped so that the
// total never exceeds capacity: Karpenter does not clamp allocatable at zero.
func Overhead(capacity corev1.ResourceList, kubelet *v1alpha1.KubeletConfiguration) *cloudprovider.InstanceTypeOverhead {
	cpuMillis := capacity.Cpu().MilliValue()
	memBytes := capacity.Memory().Value()

	kubeReserved := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewMilliQuantity(KubeReservedCPUMillis(cpuMillis), resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(KubeReservedMemoryBytes(memBytes), resource.BinarySI),
	}
	systemReserved := corev1.ResourceList{}
	eviction := corev1.ResourceList{
		corev1.ResourceMemory:           *resource.NewQuantity(defaultMemoryEvictionBytes, resource.BinarySI),
		corev1.ResourceEphemeralStorage: ratioOf(capacity[corev1.ResourceEphemeralStorage], defaultStorageEvictionRatio),
	}
	if kubelet != nil {
		for name, q := range kubelet.KubeReserved {
			kubeReserved[name] = q.DeepCopy()
		}
		for name, q := range kubelet.SystemReserved {
			systemReserved[name] = q.DeepCopy()
		}
		if q, ok := evictionQuantity(kubelet.EvictionHard["memory.available"], capacity[corev1.ResourceMemory]); ok {
			eviction[corev1.ResourceMemory] = q
		}
		if q, ok := evictionQuantity(kubelet.EvictionHard["nodefs.available"], capacity[corev1.ResourceEphemeralStorage]); ok {
			eviction[corev1.ResourceEphemeralStorage] = q
		}
	}

	remaining := capacity.DeepCopy()
	return &cloudprovider.InstanceTypeOverhead{
		KubeReserved:      takeFrom(remaining, kubeReserved),
		SystemReserved:    takeFrom(remaining, systemReserved),
		EvictionThreshold: takeFrom(remaining, eviction),
	}
}

// takeFrom returns want with every quantity capped to what is left in
// remaining (negative values count as zero), and deducts it from remaining.
// Resources the node does not have are dropped.
func takeFrom(remaining, want corev1.ResourceList) corev1.ResourceList {
	out := corev1.ResourceList{}
	for name, q := range want {
		left, ok := remaining[name]
		if !ok {
			continue
		}
		take := q.DeepCopy()
		if take.Sign() < 0 {
			take = resource.Quantity{}
		}
		if take.Cmp(left) > 0 {
			take = left.DeepCopy()
		}
		left.Sub(take)
		remaining[name] = left
		out[name] = take
	}
	return out
}

// KubeReservedCPUMillis is the default CPU reservation for a node with the
// given CPU capacity: 6% of the first core, 1% of the second, 0.5% of the
// next two and 0.25% of the rest. This is the tiered formula GKE publishes
// and other providers reuse; VKE's real values are not documented.
func KubeReservedCPUMillis(capacityMillis int64) int64 {
	tiers := []struct {
		upto  int64
		ratio float64
	}{{1000, 0.06}, {2000, 0.01}, {4000, 0.005}, {math.MaxInt64, 0.0025}}
	var reserved float64
	prev := int64(0)
	for _, t := range tiers {
		if capacityMillis <= prev {
			break
		}
		reserved += float64(min(capacityMillis, t.upto)-prev) * t.ratio
		prev = t.upto
	}
	return int64(math.Ceil(reserved))
}

// KubeReservedMemoryBytes is the default memory reservation for a node with
// the given memory capacity: 255Mi below 1Gi, otherwise 25% of the first
// 4Gi, 20% of the next 4Gi, 10% of the next 8Gi, 6% of the next 112Gi and 2%
// of the rest.
func KubeReservedMemoryBytes(capacityBytes int64) int64 {
	if capacityBytes < gibibyte {
		return min(255*mebibyte, max(capacityBytes, 0))
	}
	tiers := []struct {
		upto     int64
		per100of int64
	}{{4 * gibibyte, 25}, {8 * gibibyte, 20}, {16 * gibibyte, 10}, {128 * gibibyte, 6}, {math.MaxInt64, 2}}
	var reserved int64
	prev := int64(0)
	for _, t := range tiers {
		if capacityBytes <= prev {
			break
		}
		reserved += (min(capacityBytes, t.upto) - prev) / 100 * t.per100of
		prev = t.upto
	}
	return reserved
}

// evictionQuantity parses a kubelet eviction threshold, which is either a
// quantity ("100Mi") or a percentage of capacity ("10%").
func evictionQuantity(value string, capacity resource.Quantity) (resource.Quantity, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return resource.Quantity{}, false
	}
	if pct, ok := strings.CutSuffix(value, "%"); ok {
		f, err := strconv.ParseFloat(pct, 64)
		if err != nil || f < 0 || f > 100 {
			return resource.Quantity{}, false
		}
		return ratioOf(capacity, f/100), true
	}
	q, err := resource.ParseQuantity(value)
	if err != nil {
		return resource.Quantity{}, false
	}
	return q, true
}

func ratioOf(q resource.Quantity, ratio float64) resource.Quantity {
	return *resource.NewQuantity(int64(math.Ceil(float64(q.Value())*ratio)), q.Format)
}

// evictionSignals are the kubelet eviction signals the estimates understand.
var evictionSignals = map[string]bool{"memory.available": true, "nodefs.available": true}

// ValidateKubelet reports every setting in a kubelet configuration that the
// allocatable estimate cannot use: negative reservations, unknown eviction
// signals and thresholds that are neither a quantity nor a percentage.
func ValidateKubelet(kubelet *v1alpha1.KubeletConfiguration) error {
	if kubelet == nil {
		return nil
	}
	var errs []error
	for field, list := range map[string]corev1.ResourceList{"kubeReserved": kubelet.KubeReserved, "systemReserved": kubelet.SystemReserved} {
		names := make([]string, 0, len(list))
		for name := range list {
			names = append(names, string(name))
		}
		sort.Strings(names)
		for _, name := range names {
			if q := list[corev1.ResourceName(name)]; q.Sign() < 0 {
				errs = append(errs, fmt.Errorf("kubelet.%s[%s] is negative: %s", field, name, q.String()))
			}
		}
	}
	signals := make([]string, 0, len(kubelet.EvictionHard))
	for signal := range kubelet.EvictionHard {
		signals = append(signals, signal)
	}
	sort.Strings(signals)
	for _, signal := range signals {
		value := kubelet.EvictionHard[signal]
		if !evictionSignals[signal] {
			errs = append(errs, fmt.Errorf("kubelet.evictionHard[%s] is not supported; use memory.available or nodefs.available", signal))
			continue
		}
		if q, ok := evictionQuantity(value, resource.MustParse("1Gi")); !ok || q.Sign() < 0 {
			errs = append(errs, fmt.Errorf("kubelet.evictionHard[%s] = %q is neither a non-negative quantity nor a percentage from 0%% to 100%%", signal, value))
		}
	}
	return errors.Join(errs...)
}
