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

// Package cloudprovider implements Karpenter's CloudProvider interface for
// Vultr Kubernetes Engine.
package cloudprovider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/awslabs/operatorpkg/status"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/nodeoverlay"
	"sigs.k8s.io/karpenter/pkg/scheduling"
	"sigs.k8s.io/karpenter/pkg/utils/resources"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cache"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instancetype"
)

// Name is the provider name Karpenter reports in metrics and logs.
const Name = "vultr"

const (
	// NodeClassDrift is reported when a NodeClaim was launched from an
	// earlier version of its VultrNodeClass.
	NodeClassDrift cloudprovider.DriftReason = "NodeClassDrift"
	// NodePoolAlteredDrift is reported when the VKE node pool behind a
	// NodeClaim no longer has the shape the provider gave it.
	NodePoolAlteredDrift cloudprovider.DriftReason = "NodePoolAltered"
)

var _ cloudprovider.CloudProvider = (*CloudProvider)(nil)

// Karpenter must not take the unregistered taint for one that lasts: it would
// launch more nodes for pods that can run on the one that is starting. It
// ignores the taints in this list, and its own unregistered taint is there
// too, until it has initialized a node.
func init() {
	scheduling.KnownEphemeralTaints = append(scheduling.KnownEphemeralTaints, vke.UnregisteredTaint)
}

// CloudProvider is the Vultr implementation of Karpenter's CloudProvider.
type CloudProvider struct {
	kubeClient    client.Client
	instanceTypes *instancetype.Provider
	instances     instance.Provider
	unavailable   *cache.UnavailableOfferings
	// region is the VKE cluster's region; it doubles as the zone.
	region string
	// overlays is nil unless WithOverlays has set it.
	overlays *nodeoverlay.InstanceTypeStore
}

func New(kubeClient client.Client, instanceTypes *instancetype.Provider, instances instance.Provider,
	unavailable *cache.UnavailableOfferings, region string) *CloudProvider {
	return &CloudProvider{
		kubeClient:    kubeClient,
		instanceTypes: instanceTypes,
		instances:     instances,
		unavailable:   unavailable,
		region:        region,
	}
}

func (c *CloudProvider) Create(ctx context.Context, nodeClaim *karpv1.NodeClaim) (*karpv1.NodeClaim, error) {
	nodeClass, err := c.nodeClassFor(ctx, nodeClaim.Spec.NodeClassRef)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, cloudprovider.NewNodeClassNotReadyError(fmt.Errorf("resolving node class: %w", err))
		}
		return nil, fmt.Errorf("resolving node class: %w", err)
	}
	if !nodeClass.StatusConditions().Root().IsTrue() {
		return nil, cloudprovider.NewNodeClassNotReadyError(fmt.Errorf("node class %q is not ready", nodeClass.Name))
	}
	types, err := c.launchTypes(ctx, nodeClass, nodeClaim, c.unavailable.IsUnavailable)
	if err != nil {
		return nil, err
	}
	candidates := compatible(types, nodeClaim)
	if len(candidates) == 0 {
		// A node may be there all the same, or on its way to this NodeClaim,
		// though its plan is avoided since another did not come. The
		// instance provider knows, and asks for no more of that plan.
		if types, err = c.launchTypes(ctx, nodeClass, nodeClaim, c.refused); err != nil {
			return nil, err
		}
		candidates = compatible(types, nodeClaim)
	}
	if len(candidates) == 0 {
		return nil, cloudprovider.NewInsufficientCapacityError(c.noPlanLeft(types, nodeClaim))
	}

	req := instance.CreateRequest{
		NodeClaimName: nodeClaim.Name,
		NodeClaimUID:  string(nodeClaim.UID),
		NodePoolName:  nodeClaim.Labels[karpv1.NodePoolLabelKey],
		Tag:           deref(nodeClass.Spec.Tag),
		UserData:      deref(nodeClass.Spec.UserData),
		VPCOnly:       deref(nodeClass.Spec.VPCOnly),
		NodeClassHash: nodeClass.Hash(),
		Taints:        registrationTaints(nodeClaim),
	}
	chosen, reuse, err := c.choose(ctx, nodeClass, candidates, nodeClaim.Spec.Taints, req)
	if err != nil {
		return nil, cloudprovider.NewCreateError(err, "NodePoolCreationFailed", "looking for a VKE node pool to grow failed")
	}
	req.Plan, req.GrowOnly = chosen.it.Name, reuse
	inst, err := c.instances.Create(ctx, req)
	if errors.Is(err, instance.ErrNoPoolToGrow) {
		// The premium was for a pool that cannot grow after all.
		chosen = candidates[0]
		req.Plan, req.GrowOnly = chosen.it.Name, false
		inst, err = c.instances.Create(ctx, req)
	}
	switch {
	case errors.Is(err, instance.ErrInsufficientCapacity):
		if !slices.ContainsFunc(candidates, func(cand candidate) bool { return !c.unavailable.IsUnavailable(cand.it.Name) }) {
			none := c.noPlanLeft(types, nodeClaim)
			if c.refused(chosen.it.Name) { // then err has VKE's answer
				none = fmt.Errorf("%w (%w)", none, err)
			}
			err = none
		}
		return nil, cloudprovider.NewInsufficientCapacityError(err)
	case errors.Is(err, instance.ErrPending):
		return nil, cloudprovider.NewCreateError(err, "NodePoolProvisioning", "waiting for a VKE node pool to report the node")
	case errors.Is(err, instance.ErrQuotaExceeded):
		return nil, cloudprovider.NewCreateError(err, "NodePoolQuotaExceeded", "no node pool can be grown, and the VKE cluster cannot hold another")
	case err != nil:
		return nil, cloudprovider.NewCreateError(err, "NodePoolCreationFailed", "growing or creating a VKE node pool failed")
	}

	// An earlier attempt may have launched the instance with another plan
	// or NodeClass hash than the current one; describe what actually exists.
	out := c.toNodeClaim(inst, findType(types, inst.Plan))
	hash := inst.NodeClassHash
	if hash == "" {
		hash = nodeClass.Hash()
	}
	out.Annotations = map[string]string{v1alpha1.AnnotationNodeClassHash: hash}
	return out, nil
}

