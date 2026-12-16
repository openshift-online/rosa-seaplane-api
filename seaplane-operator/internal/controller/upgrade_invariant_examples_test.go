package controller

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// I9 and I16 are covered by the Channel publish assertions in TestUpgradeDesignDefault.
func TestUpgradeDesignDefaultInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(20, 14))
	for trial := range 300 {
		var releases []api.ChannelRelease
		var excluded []string
		proof := make(map[string]PromotionEvidence)
		listed := make(map[string]metav1.Time)
		for i := range rng.IntN(10) {
			if rng.IntN(5) == 0 {
				continue
			}
			release := exampleRelease(strconv.Itoa(10 + i))
			releases = append(releases, release)
			listed[release.Version] = metav1.NewTime(exampleEpoch.Add(-time.Duration(rng.IntN(8)) * 24 * time.Hour))
			if rng.IntN(4) == 0 {
				excluded = append(excluded, release.Version)
			}
			if rng.IntN(4) != 0 {
				proof[release.Version] = PromotionEvidence{Image: release.Image, Passed: rng.IntN(4) != 0}
			}
		}
		z, days := rng.IntN(5), rng.IntN(6)
		floor := ""
		if rng.IntN(2) == 0 {
			floor = exampleRelease(strconv.Itoa(10 + rng.IntN(10))).Version
		}
		status := api.ChannelStatus{Releases: releases, ExcludedVersions: excluded, ListedSince: listed}
		target, page := chooseDefaultRelease(status, proof, z, days, floor, exampleEpoch, false, false)
		if want := floor != "" && (target == nil || target.Version < floor); page != want {
			t.Fatalf("trial %d I12: floor %s, selected %+v, page = %t, want %t", trial, floor, target, page, want)
		}
		if target != nil {
			if slices.Contains(excluded, target.Version) {
				t.Fatalf("trial %d I10: selected excluded release %s", trial, target.Version)
			}
			if evidence, exists := proof[target.Version]; (exists && !evidence.Passed) || (!exists && target.Version != floor) {
				t.Fatalf("trial %d I11: selected %s without usable evidence", trial, target.Version)
			}
			if floor == "" {
				newest, chosen := releases[len(releases)-1].Version, target.Version
				if exampleInt(t, chosen[5:]) > exampleInt(t, newest[5:])-z {
					t.Fatalf("trial %d I13: selected %s above Z-offset %d of %v", trial, target.Version, z, releases)
				}
				if listed[target.Version].After(exampleEpoch.Add(-time.Duration(days) * 24 * time.Hour)) {
					t.Fatalf("trial %d I14: selected %s before the %d-day delay", trial, target.Version, days)
				}
			}
		}
		// All generated patches are two digits, so lexical order is numeric.
		later, _ := chooseDefaultRelease(status, proof, z, days+1, floor, exampleEpoch, false, false)
		if later != nil && (target == nil || later.Version > target.Version) {
			t.Fatalf("trial %d I15: increasing day-offset selected %v after %v", trial, later, target)
		}
	}
}

func TestUpgradeDesignFleetInvariants(t *testing.T) {
	for seed := uint64(1); seed <= 8; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			runUpgradeInvariantFleet(t, rand.New(rand.NewPCG(20, seed)))
		})
	}
}

