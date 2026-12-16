package controller

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Actions are keyed by checkpoint because the Event column is prose. Expected
// conditions, slot occupancy and metric values come directly from the tables.
var timelineActions = map[string]string{
	"T1@30s":  "healthy:14",
	"T2@120s": "healthy:14",
	"T4@30s":  "healthy:14", "T4@45s": "unhealthy", "T4@75s": "recover",
	"T5@30s": "healthy:14", "T5@40s": "unhealthy", "T5@50s": "recover", "T5@100s": "unhealthy", "T5@110s": "recover",
	"T6@20s": "stop", "T6@50s": "restart", "T6@60s": "healthy:14",
	"T7@20s": "stop", "T7@30s": "healthy:14", "T7@50s": "restart",
	"T8@20s": "default:15", "T8@30s": "healthy:14",
	"T9@20s": "exclude:14", "T9@30s": "healthy:14",
	"T10@60s": "exclude:14", "T10@300s": "healthy:14",
	"T11@60s": "pin:15", "T11@120s": "healthy:15",
	"T12@30s": "healthy:14", "T12@40s": "unhealthy", "T12@60s": "pin:13", "T12@90s": "healthy:13", "T12@200s": "unpin",
	"T13@60s": "pin:13",
	"T14@20s": "unpin", "T14@30s": "healthy:15",
	"T15@30s": "healthy:13",
	"T16@60s": "delete", "T16@120s": "finish deletion", "T16@150s": "restart",
	"T17@20s": "disable", "T17@30s": "healthy:14", "T17@100s": "default:15", "T17@120s": "pin:15",
	"T18@30s": "healthy:14", "T18@40s": "pin:13", "T18@45s": "pin:14",
	"T19@20s": "pin:99", "T19@30s": "healthy:14",
}

type upgradeTimeline struct {
	db      client.Client
	channel *api.Channel
	cluster *api.Cluster
	now     time.Time
	r       *UpgradeReconciler
	reg     *prometheus.Registry
}

func newExampleChannel(name, patch string, releases []api.ChannelRelease) *api.Channel {
	target := exampleRelease(patch)
	return &api.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace},
		Status:     api.ChannelStatus{Default: &target, Releases: releases},
	}
}

func newExampleCluster(name, channel, patch string) *api.Cluster {
	running := exampleRelease(patch)
	c := &api.Cluster{ObjectMeta: metav1.ObjectMeta{
		Name: name, UID: types.UID(name), Namespace: "account", Labels: map[string]string{},
	}}
	c.Spec.Channel = channel
	c.Spec.HostedCluster.Release.Image = running.Image
	installed := metav1.NewTime(exampleEpoch.Add(-time.Hour))
	c.Status = api.ClusterStatus{
		Phase: api.ClusterPhaseReady, Version: running.Version,
		PlacementRef:     &api.PlacementReference{ManagementCluster: "mc01"},
		CompletedRelease: &api.CompletedRelease{ChannelRelease: running, Healthy: true, CompletedAt: &installed, HealthySince: &installed},
		Conditions:       []metav1.Condition{{Type: "Available", Status: metav1.ConditionTrue}},
	}
	return c
}

func (s *upgradeTimeline) restart() {
	s.r = &UpgradeReconciler{Client: s.db, MaxConcurrent: 1, MinReady: time.Minute,
		SuccessfulTimeout: 45 * time.Second, Clock: func() time.Time { return s.now }}
	s.reg = prometheus.NewRegistry()
	s.r.Metrics = NewUpgradeMetrics(s.reg)
}