func (c *CloudProvider) Delete(ctx context.Context, nodeClaim *karpv1.NodeClaim) error {
	instanceID := ""
	if nodeClaim.Status.ProviderID != "" {
		id, err := instance.ParseProviderID(nodeClaim.Status.ProviderID)
		if err != nil {
			return err
		}
		instanceID = id
	}
	err := c.instances.Delete(ctx, string(nodeClaim.UID), instanceID)
	if errors.Is(err, instance.ErrNotFound) {
		return cloudprovider.NewNodeClaimNotFoundError(err)
	}
	return err
}

func (c *CloudProvider) Get(ctx context.Context, providerID string) (*karpv1.NodeClaim, error) {
	instanceID, err := instance.ParseProviderID(providerID)
	if err != nil {
		return nil, cloudprovider.NewNodeClaimNotFoundError(err)
	}
	inst, err := c.instances.Get(ctx, instanceID)
	if errors.Is(err, instance.ErrNotFound) {
		return nil, cloudprovider.NewNodeClaimNotFoundError(err)
	}
	if err != nil {
		return nil, err
	}
	return c.toNodeClaim(inst, c.defaultType(inst.Plan)), nil
}

func (c *CloudProvider) List(ctx context.Context) ([]*karpv1.NodeClaim, error) {
	instances, err := c.instances.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*karpv1.NodeClaim, 0, len(instances))
	for _, inst := range instances {
		out = append(out, c.toNodeClaim(inst, c.defaultType(inst.Plan)))
	}
	return out, nil
}

// GetInstanceTypes returns every instance type, including those that cannot
// be launched now, whose offerings are marked unavailable.
func (c *CloudProvider) GetInstanceTypes(ctx context.Context, nodePool *karpv1.NodePool) ([]*cloudprovider.InstanceType, error) {
	nodeClass, err := c.nodeClassFor(ctx, nodePool.Spec.Template.Spec.NodeClassRef)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// Without its NodeClass the NodePool can launch nothing.
			return nil, nil
		}
		return nil, fmt.Errorf("resolving node class: %w", err)
	}
	return c.typesFor(nodeClass, c.unavailable.IsUnavailable)
}

