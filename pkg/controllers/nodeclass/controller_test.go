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
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/awslabs/operatorpkg/status"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	clocktesting "k8s.io/utils/clock/testing"
	"pgregory.net/rapid"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/apis/v1alpha1"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/nodeclass"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/fake"
)

type fixture struct {
	ctx  context.Context
	api  *fake.API
	kube client.Client
	ctrl *nodeclass.Controller
}

func newFixture(fatalf func(string, ...any), spec v1alpha1.VultrNodeClassSpec) *fixture {
	api := fake.NewAPI()
	nc := &v1alpha1.VultrNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: spec}
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(nc).WithStatusSubresource(nc).Build()
	fakeClock := clocktesting.NewFakeClock(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
	return &fixture{ctx: context.Background(), api: api, kube: kube, ctrl: nodeclass.NewController(kube, api, fake.ClusterID, fakeClock)}
}

// reconcile runs the controller on the stored NodeClass and returns the
// NodeClass as stored afterwards.
func (f *fixture) reconcile(fatalf func(string, ...any)) (*v1alpha1.VultrNodeClass, error) {
	nc := &v1alpha1.VultrNodeClass{}
	if err := f.kube.Get(f.ctx, types.NamespacedName{Name: "default"}, nc); err != nil {
		fatalf("getting node class: %v", err)
	}
	_, reconcileErr := f.ctrl.Reconcile(f.ctx, nc)
	stored := &v1alpha1.VultrNodeClass{}
	if err := f.kube.Get(f.ctx, types.NamespacedName{Name: "default"}, stored); err != nil {
		fatalf("getting node class: %v", err)
	}
	return stored, reconcileErr
}

func TestValidNodeClassBecomesReady(t *testing.T) {
	f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{})
	f.api.SetRegion("ams")
	nc, err := f.reconcile(t.Fatalf)
	if err != nil {
		t.Fatal(err)
	}
	if !nc.StatusConditions().Root().IsTrue() {
		t.Errorf("Ready = %+v, want true", nc.StatusConditions().Root())
	}
	if nc.Status.Region != "ams" || nc.Status.ClusterVersion == "" {
		t.Errorf("status = %+v", nc.Status)
	}
}

func TestInvalidKubeletSettingsAreReported(t *testing.T) {
	f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{Kubelet: &v1alpha1.KubeletConfiguration{
		KubeReserved: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("-100m")},
		EvictionHard: map[string]string{"memory.available": "banana", "imagefs.available": "10%", "nodefs.available": "15%"},
	}})
	nc, err := f.reconcile(t.Fatalf)
	if err != nil {
		t.Fatal(err)
	}
	cond := nc.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded)
	if !cond.IsFalse() || cond.Reason != nodeclass.ReasonInvalidSpec {
		t.Fatalf("ValidationSucceeded = %+v, want false with reason %s", cond, nodeclass.ReasonInvalidSpec)
	}
	for _, want := range []string{"kubeReserved[cpu]", "memory.available", "imagefs.available"} {
		if !strings.Contains(cond.Message, want) {
			t.Errorf("message does not mention %s: %s", want, cond.Message)
		}
	}
	if strings.Contains(cond.Message, "nodefs.available") && !strings.Contains(cond.Message, "use memory.available or nodefs.available") {
		t.Errorf("message complains about the valid nodefs.available: %s", cond.Message)
	}
	if nc.StatusConditions().Root().IsTrue() {
		t.Error("an invalid NodeClass is Ready")
	}
	if f.api.Calls(fake.OpGetCluster) != 0 {
		t.Error("the API was called for a NodeClass that is invalid on its face")
	}
}