func (s *upgradeTimeline) action(t *testing.T, action string) {
	t.Helper()
	ctx := t.Context()
	name, patch, _ := strings.Cut(action, ":")
	switch name {
	case "stop":
		s.r = nil
	case "restart":
		s.restart()
	case "default", "exclude":
		if name == "exclude" {
			s.channel.Status.ExcludedVersions = []string{exampleRelease(patch).Version}
			patch = "13"
		}
		release := exampleRelease(patch)
		s.channel.Status.Default = &release
		if err := s.db.Status().Update(ctx, s.channel); err != nil {
			t.Fatal(err)
		}
	case "healthy", "unhealthy", "recover":
		at := metav1.NewTime(s.now)
		if name == "healthy" {
			release := exampleRelease(patch)
			s.cluster.Status.Version = release.Version
			s.cluster.Status.CompletedRelease = &api.CompletedRelease{ChannelRelease: release, CompletedAt: &at, Healthy: true, HealthySince: &at}
		} else {
			s.cluster.Status.CompletedRelease.Healthy = name == "recover"
			s.cluster.Status.CompletedRelease.HealthySince = nil
			if name == "recover" {
				s.cluster.Status.CompletedRelease.HealthySince = &at
			}
		}
		if err := s.db.Status().Update(ctx, s.cluster); err != nil {
			t.Fatal(err)
		}
	case "pin", "unpin", "disable", "finish deletion":
		switch name {
		case "pin":
			if s.cluster.Labels == nil {
				s.cluster.Labels = make(map[string]string)
			}
			s.cluster.Labels[api.PinVersionLabel] = exampleRelease(patch).Version
		case "unpin":
			delete(s.cluster.Labels, api.PinVersionLabel)
		case "disable":
			s.cluster.Spec.DisableUpgrades = true
		case "finish deletion":
			s.cluster.Finalizers = nil
		}
		if err := s.db.Update(ctx, s.cluster); err != nil {
			t.Fatal(err)
		}
		if name == "finish deletion" {
			var remaining api.Cluster
			if err := s.db.Get(ctx, client.ObjectKeyFromObject(s.cluster), &remaining); !apierrors.IsNotFound(err) {
				t.Fatalf("expected the cluster to be deleted after clearing finalizers, got %v", err)
			}
			s.cluster = nil
		}
	case "delete":
		if err := s.db.Delete(ctx, s.cluster); err != nil {
			t.Fatal(err)
		}
	case "":
	default:
		t.Fatalf("unknown action %q", action)
	}
}

