package controller

import (
	"encoding/json"
	"testing"
	"time"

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

func TestHostedClusterFeedbackPublishesValidationConditions(t *testing.T) {
	cluster := &api.Cluster{}
	synced := metav1.Condition{Type: "Synced", Status: metav1.ConditionTrue, Reason: "AllSynced"}
	cluster.Status.Conditions = []metav1.Condition{synced}
	at := metav1.NewTime(exampleEpoch)
	invalid := metav1.Condition{
		Type: "ValidConfiguration", Status: metav1.ConditionFalse, Reason: "InvalidConfiguration",
		Message: "internal secret lookup details", ObservedGeneration: 2, LastTransitionTime: at,
	}
	supported := metav1.Condition{
		Type: "SupportedHostedCluster", Status: metav1.ConditionTrue, Reason: "AsExpected",
		ObservedGeneration: 2, LastTransitionTime: at,
	}
	hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{UID: "original", Generation: 2, CreationTimestamp: at}}
	hc.Spec.Platform.Type = hypershift.AWSPlatform
	hc.Status.Conditions = []metav1.Condition{
		invalid, supported,
		{Type: "Synced", Status: metav1.ConditionFalse, Reason: "UpstreamOnly"},
		{Type: "Unrelated", Status: metav1.ConditionTrue, Reason: "UpstreamOnly"},
	}
	mergeHostedClusterFeedback(cluster, hc, false)
	invalid.Message = "AWS configuration is required at spec.hostedCluster.platform.aws."
	supported.Message = "The hosting environment supports this cluster configuration."
	for _, want := range []metav1.Condition{invalid, supported, synced} {
		if got := meta.FindStatusCondition(cluster.Status.Conditions, want.Type); got == nil || *got != want {
			t.Errorf("condition %s = %+v, want %+v", want.Type, got, want)
		}
	}
	if got := meta.FindStatusCondition(cluster.Status.Conditions, "Unrelated"); got != nil {
		t.Errorf("unexpected public condition: %+v", got)
	}

	// Only the latest accepted snapshot should describe the validation result.
	corrected := hc.DeepCopy()
	corrected.Generation++
	corrected.Spec.Platform.AWS = &hypershift.AWSPlatformSpec{}
	corrected.Status.Conditions = []metav1.Condition{{
		Type: "ValidConfiguration", Status: metav1.ConditionTrue, Reason: "AsExpected",
		Message: "Configuration passes validation.", ObservedGeneration: 3, LastTransitionTime: metav1.NewTime(exampleEpoch.Add(time.Minute)),
	}}
	mergeHostedClusterFeedback(cluster, corrected, false)
	mergeHostedClusterFeedback(cluster, hc, false)
	hc.Generation = corrected.Generation
	mergeHostedClusterFeedback(cluster, hc, false)
	if got := meta.FindStatusCondition(cluster.Status.Conditions, invalid.Type); got == nil || *got != corrected.Status.Conditions[0] {
		t.Errorf("corrected configuration was not retained: %+v", got)
	}
	if got := meta.FindStatusCondition(cluster.Status.Conditions, supported.Type); got != nil {
		t.Errorf("retained a condition absent from the latest snapshot: %+v", got)
	}
}

func TestHostedClusterChecksResetOnReplacement(t *testing.T) {
	cluster := &api.Cluster{}
	hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{
		UID: "original", Generation: 2, CreationTimestamp: metav1.NewTime(exampleEpoch),
	}}
	hc.Status.Conditions = []metav1.Condition{{
		Type: "SupportedHostedCluster", Status: metav1.ConditionFalse, Reason: "UnsupportedHostedCluster",
		Message: "internal operator configuration", ObservedGeneration: 2, LastTransitionTime: hc.CreationTimestamp,
	}}
	mergeHostedClusterFeedback(cluster, hc, false)
	next := hc.DeepCopy()
	next.UID, next.Generation = "replacement", 1
	next.CreationTimestamp = metav1.NewTime(exampleEpoch.Add(time.Minute))
	next.Status.Conditions[0].ObservedGeneration = 1
	next.Status.Conditions[0].LastTransitionTime = next.CreationTimestamp
	mergeHostedClusterFeedback(cluster, next, false)
	want := next.Status.Conditions[0]
	want.Message = "The hosting environment does not support this cluster configuration."
	if got := meta.FindStatusCondition(cluster.Status.Conditions, want.Type); got == nil || *got != want {
		t.Errorf("replacement condition = %+v, want %+v", got, want)
	}
}

