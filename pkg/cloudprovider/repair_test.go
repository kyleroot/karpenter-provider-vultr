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
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"pgregory.net/rapid"
	corecloudprovider "sigs.k8s.io/karpenter/pkg/cloudprovider"
	"sigs.k8s.io/karpenter/pkg/controllers/node/health"
	coreoptions "sigs.k8s.io/karpenter/pkg/operator/options"
	coretest "sigs.k8s.io/karpenter/pkg/test"

	"github.com/kyleroot/karpenter-provider-vultr/pkg/cloudprovider"
)

const (
	// Written out here, so that a change of either is a decision.
	repairAfter = 30 * time.Minute
	repairDrain = 10 * time.Minute
)

// repairMatcher is core's own reading of the provider's policies, as the
// controller builds it at start-up.
func repairMatcher(t rapid.TB, gate bool) *health.RepairPolicyMatcher {
	ctx := coreoptions.ToContext(context.Background(),
		coretest.Options(coretest.OptionsFields{FeatureGates: coretest.FeatureGates{NodeRepair: new(gate)}}))
	matcher, err := health.NewRepairPolicyMatcher(ctx, &cloudprovider.CloudProvider{})
	if err != nil {
		t.Fatalf("Karpenter refuses the repair policies: %v", err)
	}
	return matcher
}

func TestCoreAcceptsTheRepairPolicies(t *testing.T) {
	if repairMatcher(t, true) == nil {
		t.Error("no matcher with the NodeRepair gate on")
	}
	if repairMatcher(t, false) != nil {
		t.Error("a matcher with the NodeRepair gate off")
	}
}

// Property: whatever its conditions, a node is repaired exactly when it has
// not been Ready for the whole toleration, counted from when that began or
// from when the node was created, whichever is later. The repair is always a
// replacement with a bounded drain. Nothing else about the node starts one.
func TestRepairsOnlyANodeThatStaysNotReadyProperty(t *testing.T) {
	matcher := repairMatcher(t, true)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	statuses := []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionFalse, corev1.ConditionUnknown}
	others := []corev1.NodeConditionType{corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure, corev1.NodeNetworkUnavailable, "SomethingElse"}
	rapid.Check(t, func(t *rapid.T) {
		// Whole minutes around the toleration, so that its edge comes up.
		ago := func(name string) time.Time {
			return now.Add(-time.Duration(rapid.IntRange(0, 90).Draw(t, name)) * time.Minute)
		}
		condition := func(kind corev1.NodeConditionType) corev1.NodeCondition {
			return corev1.NodeCondition{
				Type: kind, Status: rapid.SampledFrom(statuses).Draw(t, string(kind)),
				Reason:             rapid.OneOf(rapid.SampledFrom([]string{"", "KubeletNotReady", "NodeStatusUnknown"}), rapid.String()).Draw(t, string(kind)+" reason"),
				LastTransitionTime: metav1.NewTime(ago(string(kind) + " since")),
			}
		}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(ago("created"))}}
		for _, kind := range rapid.SliceOfDistinct(rapid.SampledFrom(others), rapid.ID[corev1.NodeConditionType]).Draw(t, "others") {
			node.Status.Conditions = append(node.Status.Conditions, condition(kind))
		}
		want := false
		if rapid.Bool().Draw(t, "reports Ready") {
			ready := condition(corev1.NodeReady)
			node.Status.Conditions = append(node.Status.Conditions, ready)
			since := ready.LastTransitionTime.Time
			if since.Before(node.CreationTimestamp.Time) {
				since = node.CreationTimestamp.Time
			}
			want = ready.Status != corev1.ConditionTrue && now.Sub(since) >= repairAfter
		}

		got := health.Resolve(matcher.Match(node), now, time.Time{})
		if !want {
			if got.Action != "" {
				t.Fatalf("repaired for %s=%s, want it left alone", got.Condition, got.ConditionStatus)
			}
			return
		}
		if got.Action != corecloudprovider.ReplaceNode || got.Condition != corev1.NodeReady {
			t.Fatalf("got action %q for condition %q, want a replacement for Ready", got.Action, got.Condition)
		}
		if got.TerminationGracePeriod == nil || *got.TerminationGracePeriod != repairDrain {
			t.Fatalf("drain bound = %v, want %v", got.TerminationGracePeriod, repairDrain)
		}
	})
}