func (s *upgradeTimeline) reconcile(t *testing.T) (map[string]api.ClusterUpgrade, map[string]float64) {
	t.Helper()
	if s.r != nil {
		if err := s.r.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if s.cluster != nil {
		if err := s.db.Get(t.Context(), client.ObjectKeyFromObject(s.cluster), s.cluster); err != nil {
			t.Fatal(err)
		}
	}
	_, reservations, err := (&UpgradeReconciler{Client: s.db}).readCapacity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if s.r == nil {
		return reservations, nil
	}
	return reservations, upgradeExampleMetrics(t, s.reg)
}

func exampleConditions(c *api.Cluster) string {
	if c == nil {
		return "–"
	}
	var got []string
	names := []string{"Targeted", "Successful", "Soaked"}
	for i, typ := range []string{api.TargetedForUpgrade, api.UpgradeSuccessful, api.UpgradeSuccessfulSoak} {
		if condition := latestExampleCondition(c.Status.Conditions, typ); condition != nil && condition.Status == metav1.ConditionTrue {
			got = append(got, names[i]+"("+strings.TrimPrefix(condition.Message, "4.20.")+")")
		}
	}
	return strings.Join(got, ", ")
}

func latestExampleCondition(conditions []metav1.Condition, kind string) *metav1.Condition {
	var newest *metav1.Condition
	for i := range conditions {
		condition := &conditions[i]
		if condition.Type == kind && (newest == nil || !condition.LastTransitionTime.Before(&newest.LastTransitionTime)) {
			newest = condition
		}
	}
	return newest
}

func TestUpgradeDesignTimelines(t *testing.T) {
	document := upgradeExampleDocument(t)
	if !strings.Contains(document, "`minReadyDuration` = 60s, `upgradeSuccessfulTimeout` = 45s") {
		t.Fatal("update the timeline clock configuration to match the design examples")
	}
	timelines := make(map[string][]upgradeExampleRow)
	checkpoints := make(map[string]int)
	for _, row := range upgradeExampleRows(t, document) {
		if !strings.HasPrefix(row.table, "T") || len(row.cells) != 8 {
			continue
		}
		timelines[row.table] = append(timelines[row.table], row)
		key := row.table + "@" + row.cells[0]
		if strings.HasPrefix(row.cells[1], "Alternative:") {
			key += "/cap"
		}
		checkpoints[key]++
	}
	for key := range timelineActions {
		if checkpoints[key] == 0 {
			t.Errorf("no checkpoint for timeline action %s", key)
		}
	}
	if checkpoints["T8@100s"] != 1 || checkpoints["T8@100s/cap"] != 1 {
		t.Fatal("T8 needs one free-slot and one at-capacity outcome at 100s")
	}
	for i := 1; i <= len(timelines); i++ {
		id := "T" + strconv.Itoa(i)
		rows := timelines[id]
		if len(rows) == 0 || rows[0].cells[0] != "0s" {
			t.Fatalf("%s missing its initial checkpoint", id)
		}
		t.Run(id, func(t *testing.T) {
			runUpgradeTimeline(t, id, rows, false)
			if id == "T8" {
				t.Run("cap", func(t *testing.T) { runUpgradeTimeline(t, id, rows, true) })
			}
		})
	}
}

func runUpgradeTimeline(t *testing.T, id string, rows []upgradeExampleRow, capBranch bool) {
	t.Helper()
	c := newExampleCluster("example", exampleChannel, "13")
	channel := newExampleChannel(exampleChannel, "14", exampleVersions())
	if slices.Contains([]string{"T9", "T10", "T16"}, id) {
		channel.Status.Releases = channel.Status.Releases[:2]
	}
	if id == "T14" {
		c.Labels[api.PinVersionLabel] = exampleRelease("15").Version
	}
	if id == "T16" {
		c.Finalizers = []string{"example.test/cleanup"}
	}
	s := upgradeTimeline{cluster: c, channel: channel, db: exampleClient(t, c, channel), now: exampleEpoch}
	s.restart()
	for _, row := range rows {
		at, event, conditions, slot := row.cells[0], row.cells[1], row.cells[2], row.cells[3]
		key := id + "@" + at
		if key == "T8@100s" && strings.HasPrefix(event, "Alternative:") != capBranch {
			continue
		}
		elapsed := 7 * 24 * time.Hour
		if at != "7d" {
			var err error
			elapsed, err = time.ParseDuration(at)
			if err != nil {
				t.Fatal(err)
			}
		}
		s.now = exampleEpoch.Add(elapsed)
		s.action(t, timelineActions[key])
		if key == "T13@60s" || key == "T18@45s" {
			// These checkpoints include fresh confirmation that the cluster
			// is still healthy on the payload it just pinned back to.
			s.reconcile(t)
			if s.cluster.Status.Upgrade.SuccessfulAt != nil {
				t.Fatal("the prior release report started the new soak")
			}
			s.cluster.Generation++
			if err := s.db.Update(t.Context(), s.cluster); err != nil {
				t.Fatal(err)
			}
			s.cluster.Status.CompletedRelease.AppliedClusterGeneration = s.cluster.Generation
			if err := s.db.Status().Update(t.Context(), s.cluster); err != nil {
				t.Fatal(err)
			}
		}
		if capBranch && at == "90s" {
			s.addTimelineCompetitor(t)
		}
		reservations, metrics := s.reconcile(t)
		checkTimelineConditions(t, s.cluster, key, conditions, row.cells[7], elapsed)
		gotSlot := "free"
		if _, ok := reservations["example"]; ok {
			gotSlot = "held"
		}
		if gotSlot != slot {
			t.Errorf("%s slot = %s, want %s (%s)", key, gotSlot, slot, row.cells[7])
		}
		if capBranch && at == "100s" {
			if _, held := reservations["competing"]; !held {
				t.Error("T8 alternative did not reach the management cluster cap")
			}
		}
		if id == "T19" {
			warn := elapsed >= 20*time.Second
			if (metrics["seaplane_cluster_upgrade_pin_unknown/"] == 1) != warn {
				t.Errorf("%s unknown-pin warning present = %t, want %t", key, !warn, warn)
			}
		}
		checkTimelineMetrics(t, key, metrics, row.cells[4:7])
		t.Logf("%s checked %s", key, row.cells[7])
	}
}

func (s *upgradeTimeline) addTimelineCompetitor(t *testing.T) {
	t.Helper()
	// A cluster in a different channel wins this slot as 14 soaks.
	otherChannel := newExampleChannel("fast-4.20", "16", nil)
	otherCluster := newExampleCluster("competing", otherChannel.Name, "13")
	channelStatus, clusterStatus := otherChannel.Status, otherCluster.Status
	for _, object := range []client.Object{otherChannel, otherCluster} {
		if err := s.db.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	otherChannel.Status, otherCluster.Status = channelStatus, clusterStatus
	for _, object := range []client.Object{otherChannel, otherCluster} {
		if err := s.db.Status().Update(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
}

func checkTimelineConditions(t *testing.T, cluster *api.Cluster, key, conditions, rules string, elapsed time.Duration) {
	t.Helper()
	if cluster != nil {
		seen := make(map[string]bool)
		for _, condition := range cluster.Status.Conditions {
			switch condition.Type {
			case api.TargetedForUpgrade, api.UpgradeSuccessful, api.UpgradeSuccessfulSoak:
				if seen[condition.Type] {
					t.Errorf("%s L4: duplicate condition %s", key, condition.Type)
				}
				seen[condition.Type] = true
			}
		}
	}
	if got := exampleConditions(cluster); got != conditions {
		t.Errorf("%s conditions = %s, want %s (%s)", key, got, conditions, rules)
	}
	if cluster != nil && cluster.Status.Upgrade != nil {
		target := cluster.Status.Upgrade.Target
		if cluster.Spec.HostedCluster.Release.Image != target.Image {
			t.Errorf("%s desired image = %s, want %s", key, cluster.Spec.HostedCluster.Release.Image, target.Image)
		}
		var wantSuccessfulAt time.Duration
		switch key {
		case "T7@50s":
			wantSuccessfulAt = 30 * time.Second
		case "T13@60s", "T18@45s":
			wantSuccessfulAt = elapsed
		}
		if wantSuccessfulAt != 0 {
			success := latestExampleCondition(cluster.Status.Conditions, api.UpgradeSuccessful)
			if success == nil || !success.LastTransitionTime.Time.Equal(exampleEpoch.Add(wantSuccessfulAt)) {
				t.Errorf("%s Successful condition = %+v, want time %s", key, success, wantSuccessfulAt)
			}
		}
	}
}

var timelineMetricCell = regexp.MustCompile(`^(?:[0-9]+:)?[01]$`)

func checkTimelineMetrics(t *testing.T, key string, metrics map[string]float64, cells []string) {
	t.Helper()
	soleTarget := "14"
	if strings.HasPrefix(key, "T14@") {
		soleTarget = "15"
	}
	for i, name := range []string{"stuck", "soak_stuck", "started"} {
		cell := cells[i]
		if cell == "–" {
			if metrics != nil {
				t.Errorf("%s %s emitted while controller was down", key, name)
			}
			continue
		}
		prefix := "seaplane_channel_upgrades_" + name + "/"
		expected := make(map[string]string)
		for metric := range metrics {
			if version, ok := strings.CutPrefix(metric, prefix); ok {
				expected[version] = "0"
			}
		}
		for _, pair := range strings.Fields(cell) {
			if !timelineMetricCell.MatchString(pair) {
				t.Fatalf("%s unsupported %s expectation %q", key, name, cell)
			}
			if patch, value, explicit := strings.Cut(pair, ":"); explicit {
				expected["4.20."+patch] = value
			} else if pair == "1" {
				expected["4.20."+soleTarget] = pair
			} else {
				for version := range expected {
					expected[version] = "0"
				}
			}
		}
		for version, want := range expected {
			got := fmt.Sprint(metrics[prefix+version])
			if got != want {
				t.Errorf("%s %s %s = %s, want %s", key, name, version, got, want)
			}
		}
	}
}
