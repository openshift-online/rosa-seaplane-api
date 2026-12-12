package controller

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func moveExampleChannel(name, version string) *api.Channel {
	return &api.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace},
		Spec:       api.ChannelSpec{RequiredAcknowledgements: []string{"target-ack"}},
		Status: api.ChannelStatus{Default: &api.ChannelRelease{
			Version: version, Image: "quay.example/release:" + version,
		}},
	}
}

func reportMoveExampleHealth(t *testing.T, db client.Client, cluster *api.Cluster, release api.ChannelRelease, at time.Time) {
	t.Helper()
	reported := metav1.NewTime(at)
	cluster.Status.Version = release.Version
	cluster.Status.CompletedRelease = &api.CompletedRelease{ChannelRelease: release, Healthy: true, CompletedAt: &reported, HealthySince: &reported}
	if err := db.Status().Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeDesignEUSWalk(t *testing.T) {
	intermediate := moveExampleChannel("stable-4.21", "4.21.7")
	destination := moveExampleChannel("eus-4.22", "4.22.1")
	cluster := newExampleCluster("example", destination.Name, "13")
	s := upgradeTimeline{
		db:      exampleClient(t, intermediate, destination, cluster),
		cluster: cluster, now: exampleEpoch,
	}
	s.restart()
	targets := map[string]*api.ChannelRelease{intermediate.Name: intermediate.Status.Default, destination.Name: destination.Status.Default}
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "T20" {
			continue
		}
		count++
		at, event, target, running, slot := row.cells[0], row.cells[1], row.cells[2], row.cells[3], row.cells[4]
		elapsed, err := time.ParseDuration(at)
		if err != nil {
			t.Fatal(err)
		}
		s.now = exampleEpoch.Add(elapsed)
		switch {
		case strings.HasPrefix(event, "Channel set"):
		case strings.HasPrefix(event, "Targeted at"):
			s.reconcile(t)
		case strings.HasPrefix(event, "Soaked on"):
			release := *intermediate.Status.Default
			if running == destination.Status.Default.Version {
				release = *destination.Status.Default
			}
			reportMoveExampleHealth(t, s.db, cluster, release, s.now.Add(-time.Minute))
			s.reconcile(t)
		default:
			t.Fatalf("T20 has an unknown event %q", event)
		}
		got := immediateChannelTarget(cluster, targets)
		_, reservations, err := s.r.readCapacity(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if cluster.Spec.Channel != destination.Name || cluster.Status.Version != running ||
			got == nil || !strings.HasPrefix(target, got.Version+",") {
			t.Errorf("T20 %s: channel %s, running %s, target %+v; want running %s and target %s", event, cluster.Spec.Channel, cluster.Status.Version, got, running, target)
		}
		claim, held := reservations[string(cluster.UID)]
		checkpointHeld := held
		if strings.HasPrefix(event, "Soaked on") {
			soaked := latestExampleCondition(cluster.Status.Conditions, api.UpgradeSuccessfulSoak)
			if soaked == nil || soaked.Message != running {
				t.Errorf("T20 %s: missing soak condition for %s", event, running)
			}
			// A continuation may already own the released slot in this pass.
			checkpointHeld = held && claim.Target.Version == running
		}
		if checkpointHeld != (slot == "held") || held && (got == nil || claim.Target != *got || cluster.Spec.HostedCluster.Release.Image != claim.Target.Image) {
			t.Errorf("T20 %s: slot or target differs from the row, want %s and %s", event, slot, target)
		}
	}
	if count == 0 {
		t.Fatal("document has no T20 checkpoints")
	}
}

func TestEUSContinuationRechecksWorkerSkew(t *testing.T) {
	intermediate := moveExampleChannel("stable-4.21", "4.21.7")
	destination := moveExampleChannel("eus-4.22", "4.22.1")
	cluster := newExampleCluster("example", destination.Name, "13")
	// This pool appeared after the channel move was accepted. It is two
	// minors behind the first leg but three behind the final leg.
	pool := &api.NodePool{
		ObjectMeta: metav1.ObjectMeta{Name: "late-pool", Namespace: cluster.Namespace, Labels: map[string]string{api.ClusterUIDLabel: string(cluster.UID)}},
		Status:     api.NodePoolStatus{Version: "4.19.11"},
	}
	s := upgradeTimeline{db: exampleClient(t, intermediate, destination, cluster, pool), cluster: cluster, now: exampleEpoch}
	s.restart()
	reservations, _ := s.reconcile(t)
	if got := reservations[string(cluster.UID)].Target; got != *intermediate.Status.Default {
		t.Fatalf("first leg target = %+v, want %+v", got, *intermediate.Status.Default)
	}
	completedAt := s.now.Add(time.Second)
	reportMoveExampleHealth(t, s.db, cluster, *intermediate.Status.Default, completedAt)
	s.now = completedAt.Add(s.r.MinReady)
	reservations, _ = s.reconcile(t)
	if len(reservations) != 0 || cluster.Spec.HostedCluster.Release.Image != intermediate.Status.Default.Image ||
		cluster.Status.Upgrade == nil || cluster.Status.Upgrade.SoakedAt == nil {
		t.Fatalf("second leg should wait without a slot after the first leg soaks: claim=%+v image=%s", reservations, cluster.Spec.HostedCluster.Release.Image)
	}

	if err := s.db.Get(t.Context(), client.ObjectKeyFromObject(pool), pool); err != nil {
		t.Fatal(err)
	}
	pool.Status.Version = "4.20.13"
	if err := s.db.Update(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	reservations, _ = s.reconcile(t)
	if got := reservations[string(cluster.UID)].Target; got != *destination.Status.Default {
		t.Fatalf("second leg target after the workers caught up = %+v, want %+v", got, *destination.Status.Default)
	}
}

func TestUpgradeDesignChannelChangeInFlight(t *testing.T) {
	channel := newExampleChannel(exampleChannel, "14", exampleVersions())
	next := moveExampleChannel("stable-4.21", "4.21.7")
	cluster := newExampleCluster("example", channel.Name, "13")
	s := upgradeTimeline{db: exampleClient(t, channel, next, cluster), cluster: cluster, now: exampleEpoch}
	s.restart()
	s.reconcile(t)
	cluster.Spec.Channel = next.Name
	if err := s.db.Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	s.now = s.now.Add(time.Second)
	s.reconcile(t)
	if cluster.Status.Upgrade.Target != *channel.Status.Default || cluster.Status.Upgrade.Channel != channel.Name {
		t.Fatal("M19: the admitted channel change replaced or relabelled the active attempt")
	}
	reportMoveExampleHealth(t, s.db, cluster, *channel.Status.Default, s.now)
	s.now = s.now.Add(time.Minute)
	s.reconcile(t)
	if cluster.Status.Upgrade.SoakedAt == nil || cluster.Status.Upgrade.Target != *channel.Status.Default {
		t.Fatal("M19: the original attempt did not finish first")
	}
	s.reconcile(t)
	if cluster.Status.Upgrade.Target != *next.Status.Default || cluster.Status.Upgrade.Channel != next.Name {
		t.Fatal("M19: next attempt did not follow the new channel")
	}
}

const exampleDay = 24 * time.Hour

type eolExample struct {
	dying, next, intermediate *api.Channel
	cluster                   *api.Cluster
	pool                      *api.NodePool
	notifier                  *recordingNotifier
	db                        client.Client
	now                       time.Time
	reconciler                *EOLReconciler
	scheduler                 *UpgradeReconciler
}

func newEOLExample(t *testing.T, eus bool) *eolExample {
	t.Helper()
	dying := moveExampleChannel(exampleChannel, "4.20.15")
	next := moveExampleChannel("stable-4.21", "4.21.7")
	intermediate := moveExampleChannel("stable-4.21", "4.21.7")
	if eus {
		dying.Name = "eus-4.20"
		next = moveExampleChannel("eus-4.22", "4.22.1")
	}
	deadline := metav1.NewTime(exampleEpoch)
	closed := metav1.NewTime(exampleEpoch.Add(-60 * exampleDay))
	dying.Spec.EOLDate, dying.Spec.InstallsClosedDate = &deadline, &closed
	cluster := newExampleCluster("example", dying.Name, "15")
	pool := &api.NodePool{ObjectMeta: metav1.ObjectMeta{
		Name: "workers", Namespace: cluster.Namespace, Labels: map[string]string{api.ClusterUIDLabel: string(cluster.UID)},
	}, Status: api.NodePoolStatus{Version: "4.20.1"}}
	objects := []client.Object{dying, next, cluster, pool}
	if eus {
		objects = append(objects, intermediate)
	}
	s := &eolExample{dying: dying, next: next, intermediate: intermediate, cluster: cluster, pool: pool,
		notifier: &recordingNotifier{}, db: exampleClient(t, objects...)}
	clock := func() time.Time { return s.now }
	s.reconciler = &EOLReconciler{Client: s.db, Notifier: s.notifier, Clock: clock,
		NoticeLead: 30 * exampleDay, MigrationWindow: 10 * exampleDay}
	s.scheduler = &UpgradeReconciler{Client: s.db, Clock: clock, MaxConcurrent: 1, MinReady: time.Minute}
	return s
}

func (s *eolExample) read(t *testing.T) {
	t.Helper()
	if err := s.db.Get(t.Context(), client.ObjectKeyFromObject(s.cluster), s.cluster); err != nil {
		t.Fatal(err)
	}
}

func (s *eolExample) reconcile(t *testing.T) {
	t.Helper()
	if err := s.reconciler.Reconcile(t.Context()); !errors.Is(err, s.notifier.err) {
		t.Fatalf("EOL reconcile = %v, notifier = %v", err, s.notifier.err)
	}
	s.read(t)
}

func (s *eolExample) page(t *testing.T) bool {
	t.Helper()
	registry := prometheus.NewRegistry()
	channels := []api.Channel{*s.dying, *s.next}
	if err := NewUpgradeMetrics(registry).setFleet([]api.Cluster{*s.cluster}, channels, nil, nil, nil, s.now, 0); err != nil {
		t.Fatal(err)
	}
	gathered, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var blocked, pinned, scheduled bool
	for _, family := range gathered {
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() != "channel" || label.GetValue() != s.cluster.Spec.Channel {
					continue
				}
				present := metric.GetGauge().GetValue() == 1
				switch family.GetName() {
				case "seaplane_cluster_eol_migration_blocked":
					blocked = present
				case "seaplane_cluster_pin_active":
					pinned = present
				case "seaplane_channel_eol_scheduled":
					scheduled = present
				}
			}
		}
	}
	return blocked || (pinned && scheduled)
}