func TestHostedClusterFeedbackTracksDocumentGeneration(t *testing.T) {
	cluster := newExampleCluster("example", exampleChannel, "13")
	db := exampleClient(t, cluster)
	fake := &fakeDynamo{}
	r := ClusterReconciler{Client: db, Dynamo: fake}
	deliver := func(report *dynamo.ReadDesireStatus) api.ClusterStatus {
		t.Helper()
		fake.readStatus = report
		r.updateStatusFromDynamo(t.Context(), cluster, "", "replay", nil)
		var got api.Cluster
		if err := db.Get(t.Context(), client.ObjectKeyFromObject(cluster), &got); err != nil {
			t.Fatal(err)
		}
		return got.Status
	}
	// Available still describes generation one when the newer spec arrives.
	hc := completedHostedCluster(2, exampleRelease("14"))
	hc.Status.Conditions[0].ObservedGeneration = 1
	lagging := hostedFeedback(t, hc)
	deliver(lagging)
	got := deliver(completedFeedback(t, 1, exampleRelease("13")))
	if got.Version != "4.20.14" || got.CompletedRelease == nil || got.CompletedRelease.Healthy {
		t.Fatalf("delayed completion changed status: %+v", got.CompletedRelease)
	}
	hc.Generation = 3
	hc.Status.Conditions = nil
	hc.Status.ControlPlaneVersion.History[0].State = configv1.PartialUpdate
	deliver(hostedFeedback(t, hc))
	if got := deliver(lagging); got.CompletedRelease != nil {
		t.Fatal("delayed completion replaced an in-progress update")
	}
	if got := deliver(completedFeedback(t, 3, exampleRelease("15"))); got.CompletedRelease == nil || !got.CompletedRelease.Healthy {
		t.Fatal("ignored a health update for the same generation")
	}
}

func TestHostedClusterIdentityAndSoak(t *testing.T) {
	for _, scenario := range []string{"same second replacement", "legacy status", "delayed same UID"} {
		t.Run(scenario, func(t *testing.T) {
			cluster := newExampleCluster("example", exampleChannel, "13")
			at := metav1.NewTime(exampleEpoch.Add(-time.Hour))
			cluster.Status.Upgrade = &api.ClusterUpgrade{Target: exampleRelease("13"), TargetedAt: at, HealthySince: &at}
			cluster.Status.CompletedRelease.ObservedGeneration = 9
			if scenario != "legacy status" {
				cluster.Status.HostedClusterObservation = &api.HostedClusterObservation{UID: "original", CreatedAt: at, Generation: 9}
			}
			hc := completedHostedCluster(1, exampleRelease("14"))
			hc.UID, hc.CreationTimestamp = "replacement", at
			if scenario == "delayed same UID" {
				hc.UID = "original"
			}
			db := exampleClient(t, cluster)
			r := ClusterReconciler{Client: db, Dynamo: &fakeDynamo{readStatus: hostedFeedback(t, hc)}}
			r.updateStatusFromDynamo(t.Context(), cluster, "", "replay", nil)
			if err := db.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster); err != nil {
				t.Fatal(err)
			}
			observeUpgrade(&cluster.Status, cluster.Generation, exampleEpoch, time.Minute)
			if soaked := cluster.Status.Upgrade.SoakedAt != nil; soaked != (scenario == "delayed same UID") {
				t.Fatalf("soaked=%t, retained release=%+v", soaked, cluster.Status.CompletedRelease)
			}
		})
	}
}

func TestHostedClusterGenerationRestartsAfterRecreation(t *testing.T) {
	before := metav1.NewTime(exampleEpoch)
	after := metav1.NewTime(exampleEpoch.Add(time.Minute))
	status := api.ClusterStatus{HostedClusterObservation: &api.HostedClusterObservation{UID: "old", CreatedAt: before, Generation: 9}}
	hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{UID: "new", CreationTimestamp: after, Generation: 1}}
	if !shouldObserveHostedCluster(&status, hc) {
		t.Fatal("recreated HostedCluster could not restart at generation one")
	}
	status.HostedClusterObservation = &api.HostedClusterObservation{UID: "new", CreatedAt: after, Generation: 1}
	hc.UID, hc.CreationTimestamp, hc.Generation = "old", before, 9
	if shouldObserveHostedCluster(&status, hc) {
		t.Fatal("accepted a document from the previous HostedCluster")
	}
}

func completedFeedback(t *testing.T, generation int64, release api.ChannelRelease) *dynamo.ReadDesireStatus {
	t.Helper()
	return hostedFeedback(t, completedHostedCluster(generation, release))
}

func completedHostedCluster(generation int64, release api.ChannelRelease) *hypershift.HostedCluster {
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
	return hc
}

func hostedFeedback(t *testing.T, hc *hypershift.HostedCluster) *dynamo.ReadDesireStatus {
	t.Helper()
	raw, err := json.Marshal(hc)
	if err != nil {
		t.Fatal(err)
	}
	return &dynamo.ReadDesireStatus{KubeContent: &runtime.RawExtension{Raw: raw}}
}
