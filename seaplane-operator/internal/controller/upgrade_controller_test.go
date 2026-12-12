package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEUSUpgradeSurvivesRestartAndGetsNextRegionalSlot(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	release := func(version string) api.ChannelRelease {
		return api.ChannelRelease{Version: version, Image: "image-" + version}
	}
	initial, first, final, newFinal := release("4.20.13"), release("4.21.7"), release("4.22.1"), release("4.22.2")
	channel := func(name string, target api.ChannelRelease) *api.Channel {
		return &api.Channel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace},
			Status:     api.ChannelStatus{Default: &target},
		}
	}
	intermediate := channel("stable-4.21", first)
	destination := channel("eus-4.22", final)
	cluster := func(name string) *api.Cluster {
		result := &api.Cluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "account", UID: types.UID(name)}}
		result.Spec.Channel = destination.Name
		result.Spec.HostedCluster.Release.Image = initial.Image
		result.Status = api.ClusterStatus{
			Phase: api.ClusterPhaseReady, Version: initial.Version,
			CompletedRelease: &api.CompletedRelease{ChannelRelease: initial, Healthy: true},
			Conditions:       []metav1.Condition{{Type: "Available", Status: metav1.ConditionTrue}},
		}
		return result
	}
	firstCluster, queued := cluster("first"), cluster("queued")
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	db := fake.NewClientBuilder().WithScheme(scheme).WithObjects(intermediate, destination, firstCluster, queued).
		WithStatusSubresource(firstCluster, destination).Build()
	start := func() *UpgradeReconciler {
		return &UpgradeReconciler{Client: db, MaxConcurrent: 1, MinReady: time.Minute, Clock: func() time.Time { return now }}
	}
	run := func(r *UpgradeReconciler) {
		t.Helper()
		if err := r.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(c *api.Cluster, want string) {
		t.Helper()
		if err := db.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil || c.Spec.HostedCluster.Release.Image != want || c.Spec.Channel != destination.Name {
			t.Fatalf("%s image = %s, final channel = %s, error = %v, want %s", c.Name, c.Spec.HostedCluster.Release.Image, c.Spec.Channel, err, want)
		}
	}
	var shards sync.WaitGroup
	for range 2 {
		shards.Go(func() {
			if err := start().Reconcile(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	shards.Wait()
	check(firstCluster, first.Image)
	check(queued, initial.Image)
	destination.Status.Default = &newFinal
	if err := db.Status().Update(ctx, destination); err != nil {
		t.Fatal(err)
	}
	firstCluster.Status.Version = first.Version
	completedAt := metav1.NewTime(now.Add(time.Second))
	firstCluster.Status.CompletedRelease = &api.CompletedRelease{ChannelRelease: first, CompletedAt: &completedAt, HealthySince: &completedAt, Healthy: true}
	if err := db.Status().Update(ctx, firstCluster); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	run(start())
	check(firstCluster, first.Image)
	check(queued, initial.Image)
	now = now.Add(time.Minute)
	run(start())
	check(firstCluster, newFinal.Image)
	check(queued, initial.Image)
}

func TestUpgradeSoakRestartsOnHealthLoss(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	target := api.ChannelRelease{Version: "4.20.14", Image: "release"}
	targeted := metav1.NewTime(now)
	oldCompletion := metav1.NewTime(now.Add(-time.Minute))
	status := api.ClusterStatus{
		Upgrade:          &api.ClusterUpgrade{Target: target, TargetedAt: targeted},
		CompletedRelease: &api.CompletedRelease{ChannelRelease: target, Healthy: true, CompletedAt: &oldCompletion, HealthySince: &oldCompletion},
	}
	observeUpgrade(&status, now, time.Minute)
	if status.Upgrade.SuccessfulAt != nil {
		t.Fatal("an earlier completion matched the new target")
	}
	status.CompletedRelease.CompletedAt = &targeted
	status.CompletedRelease.HealthySince = &targeted
	observeUpgrade(&status, now, time.Minute)
	status.CompletedRelease.Healthy = false
	observeUpgrade(&status, now.Add(30*time.Second), time.Minute)
	status.CompletedRelease.Healthy = true
	now = now.Add(time.Minute)
	recoveredAt := metav1.NewTime(now.Add(-15 * time.Second))
	status.CompletedRelease.HealthySince = &recoveredAt
	observeUpgrade(&status, now, time.Minute)
	if status.Upgrade.SoakedAt != nil || !status.Upgrade.HealthySince.Equal(&recoveredAt) {
		t.Fatalf("soak did not restart on recovery: %+v", status.Upgrade)
	}
	observeUpgrade(&status, now.Add(time.Minute), time.Minute)
	if status.Upgrade.SoakedAt == nil || !status.Upgrade.SoakedAt.Equal(&metav1.Time{Time: recoveredAt.Add(time.Minute)}) {
		t.Fatal("a full soak after recovery did not complete")
	}
}