func (s *eolExample) runScheduler(t *testing.T) {
	t.Helper()
	if err := s.scheduler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.read(t)
}

func (s *eolExample) setRunning(t *testing.T, patch string) {
	t.Helper()
	release := exampleRelease(patch)
	s.cluster.Spec.HostedCluster.Release.Image = release.Image
	if err := s.db.Update(t.Context(), s.cluster); err != nil {
		t.Fatal(err)
	}
	reportMoveExampleHealth(t, s.db, s.cluster, release, s.now)
}

const (
	eus                = "eus-4.20 is dying; the cluster runs its Default Z; stable-4.21 has a Default Z"
	lateNotice         = "the notice is still undelivered and D − 30d has passed"
	pastDeadline       = "D has passed, and the cluster is still on stable-4.20 for any reason"
	nextWithoutDefault = "stable-4.21 has no Default Z"
)

func TestUpgradeDesignEOLFlipDecisions(t *testing.T) {
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "flips" {
			continue
		}
		count++
		t.Run(row.cells[0], func(t *testing.T) {
			id, situation, outcome, sre := row.cells[0], row.cells[1], row.cells[2], row.cells[3]
			s := newEOLExample(t, situation == eus)
			s.now = exampleEpoch.Add(-40 * exampleDay)
			if situation == lateNotice || situation == pastDeadline {
				s.notifier.err = errors.New("notifications unavailable")
			}
			s.reconcile(t)
			s.now = exampleEpoch.Add(-10 * exampleDay)
			applyEOLFlipSituation(t, s, situation)
			s.reconcile(t)
			wantChannel := s.dying.Name
			switch outcome {
			case "moved to stable-4.21", "nothing happens; it is not on a dying channel":
				wantChannel = "stable-4.21"
			case "moved to eus-4.22, walking through stable-4.21":
				wantChannel = "eus-4.22"
			case "stays", "no flip time; stays", "stays until it reaches 4.20.15, then moves", "stays until it soaks, then moves":
			default:
				t.Fatalf("unsupported flip outcome %q", outcome)
			}
			if sre != "–" && sre != "page" {
				t.Fatalf("unsupported SRE expectation %q", sre)
			}
			if s.cluster.Spec.Channel != wantChannel || s.page(t) != (sre == "page") {
				t.Errorf("%s channel = %s, page = %t; want %s and %s", id, s.cluster.Spec.Channel, s.page(t), outcome, sre)
			}
			if outcome == "no flip time; stays" && (s.cluster.Status.EOLNotice == nil || !s.cluster.Status.EOLNotice.ScheduledAt.IsZero()) {
				t.Error("an undelivered notice produced a flip time")
			}
			if outcome == "moved to eus-4.22, walking through stable-4.21" {
				s.runScheduler(t)
				if s.cluster.Status.Upgrade == nil || s.cluster.Status.Upgrade.Target != *s.intermediate.Status.Default {
					t.Error("the EUS flip did not start at the intermediate channel")
				}
			}
			if outcome == "stays until it reaches 4.20.15, then moves" || outcome == "stays until it soaks, then moves" {
				if outcome == "stays until it reaches 4.20.15, then moves" {
					s.runScheduler(t)
				}
				reportMoveExampleHealth(t, s.db, s.cluster, *s.dying.Status.Default, s.now)
				s.now = s.now.Add(time.Minute)
				s.runScheduler(t)
				s.reconcile(t)
				if s.cluster.Spec.Channel != s.next.Name || s.page(t) {
					t.Errorf("%s did not flip after reaching and soaking on the dying default", id)
				}
			}
		})
	}
	if count != 12 {
		t.Fatalf("read %d flip decisions, want F1–F12", count)
	}
}

