package controller

import (
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSoakedPinBeforeEUSWalk(t *testing.T) {
	c := newExampleCluster("pinned", "eus-4.22", "14")
	soaked := metav1.NewTime(exampleEpoch)
	c.Status.Upgrade = &api.ClusterUpgrade{Target: exampleRelease("14"), Channel: c.Spec.Channel, PinVersion: "4.20.14", SoakedAt: &soaked}
	if completedEUSIntermediate(c) {
		t.Fatal("a pin on 4.20 must not give the first leg to 4.21 continuation priority")
	}
}

func TestUpgradeDesignSlotOrder(t *testing.T) {
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "order" {
			continue
		}
		count++
		t.Run(row.cells[0], func(t *testing.T) { runSlotOrderExample(t, row.cells) })
	}
	if count != 7 {
		t.Fatalf("read %d slot order rows, want O1–O7", count)
	}
}

func runSlotOrderExample(t *testing.T, cells []string) {
	t.Helper()
	winner, extra, _ := strings.Cut(cells[2], "; ")
	warn := extra == "e is not waiting, and SRE is warned about it"
	if extra != "" && !warn {
		t.Fatalf("unsupported slot-order outcome %q", cells[2])
	}
	now := exampleEpoch
	channel := newExampleChannel(exampleChannel, "15", exampleVersions())
	destination := moveExampleChannel("eus-4.22", "4.22.1")
	objects := []client.Object{channel, destination}
	addWaiting := func(name string, hours time.Duration, pinned, eus, unhealthy bool) {
		t.Helper()
		cluster := newExampleCluster(name, exampleChannel, "13")
		pin := ""
		if eus {
			running := moveExampleChannel("stable-4.21", "4.21.7").Status.Default
			cluster.Spec.Channel = destination.Name
			cluster.Spec.HostedCluster.Release.Image = running.Image
			cluster.Status.Version = running.Version
			cluster.Status.CompletedRelease.ChannelRelease = *running
			soaked := metav1.NewTime(now.Add(-hours))
			cluster.Status.Upgrade = &api.ClusterUpgrade{Target: *running, SoakedAt: &soaked, Channel: destination.Name}
		}
		if pinned {
			pin = exampleRelease("14").Version
			cluster.Labels[api.PinVersionLabel] = pin
		}
		if unhealthy {
			cluster.Status.Phase = api.ClusterPhaseProvisioning
			cluster.Status.CompletedRelease.Healthy = false
			cluster.Status.Conditions[0].Status = metav1.ConditionFalse
		}
		since := metav1.NewTime(now.Add(-hours))
		queue := &api.UpgradeQueue{Channel: cluster.Spec.Channel, PinVersion: pin, WaitingSince: &since}
		if unhealthy && !pinned {
			queue.UnhealthySince = &since
			queue.WaitingSince = nil
		}
		cluster.Status.UpgradeQueue = queue
		objects = append(objects, cluster)
	}
	switch cells[1] {
	case "a (3h), b (1h)":
		addWaiting("a", 3*time.Hour, false, false, false)
		addWaiting("b", time.Hour, false, false, false)
	case "a (3h), b (1h, pinned)":
		addWaiting("a", 3*time.Hour, false, false, false)
		addWaiting("b", time.Hour, true, false, false)
	case "a (3h), c (1h, EUS walk in progress)":
		addWaiting("a", 3*time.Hour, false, false, false)
		addWaiting("c", time.Hour, false, true, false)
	case "b (1h, pinned), c (5h, EUS walk in progress)":
		addWaiting("b", time.Hour, true, false, false)
		addWaiting("c", 5*time.Hour, false, true, false)
	case "a (2h), d (2h)":
		addWaiting("d", 2*time.Hour, false, false, false)
		addWaiting("a", 2*time.Hour, false, false, false)
	case "a (3h); e is behind its channel target but has been unhealthy for 9 days":
		addWaiting("a", 3*time.Hour, false, false, false)
		addWaiting("e", 9*24*time.Hour, false, false, true)
	case "a (3h), e (1h, pinned, unhealthy)":
		addWaiting("a", 3*time.Hour, false, false, false)
		addWaiting("e", time.Hour, true, false, true)
	default:
		t.Fatalf("unsupported slot-order setup %q", cells[1])
	}
	db := exampleClient(t, objects...)
	registry := prometheus.NewRegistry()
	scheduler := UpgradeReconciler{Client: db, MaxConcurrent: 1, UnhealthyWarnAfter: 7 * 24 * time.Hour,
		Clock: func() time.Time { return now }, Metrics: NewUpgradeMetrics(registry)}
	if err := scheduler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, claims, err := scheduler.readCapacity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, gotSlot := claims[winner]; !gotSlot || len(claims) != 1 {
		t.Fatalf("%s: reservations = %+v, want %s (%s)", cells[1], claims, winner, cells[3])
	}
	if warned := exampleSeries(t, registry, "seaplane_cluster_upgrade_unhealthy", map[string]string{"uuid": "e"}); warned != warn {
		t.Errorf("unhealthy upgrade warning = %t, want %t", warned, warn)
	}
	if warn || winner == "e" {
		var e api.Cluster
		if err := db.Get(t.Context(), client.ObjectKey{Namespace: "account", Name: "e"}, &e); err != nil {
			t.Fatal(err)
		}
		if warn && (e.Status.Upgrade != nil || e.Status.UpgradeQueue == nil || e.Status.UpgradeQueue.WaitingSince != nil) {
			t.Error("unhealthy unpinned cluster joined the queue")
		}
		if winner == "e" && (e.Status.Upgrade == nil || e.Status.Upgrade.Target.Version != "4.20.14") {
			t.Error("unhealthy pinned cluster did not start at its exact pin")
		}
	}
}

