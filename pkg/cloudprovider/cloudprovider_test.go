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
	"testing"

	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
)

// The scaffold must tell core the truth: nothing is launched, nothing exists.
func TestScaffoldReportsNothingExists(t *testing.T) {
	ctx := context.Background()
	cp := cloudprovider.New(nil)

	if _, err := cp.Create(ctx, &karpv1.NodeClaim{}); err == nil {
		t.Error("Create must fail until launching is implemented")
	}
	if err := cp.Delete(ctx, &karpv1.NodeClaim{}); !corecloudprovider.IsNodeClaimNotFoundError(err) {
		t.Errorf("Delete = %v, want NodeClaimNotFoundError", err)
	}
	if _, err := cp.Get(ctx, "vultr://x"); !corecloudprovider.IsNodeClaimNotFoundError(err) {
		t.Errorf("Get = %v, want NodeClaimNotFoundError", err)
	}
	if err := cp.Reboot(ctx, &karpv1.NodeClaim{}, "op"); !corecloudprovider.IsNodeRebootNotImplementedError(err) {
		t.Errorf("Reboot = %v, want NodeRebootNotImplementedError", err)
	}
	classes := cp.GetSupportedNodeClasses()
	if len(classes) != 1 {
		t.Fatalf("GetSupportedNodeClasses returned %d classes, want 1", len(classes))
	}
	if _, ok := classes[0].(*v1alpha1.VultrNodeClass); !ok {
		t.Errorf("default node class is %T, want *VultrNodeClass", classes[0])
	}
}