func applyEOLFlipSituation(t *testing.T, s *eolExample, situation string) {
	t.Helper()
	switch situation {
	case "runs 4.20.15", lateNotice, eus:
	case "runs 4.20.16; 4.20.16 was excluded after the cluster reached it, so the Default Z is 4.20.15":
		s.setRunning(t, "16")
		s.dying.Status.ExcludedVersions = []string{"4.20.16"}
		if err := s.db.Status().Update(t.Context(), s.dying); err != nil {
			t.Fatal(err)
		}
	case "runs 4.20.13 and waits for a free slot":
		s.setRunning(t, "13")
	case "an upgrade to 4.20.15 is in flight":
		s.setRunning(t, "13")
		s.runScheduler(t)
	case "pinned to 4.20.13":
		s.cluster.Labels = map[string]string{api.PinVersionLabel: "4.20.13"}
		if err := s.db.Update(t.Context(), s.cluster); err != nil {
			t.Fatal(err)
		}
		s.setRunning(t, "13")
	case "every remaining Z in stable-4.20 is excluded, so it has no Default Z", nextWithoutDefault:
		unavailable := s.dying
		if situation == nextWithoutDefault {
			unavailable = s.next
		}
		unavailable.Status.Default = nil
		if err := s.db.Status().Update(t.Context(), unavailable); err != nil {
			t.Fatal(err)
		}
	case "a node pool runs 4.18":
		s.pool.Status.Version = "4.18.1"
		if err := s.db.Update(t.Context(), s.pool); err != nil {
			t.Fatal(err)
		}
	case pastDeadline:
		s.now = exampleEpoch.Add(exampleDay)
	case "the customer already moved the cluster to stable-4.21":
		s.cluster.Spec.Channel = s.next.Name
		if err := s.db.Update(t.Context(), s.cluster); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unsupported flip situation %q", situation)
	}
}

