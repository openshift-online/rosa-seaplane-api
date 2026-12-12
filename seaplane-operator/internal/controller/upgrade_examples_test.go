package controller

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const exampleChannel = "stable-4.20"

var exampleEpoch = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

//go:embed testdata/cluster-upgrades-examples.md
var exampleTables string

func upgradeExampleDocument(t *testing.T) string {
	t.Helper()
	path := os.Getenv("SEAPLANE_UPGRADE_EXAMPLES")
	if path != "" {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(doc)
	}
	// Prefer the working design when the two worktrees are siblings.
	doc, err := os.ReadFile("../../../../rosa-seaplane-cluster-ugprades/docs/design/cluster-upgrades-examples.md")
	if os.IsNotExist(err) {
		return exampleTables
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

type upgradeExampleRow struct {
	table string
	cells []string
}

// Only the fixed table columns are inputs. The design citations remain prose.
func upgradeExampleRows(t *testing.T, document string) []upgradeExampleRow {
	t.Helper()
	timelineHeading := regexp.MustCompile(`^#{3,4} (T[0-9]+):`)
	var rows []upgradeExampleRow
	var table string
	var columns int
	defaultPart := false
	for line := range strings.SplitSeq(document, "\n") {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "#### ") {
			table = ""
			if strings.HasPrefix(line, "## ") {
				defaultPart = strings.HasPrefix(line, "## Part 1:")
			}
			switch {
			case line == "### Examples" && defaultPart:
				table, columns = "default", 7
			case line == "### Channel discovery":
				table, columns = "discovery", 4
			case line == "### Nightly and candidate examples":
				table, columns = "prerelease", 5
			case line == "### Slot order examples":
				table, columns = "order", 4
			case line == "### Channel change examples":
				table, columns = "moves", 7
			case line == "#### Flip decisions":
				table, columns = "flips", 5
			case timelineHeading.MatchString(line):
				table, columns = timelineHeading.FindStringSubmatch(line)[1], 8
				switch table {
				case "T20":
					columns = 6
				case "T21", "T22", "T23":
					columns = 7
				}
			}
			continue
		}
		if table == "" || !strings.HasPrefix(line, "| ") {
			continue
		}
		cells := strings.SplitN(strings.Trim(line, "|"), "|", columns)
		if len(cells) != columns {
			t.Fatalf("%s: expected %d columns in %s", table, columns, line)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if cells[0] == "#" || cells[0] == "Time" || strings.Trim(cells[0], "-") == "" || (table == "discovery" && len(cells[0]) > 2) {
			continue
		}
		rows = append(rows, upgradeExampleRow{table: table, cells: cells})
	}
	return rows
}

func exampleClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&api.Cluster{}, &api.Channel{}).Build()
}

func exampleRelease(patch string) api.ChannelRelease {
	return api.ChannelRelease{Version: "4.20." + patch, Image: "quay.example/release:4.20." + patch}
}

