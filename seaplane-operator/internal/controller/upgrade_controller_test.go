package controller

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	configv1 "github.com/openshift/api/config/v1"
	hypershift "github.com/openshift/hypershift/api/hypershift/v1beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// Simulate the Cluster controller winning a concurrent status write.
func conflictOnClusterStatus(db client.Client, cluster *api.Cluster) client.Client {
	return interceptor.NewClient(db.(client.WithWatch), interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if sub == "status" && obj.GetUID() == cluster.UID {
				return apierrors.NewConflict(api.GroupVersion.WithResource("clusters").GroupResource(), cluster.Name, errors.New("concurrent update"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	})
}

func TestSoakAlertSurvivesStatusConflict(t *testing.T) {
	for _, action := range []string{"soak", "pin:15"} {
		t.Run(action, func(t *testing.T) { checkSoakAlertConflict(t, action) })
	}
}

func checkSoakAlertConflict(t *testing.T, action string) {
	c := newExampleCluster("example", exampleChannel, "13")
	s := upgradeTimeline{cluster: c, db: exampleClient(t, c, newExampleChannel(exampleChannel, "14", exampleVersions())), now: exampleEpoch}
	s.restart()
	s.reconcile(t)
	for _, action := range []string{"healthy:14", "unhealthy", "recover"} {
		s.now = s.now.Add(time.Second)
		s.action(t, action)
		s.reconcile(t)
	}
	const alert = "seaplane_channel_upgrades_soak_stuck/4.20.14"
	s.now = s.now.Add(s.r.MinReady)
	if action != "soak" {
		s.action(t, action)
	}
	s.r.Client = conflictOnClusterStatus(s.db, c)
	claims, metrics := s.reconcile(t)
	if len(claims) != 1 || c.Status.Upgrade.SoakedAt != nil || metrics[alert] != 1 {
		t.Fatalf("failed soak write: slots=%d, soaked=%v, alert=%v", len(claims), c.Status.Upgrade.SoakedAt, metrics[alert])
	}
	if action == "pin:15" && (claims["example"].Target != exampleRelease("15") || c.Spec.HostedCluster.Release.Image != exampleRelease("14").Image) {
		t.Fatal("the pin must hold its slot without delivering the new image until status is saved")
	}
	s.r.Client = s.db
	claims, metrics = s.reconcile(t)
	if action != "soak" {
		if claims["example"].PinVersion != "4.20.15" || c.Status.Upgrade.Target != exampleRelease("15") || metrics[alert] != 0 {
			t.Fatalf("pin retry: upgrade=%+v, alert=%v", c.Status.Upgrade, metrics[alert])
		}
		return
	}
	if len(claims) != 0 || c.Status.Upgrade.SoakedAt == nil || metrics[alert] != 0 {
		t.Fatalf("successful retry: slots=%d, soaked=%v, alert=%v", len(claims), c.Status.Upgrade.SoakedAt, metrics[alert])
	}
}

func TestStuckAlertSurvivesUnreadableHistory(t *testing.T) {
	c := newExampleCluster("example", exampleChannel, "13")
	s := upgradeTimeline{db: exampleClient(t, c, newExampleChannel(exampleChannel, "14", exampleVersions())), now: exampleEpoch}
	s.restart()
	s.reconcile(t)
	broken := &api.Index{ObjectMeta: metav1.ObjectMeta{Namespace: upgradeStartsNamespace, Name: "retired"}}
	if err := s.db.Create(t.Context(), broken); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(s.r.SuccessfulTimeout)
	if err := s.r.Reconcile(t.Context()); err == nil {
		t.Fatal("expected a start history error")
	}
	metrics := upgradeExampleMetrics(t, s.reg)
	if metrics["seaplane_channel_upgrades_stuck/4.20.14"] != 1 || metrics["seaplane_channel_upgrades_started/4.20.14"] != 1 {
		t.Fatal("expected a fresh stuck alert and the previous start count")
	}
}

func TestUnhealthyQueueAlertSurvivesStatusConflict(t *testing.T) {
	c := newExampleCluster("example", exampleChannel, "13")
	c.Status.CompletedRelease.Healthy = false
	s := upgradeTimeline{cluster: c, db: exampleClient(t, c, newExampleChannel(exampleChannel, "14", exampleVersions())), now: exampleEpoch}
	s.restart()
	s.reconcile(t)
	s.now = s.now.Add(DefaultUnhealthyUpgradeWarnAfter + time.Minute)
	s.action(t, "disable")
	s.r.Client = conflictOnClusterStatus(s.db, c)
	const alert = "seaplane_cluster_upgrade_unhealthy/"
	if _, metrics := s.reconcile(t); c.Status.UpgradeQueue == nil || metrics[alert] != 1 {
		t.Fatal("lost the unhealthy alert before clearing the queue")
	}
	s.r.Client = s.db
	if _, metrics := s.reconcile(t); c.Status.UpgradeQueue != nil || metrics[alert] != 0 {
		t.Fatal("unhealthy alert remained after clearing the queue")
	}
}

func TestPinPrioritySurvivesQueueConflict(t *testing.T) {
	pinned := newExampleCluster("pinned", exampleChannel, "13")
	pinned.Labels[api.PinVersionLabel] = exampleRelease("15").Version
	automatic := newExampleCluster("automatic", exampleChannel, "13")
	other := newExampleCluster("other", exampleChannel, "13")
	other.Status.PlacementRef.ManagementCluster = "mc02"
	db := exampleClient(t, pinned, automatic, other, newExampleChannel(exampleChannel, "14", exampleVersions()))
	s := upgradeTimeline{cluster: pinned, db: db, now: exampleEpoch}
	s.restart()
	s.r.Client = conflictOnClusterStatus(db, pinned)
	claims, _ := s.reconcile(t)
	if len(claims) != 1 || claims["other"].ManagementCluster != "mc02" {
		t.Fatalf("only mc02 should admit an automatic upgrade during the conflict, got %v", claims)
	}
	s.r.Client = db
	claims, _ = s.reconcile(t)
	if len(claims) != 2 || claims["pinned"].PinVersion != "4.20.15" {
		t.Fatalf("pin lost priority on retry: %v", claims)
	}
}

func TestChannelLessPinCannotDeliverAnImage(t *testing.T) {
	for _, mode := range []string{"new", "reserved", "delivered"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			cluster := newExampleCluster("example", "", "13")
			cluster.Labels[api.PinVersionLabel] = "4.20.15"
			if mode == "delivered" {
				cluster.Spec.HostedCluster.Release.Image = exampleRelease("14").Image
			}
			original := cluster.Spec.HostedCluster.Release.Image
			db := exampleClient(t, cluster, newExampleChannel(exampleChannel, "15", exampleVersions()))
			r := UpgradeReconciler{Client: db}
			if mode != "new" {
				intent := newUpgradeIntent(cluster, exampleRelease("14"), "4.20.14", exampleEpoch)
				if _, admitted, err := r.reserve(ctx, string(cluster.UID), intent, 1); err != nil || !admitted {
					t.Fatalf("reserve: admitted=%t, err=%v", admitted, err)
				}
			}
			if err := r.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if err := db.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
				t.Fatal(err)
			}
			claims, err := r.Reservations(ctx)
			_, held := claims[string(cluster.UID)]
			if err != nil || cluster.Spec.HostedCluster.Release.Image != original || held != (mode == "delivered") {
				t.Fatalf("image=%q, claims=%v, err=%v", cluster.Spec.HostedCluster.Release.Image, claims, err)
			}
		})
	}
}

