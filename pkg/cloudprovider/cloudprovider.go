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

	"github.com/awslabs/operatorpkg/status"
	"sigs.k8s.io/controller-runtime/pkg/client"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
)

// Name is the provider name Karpenter reports in metrics and logs.
const Name = "vultr"

// errNotImplemented marks the methods the scaffold does not implement yet.
// See docs/design.md, milestones 3 and 4.
var errNotImplemented = errors.New("not implemented yet")

var _ cloudprovider.CloudProvider = (*CloudProvider)(nil)

// CloudProvider is the Vultr implementation of Karpenter's CloudProvider.
//
// This is the scaffold: it wires into Karpenter core and compiles, but it
// launches nothing. Create fails, and Get, List and GetInstanceTypes report
// that nothing exists.
type CloudProvider struct {
	kubeClient client.Client
}

func New(kubeClient client.Client) *CloudProvider {
	return &CloudProvider{kubeClient: kubeClient}
}

func (c *CloudProvider) Create(_ context.Context, _ *karpv1.NodeClaim) (*karpv1.NodeClaim, error) {
	return nil, cloudprovider.NewCreateError(errNotImplemented, "NotImplemented", "the Vultr provider cannot launch nodes yet")
}

func (c *CloudProvider) Delete(_ context.Context, nodeClaim *karpv1.NodeClaim) error {
	// Nothing can have been launched, so there is nothing to delete.
	return cloudprovider.NewNodeClaimNotFoundError(fmt.Errorf("no instance for nodeclaim %q: %w", nodeClaim.Name, errNotImplemented))
}

func (c *CloudProvider) Get(_ context.Context, providerID string) (*karpv1.NodeClaim, error) {
	return nil, cloudprovider.NewNodeClaimNotFoundError(fmt.Errorf("no instance with provider id %q: %w", providerID, errNotImplemented))
}

func (c *CloudProvider) List(_ context.Context) ([]*karpv1.NodeClaim, error) {
	return nil, nil
}

func (c *CloudProvider) GetInstanceTypes(_ context.Context, _ *karpv1.NodePool) ([]*cloudprovider.InstanceType, error) {
	return nil, nil
}

func (c *CloudProvider) IsDrifted(_ context.Context, _ *karpv1.NodeClaim) (cloudprovider.DriftReason, error) {
	return "", nil
}

// Reboot is not supported: VKE's "recycle" destroys and redeploys the node.
func (c *CloudProvider) Reboot(_ context.Context, _ *karpv1.NodeClaim, _ string) error {
	return cloudprovider.NewNodeRebootNotImplementedError()
}

// RepairPolicies returns none for now; the NodeRepair feature gate must stay
// off until policies are defined.
func (c *CloudProvider) RepairPolicies() []cloudprovider.RepairPolicy {
	return nil
}

func (c *CloudProvider) Name() string {
	return Name
}

func (c *CloudProvider) GetSupportedNodeClasses() []status.Object {
	return []status.Object{&v1alpha1.VultrNodeClass{}}
}
