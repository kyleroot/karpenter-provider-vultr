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
package nodeclass_test

import (
	"context"
	"fmt"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"
	"sigs.k8s.io/karpenter/pkg/test"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodeclass"
)

func claimUsing(name, group, kind, nodeClass string) *karpv1.NodeClaim {
	nc := &karpv1.NodeClaim{ObjectMeta: metav1.ObjectMeta{Name: name}}
	nc.Spec.NodeClassRef = &karpv1.NodeClassReference{Group: group, Kind: kind, Name: nodeClass}
	return nc
}

// terminate reconciles the NodeClass "default" and returns it as stored
// afterwards, or nil once it is gone.
func terminate(fatalf func(string, ...any), kube client.Client, recorder *test.EventRecorder) *v1alpha1.VultrNodeClass {
	ctx := context.Background()
	nc := &v1alpha1.VultrNodeClass{}
	if err := kube.Get(ctx, types.NamespacedName{Name: "default"}, nc); err != nil {
		fatalf("getting node class: %v", err)
	}
	if _, err := nodeclass.NewTermination(kube, recorder).Reconcile(ctx, nc); err != nil {
		fatalf("reconcile: %v", err)
	}
	stored := &v1alpha1.VultrNodeClass{}
	if err := kube.Get(ctx, types.NamespacedName{Name: "default"}, stored); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		fatalf("getting node class: %v", err)
	}
	return stored
}

func TestNodeClassGetsAFinalizerAndWaitsForItsNodeClaims(t *testing.T) {
	ctx := context.Background()
	nodeClass := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	claim := claimUsing("claim-1", apis.Group, "VultrNodeClass", "default")
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(nodeClass, claim).Build()
	recorder := test.NewEventRecorder()

	stored := terminate(t.Fatalf, kube, recorder)
	if !controllerutil.ContainsFinalizer(stored, nodeclass.TerminationFinalizer) {
		t.Fatal("a new NodeClass got no finalizer")
	}

	if err := kube.Delete(ctx, stored); err != nil {
		t.Fatal(err)
	}
	if stored = terminate(t.Fatalf, kube, recorder); stored == nil {
		t.Fatal("the NodeClass was removed while a NodeClaim uses it")
	}
	if recorder.Calls(nodeclass.ReasonWaitingOnNodeClaims) != 1 {
		t.Errorf("%d waiting events, want 1", recorder.Calls(nodeclass.ReasonWaitingOnNodeClaims))
	}

	if err := kube.Delete(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if stored = terminate(t.Fatalf, kube, recorder); stored != nil {
		t.Fatalf("the NodeClass is still there with finalizers %v after its last NodeClaim went", stored.Finalizers)
	}
}

// Property: a NodeClass that is being deleted goes exactly when no NodeClaim
// refers to it by group, kind and name. NodeClaims of other NodeClasses,
// kinds or providers never hold it back.
func TestDeletionWaitsExactlyForNodeClaimsThatUseTheNodeClass(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		nodeClass := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default", Finalizers: []string{nodeclass.TerminationFinalizer}}}
		objects := []client.Object{nodeClass}
		used := false
		for i := range rapid.IntRange(0, 5).Draw(t, "claims") {
			group := rapid.SampledFrom([]string{apis.Group, "karpenter.k8s.aws"}).Draw(t, "group")
			kind := rapid.SampledFrom([]string{"VultrNodeClass", "EC2NodeClass"}).Draw(t, "kind")
			name := rapid.SampledFrom([]string{"default", "other"}).Draw(t, "name")
			objects = append(objects, claimUsing(fmt.Sprintf("claim-%d", i), group, kind, name))
			used = used || (group == apis.Group && kind == "VultrNodeClass" && name == "default")
		}
		kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objects...).Build()
		if err := kube.Delete(context.Background(), nodeClass); err != nil {
			t.Fatal(err)
		}
		stored := terminate(t.Fatalf, kube, test.NewEventRecorder())
		if used && stored == nil {
			t.Fatal("the NodeClass was removed while a NodeClaim uses it")
		}
		if !used && stored != nil {
			t.Fatal("the NodeClass was kept though no NodeClaim uses it")
		}
	})
}