func TestUpgradeDesignEOLTimelines(t *testing.T) {
	timelines := make(map[string][]upgradeExampleRow)
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		switch row.table {
		case "T21", "T22", "T23":
			timelines[row.table] = append(timelines[row.table], row)
		}
	}
	for _, id := range []string{"T21", "T22", "T23"} {
		t.Run(id, func(t *testing.T) {
			rows := timelines[id]
			if len(rows) == 0 {
				t.Fatal("document has no checkpoints")
			}
			s := newEOLExample(t, false)
			s.now = exampleEpoch.Add(-61 * exampleDay)
			if id != "T22" {
				s.setRunning(t, "13")
			}
			if id == "T23" {
				s.cluster.Labels = map[string]string{api.PinVersionLabel: "4.20.13"}
				if err := s.db.Update(t.Context(), s.cluster); err != nil {
					t.Fatal(err)
				}
			}
			for _, row := range rows {
				runEOLCheckpoint(t, s, row)
			}
		})
	}
}

func runEOLCheckpoint(t *testing.T, s *eolExample, row upgradeExampleRow) {
	t.Helper()
	at, event, channel, running, notice, sre := row.cells[0], row.cells[1], row.cells[2], row.cells[3], row.cells[4], row.cells[5]
	s.now = exampleEpoch.Add(eolExampleOffset(t, at))
	switch event {
	case "`installsClosedDate` passes":
		publisher := ChannelReconciler{Client: s.db, Clock: func() time.Time { return s.now }, Channels: []api.Channel{*s.dying}}
		if err := publisher.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.db.Get(t.Context(), api.ChannelKey(s.dying.Name), s.dying); err != nil {
			t.Fatal(err)
		}
		condition := meta.FindStatusCondition(s.dying.Status.Conditions, api.ChannelSelectable)
		if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != "InstallsClosed" || !s.dying.HasUsableDefault() {
			t.Fatalf("E1: installs closed without preserving the default: %+v", s.dying.Status)
		}
		s.runScheduler(t)
		if row.table == "T21" && (s.cluster.Status.Upgrade == nil || s.cluster.Status.Upgrade.Target != *s.dying.Status.Default) {
			t.Error("E1: closing installs stopped upgrades on the existing channel")
		}
	case "Upgraded to the dying channel's Default Z", "Soaked on 4.20.15; flipped":
		reportMoveExampleHealth(t, s.db, s.cluster, *s.dying.Status.Default, s.now.Add(-time.Minute))
		s.runScheduler(t)
		s.reconcile(t)
	case "Notice cannot be delivered", "Still undelivered":
		s.notifier.err = errors.New("notifications unavailable")
		s.reconcile(t)
	case "Notice delivered", "Notice delivered; flip at D + 10d":
		s.notifier.err = nil
		s.reconcile(t)
	case "Flip", "Flip time; pinned, so not moved":
		s.reconcile(t)
	case "Targeted at 4.21.7":
		s.runScheduler(t)
		if s.cluster.Status.Upgrade == nil || s.cluster.Status.Upgrade.Target != *s.next.Status.Default {
			t.Error("E5: the flip did not start an upgrade to the new default")
		}
	case "Soaked on 4.21.7":
		reportMoveExampleHealth(t, s.db, s.cluster, *s.next.Status.Default, s.now.Add(-time.Minute))
		s.runScheduler(t)
		if s.cluster.Status.Upgrade == nil || s.cluster.Status.Upgrade.SoakedAt == nil {
			t.Error("L3: the cluster did not finish soaking in the next channel")
		}
	case "SRE removes the pin; targeted at 4.20.15":
		delete(s.cluster.Labels, api.PinVersionLabel)
		if err := s.db.Update(t.Context(), s.cluster); err != nil {
			t.Fatal(err)
		}
		s.runScheduler(t)
		s.reconcile(t)
		if s.cluster.Status.Upgrade == nil || s.cluster.Status.Upgrade.Target != *s.dying.Status.Default {
			t.Error("L10: removing the pin did not restart the climb")
		}
	default:
		t.Fatalf("%s: unhandled event %q", row.table, event)
	}
	checkEOLNotice(t, s.cluster.Status.EOLNotice, row.table, at, event, notice)
	if s.cluster.Spec.Channel != channel || s.cluster.Status.Version != running || s.page(t) != (sre == "page") {
		t.Errorf("%s %s: channel=%s running=%s page=%t; want %s %s %s (%s)", row.table, at,
			s.cluster.Spec.Channel, s.cluster.Status.Version, s.page(t), channel, running, sre, row.cells[6])
	}
	t.Logf("%s %s checked %s", row.table, at, event)
}