func runUpgradeInvariantFleet(t *testing.T, rng *rand.Rand) {
	t.Helper()
	ctx := t.Context()
	channel := newExampleChannel(exampleChannel, "15", exampleVersions())
	objects := []client.Object{channel}
	for i := range 8 {
		cluster := newExampleCluster(fmt.Sprintf("cluster-%d", i), exampleChannel, "13")
		cluster.Status.PlacementRef.ManagementCluster = fmt.Sprintf("mc%d", i/4)
		if i%2 == 0 {
			cluster.Labels[api.PinVersionLabel] = exampleRelease("14").Version
		}
		objects = append(objects, cluster)
	}
	s := upgradeTimeline{channel: channel, db: exampleClient(t, objects...), now: exampleEpoch}
	s.restart()
	s.r.MaxConcurrent = 1 + rng.IntN(3)
	claims := make(map[string]api.ClusterUpgrade)
	var fleet api.ClusterList
	starts := make(map[string]float64)
	for tick := range 45 {
		s.now = s.now.Add(15 * time.Second)
		if rng.IntN(5) == 0 {
			target := exampleVersions()[rng.IntN(3)]
			channel.Status.Default = &target
			if err := s.db.Status().Update(ctx, channel); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.db.List(ctx, &fleet); err != nil {
			t.Fatal(err)
		}
		changeInvariantFleet(t, &s, fleet.Items, claims, rng)
		previous := claims
		before := make(map[string]api.Cluster, len(fleet.Items))
		for _, cluster := range fleet.Items {
			before[string(cluster.UID)] = cluster
		}
		// Rotate the conflicting cluster and check the same invariants after retry.
		if tick%3 == 0 {
			s.r.Client = conflictOnClusterStatus(s.db, &fleet.Items[tick%len(fleet.Items)])
			s.reconcile(t)
			s.r.Client = s.db
		}
		claims, _ = s.reconcile(t)
		used := make(map[string]int)
		for uid, claim := range claims {
			mc := before[uid].Status.PlacementRef.ManagementCluster
			used[mc]++
			if claim.ManagementCluster != mc || used[mc] > s.r.MaxConcurrent {
				t.Fatalf("tick %d I1: %s claimed %s, placement %s has %d reservations at cap %d", tick, uid, claim.ManagementCluster, mc, used[mc], s.r.MaxConcurrent)
			}
		}
		if err := s.db.List(ctx, &fleet); err != nil {
			t.Fatal(err)
		}
		checkInvariantFleetClaims(t, tick, fleet.Items, before, previous, claims)
		stalls := exampleStallSeries(t, s.reg)
		for _, states := range stalls {
			if states == 3 {
				t.Fatalf("tick %d I6: stuck and soak_stuck emitted together: %v", tick, stalls)
			}
		}
		values := upgradeExampleMetrics(t, s.reg)
		for _, release := range exampleVersions() {
			key := "seaplane_channel_upgrades_started/" + release.Version
			if values[key] < starts[key] {
				t.Fatalf("tick %d I7: %s fell from %g to %g", tick, key, starts[key], values[key])
			}
		}
		starts = values
		if tick%5 == 0 {
			capacity := s.r.MaxConcurrent
			var history api.IndexList
			if err := s.db.List(ctx, &history, client.InNamespace(upgradeStartsNamespace)); err != nil {
				t.Fatal(err)
			}
			s.restart()
			s.r.MaxConcurrent = capacity
			s.r.Metrics.setFleet(fleet.Items, []api.Channel{*channel}, nil, nil, s.now, s.r.SuccessfulTimeout)
			if err := s.r.Metrics.setStartCounts(history.Items); err != nil {
				t.Fatal(err)
			}
			if restarted := exampleStallSeries(t, s.reg); !reflect.DeepEqual(stalls, restarted) {
				t.Fatalf("tick %d I8: restart changed stalls from %v to %v", tick, stalls, restarted)
			}
			for _, release := range exampleVersions() {
				key := "seaplane_channel_upgrades_started/" + release.Version
				if after := upgradeExampleMetrics(t, s.reg)[key]; after != starts[key] {
					t.Fatalf("tick %d I8: restart changed %s from %g to %g", tick, key, starts[key], after)
				}
			}
		}
	}
}

func changeInvariantFleet(t *testing.T, s *upgradeTimeline, fleet []api.Cluster, claims map[string]api.ClusterUpgrade, rng *rand.Rand) {
	t.Helper()
	ctx := t.Context()
	for i := range fleet {
		c := &fleet[i]
		specChanged := false
		if rng.IntN(12) == 0 {
			if c.Labels == nil {
				c.Labels = make(map[string]string)
			}
			if c.Labels[api.PinVersionLabel] != "" {
				delete(c.Labels, api.PinVersionLabel)
			} else {
				c.Labels[api.PinVersionLabel] = exampleVersions()[rng.IntN(3)].Version
			}
			specChanged = true
		}
		if rng.IntN(10) == 0 {
			c.Spec.DisableUpgrades = !c.Spec.DisableUpgrades
			specChanged = true
		}
		if specChanged {
			if err := s.db.Update(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		active, reserved := claims[string(c.UID)]
		if !reserved {
			if rng.IntN(7) == 0 {
				c.Status.CompletedRelease.Healthy = !c.Status.CompletedRelease.Healthy
				if err := s.db.Status().Update(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		at := metav1.NewTime(s.now)
		feedback := c.Status.CompletedRelease
		if feedback == nil || feedback.ChannelRelease != active.Target || !feedback.Healthy {
			if rng.IntN(3) == 0 {
				c.Status.Version = active.Target.Version
				c.Status.CompletedRelease = &api.CompletedRelease{ChannelRelease: active.Target, CompletedAt: &at, HealthySince: &at, Healthy: true}
			}
		} else if rng.IntN(5) == 0 {
			feedback.Healthy = false
			feedback.HealthySince = nil
		}
		if err := s.db.Status().Update(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
}

func checkInvariantFleetClaims(t *testing.T, tick int, fleet []api.Cluster, before map[string]api.Cluster, previous, claims map[string]api.ClusterUpgrade) {
	t.Helper()
	for _, cluster := range fleet {
		uid := string(cluster.UID)
		claim, reserved := claims[uid]
		upgrade := cluster.Status.Upgrade
		targeted := latestExampleCondition(cluster.Status.Conditions, api.TargetedForUpgrade)
		if reserved != (upgrade != nil && upgrade.SoakedAt == nil) || reserved &&
			(targeted == nil || targeted.Message != claim.Target.Version || !sameUpgrade(*upgrade, claim)) {
			t.Fatalf("tick %d I2: reservation and active target disagree for %s", tick, uid)
		}
		if old, wasReserved := previous[uid]; wasReserved {
			soaked := latestExampleCondition(cluster.Status.Conditions, api.UpgradeSuccessfulSoak)
			if !reserved {
				if upgrade == nil || upgrade.SoakedAt == nil || soaked == nil || soaked.Message != old.Target.Version {
					t.Fatalf("tick %d I3: %s left the rollout without soaking %s", tick, uid, old.Target.Version)
				}
			}
			pin := cluster.Labels[api.PinVersionLabel]
			replacedByPin := pin != "" && pin != old.PinVersion && claim.PinVersion == pin && claim.Target.Version == pin
			if reserved && claim.Target != old.Target && !replacedByPin {
				if soaked == nil || soaked.Message != old.Target.Version || !soaked.LastTransitionTime.After(old.TargetedAt.Time) {
					t.Fatalf("tick %d I4: %s changed its active target without a pin or soak", tick, uid)
				}
			}
		}
		if reserved && claim.PinVersion == "" && claim.Target.Version < cluster.Status.Version {
			t.Fatalf("tick %d I5: %s targeted a downgrade from %s to %s", tick, uid, cluster.Status.Version, claim.Target.Version)
		}
		if _, wasReserved := previous[uid]; !wasReserved && reserved && claim.PinVersion == "" {
			checkAutomaticAdmission(t, tick, uid, before, previous, claims)
		}
	}
}

func checkAutomaticAdmission(t *testing.T, tick int, uid string, before map[string]api.Cluster, previous, claims map[string]api.ClusterUpgrade) {
	t.Helper()
	input := before[uid]
	if !input.Status.CompletedRelease.Healthy {
		t.Fatalf("tick %d I25: unhealthy cluster %s started an automatic upgrade", tick, uid)
	}
	if input.Spec.DisableUpgrades {
		t.Fatalf("tick %d I28: cluster %s started an automatic upgrade while disabled", tick, uid)
	}
	for other, waiting := range before {
		if waiting.Status.PlacementRef.ManagementCluster != input.Status.PlacementRef.ManagementCluster {
			continue
		}
		_, alreadyHeld := previous[other]
		_, gotSlot := claims[other]
		pin := waiting.Labels[api.PinVersionLabel]
		if !alreadyHeld && !gotSlot && pin != "" && waiting.Status.Version != pin {
			t.Fatalf("tick %d I26: automatic upgrade passed over waiting pin on %s", tick, other)
		}
	}
}

// Exercise the shared slot when a channel move, exclusion, and deletion
// overlap an EUS walk (I1–I4, I7 and C7–C8).
func TestUpgradeDesignMixedFleet(t *testing.T) {
	stable := newExampleChannel(exampleChannel, "14", exampleVersions())
	fast := newExampleChannel("fast-4.20", "13", exampleVersions())
	intermediate := moveExampleChannel("stable-4.21", "4.21.7")
	destination := moveExampleChannel("eus-4.22", "4.22.1")
	walker := newExampleCluster("walker", stable.Name, "13")
	other := newExampleCluster("other", fast.Name, "13")
	ctx := t.Context()
	db := exampleClient(t, stable, fast, intermediate, destination, walker, other)
	s := upgradeTimeline{db: db, now: exampleEpoch}
	s.restart()
	checkSlot := func(holder *api.Cluster, channel string, release api.ChannelRelease) {
		t.Helper()
		claims, _ := s.reconcile(t)
		if holder == nil {
			if len(claims) != 0 {
				t.Fatalf("want empty capacity, got %+v", claims)
			}
			return
		}
		claim := claims[string(holder.UID)]
		if len(claims) != 1 || claim.Channel != channel || claim.Target != release {
			t.Fatalf("want %s to hold the only slot for %s on %s, got %+v", holder.Name, release.Version, channel, claims)
		}
		if err := db.Get(ctx, client.ObjectKeyFromObject(holder), holder); err != nil {
			t.Fatal(err)
		}
		if holder.Status.Upgrade == nil || !sameUpgrade(*holder.Status.Upgrade, claim) || holder.Spec.HostedCluster.Release.Image != release.Image {
			t.Fatalf("%s: claim, persisted attempt and desired image disagree", holder.Name)
		}
	}

	original := *stable.Status.Default
	checkSlot(walker, stable.Name, original)
	walker.Spec.Channel = destination.Name
	if err := db.Update(ctx, walker); err != nil {
		t.Fatal(err)
	}
	fallback, fastTarget := exampleRelease("13"), exampleRelease("15")
	stable.Status.Default, stable.Status.ExcludedVersions = &fallback, []string{original.Version}
	fast.Status.Default = &fastTarget
	for _, channel := range []*api.Channel{stable, fast} {
		if err := db.Status().Update(ctx, channel); err != nil {
			t.Fatal(err)
		}
	}
	s.now = s.now.Add(time.Second)
	checkSlot(walker, stable.Name, original)
	reportMoveExampleHealth(t, db, walker, original, s.now)
	s.now = s.now.Add(s.r.MinReady)
	checkSlot(other, fast.Name, fastTarget)

	if err := db.Delete(ctx, other); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(time.Second)
	checkSlot(walker, destination.Name, *intermediate.Status.Default)
	if !exampleSeries(t, s.reg, "seaplane_channel_upgrades_started", map[string]string{"channel": fast.Name, "version": fastTarget.Version}) {
		t.Fatal("deleting the fast cluster lost its recorded upgrade start")
	}
	reportMoveExampleHealth(t, db, walker, *intermediate.Status.Default, s.now)
	s.now = s.now.Add(s.r.MinReady)
	checkSlot(walker, destination.Name, *destination.Status.Default)
	reportMoveExampleHealth(t, db, walker, *destination.Status.Default, s.now)
	s.now = s.now.Add(s.r.MinReady)
	checkSlot(nil, "", api.ChannelRelease{})
	if err := db.Get(ctx, client.ObjectKeyFromObject(walker), walker); err != nil {
		t.Fatal(err)
	}
	if walker.Spec.Channel != destination.Name || walker.Status.Version != destination.Status.Default.Version ||
		walker.Status.Upgrade == nil || walker.Status.Upgrade.SoakedAt == nil {
		t.Fatalf("cluster did not settle on the EUS destination: %+v", walker.Status)
	}
}

func exampleStallSeries(t *testing.T, reg *prometheus.Registry) map[[3]string]int {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	stalls := make(map[[3]string]int)
	for _, family := range families {
		var state int
		switch family.GetName() {
		case "seaplane_channel_upgrades_stuck":
			state = 1
		case "seaplane_channel_upgrades_soak_stuck":
			state = 2
		default:
			continue
		}
		for _, metric := range family.Metric {
			labels := make(map[string]string)
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			stalls[[3]string{labels["uuid"], labels["channel"], labels["version"]}] |= state
		}
	}
	return stalls
}