// GetDriftStatus reports drift that only a new node resolves. It never asks for
// a reboot: the provider has none, see Reboot.
func (c *CloudProvider) GetDriftStatus(ctx context.Context, nodeClaim *karpv1.NodeClaim) (cloudprovider.DriftStatus, error) {
	nodeClass, err := c.nodeClassFor(ctx, nodeClaim.Spec.NodeClassRef)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return cloudprovider.NotDrifted, nil
		}
		return cloudprovider.DriftStatus{}, fmt.Errorf("resolving node class: %w", err)
	}
	if recorded, ok := nodeClaim.Annotations[v1alpha1.AnnotationNodeClassHash]; ok && recorded != nodeClass.Hash() {
		return replaceFor(NodeClassDrift), nil
	}
	if nodeClaim.Status.ProviderID == "" {
		return cloudprovider.NotDrifted, nil
	}
	instanceID, err := instance.ParseProviderID(nodeClaim.Status.ProviderID)
	if err != nil {
		return cloudprovider.NotDrifted, nil
	}
	inst, err := c.instances.Get(ctx, instanceID)
	if errors.Is(err, instance.ErrNotFound) {
		// A missing instance is for garbage collection, not drift.
		return cloudprovider.NotDrifted, nil
	}
	if err != nil {
		return cloudprovider.DriftStatus{}, err
	}
	if inst.Altered != "" {
		return replaceFor(NodePoolAlteredDrift), nil
	}
	if wanted := nodeClaim.Labels[corev1.LabelInstanceTypeStable]; wanted != "" && inst.Plan != wanted {
		return replaceFor(NodePoolAlteredDrift), nil
	}
	return cloudprovider.NotDrifted, nil
}

func replaceFor(reason cloudprovider.DriftReason) cloudprovider.DriftStatus {
	return cloudprovider.DriftStatus{Action: cloudprovider.ReplaceNode, Reason: reason}
}

// Reboot is not supported: VKE's "recycle" destroys and redeploys the node.
func (c *CloudProvider) Reboot(_ context.Context, _ *karpv1.NodeClaim, _ string, _ karpv1.DisruptionReason) error {
	return cloudprovider.NewNodeRebootNotImplementedError()
}

const (
	// repairToleration is how long a node may be unhealthy before Karpenter
	// replaces it. A node is not to be replaced while it may still become
	// Ready by itself: it took two and a half to seven and a half minutes to
	// join VKE in the live runs of 2026-11-30 and 2026-12-22. A replacement is
	// billed for at least an hour, and Kubernetes by default evicts pods from
	// such a node after five minutes, so waiting costs little. Vultr's own
	// cluster-autoheal waits as long by default (its README, read 2026-12-29).
	repairToleration = 30 * time.Minute
	// repairDrain bounds how long repair waits for the pods to leave. Without
	// a bound, a pod that may not be evicted, or that a silent kubelet never
	// reports as stopped, would keep a broken node for ever. It is not zero,
	// because a node may be cut off from the control plane while its pods
	// still run, and PodDisruptionBudgets hold until it has passed.
	repairDrain = 10 * time.Minute
)

// RepairPolicies names the conditions for which Karpenter replaces a node when
// its NodeRepair feature gate is on: the kubelet says that the node is not
// Ready, or has stopped reporting. Other conditions, such as memory pressure,
// can pass, and are left alone. The action is never a reboot, see Reboot.
func (c *CloudProvider) RepairPolicies() []cloudprovider.RepairPolicy {
	return []cloudprovider.RepairPolicy{
		{
			// Without a ReasonRegex this is also the set's default policy, of
			// which Karpenter requires exactly one.
			ConditionType:          corev1.NodeReady,
			ConditionStatus:        corev1.ConditionFalse,
			TolerationDuration:     repairToleration,
			TerminationGracePeriod: new(repairDrain),
			Action:                 cloudprovider.ReplaceNode,
		},
		{
			ConditionType:          corev1.NodeReady,
			ConditionStatus:        corev1.ConditionUnknown,
			ReasonRegex:            ".*",
			TolerationDuration:     repairToleration,
			TerminationGracePeriod: new(repairDrain),
			Action:                 cloudprovider.ReplaceNode,
		},
	}
}

func (c *CloudProvider) Name() string {
	return Name
}

func (c *CloudProvider) GetSupportedNodeClasses() []status.Object {
	return []status.Object{&v1alpha1.VultrNodeClass{}}
}