func TestPinDuringPartialRolloutAtEnrollment(t *testing.T) {
	// A manual rollout to 14 started before enrollment. Version still reports 13.
	cluster := newExampleCluster("example", exampleChannel, "13")
	pin := exampleRelease("13")
	cluster.Labels[api.PinVersionLabel] = pin.Version
	releases := map[string]api.ChannelRelease{pin.Version: pin}

	// The first feedback about the manual rollout may still be in transit.
	for _, completed := range []*api.CompletedRelease{cluster.Status.CompletedRelease, nil} {
		cluster.Status.CompletedRelease = completed
		cluster.Spec.HostedCluster.Release.Image = exampleRelease("14").Image
		candidate, _ := nextUpgrade(cluster, nil, releases, exampleEpoch)
		if candidate == nil || candidate.target != pin || candidate.pin != pin.Version {
			t.Fatalf("completion=%v: expected a rollback to %s, got %+v", completed, pin.Version, candidate)
		}
		cluster.Spec.HostedCluster.Release.Image = pin.Image
		if candidate, _ := nextUpgrade(cluster, nil, releases, exampleEpoch); candidate != nil {
			t.Fatalf("pin already matches the desired image, got %+v", candidate)
		}
	}
}

func TestReservationCapacityDocument(t *testing.T) {
	for _, encoded := range []string{"", "{}", "null", "{"} {
		t.Run("annotation="+encoded, func(t *testing.T) {
			index := &api.Index{ObjectMeta: metav1.ObjectMeta{Namespace: upgradeCapacityKey.Namespace, Name: upgradeCapacityKey.Name}}
			if encoded != "" {
				index.Annotations = map[string]string{upgradeReservationsAnnotation: encoded}
			}
			r := UpgradeReconciler{Client: exampleClient(t, index)}
			_, admitted, err := r.reserve(t.Context(), "example", api.ClusterUpgrade{}, 1)
			valid := encoded == "" || encoded == "{}"
			if admitted != valid || (err == nil) != valid {
				t.Fatalf("reserve: admitted=%t, err=%v", admitted, err)
			}
		})
	}
}