// A wait is recorded when the candidate first qualifies, independent of z-lag
// or scheduler restarts. An unhealthy candidate enters when it recovers.
func TestUpgradeDesignQueuePersistsAcrossRestart(t *testing.T) {
	channel := newExampleChannel(exampleChannel, "15", exampleVersions())
	a := newExampleCluster("a", exampleChannel, "13")
	b := newExampleCluster("b", exampleChannel, "14")
	blocker := newExampleCluster("blocker", exampleChannel, "13")
	b.Status.CompletedRelease.Healthy = false
	b.Status.Conditions[0].Status = metav1.ConditionFalse
	db := exampleClient(t, channel, a, b, blocker)
	now := exampleEpoch
	newScheduler := func() *UpgradeReconciler {
		return &UpgradeReconciler{Client: db, MaxConcurrent: 1, Clock: func() time.Time { return now }}
	}
	r := newScheduler()
	block := newUpgradeIntent(blocker, exampleRelease("15"), "", now)
	if _, admitted, err := r.reserve(t.Context(), string(blocker.UID), block, 1); err != nil || !admitted {
		t.Fatalf("reserve initial slot: admitted=%t, err=%v", admitted, err)
	}
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := db.Get(t.Context(), client.ObjectKeyFromObject(b), b); err != nil {
		t.Fatal(err)
	}
	b.Status.CompletedRelease.Healthy = true
	b.Status.Conditions[0].Status = metav1.ConditionTrue
	if err := db.Status().Update(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if err := newScheduler().Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, cluster := range []*api.Cluster{a, b} {
		if err := db.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster); err != nil {
			t.Fatal(err)
		}
		wait := cluster.Status.UpgradeQueue
		if wait == nil || wait.UnhealthySince != nil || wait.WaitingSince == nil ||
			!wait.WaitingSince.Time.Equal(exampleEpoch.Add(time.Duration(i)*time.Hour)) {
			t.Fatalf("%s lost its eligibility time across restart: %+v", cluster.Name, wait)
		}
	}
	if err := db.Delete(t.Context(), blocker); err != nil {
		t.Fatal(err)
	}
	if err := newScheduler().Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, claims, err := r.readCapacity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, first := claims["a"]; !first || len(claims) != 1 {
		t.Fatalf("first waiter did not get the released slot: %+v", claims)
	}
}