func (c *CloudProvider) nodeClassFor(ctx context.Context, ref *karpv1.NodeClassReference) (*v1alpha1.VultrNodeClass, error) {
	if ref == nil {
		return nil, apierrors.NewNotFound(v1alpha1.GroupVersion.WithResource("vultrnodeclasses").GroupResource(), "")
	}
	nodeClass := &v1alpha1.VultrNodeClass{}
	if err := c.kubeClient.Get(ctx, types.NamespacedName{Name: ref.Name}, nodeClass); err != nil {
		return nil, err
	}
	if !nodeClass.DeletionTimestamp.IsZero() {
		return nil, apierrors.NewNotFound(v1alpha1.GroupVersion.WithResource("vultrnodeclasses").GroupResource(), ref.Name)
	}
	return nodeClass, nil
}

// refused reports whether VKE has just refused a plan.
func (c *CloudProvider) refused(plan string) bool {
	e, ok := c.unavailable.Get(plan)
	return ok && e.Why == cache.Refused
}

// launchTypes returns the types a NodeClaim may be launched with, those to
// avoid marked unavailable, and with NodeOverlays applied.
func (c *CloudProvider) launchTypes(ctx context.Context, nodeClass *v1alpha1.VultrNodeClass, nodeClaim *karpv1.NodeClaim, avoid func(plan string) bool) ([]*cloudprovider.InstanceType, error) {
	types, err := c.typesFor(nodeClass, avoid)
	if err != nil {
		return nil, cloudprovider.NewCreateError(err, "InstanceTypesUnavailable", "the Vultr plan catalogue is not loaded yet")
	}
	return c.overlaid(ctx, nodeClaim, types)
}

// typesFor returns the catalogue for a NodeClass with the plans to avoid
// marked unavailable. Instance types from the catalogue are shared, so a
// changed one is a copy.
func (c *CloudProvider) typesFor(nodeClass *v1alpha1.VultrNodeClass, avoid func(plan string) bool) ([]*cloudprovider.InstanceType, error) {
	base, err := c.instanceTypes.List(nodeClass.Spec.Kubelet)
	if err != nil {
		return nil, err
	}
	vpcOnly := deref(nodeClass.Spec.VPCOnly)
	out := make([]*cloudprovider.InstanceType, len(base))
	for i, it := range base {
		if avoid(it.Name) && len(it.Offerings.Available()) > 0 {
			it = withoutAvailability(it)
		}
		if vpcOnly {
			it = privateOnly(it)
		}
		out[i] = it
	}
	return out, nil
}

// privateOnly returns the instance type as a VPC-only NodeClass offers it.
// The catalogue says VKE labels the node as not private-only; a node of a
// VPC-only pool gets "true" (seen 2026-12-31 on VKE v1.36.8). VKE runs a
// DaemonSet of its own on such nodes, calico-node-private, which selects them
// by this label, so Karpenter leaves room for it only if the label is known.
func privateOnly(it *cloudprovider.InstanceType) *cloudprovider.InstanceType {
	reqs := scheduling.NewRequirements()
	for key, req := range it.Requirements {
		if key != v1alpha1.VKEPrivateOnlyLabelKey {
			reqs.Add(req)
		}
	}
	reqs.Add(scheduling.NewRequirement(v1alpha1.VKEPrivateOnlyLabelKey, corev1.NodeSelectorOpIn, "true"))
	return &cloudprovider.InstanceType{
		Name:         it.Name,
		Requirements: reqs,
		Offerings:    it.Offerings,
		Capacity:     it.Capacity,
		Overhead:     it.Overhead,
	}
}

func withoutAvailability(it *cloudprovider.InstanceType) *cloudprovider.InstanceType {
	offerings := make(cloudprovider.Offerings, len(it.Offerings))
	for i, o := range it.Offerings {
		unavailable := *o
		unavailable.Available = false
		offerings[i] = &unavailable
	}
	return &cloudprovider.InstanceType{
		Name:         it.Name,
		Requirements: it.Requirements,
		Offerings:    offerings,
		Capacity:     it.Capacity,
		Overhead:     it.Overhead,
	}
}