func TestStaleReservationCannotReplaceDeliveredTarget(t *testing.T) {
	ctx := t.Context()
	cluster := newExampleCluster("example", exampleChannel, "12")
	stale := newUpgradeIntent(cluster, exampleRelease("13"), "", exampleEpoch)
	current := newUpgradeIntent(cluster, exampleRelease("14"), "4.20.14", exampleEpoch.Add(time.Second))
	cluster.Spec.HostedCluster.Release.Image = current.Target.Image
	cluster.Status.Upgrade = &current
	db := exampleClient(t, cluster)
	r := UpgradeReconciler{Client: db}
	if _, admitted, err := r.reserve(ctx, string(cluster.UID), current, 1); err != nil || !admitted {
		t.Fatalf("reserve current target: admitted=%t, err=%v", admitted, err)
	}
	if err := r.processReservation(ctx, cluster, stale, exampleEpoch); !apierrors.IsConflict(err) {
		t.Fatalf("process stale reservation returned %v, want conflict", err)
	}
	if err := db.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
		t.Fatal(err)
	}
	if cluster.Spec.HostedCluster.Release.Image != current.Target.Image || cluster.Status.Upgrade == nil || !sameUpgrade(*cluster.Status.Upgrade, current) {
		t.Fatalf("stale reservation changed the delivered target: %+v", cluster.Status.Upgrade)
	}
}