func TestOversizedUserData(t *testing.T) {
	big := strings.Repeat("x", nodeclass.MaxUserDataBytes+1)
	f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{UserData: &big})
	nc, _ := f.reconcile(t.Fatalf)
	if !nc.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded).IsFalse() {
		t.Error("oversized userData was accepted")
	}

	// Raw length fits, but base64-encoded length exceeds MaxUserDataBytes.
	encodedOverflow := strings.Repeat("x", nodeclass.MaxUserDataBytes*3/4+1)
	f2 := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{UserData: &encodedOverflow})
	nc2, _ := f2.reconcile(t.Fatalf)
	if !nc2.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded).IsFalse() {
		t.Error("userData exceeding MaxUserDataBytes after base64 encoding was accepted")
	}
}

// Property: userData passes Validate iff its base64-encoded length fits
// within MaxUserDataBytes.
func TestUserDataEncodedLengthBoundary(t *testing.T) {
	maxRaw := nodeclass.MaxUserDataBytes * 3 / 4
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(maxRaw-16, maxRaw+16).Draw(t, "rawLen")
		ud := strings.Repeat("a", n)
		nc := &v1alpha1.VultrNodeClass{Spec: v1alpha1.VultrNodeClassSpec{UserData: &ud}}
		err := nodeclass.Validate(nc)
		wantOK := base64.StdEncoding.EncodedLen(n) <= nodeclass.MaxUserDataBytes
		if (err == nil) != wantOK {
			t.Fatalf("rawLen=%d encodedLen=%d: Validate err=%v, wantOK=%v",
				n, base64.StdEncoding.EncodedLen(n), err, wantOK)
		}
	})
}

func FuzzValidateUserData(f *testing.F) {
	f.Add("")
	f.Add("#cloud-config\npackages: []\n")
	f.Add(strings.Repeat("x", nodeclass.MaxUserDataBytes*3/4))
	f.Add(strings.Repeat("x", nodeclass.MaxUserDataBytes*3/4+1))
	f.Fuzz(func(t *testing.T, ud string) {
		err := nodeclass.Validate(&v1alpha1.VultrNodeClass{Spec: v1alpha1.VultrNodeClassSpec{UserData: &ud}})
		wantOK := base64.StdEncoding.EncodedLen(len(ud)) <= nodeclass.MaxUserDataBytes
		if (err == nil) != wantOK {
			t.Fatalf("rawLen=%d encodedLen=%d: err=%v, wantOK=%v",
				len(ud), base64.StdEncoding.EncodedLen(len(ud)), err, wantOK)
		}
	})
}

func TestOutageDoesNotUnreadyAWorkingNodeClass(t *testing.T) {
	f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{})
	boom := errors.New("api down")

	// Never validated and the API is down: not ready, and the error is
	// returned so that the controller retries.
	f.api.FailNext(fake.OpGetCluster, fake.Before, boom)
	nc, err := f.reconcile(t.Fatalf)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the API error", err)
	}
	cond := nc.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded)
	if !cond.IsFalse() || cond.Reason != nodeclass.ReasonClusterUnreachable {
		t.Fatalf("ValidationSucceeded = %+v, want false with reason %s", cond, nodeclass.ReasonClusterUnreachable)
	}

	// The API recovers.
	nc, err = f.reconcile(t.Fatalf)
	if err != nil || !nc.StatusConditions().Root().IsTrue() {
		t.Fatalf("after recovery: Ready = %+v, err = %v", nc.StatusConditions().Root(), err)
	}

	// A later outage leaves it ready but is still reported.
	f.api.FailNext(fake.OpGetCluster, fake.Before, boom)
	nc, err = f.reconcile(t.Fatalf)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the API error", err)
	}
	if !nc.StatusConditions().Root().IsTrue() {
		t.Error("an API outage made a working NodeClass not ready")
	}
}

