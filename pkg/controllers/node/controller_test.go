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
// Package nodepool warns about NodePool settings that cannot work on Vultr.
package node_test

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"pgregory.net/rapid"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	karpv1 "sigs.k8s.io/karpenter/pkg/apis/v1"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/controllers/node"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/metrics/metricstest"
	"github.com/kyleroot/karpenter-provider-vultr/pkg/providers/instance/vke"
)

var (
	unregistered = vke.UnregisteredTaint
	coreTaint    = karpv1.UnregisteredNoExecuteTaint
	dedicated    = corev1.Taint{Key: "dedicated", Value: "db", Effect: corev1.TaintEffectNoSchedule}
	notReady     = corev1.Taint{Key: corev1.TaintNodeNotReady, Effect: corev1.TaintEffectNoExecute}
)

func newNode(labels map[string]string, taints ...corev1.Taint) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: labels},
		Spec:       corev1.NodeSpec{Taints: taints},
	}
}

// reconcile stores the node, runs the controller on it and returns the taints
// stored afterwards.
func reconcile(fatalf func(string, ...any), n *corev1.Node) []corev1.Taint {
	ctx := context.Background()
	kube := clientfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(n).Build()
	read := &corev1.Node{}
	if err := kube.Get(ctx, types.NamespacedName{Name: n.Name}, read); err != nil {
		fatalf("getting node: %v", err)
	}
	if _, err := node.NewController(kube).Reconcile(ctx, read); err != nil {
		fatalf("reconcile: %v", err)
	}
	stored := &corev1.Node{}
	if err := kube.Get(ctx, types.NamespacedName{Name: n.Name}, stored); err != nil {
		fatalf("getting node: %v", err)
	}
	return stored.Spec.Taints
}

var registeredAndManaged = map[string]string{vke.LabelManaged: vke.ManagedShared, karpv1.NodeRegisteredLabelKey: "true"}

// What happened live on 2026-12-22: Karpenter registered the node and lifted
// the taint, then VKE applied the pool's taints again.
func TestLiftsTheTaintVKEPutBack(t *testing.T) {
	for taint, managed := range map[corev1.Taint]string{
		unregistered: vke.ManagedShared,
		// On the pools of earlier versions.
		coreTaint: vke.ManagedPerClaim,
	} {
		labels := map[string]string{vke.LabelManaged: managed, karpv1.NodeRegisteredLabelKey: "true"}
		got := reconcile(t.Fatalf, newNode(labels, dedicated, taint, notReady))
		if want := []corev1.Taint{dedicated, notReady}; !slices.Equal(got, want) {
			t.Errorf("taints = %+v, want %+v", got, want)
		}
	}
}

func TestLeavesOtherNodesAlone(t *testing.T) {
	for name, labels := range map[string]map[string]string{
		// Karpenter has not taken the node on yet: the taint is doing its job.
		"not yet registered": {vke.LabelManaged: vke.ManagedShared},
		// Not one of this provider's nodes.
		"not managed":         {karpv1.NodeRegisteredLabelKey: "true"},
		"managed label false": {vke.LabelManaged: "false", karpv1.NodeRegisteredLabelKey: "true"},
		"no labels":           nil,
	} {
		got := reconcile(t.Fatalf, newNode(labels, dedicated, unregistered))
		if want := []corev1.Taint{dedicated, unregistered}; !slices.Equal(got, want) {
			t.Errorf("%s: taints = %+v, want them untouched", name, got)
		}
	}
}

func TestLeavesANodeBeingDeletedAlone(t *testing.T) {
	n := newNode(registeredAndManaged, unregistered)
	now := metav1.Now()
	n.DeletionTimestamp = &now
	if node.NeedsRepair(n) {
		t.Error("a node being deleted was reported as needing repair")
	}
}

// Property: for any labels and taints, the controller removes exactly the
// unregistered taint, and only from a registered node of a managed pool;
// every other taint stays, in order; and a second pass changes nothing.
func TestRemovesOnlyTheUnregisteredTaint(t *testing.T) {
	genTaint := rapid.Custom(func(t *rapid.T) corev1.Taint {
		return corev1.Taint{
			Key:    rapid.SampledFrom([]string{"a", "example.com/b", corev1.TaintNodeNotReady, vke.UnregisteredTaint.Key, karpv1.UnregisteredTaintKey, karpv1.DisruptedTaintKey}).Draw(t, "key"),
			Value:  rapid.SampledFrom([]string{"", "x"}).Draw(t, "value"),
			Effect: rapid.SampledFrom([]corev1.TaintEffect{corev1.TaintEffectNoSchedule, corev1.TaintEffectNoExecute}).Draw(t, "effect"),
		}
	})
	rapid.Check(t, func(t *rapid.T) {
		labels := map[string]string{}
		if v := rapid.SampledFrom([]string{"", "true", "shared", "false"}).Draw(t, "managed"); v != "" {
			labels[vke.LabelManaged] = v
		}
		if v := rapid.SampledFrom([]string{"", "true"}).Draw(t, "registered"); v != "" {
			labels[karpv1.NodeRegisteredLabelKey] = v
		}
		// The API server refuses two taints with one key and effect.
		taints := rapid.SliceOfNDistinct(genTaint, 0, 5, func(t corev1.Taint) string { return t.Key + "/" + string(t.Effect) }).Draw(t, "taints")
		ours := (labels[vke.LabelManaged] == "true" || labels[vke.LabelManaged] == "shared") && labels[karpv1.NodeRegisteredLabelKey] == "true"

		want := taints
		if ours {
			want = slices.DeleteFunc(slices.Clone(taints), func(taint corev1.Taint) bool {
				return taint.Key == karpv1.UnregisteredTaintKey && taint.Effect == corev1.TaintEffectNoExecute ||
					taint.Key == vke.UnregisteredTaint.Key && taint.Effect == corev1.TaintEffectNoSchedule
			})
		}
		n := newNode(labels, taints...)
		got := reconcile(t.Fatalf, n)
		if !slices.Equal(got, want) && (len(got) != 0 || len(want) != 0) {
			t.Fatalf("labels %v: taints %+v became %+v, want %+v", labels, taints, got, want)
		}
		after := newNode(labels, got...)
		if ours && node.NeedsRepair(after) {
			t.Fatalf("still needs repair after a pass: %+v", got)
		}
		if again := reconcile(t.Fatalf, after); !slices.Equal(again, got) && (len(again) != 0 || len(got) != 0) {
			t.Fatalf("second pass changed %+v to %+v", got, again)
		}
	})
}

// The counter moves once for each repair, and not at all for a node that
// needs none.
func TestCountsRepairs(t *testing.T) {
	const name = "karpenter_vultr_node_unregistered_taints_removed_total"
	before := metricstest.Value(t, name, nil)
	reconcile(t.Fatalf, newNode(registeredAndManaged, dedicated, unregistered))
	if got := metricstest.Value(t, name, nil) - before; got != 1 {
		t.Errorf("a repair moved the counter by %v, want 1", got)
	}
	before = metricstest.Value(t, name, nil)
	reconcile(t.Fatalf, newNode(registeredAndManaged, dedicated))
	reconcile(t.Fatalf, newNode(map[string]string{vke.LabelManaged: "true"}, unregistered))
	if got := metricstest.Value(t, name, nil) - before; got != 0 {
		t.Errorf("nodes needing no repair moved the counter by %v", got)
	}
}