func TestAmbiguousPinPreservesActiveTargetUntilResolved(t *testing.T) {
	ctx := t.Context()
	cluster := newExampleCluster("example", exampleChannel, "13")
	channel := newExampleChannel(exampleChannel, "14", exampleVersions())
	s := upgradeTimeline{db: exampleClient(t, cluster, channel), cluster: cluster, now: exampleEpoch}
	s.restart()
	claims, _ := s.reconcile(t)
	original := claims[string(cluster.UID)]
	if original.Target != exampleRelease("14") {
		t.Fatalf("expected an active upgrade to 4.20.14, got %+v", original)
	}

	// The catalog can become ambiguous after the API accepts a valid pin.
	s.action(t, "pin:15")
	pinned := exampleRelease("15")
	conflict := newExampleChannel("fast-4.20", "14", []api.ChannelRelease{{Version: pinned.Version, Image: "another-image"}})
	if err := s.db.Create(ctx, conflict); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(time.Second)
	claims, metrics := s.reconcile(t)
	if !sameUpgrade(claims[string(cluster.UID)], original) || cluster.Status.Upgrade == nil ||
		!sameUpgrade(*cluster.Status.Upgrade, original) || cluster.Spec.HostedCluster.Release.Image != original.Target.Image {
		t.Fatalf("ambiguous pin changed the upgrade: claim=%+v status=%+v image=%q", claims, cluster.Status.Upgrade, cluster.Spec.HostedCluster.Release.Image)
	}
	if metrics["seaplane_cluster_upgrade_target_unresolved/"] != 1 {
		t.Fatal("expected an unresolved target while the channels disagree")
	}

	if err := s.db.Delete(ctx, conflict); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(time.Second)
	claims, metrics = s.reconcile(t)
	current := claims[string(cluster.UID)]
	if len(claims) != 1 || current.ManagementCluster != original.ManagementCluster || current.Target != pinned ||
		current.PinVersion != pinned.Version || cluster.Spec.HostedCluster.Release.Image != pinned.Image ||
		cluster.Status.Upgrade == nil || !sameUpgrade(*cluster.Status.Upgrade, current) {
		t.Fatalf("resolved pin did not replace the target in its slot: claim=%+v status=%+v", claims, cluster.Status.Upgrade)
	}
	if metrics["seaplane_cluster_upgrade_target_unresolved/"] != 0 {
		t.Fatal("unresolved target remained after the channels agreed")
	}
}

func TestUpgradeFollowsControlPlaneInsteadOfGuest(t *testing.T) {
	target := exampleRelease("14")
	previous := exampleRelease("13")
	at := metav1.NewTime(exampleEpoch)
	hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{Generation: 2}}
	hc.Spec.Release.Image = target.Image
	hc.Status.Conditions = []metav1.Condition{
		{Type: "Available", Status: metav1.ConditionTrue, ObservedGeneration: hc.Generation, LastTransitionTime: at},
	}
	hc.Status.Version = &hypershift.ClusterVersionStatus{
		History: []configv1.UpdateHistory{{State: configv1.CompletedUpdate, Version: target.Version, Image: target.Image, CompletionTime: &at}},
	}
	status := api.ClusterStatus{
		Version:          previous.Version,
		CompletedRelease: &api.CompletedRelease{ChannelRelease: previous, Healthy: true},
		Upgrade:          &api.ClusterUpgrade{Target: target, TargetedAt: at},
	}
	observeClusterRelease(&status, hc)
	if status.CompletedRelease != nil || status.Version != previous.Version {
		t.Fatalf("guest completion alone advanced the control plane: %+v", status)
	}

	hc.Status.ControlPlaneVersion = hypershift.ControlPlaneVersionStatus{
		ObservedGeneration: 7, // HostedControlPlane and HostedCluster generations are independent.
		History: []hypershift.ControlPlaneUpdateHistory{
			{State: configv1.PartialUpdate, Version: target.Version, Image: target.Image},
			{State: configv1.CompletedUpdate, Version: previous.Version, Image: previous.Image, CompletionTime: at},
		},
	}
	status.Version = ""
	observeClusterRelease(&status, hc)
	if status.Version != previous.Version || status.CompletedRelease != nil || observeUpgrade(&status, 2, exampleEpoch, time.Minute) {
		t.Fatalf("partial control plane rollout started soaking: %+v", status)
	}

	hc.Status.Version.History[0].State = configv1.PartialUpdate
	hc.Status.Version.History[0].CompletionTime = nil
	head := &hc.Status.ControlPlaneVersion.History[0]
	head.State = configv1.CompletedUpdate
	observeClusterRelease(&status, hc)
	if status.CompletedRelease != nil {
		t.Fatal("accepted a control plane completion with no timestamp")
	}
	head.CompletionTime = metav1.NewTime(exampleEpoch.Add(time.Minute))
	observeClusterRelease(&status, hc)
	if status.Version != target.Version || !observeUpgrade(&status, 2, head.CompletionTime.Time, time.Minute) ||
		!head.CompletionTime.Equal(status.Upgrade.SuccessfulAt) || status.Upgrade.SoakedAt != nil {
		t.Fatalf("control plane completion did not start the soak while the guest was updating: %+v", status.Upgrade)
	}
}