func genKubelet() *rapid.Generator[*v1alpha1.KubeletConfiguration] {
	quantity := rapid.Custom(func(t *rapid.T) resource.Quantity {
		return *resource.NewMilliQuantity(rapid.Int64Range(-2000, 4000).Draw(t, "milli"), resource.DecimalSI)
	})
	return rapid.Custom(func(t *rapid.T) *v1alpha1.KubeletConfiguration {
		if rapid.IntRange(0, 4).Draw(t, "nil") == 0 {
			return nil
		}
		k := &v1alpha1.KubeletConfiguration{KubeReserved: corev1.ResourceList{}, SystemReserved: corev1.ResourceList{}, EvictionHard: map[string]string{}}
		for _, name := range rapid.SliceOfDistinct(rapid.SampledFrom([]corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory}), rapid.ID[corev1.ResourceName]).Draw(t, "kube") {
			k.KubeReserved[name] = quantity.Draw(t, "kube "+string(name))
		}
		for _, name := range rapid.SliceOfDistinct(rapid.SampledFrom([]corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory}), rapid.ID[corev1.ResourceName]).Draw(t, "system") {
			k.SystemReserved[name] = quantity.Draw(t, "system "+string(name))
		}
		for _, signal := range rapid.SliceOfDistinct(rapid.SampledFrom([]string{"memory.available", "nodefs.available", "imagefs.available"}), rapid.ID[string]).Draw(t, "signals") {
			k.EvictionHard[signal] = rapid.SampledFrom([]string{"100Mi", "0", "5%", "100%", "101%", "-1%", "-5Mi", "banana", ""}).Draw(t, signal)
		}
		return k
	})
}

// Property: with the API up, a NodeClass is Ready exactly when its kubelet
// settings are usable: no negative reservation, only known eviction signals,
// and thresholds that are a non-negative quantity or a percentage up to 100.
func TestReadyExactlyWhenUsable(t *testing.T) {
	goodThreshold := map[string]bool{"100Mi": true, "0": true, "5%": true, "100%": true}
	rapid.Check(t, func(t *rapid.T) {
		k := genKubelet().Draw(t, "kubelet")
		usable := true
		if k != nil {
			for _, list := range []corev1.ResourceList{k.KubeReserved, k.SystemReserved} {
				for _, q := range list {
					usable = usable && q.Sign() >= 0
				}
			}
			for signal, value := range k.EvictionHard {
				usable = usable && signal != "imagefs.available" && goodThreshold[value]
			}
		}
		f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{Kubelet: k})
		nc, err := f.reconcile(t.Fatalf)
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		ready := nc.StatusConditions().Get(status.ConditionReady)
		if ready.IsTrue() != usable {
			t.Fatalf("Ready = %v, usable = %v, kubelet = %+v, message = %q", ready.IsTrue(), usable, k,
				nc.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded).Message)
		}
		if !usable && !ready.IsFalse() {
			t.Fatalf("an unusable NodeClass must be explicitly not ready, got %+v", ready)
		}
	})
}

func TestClusterUnreachableMessageIsCompacted(t *testing.T) {
	f := newFixture(t.Fatalf, v1alpha1.VultrNodeClassSpec{})
	f.api.FailNext(fake.OpGetCluster, fake.Before, errors.New("line1\n   line2\t"+strings.Repeat("x", 400)))
	nc, err := f.reconcile(t.Fatalf)
	if err == nil {
		t.Fatal("expected reconcile error when cluster lookup fails")
	}
	cond := nc.StatusConditions().Get(v1alpha1.ConditionTypeValidationSucceeded)
	if !cond.IsFalse() || cond.Reason != nodeclass.ReasonClusterUnreachable {
		t.Fatalf("ValidationSucceeded = %+v, want false with reason %s", cond, nodeclass.ReasonClusterUnreachable)
	}
	if strings.ContainsAny(cond.Message, "\n\t") {
		t.Fatalf("condition message contains control whitespace: %q", cond.Message)
	}
	if len([]rune(cond.Message)) > 256 || !strings.HasSuffix(cond.Message, "…") {
		t.Fatalf("condition message length = %d, message = %q", len([]rune(cond.Message)), cond.Message)
	}
}