func checkEOLNotice(t *testing.T, stored *api.EOLNotice, table, at, event, notice string) {
	t.Helper()
	switch {
	case notice == "–":
		if stored != nil {
			t.Errorf("%s %s: unexpected customer notice %+v", table, at, stored)
		}
	case notice == "retrying":
		if stored == nil || stored.Delivered || !stored.ScheduledAt.IsZero() {
			t.Errorf("%s %s: a failed notice produced a flip time: %+v", table, at, stored)
		}
	case strings.HasPrefix(notice, "delivered"):
		if stored == nil || !stored.Delivered {
			t.Fatalf("%s %s: expected a delivered notice, got %+v", table, at, stored)
		}
		_, flipAt, found := strings.Cut(notice, "flip at ")
		if !found {
			_, flipAt, found = strings.Cut(event, "flip at ")
		}
		if found && !stored.ScheduledAt.Time.Equal(exampleEpoch.Add(eolExampleOffset(t, flipAt))) {
			t.Errorf("%s %s: flip scheduled at %s, want %s", table, at, stored.ScheduledAt, flipAt)
		}
	default:
		t.Fatalf("unsupported customer notice %q", notice)
	}
}

func eolExampleOffset(t *testing.T, date string) time.Duration {
	t.Helper()
	parts := strings.Fields(date)
	if len(parts) != 3 || parts[0] != "D" || !strings.HasSuffix(parts[2], "d") {
		t.Fatalf("unsupported EOL checkpoint time %q", date)
	}
	elapsed := time.Duration(exampleInt(t, strings.TrimSuffix(parts[2], "d"))) * exampleDay
	switch parts[1] {
	case "−":
		return -elapsed
	case "+":
		return elapsed
	default:
		t.Fatalf("unsupported EOL date operator %q", parts[1])
		return 0
	}
}

func TestUpgradeDesignMoveInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 20))
	for trial := range 200 {
		runningMinor := 20 + rng.IntN(3)
		targetMajor, targetMinor := 4+rng.IntN(2), 19+rng.IntN(6)
		group := []string{"stable", "eus"}[rng.IntN(2)]
		target := fmt.Sprintf("%s-%d.%d", group, targetMajor, targetMinor)
		running := fmt.Sprintf("4.%d.13", runningMinor)
		hops, intermediate, err := upgrades.ChannelHop(running, target)
		if err != nil {
			continue
		}
		if targetMajor != 4 || targetMinor < runningMinor {
			t.Fatalf("trial %d I18: accepted %s from %s", trial, target, running)
		}
		if hops == 0 {
			continue
		}
		poolMajor, poolMinor := 4+rng.IntN(2), 17+rng.IntN(7)
		pool := api.NodePool{Status: api.NodePoolStatus{Version: fmt.Sprintf("%d.%d.1", poolMajor, poolMinor)}}
		legs := []string{target}
		if intermediate != "" {
			legs = append(legs, intermediate)
		}
		for _, name := range legs {
			_, major, minor, _ := api.ChannelMinor(name)
			leg := moveExampleChannel(name, fmt.Sprintf("%d.%d.1", major, minor))
			err := upgrades.ValidateUpgradeLeg(leg, []string{"target-ack"}, []api.NodePool{pool}, false)
			if err == nil && (poolMajor != major || minor-poolMinor >= 3) {
				t.Fatalf("trial %d I19: %s admitted workers on %s", trial, name, pool.Status.Version)
			}
		}
	}
}

func TestUpgradeDesignEOLInvariants(t *testing.T) {
	rng := rand.New(rand.NewPCG(30, 10))
	for trial := range 24 {
		t.Run(strconv.Itoa(trial), func(t *testing.T) {
			s := newEOLExample(t, false)
			pinned, noDefault, skew := rng.IntN(3) == 0, rng.IntN(3) == 0, rng.IntN(3) == 0
			if pinned {
				s.cluster.Labels = map[string]string{api.PinVersionLabel: "4.20.15"}
				if err := s.db.Update(t.Context(), s.cluster); err != nil {
					t.Fatal(err)
				}
			}
			if noDefault {
				s.next.Status.ExcludedVersions = []string{s.next.Status.Default.Version}
				if err := s.db.Status().Update(t.Context(), s.next); err != nil {
					t.Fatal(err)
				}
			}
			if skew {
				s.pool.Status.Version = "4.18.1"
				if err := s.db.Update(t.Context(), s.pool); err != nil {
					t.Fatal(err)
				}
			}
			deliveredAt := exampleEpoch.Add(-time.Duration(20+rng.IntN(21)) * exampleDay)
			s.now = deliveredAt
			s.reconcile(t)
			if s.cluster.Status.EOLNotice == nil || !s.cluster.Status.EOLNotice.Delivered {
				t.Fatal("expected the local notifier to deliver")
			}
			flip := s.cluster.Status.EOLNotice.ScheduledAt.Time
			for _, now := range []time.Time{flip.Add(-time.Second), maxTimeForEOLExample(flip, exampleEpoch), maxTimeForEOLExample(flip, exampleEpoch).Add(time.Second)} {
				s.now = now
				s.reconcile(t)
				moved := s.cluster.Spec.Channel == s.next.Name
				if moved && (pinned || noDefault || skew) {
					t.Fatal("I20: EOL bypassed a pin, exclusion, or skew")
				}
				if moved && s.now.Sub(deliveredAt) < s.reconciler.NoticeLead {
					t.Fatal("I21: EOL flipped before the customer received the full lead time")
				}
				if !moved && !s.now.Before(exampleEpoch) && !s.page(t) {
					t.Fatal("I22: a cluster still on the dying channel did not page at EOL")
				}
			}
		})
	}
}

func maxTimeForEOLExample(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