func exampleInt(t *testing.T, input string) int {
	t.Helper()
	n, err := strconv.Atoi(input)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

type exampleRoundTripper func(*http.Request) (*http.Response, error)

func (f exampleRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestUpgradeDesignDefault(t *testing.T) {
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "default" {
			continue
		}
		count++
		t.Run("row_"+row.cells[0], func(t *testing.T) { runDefaultExample(t, row.cells) })
	}
	if count == 0 {
		t.Fatal("document has no Default Z rows")
	}
}

var exampleAge = regexp.MustCompile(`([0-9]+) days? old`)
var exampleReleaseItem = regexp.MustCompile(`[0-9]+(?: _\([^)]*\)_)?`)
var examplePreviousDefault = regexp.MustCompile(`^_\(Cincinnati unreachable; the default was ([0-9]+)\)_$`)

func runDefaultExample(t *testing.T, cells []string) {
	t.Helper()
	id, releases, offset, days, floor, want, rules := cells[0], cells[1], cells[2], cells[3], cells[4], cells[5], cells[6]
	channel := newExampleChannel(exampleChannel, "99", nil)
	channel.Labels = map[string]string{channelCatalogLabel: "true"}
	channel.Status.ListedSince = make(map[string]metav1.Time)
	fast := newExampleChannel("fast-4.20", "99", nil)
	fast.Labels = channel.Labels
	fast.Status.ListedSince = make(map[string]metav1.Time)
	streams := []string{channel.Name}
	var nodes, edges []map[string]string
	evidence := make(map[string]PromotionEvidence)
	outage := examplePreviousDefault.FindStringSubmatch(releases)
	withCluster := !strings.Contains(releases, "no cluster uses the channel")
	releases, gated := strings.CutSuffix(releases, "; _the channel requires a feature gate_")
	if gated {
		channel.Spec.FeatureGates = []string{"example-gate"}
	}
	if outage != nil {
		previous := exampleRelease(outage[1])
		channel.Status.Default = &previous
	} else if releases != "_(no releases)_" {
		items := exampleReleaseItem.FindAllString(releases, -1)
		if strings.Join(items, ", ") != releases {
			t.Fatalf("unsupported release list %q", releases)
		}
		for _, item := range items {
			patch, annotation, _ := strings.Cut(item, " _(")
			exampleInt(t, patch)
			release := exampleRelease(patch)
			nodes = append(nodes, map[string]string{"version": release.Version, "payload": release.Image})
			age := 30
			switch annotation {
			case "", "CI failed)_", "no CI result)_", "SLO breach alert firing)_", "14 never in the channel)_", "no cluster uses the channel)_":
			case "excluded)_", "excluded; was the default)_":
				edges = append(edges, map[string]string{"from": "4.20.0", "to": release.Version})
				if strings.Contains(annotation, "was the default") {
					channel.Status.Default = &release
				}
			case "blocked only for upgrades from 10–12)_":
				edges = append(edges, map[string]string{"from": "4.20.10", "to": release.Version})
			case "listed twice, with two different images)_":
				nodes = append(nodes, map[string]string{"version": release.Version, "payload": release.Image + "-other"})
			default:
				matches := exampleAge.FindAllStringSubmatch(annotation, -1)
				if len(matches) == 0 || len(matches) > 2 {
					t.Fatalf("unsupported release annotation %q", annotation)
				}
				age = exampleInt(t, matches[0][1])
				if len(matches) == 2 {
					streams = append(streams, fast.Name)
					fast.Status.ListedSince[release.Version] = metav1.NewTime(exampleEpoch.Add(-time.Duration(exampleInt(t, matches[1][1])) * 24 * time.Hour))
				}
			}
			channel.Status.ListedSince[release.Version] = metav1.NewTime(exampleEpoch.Add(-time.Duration(age) * 24 * time.Hour))
			if annotation != "no CI result)_" {
				evidence[release.Version] = PromotionEvidence{Image: release.Image, Passed: annotation != "CI failed)_"}
			}
		}
	}
	floor = strings.Trim(strings.SplitN(floor, " _(", 2)[0], "`")
	switch {
	case floor == "–":
		floor = ""
	case !strings.Contains(floor, "."):
		exampleInt(t, floor)
		floor = exampleRelease(floor).Version
	}
	graph, err := json.Marshal(map[string]any{
		"nodes": nodes,
		"conditionalEdges": []any{map[string]any{
			"edges": edges,
			"risks": []any{map[string]any{"name": "ROSA", "matchingRules": []any{map[string]string{"type": "Always"}}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: exampleRoundTripper(func(req *http.Request) (*http.Response, error) {
		if !slices.Contains(streams, req.URL.Query().Get("channel")) {
			t.Fatalf("unexpected Cincinnati request %s", req.URL)
		}
		if outage != nil {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 unavailable", Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(graph))}, nil
	})}
	channel.Spec.MinVersion = floor
	catalog, err := NewReleaseCatalog(ReleaseCatalogConfig{
		CincinnatiURL: "https://cincinnati.example", DiscoveryChannels: streams,
		Rules:             []ReleaseChannelRule{{Match: `(?:stable|fast)-4\.20`, ZOffset: exampleInt(t, offset), ChannelSpec: channel.Spec}},
		RegionalDayOffset: exampleInt(t, days), Evidence: evidence,
	}, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	objects := []client.Object{channel}
	if len(streams) > 1 {
		objects = append(objects, fast)
	}
	if withCluster {
		runningPatch := "18"
		if strings.HasPrefix(want, "none, blocked") {
			runningPatch = "12"
		}
		running := newExampleCluster("example", exampleChannel, runningPatch)
		if id == "13" {
			target := exampleRelease("15")
			running.Status.Upgrade = &api.ClusterUpgrade{Target: target, Channel: exampleChannel, TargetedAt: metav1.NewTime(exampleEpoch.Add(-time.Hour))}
			running.Status.UpgradeStarts = []api.UpgradeStart{{Channel: exampleChannel, Version: target.Version}}
		}
		objects = append(objects, running)
	}
	db := exampleClient(t, objects...)
	reconciler := ChannelReconciler{Client: db, Catalog: catalog, Clock: func() time.Time { return exampleEpoch }}
	if err := reconciler.Reconcile(t.Context()); (err != nil) != (outage != nil) {
		t.Fatalf("reconcile error = %v, unavailable source = %v", err, outage != nil)
	}
	if err := db.Get(t.Context(), api.ChannelKey(exampleChannel), channel); err != nil {
		t.Fatal(err)
	}
	expectDefault, severity, _ := strings.Cut(want, " (")
	severity = strings.TrimSuffix(severity, ")")
	blocked := expectDefault == "none, blocked"
	selectable := meta.FindStatusCondition(channel.Status.Conditions, api.ChannelSelectable)
	if blocked {
		if channel.Status.Default != nil || channel.HasUsableDefault() || selectable == nil ||
			selectable.Status != metav1.ConditionFalse || selectable.Reason != "NoDefault" {
			t.Errorf("%s: channel not blocked with NoDefault: %+v", rules, channel.Status)
		}
	} else {
		exampleInt(t, expectDefault)
		if expected := exampleRelease(expectDefault); channel.Status.Default == nil || *channel.Status.Default != expected ||
			!channel.HasUsableDefault() || selectable == nil || selectable.Status != metav1.ConditionTrue {
			t.Errorf("%s: channel status = %+v, want selectable default %+v", rules, channel.Status, expected)
		}
	}
	if len(streams) > 1 {
		if err := db.Get(t.Context(), api.ChannelKey(fast.Name), fast); err != nil {
			t.Fatal(err)
		}
		if fast.Status.Default == nil || *fast.Status.Default != exampleRelease("15") {
			t.Errorf("the same release should be aged in fast: %+v", fast.Status)
		}
	}
	reg := prometheus.NewRegistry()
	scheduler := UpgradeReconciler{Client: db, Metrics: NewUpgradeMetrics(reg),
		Clock: func() time.Time { return exampleEpoch }, SuccessfulTimeout: 45 * time.Second}
	if err := scheduler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	metrics := upgradeExampleMetrics(t, reg)
	if blocked && withCluster {
		var existing api.Cluster
		if err := db.Get(t.Context(), client.ObjectKey{Namespace: "account", Name: "example"}, &existing); err != nil {
			t.Fatal(err)
		}
		if existing.Spec.Channel != exampleChannel || existing.Spec.HostedCluster.Release.Image != exampleRelease("12").Image || existing.Status.Upgrade != nil {
			t.Errorf("%s: blocked channel moved or targeted an existing cluster: %+v", rules, existing)
		}
	}
	wantFloor := severity == "page" && !blocked
	if (metrics["seaplane_channel_hotfix_floor_unavailable/"+floor] == 1) != wantFloor {
		t.Errorf("%s: hotfix page = %t, want %t", rules, !wantFloor, wantFloor)
	}
	if channel.Status.FloorUnavailable != wantFloor {
		t.Errorf("%s: FloorUnavailable = %t, want %t", rules, channel.Status.FloorUnavailable, wantFloor)
	}
	if blocked {
		wantLabel := "critical"
		if severity == "warn" {
			wantLabel = "warning"
		}
		if metrics["seaplane_channel_default_unavailable/"+wantLabel] != 1 {
			t.Errorf("%s: expected one %s signal, got %v", rules, wantLabel, metrics)
		}
	} else if metrics["seaplane_channel_default_unavailable/critical"] != 0 || metrics["seaplane_channel_default_unavailable/warning"] != 0 {
		t.Error("channel with a default emitted a missing-default signal")
	}
	if (metrics["seaplane_channel_release_source_unreadable/"] == 1) != (outage != nil) {
		t.Errorf("%s: unexpected source warning state", rules)
	}
	if id == "13" && (metrics["seaplane_channel_upgrades_started/4.20.15"] != 1 || metrics["seaplane_channel_upgrades_stuck/4.20.15"] != 1) {
		t.Error("expected a 100% stuck ratio to exercise the SLO example")
	}
	// I9 and D9: current healthy inputs produce the same result from a
	// different prior default, including in the SLO breach example.
	if outage == nil {
		previous := channel.DeepCopy()
		other := exampleRelease("98")
		channel.Status.Default = &other
		if err := db.Status().Update(t.Context(), channel); err != nil {
			t.Fatal(err)
		}
		if err := reconciler.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := db.Get(t.Context(), api.ChannelKey(exampleChannel), channel); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(channel.Status, previous.Status) {
			t.Errorf("changing the previous default changed the published status: %+v, want %+v", channel.Status, previous.Status)
		}
	}
}

func upgradeExampleMetrics(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := make(map[string]float64)
	for _, family := range families {
		for _, metric := range family.Metric {
			var channel, version string
			for _, label := range metric.Label {
				switch label.GetName() {
				case "version", "severity":
					version = label.GetValue()
				case "channel":
					channel = label.GetValue()
				}
			}
			if channel == "" || channel == exampleChannel {
				values[family.GetName()+"/"+version] += metric.GetGauge().GetValue()
			}
		}
	}
	return values
}

func exampleVersions() []api.ChannelRelease {
	return []api.ChannelRelease{exampleRelease("13"), exampleRelease("14"), exampleRelease("15")}
}

// D1, D3 and D8 also apply before the channel has a prior default and
// when CI becomes unreadable independently of Cincinnati.
func TestUpgradeDesignChannelSourceRecovery(t *testing.T) {
	now := exampleEpoch
	release := exampleRelease("14")
	var unavailable bool
	var failed bool
	httpClient := &http.Client{Transport: exampleRoundTripper(func(req *http.Request) (*http.Response, error) {
		reply := &http.Response{StatusCode: http.StatusOK}
		var payload any
		switch req.URL.Host {
		case "cincinnati.example":
			payload = map[string]any{"nodes": []map[string]string{{"version": release.Version, "payload": release.Image}}}
		case "ci.example":
			if unavailable {
				reply.StatusCode, reply.Status = http.StatusServiceUnavailable, "503 unavailable"
			}
			payload = map[string]PromotionEvidence{release.Version: {Image: release.Image, Passed: !failed}}
		default:
			t.Fatalf("unexpected request %s", req.URL)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		reply.Body = io.NopCloser(bytes.NewReader(raw))
		return reply, nil
	})}
	catalog, err := NewReleaseCatalog(ReleaseCatalogConfig{
		CincinnatiURL: "https://cincinnati.example", DiscoveryChannels: []string{exampleChannel},
		EvidenceURL: "https://ci.example/evidence", RegionalDayOffset: 1,
		Rules: []ReleaseChannelRule{{Match: `stable-4\.20`}},
	}, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	db := exampleClient(t)
	publisher := ChannelReconciler{Client: db, Catalog: catalog, Clock: func() time.Time { return now }}
	reg := prometheus.NewRegistry()
	scheduler := UpgradeReconciler{Client: db, Metrics: NewUpgradeMetrics(reg)}
	for _, step := range []struct {
		name                string
		elapsed             time.Duration
		unavailable, failed bool
		wantDefault         bool
	}{
		{name: "initial CI outage", unavailable: true},
		{name: "first successful observation"},
		{name: "one second short", elapsed: 24*time.Hour - time.Second},
		{name: "exactly 24 hours", elapsed: 24 * time.Hour, wantDefault: true},
		{name: "CI outage with an existing default", elapsed: 25 * time.Hour, unavailable: true, wantDefault: true},
		{name: "readable CI failure blocks the channel", elapsed: 26 * time.Hour, failed: true},
		{name: "CI recovers and makes the channel selectable", elapsed: 27 * time.Hour, wantDefault: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			now = exampleEpoch.Add(step.elapsed)
			unavailable, failed = step.unavailable, step.failed
			if err := publisher.Reconcile(t.Context()); (err != nil) != unavailable {
				t.Fatalf("source outage = %t, reconcile error = %v", unavailable, err)
			}
			var channel api.Channel
			if err := db.Get(t.Context(), api.ChannelKey(exampleChannel), &channel); err != nil {
				t.Fatal(err)
			}
			if channel.HasUsableDefault() != step.wantDefault || (channel.Status.Default != nil) != step.wantDefault {
				t.Errorf("published status = %+v, want selectable = %t", channel.Status, step.wantDefault)
			}
			if err := scheduler.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			metrics := upgradeExampleMetrics(t, reg)
			if (metrics["seaplane_channel_release_source_unreadable/"] == 1) != unavailable {
				t.Errorf("unexpected source warning, got %v", metrics)
			}
			if (metrics["seaplane_channel_default_unavailable/warning"] == 1) != (!unavailable && !step.wantDefault) ||
				metrics["seaplane_channel_default_unavailable/critical"] != 0 {
				t.Errorf("unexpected no-default alerts, got %v", metrics)
			}
		})
	}
}
