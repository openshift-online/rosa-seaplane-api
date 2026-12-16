package controller

import (
	"encoding/json"
	"testing"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	configv1 "github.com/openshift/api/config/v1"
	hypershift "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestClusterIgnoresDelayedHostedClusterCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		generation  int64
	}{
		{name: "upgrade in progress", patch: "14", generation: 2},
		{name: "pinned back to initial release", patch: "13", generation: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newExampleCluster("example", exampleChannel, "13")
			target := exampleRelease(tc.patch)
			cluster.Spec.HostedCluster.Release.Image = target.Image
			cluster.Status.Conditions = []metav1.Condition{{
				Type:   "Available",
				Status: metav1.ConditionFalse, Reason: "Progressing", ObservedGeneration: tc.generation,
			}}
			cluster.Status.CompletedRelease = nil
			cluster.Status.Upgrade = &api.ClusterUpgrade{Target: target, TargetedAt: metav1.NewTime(exampleEpoch)}
			db := exampleClient(t, cluster)
			fake := &fakeDynamo{}
			r := ClusterReconciler{Client: db, Dynamo: fake}
			deliver := func(generation int64, release api.ChannelRelease) api.ClusterStatus {
				t.Helper()
				fake.readStatus = completedFeedback(t, generation, release)
				r.updateStatusFromDynamo(t.Context(), cluster, "", "replay", nil)
				var got api.Cluster
				if err := db.Get(t.Context(), client.ObjectKeyFromObject(cluster), &got); err != nil {
					t.Fatal(err)
				}
				return got.Status
			}
			// Deliver the original install completion synchronously before checking status.
			got := deliver(1, exampleRelease("13"))
			cond := meta.FindStatusCondition(got.Conditions, "Available")
			if cond == nil || cond.ObservedGeneration != tc.generation || cond.Status != metav1.ConditionFalse ||
				cond.Reason != "Progressing" || got.CompletedRelease != nil {
				t.Fatalf("stale completion was accepted: %+v", cond)
			}
			got = deliver(tc.generation, target)
			if got.CompletedRelease == nil || !got.CompletedRelease.Healthy || got.CompletedRelease.ChannelRelease != target {
				t.Fatal("current completion was lost")
			}
		})
	}
}

func completedFeedback(t *testing.T, generation int64, release api.ChannelRelease) *dynamo.ReadDesireStatus {
	t.Helper()
	hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{Generation: generation}}
	hc.Spec.Release.Image = release.Image
	hc.Status.Conditions = []metav1.Condition{{
		Type:   "Available",
		Status: metav1.ConditionTrue, Reason: "Completed", ObservedGeneration: generation,
	}}
	hc.Status.ControlPlaneVersion.History = []hypershift.ControlPlaneUpdateHistory{{
		Version: release.Version, Image: release.Image,
		State: configv1.CompletedUpdate, CompletionTime: metav1.NewTime(exampleEpoch),
	}}
	raw, err := json.Marshal(hc)
	if err != nil {
		t.Fatal(err)
	}
	return &dynamo.ReadDesireStatus{KubeContent: &runtime.RawExtension{Raw: raw}}
}