func TestHostedClusterHealthRequiresCurrentConditions(t *testing.T) {
	at := metav1.NewTime(exampleEpoch)
	for _, generations := range [][2]int64{{1, 2}, {2, 1}, {2, 2}} {
		hc := &hypershift.HostedCluster{ObjectMeta: metav1.ObjectMeta{Generation: 2}}
		hc.Status.ControlPlaneVersion = hypershift.ControlPlaneVersionStatus{
			History: []hypershift.ControlPlaneUpdateHistory{{Version: "4.20.14", Image: "image", State: configv1.CompletedUpdate, CompletionTime: at}},
		}
		hc.Status.Conditions = []metav1.Condition{
			{Type: "Available", ObservedGeneration: generations[0], Status: metav1.ConditionTrue, LastTransitionTime: at},
			{Type: "Degraded", ObservedGeneration: generations[1], Status: metav1.ConditionFalse, LastTransitionTime: at},
		}
		var status api.ClusterStatus
		observeClusterRelease(&status, hc)
		wantHealthy := generations[0] == 2 && generations[1] == 2
		if status.CompletedRelease == nil || status.CompletedRelease.Healthy != wantHealthy {
			t.Fatalf("condition generations %v: got %+v, want healthy=%t", generations, status.CompletedRelease, wantHealthy)
		}
	}
}

func TestPinBackToPriorReleaseRequiresApplyAcknowledgement(t *testing.T) {
	target := exampleRelease("13")
	targeted := metav1.NewTime(exampleEpoch)
	previous := metav1.NewTime(exampleEpoch.Add(-time.Hour))
	status := api.ClusterStatus{
		Version: target.Version,
		Upgrade: &api.ClusterUpgrade{Target: target, PinVersion: target.Version, TargetedAt: targeted},
		CompletedRelease: &api.CompletedRelease{
			ChannelRelease: target, ObservedGeneration: 2, Healthy: true, CompletedAt: &previous, HealthySince: &previous, AppliedClusterGeneration: 3,
		},
	}
	if observeUpgrade(&status, 5, exampleEpoch.Add(time.Minute), time.Minute) || status.Upgrade.SuccessfulAt != nil {
		t.Fatal("old completion started soaking the retargeted attempt")
	}
	status.CompletedRelease.AppliedClusterGeneration = 5
	if !observeUpgrade(&status, 5, exampleEpoch, time.Minute) || !targeted.Equal(status.Upgrade.HealthySince) || status.Upgrade.SoakedAt != nil {
		t.Fatalf("an acknowledged no-op apply should start the new soak: %+v", status.Upgrade)
	}
}

func TestUpgradeSlotsAreIndependentPerManagementCluster(t *testing.T) {
	ctx := t.Context()
	channel := newExampleChannel(exampleChannel, "15", exampleVersions())
	a := newExampleCluster("a", exampleChannel, "13")
	b := newExampleCluster("b", exampleChannel, "13")
	c := newExampleCluster("c", exampleChannel, "13")
	c.Status.PlacementRef.ManagementCluster = "mc02"
	unplaced := newExampleCluster("unplaced", exampleChannel, "13")
	unplaced.Status.PlacementRef = nil
	unplaced.Labels[api.PinVersionLabel] = exampleRelease("14").Version
	db := exampleClient(t, channel, a, b, c, unplaced)
	reconcile := func() map[string]api.ClusterUpgrade {
		t.Helper()
		r := UpgradeReconciler{Client: db, MaxConcurrent: 1, Clock: func() time.Time { return exampleEpoch }}
		if err := r.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		claims, err := r.Reservations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return claims
	}

	// UID ordering puts b ahead of c, but only mc01 is full.
	claims := reconcile()
	if len(claims) != 2 || claims["a"].ManagementCluster != "mc01" || claims["c"].ManagementCluster != "mc02" {
		t.Fatalf("want a and c on separate management clusters, got %+v", claims)
	}
	if err := db.Delete(ctx, a); err != nil {
		t.Fatal(err)
	}
	// A restarted scheduler can retire a's orphaned claim without looking up its placement.
	after := reconcile()
	if len(after) != 2 || after["b"].ManagementCluster != "mc01" || !sameUpgrade(after["c"], claims["c"]) {
		t.Fatalf("orphan cleanup should free only the mc01 slot, got %+v", after)
	}
}