// registrationTaints are the taints a node must carry when it first joins:
// the NodeClaim's own, and the provider's unregistered taint, which keeps pods
// off until Karpenter has taken the node on.
//
// They go on the node pool, and VKE hands them to the kubelet to register
// with. VKE also applies the pool's taints to its nodes again: after a node
// has joined (seen live, 2026-12-22), and to every node of the pool while it
// grows (2026-12-26). So only taints meant to last belong on the pool, plus
// the unregistered taint, which the node controller lifts whenever it comes
// back. See vke.UnregisteredTaint for why it is not Karpenter's own. Startup
// taints stay off the pool: Karpenter adds them to the node itself when it
// registers it, while the unregistered taint still keeps pods away, and a
// copy on the pool would return after its owner had removed it.
func registrationTaints(nodeClaim *karpv1.NodeClaim) []corev1.Taint {
	var out []corev1.Taint
	for _, group := range [][]corev1.Taint{nodeClaim.Spec.Taints, {vke.UnregisteredTaint}} {
		for _, taint := range group {
			if !slices.ContainsFunc(out, func(have corev1.Taint) bool { return have.MatchTaint(&taint) }) {
				out = append(out, taint)
			}
		}
	}
	return out
}

// candidate is an instance type a NodeClaim could be launched with.
type candidate struct {
	it    *cloudprovider.InstanceType
	price float64
}

// compatible returns the instance types that satisfy the NodeClaim's
// requirements, have an available offering and fit its resource requests, the
// cheapest first. Ties go to the name that sorts first, so the order is stable.
func compatible(types []*cloudprovider.InstanceType, nodeClaim *karpv1.NodeClaim) []candidate {
	reqs := scheduling.NewNodeSelectorRequirementsWithMinValues(nodeClaim.Spec.Requirements...)
	var candidates []candidate
	for _, it := range types {
		if reqs.Compatible(it.Requirements, scheduling.AllowUndefinedWellKnownLabels) != nil {
			continue
		}
		offerings := it.Offerings.Available().Compatible(reqs)
		if len(offerings) == 0 {
			continue
		}
		if !resources.Fits(nodeClaim.Spec.Resources.Requests, it.Allocatable()) {
			continue
		}
		candidates = append(candidates, candidate{it: it, price: offerings.Cheapest().Price})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].price != candidates[j].price {
			return candidates[i].price < candidates[j].price
		}
		return candidates[i].it.Name < candidates[j].it.Name
	})
	return candidates
}

func findType(types []*cloudprovider.InstanceType, name string) *cloudprovider.InstanceType {
	for _, it := range types {
		if it.Name == name {
			return it
		}
	}
	return nil
}

// defaultType looks a plan up in the catalogue built with default kubelet
// settings; nil when the catalogue is not loaded or lacks the plan.
func (c *CloudProvider) defaultType(plan string) *cloudprovider.InstanceType {
	types, err := c.instanceTypes.List(nil)
	if err != nil {
		return nil
	}
	return findType(types, plan)
}

// toNodeClaim describes an instance as a NodeClaim. it may be nil when the
// instance's plan is no longer in the catalogue.
func (c *CloudProvider) toNodeClaim(inst *instance.Instance, it *cloudprovider.InstanceType) *karpv1.NodeClaim {
	labels := map[string]string{
		corev1.LabelInstanceTypeStable: inst.Plan,
		corev1.LabelTopologyZone:       c.region,
		corev1.LabelTopologyRegion:     c.region,
		karpv1.CapacityTypeLabelKey:    karpv1.CapacityTypeOnDemand,
	}
	nodeClaim := &karpv1.NodeClaim{}
	if it != nil {
		for key, req := range it.Requirements {
			if req.Len() == 1 && req.Operator() == corev1.NodeSelectorOpIn {
				labels[key] = req.Values()[0]
			}
		}
		nodeClaim.Status.Capacity = it.Capacity.DeepCopy()
		nodeClaim.Status.Allocatable = it.Allocatable().DeepCopy()
	}
	// The type may be from the catalogue, or from a NodeClass that has changed
	// since the launch. The pool says what the node is.
	labels[v1alpha1.VKEPrivateOnlyLabelKey] = strconv.FormatBool(inst.VPCOnly)
	if inst.NodePoolName != "" {
		labels[karpv1.NodePoolLabelKey] = inst.NodePoolName
	}
	nodeClaim.Name = inst.NodeClaimName
	nodeClaim.Labels = labels
	if inst.Deleting {
		now := metav1.Now()
		nodeClaim.DeletionTimestamp = &now
	}
	if inst.ID != "" {
		nodeClaim.Status.ProviderID = instance.ProviderID(inst.ID)
	}
	return nodeClaim
}

func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