func TestConcurrentSchedulersShareOneUpgradeSlot(t *testing.T) {
	ctx := t.Context()
	channel := newExampleChannel(exampleChannel, "14", exampleVersions())
	a := newExampleCluster("a", exampleChannel, "13")
	b := newExampleCluster("b", exampleChannel, "13")
	db := exampleClient(t, channel, a, b)

	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() {
			r := UpgradeReconciler{Client: db, MaxConcurrent: 1, Clock: func() time.Time { return exampleEpoch }}
			if err := r.Reconcile(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()

	claims, err := (&UpgradeReconciler{Client: db}).Reservations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Fatalf("want exactly one reservation, got %+v", claims)
	}
	// Either queue write may win. Only the slot holder may change its image.
	for _, cluster := range []*api.Cluster{a, b} {
		if err := db.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
			t.Fatal(err)
		}
		claim, held := claims[string(cluster.UID)]
		want := exampleRelease("13")
		if held {
			want = exampleRelease("14")
		}
		if cluster.Spec.HostedCluster.Release.Image != want.Image || held != (cluster.Status.Upgrade != nil) ||
			(held && !sameUpgrade(*cluster.Status.Upgrade, claim)) {
			t.Fatalf("%s: slot held=%t, image=%q, status=%+v", cluster.Name, held, cluster.Spec.HostedCluster.Release.Image, cluster.Status.Upgrade)
		}
	}
}

func TestEUSUpgradeSurvivesRestartAndGetsNextSlot(t *testing.T) {
	ctx := t.Context()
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
	destination.Status.Conditions = []metav1.Condition{{Type: api.ChannelAllowed, Status: metav1.ConditionFalse}}
	cluster := func(name string) *api.Cluster {
		result := &api.Cluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "account", UID: types.UID(name)}}
		result.Spec.Channel = destination.Name
		result.Spec.HostedCluster.Release.Image = initial.Image
		result.Status = api.ClusterStatus{
			Phase: api.ClusterPhaseReady, Version: initial.Version,
			PlacementRef:     &api.PlacementReference{ManagementCluster: "mc01"},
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
	run(start())
	check(firstCluster, initial.Image)
	check(queued, initial.Image)
	destination.Status.Conditions = nil
	if err := db.Status().Update(ctx, destination); err != nil {
		t.Fatal(err)
	}
	run(start())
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
	observeUpgrade(&status, 1, now, time.Minute)
	if status.Upgrade.SuccessfulAt != nil {
		t.Fatal("an earlier completion matched the new target")
	}
	status.CompletedRelease.CompletedAt = &targeted
	status.CompletedRelease.HealthySince = &targeted
	observeUpgrade(&status, 1, now, time.Minute)
	status.CompletedRelease.Healthy = false
	observeUpgrade(&status, 1, now.Add(30*time.Second), time.Minute)
	status.CompletedRelease.Healthy = true
	now = now.Add(time.Minute)
	recoveredAt := metav1.NewTime(now.Add(-15 * time.Second))
	status.CompletedRelease.HealthySince = &recoveredAt
	observeUpgrade(&status, 1, now, time.Minute)
	if status.Upgrade.SoakedAt != nil || !status.Upgrade.HealthySince.Equal(&recoveredAt) {
		t.Fatalf("soak did not restart on recovery: %+v", status.Upgrade)
	}
	observeUpgrade(&status, 1, now.Add(time.Minute), time.Minute)
	if status.Upgrade.SoakedAt == nil || !status.Upgrade.SoakedAt.Equal(&metav1.Time{Time: recoveredAt.Add(time.Minute)}) {
		t.Fatal("a full soak after recovery did not complete")
	}
}
