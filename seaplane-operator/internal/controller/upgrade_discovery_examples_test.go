package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestUpgradeDesignDiscovery(t *testing.T) {
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "discovery" {
			continue
		}
		count++
		t.Run("row_"+row.cells[0], func(t *testing.T) { runDiscoveryExample(t, row.cells) })
	}
	if count != 10 {
		t.Fatalf("read %d discovery rows, want 51–60", count)
	}
}

const (
	unlisted   = "Cincinnati stops listing stable-4.19"
	disallowed = "GitOps drops `fast-4\\..*` while Cincinnati still lists fast-4.21"
	both       = "Both of the above happen to one channel"
	relisted   = "Cincinnati lists stable-4.19 again"
	unreadable = "Cincinnati cannot be read"
	partial    = "The allowlist holds only `stable-4\\.2`; Cincinnati lists stable-4.20"
	closed     = "stable-4.19 is disabled, has no default, and its installs have closed"
)

func discoveryExampleChannel(t *testing.T, situation string) string {
	t.Helper()
	name := "stable-4.19"
	switch {
	case strings.HasPrefix(situation, "Cincinnati lists ") && situation != relisted:
		name = strings.TrimPrefix(situation, "Cincinnati lists ")
	case situation == partial:
		name = "stable-4.20"
	case situation == disallowed || situation == both:
		name = "fast-4.21"
	case situation == unlisted || situation == relisted || situation == unreadable || situation == closed:
	default:
		t.Fatalf("unsupported discovery situation %q", situation)
	}
	return name
}

func runDiscoveryExample(t *testing.T, cells []string) {
	t.Helper()
	situation, outcome := cells[1], cells[2]
	name := discoveryExampleChannel(t, situation)
	_, major, minor, ok := api.ChannelMinor(name)
	if !ok {
		t.Fatalf("invalid channel %q in discovery situation %q", name, situation)
	}
	rules := []ReleaseChannelRule{
		{Match: `stable-4\.20`},
		{Match: `stable-4\..*`, ZOffset: 1},
		{Match: `fast-4\..*`, ChannelSpec: api.ChannelSpec{FeatureGates: []string{"fast-gate"}}},
	}
	if situation == partial {
		rules = []ReleaseChannelRule{{Match: `stable-4\.2`}}
	}
	if situation == closed {
		closed := metav1.NewTime(exampleEpoch.Add(-time.Hour))
		rules[1].InstallsClosedDate = &closed
	}
	proof := make(map[string]PromotionEvidence)
	nodes := []map[string]string{}
	for _, patch := range []int{13, 14, 15} {
		release := fmt.Sprintf("%d.%d.%d", major, minor, patch)
		image := "quay.example/release:" + release
		nodes = append(nodes, map[string]string{"version": release, "payload": image})
		proof[release] = PromotionEvidence{Image: image, Passed: true}
	}
	listed := true
	reachable := true
	db := exampleClient(t)
	httpClient := &http.Client{Transport: exampleRoundTripper(func(req *http.Request) (*http.Response, error) {
		if !reachable {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 unavailable", Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		if !listed {
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 not found", Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		data, err := json.Marshal(map[string]any{"nodes": nodes})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	reconcile := func(selected []ReleaseChannelRule) api.Channel {
		t.Helper()
		catalog, err := NewReleaseCatalog(ReleaseCatalogConfig{
			CincinnatiURL: "https://cincinnati.example", DiscoveryChannels: []string{name}, Evidence: proof, Rules: selected,
		}, httpClient)
		if err != nil {
			t.Fatal(err)
		}
		r := ChannelReconciler{Client: db, Catalog: catalog, Clock: func() time.Time { return exampleEpoch }}
		if err := r.Reconcile(t.Context()); (err != nil) == reachable {
			t.Fatalf("reachable=%t, reconcile error=%v", reachable, err)
		}
		var channel api.Channel
		err = db.Get(t.Context(), api.ChannelKey(name), &channel)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		return channel
	}
	initial := reconcile(rules)
	switch situation {
	case unlisted, relisted, closed:
		listed = false
	case disallowed:
		rules = rules[:2]
	case both:
		listed, rules = false, rules[:2]
	case unreadable:
		reachable = false
	}
	channel := reconcile(rules)
	if situation == relisted {
		assertChannelCondition(t, channel, api.ChannelListed, metav1.ConditionFalse, "RemovedFromReleaseSource")
		listed = true
		channel = reconcile(rules)
	}
	checkDiscoveryOutcome(t, db, initial, channel, name, outcome)
}

func checkDiscoveryOutcome(t *testing.T, db client.Client, initial, channel api.Channel, name, outcome string) {
	t.Helper()
	wantListed, wantAllowed := true, true
	wantPatch := 14
	wantPage := false
	switch outcome {
	case "none: no entry matches", "none: a pattern must match the whole name":
		if channel.Name != "" {
			t.Fatalf("%s unexpectedly created %s", outcome, channel.Name)
		}
		return
	case "exists and is enabled; Z-offset 1, from `stable-4\\..*`",
		"`Listed` is True; it is enabled and its default is computed again":
	case "exists and is enabled; Z-offset 0, because `stable-4\\.20` comes first":
		wantPatch = 15
	case "`Listed` is False, so it is disabled: no default, not selectable (`Disabled`); clusters on it stay; SRE paged if clusters use it":
		wantListed, wantPage = false, true
	case "`Allowed` is False, so it is disabled":
		wantAllowed = false
	case "both conditions are False; it is disabled":
		wantListed, wantAllowed = false, false
	case "`Selectable` is False with reason `Disabled`":
		wantListed = false
		if channel.Spec.InstallsClosedDate == nil || exampleEpoch.Before(channel.Spec.InstallsClosedDate.Time) {
			t.Fatal("disabled must take precedence over closed installs")
		}
	case "conditions and default unchanged":
		checkDiscoveryOutage(t, initial, channel)
		return
	default:
		t.Fatalf("unsupported discovery outcome %q", outcome)
	}
	for kind, want := range map[string]bool{api.ChannelListed: wantListed, api.ChannelAllowed: wantAllowed} {
		status := metav1.ConditionFalse
		if want {
			status = metav1.ConditionTrue
		}
		assertChannelCondition(t, channel, kind, status, "")
	}
	disabled := !wantListed || !wantAllowed
	if channel.Disabled() != disabled || channel.Name != name {
		t.Fatalf("%s: wrong existence or disabled status: %+v", outcome, channel)
	}
	if disabled {
		assertChannelCondition(t, channel, api.ChannelSelectable, metav1.ConditionFalse, "Disabled")
		if channel.Status.Default != nil {
			t.Fatalf("disabled channel retained a default: %+v", channel.Status.Default)
		}
	} else {
		_, major, minor, _ := api.ChannelMinor(name)
		expected := fmt.Sprintf("%d.%d.%d", major, minor, wantPatch)
		assertChannelCondition(t, channel, api.ChannelSelectable, metav1.ConditionTrue, "DefaultAvailable")
		if channel.Status.Default == nil || channel.Status.Default.Version != expected {
			t.Errorf("%s: default = %+v, want %s", outcome, channel.Status.Default, expected)
		}
	}
	if wantPage {
		checkDiscoveryPage(t, db, name)
	}
}

func checkDiscoveryOutage(t *testing.T, initial, channel api.Channel) {
	t.Helper()
	assertChannelCondition(t, channel, api.ChannelCatalogReady, metav1.ConditionFalse, "SourceUnreadable")
	for _, kind := range []string{api.ChannelListed, api.ChannelAllowed, api.ChannelSelectable} {
		if before, after := meta.FindStatusCondition(initial.Status.Conditions, kind), meta.FindStatusCondition(channel.Status.Conditions, kind); before == nil || !reflect.DeepEqual(before, after) {
			t.Errorf("outage changed %s: before %+v, after %+v", kind, before, after)
		}
	}
	if initial.Status.Default == nil || !reflect.DeepEqual(initial.Status.Default, channel.Status.Default) {
		t.Fatal("outage changed the previous default")
	}
}

func checkDiscoveryPage(t *testing.T, db client.Client, name string) {
	t.Helper()
	cluster := newExampleCluster("example", name, "12")
	status := cluster.Status
	if err := db.Create(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	cluster.Status = status
	if err := db.Status().Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	registry := prometheus.NewRegistry()
	scheduler := UpgradeReconciler{Client: db, Metrics: NewUpgradeMetrics(registry)}
	if err := scheduler.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster); err != nil {
		t.Fatal(err)
	}
	if cluster.Spec.Channel != name || cluster.Status.Upgrade != nil {
		t.Fatal("disabled channel caused an upgrade or moved the enrolled cluster")
	}
	if !exampleSeries(t, registry, "seaplane_channel_default_unavailable", map[string]string{"channel": name, "severity": "critical"}) {
		t.Fatal("disabled channel in use did not page")
	}
}

func assertChannelCondition(t *testing.T, channel api.Channel, kind string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	condition := meta.FindStatusCondition(channel.Status.Conditions, kind)
	if condition == nil || condition.Status != status || (reason != "" && condition.Reason != reason) {
		t.Errorf("%s condition %s = %+v, want %s %s", channel.Name, kind, condition, status, reason)
	}
}

func exampleSeries(t *testing.T, registry *prometheus.Registry, name string, labels map[string]string) bool {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, series := range family.Metric {
			matches := 0
			for _, label := range series.Label {
				if want, ok := labels[label.GetName()]; ok && want == label.GetValue() {
					matches++
				}
			}
			if matches == len(labels) && series.GetGauge().GetValue() == 1 {
				return true
			}
		}
	}
	return false
}

func TestUpgradeDesignPrereleases(t *testing.T) {
	count := 0
	for _, row := range upgradeExampleRows(t, upgradeExampleDocument(t)) {
		if row.table != "prerelease" {
			continue
		}
		count++
		t.Run("row_"+row.cells[0], func(t *testing.T) { runPrereleaseExample(t, row.cells) })
	}
	if count != 7 {
		t.Fatalf("read %d prerelease rows, want 61–67", count)
	}
}

func runPrereleaseExample(t *testing.T, cells []string) {
	t.Helper()
	id, releases, offset := cells[0], cells[1], exampleInt(t, cells[2])
	name := strings.SplitN(releases, ":", 2)[0]
	if id == "67" {
		name = "nightly-4.21"
	}
	versions := map[string]string{}
	proof := map[string]PromotionEvidence{}
	var tags []map[string]string
	var nodes []map[string]string
	if name == "nightly-4.21" {
		for i := 1; i <= 4; i++ {
			version := fmt.Sprintf("4.21.0-0.nightly-2026-12-%02d-000000", i)
			if id == "67" && i > 2 || id != "64" && i == 4 {
				continue
			}
			versions[fmt.Sprintf("n%d", i)] = version
			phase := "Accepted"
			if i == 4 {
				phase = "Rejected"
			}
			image := "quay.example/release:" + version
			tags = append(tags, map[string]string{"release_tag": version, "phase": phase, "stream": "nightly", "architecture": "amd64", "pull_spec": image})
			if id != "63" || i != 3 {
				proof[version] = PromotionEvidence{Image: image, Passed: id != "62" || i != 3}
			}
		}
	} else {
		for _, version := range strings.Split(strings.SplitN(releases, ": ", 2)[1], ", ") {
			versions[version] = version
			image := "quay.example/release:" + version
			nodes = append(nodes, map[string]string{"version": version, "payload": image})
			proof[version] = PromotionEvidence{Image: image, Passed: true}
		}
	}
	outage := false
	httpClient := &http.Client{Transport: exampleRoundTripper(func(req *http.Request) (*http.Response, error) {
		if outage && req.URL.Host == "sippy.example" {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 unavailable", Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		var body any = tags
		if req.URL.Host == "cincinnati.example" {
			body = map[string]any{"nodes": nodes}
		}
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})}
	cfg := ReleaseCatalogConfig{
		CincinnatiURL: "https://cincinnati.example", SippyURL: "https://sippy.example", Evidence: proof,
		Rules: []ReleaseChannelRule{{Match: `(?:nightly|candidate)-4\.(?:21|22)`, ZOffset: offset}},
	}
	if name == "nightly-4.21" {
		cfg.NightlyChannels = []string{name}
	} else {
		cfg.DiscoveryChannels = []string{name}
	}
	catalog, err := NewReleaseCatalog(cfg, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	db := exampleClient(t)
	r := ChannelReconciler{Client: db, Catalog: catalog, Clock: func() time.Time { return exampleEpoch }}
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if id == "67" {
		outage = true
		if err := r.Reconcile(t.Context()); err == nil {
			t.Fatal("unreadable Sippy returned no error")
		}
		reg := prometheus.NewRegistry()
		metrics := UpgradeReconciler{Client: db, Metrics: NewUpgradeMetrics(reg)}
		if err := metrics.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !exampleSeries(t, reg, "seaplane_channel_release_source_unreadable", map[string]string{"channel": name}) {
			t.Fatal("expected a warning for the unreadable nightly source")
		}
	}
	var channel api.Channel
	if err := db.Get(t.Context(), api.ChannelKey(name), &channel); err != nil {
		t.Fatal(err)
	}
	want := versions[strings.TrimSuffix(cells[3], " (warn)")]
	if channel.Status.Default == nil || channel.Status.Default.Version != want {
		t.Fatalf("default = %+v, want %s (%s)", channel.Status.Default, want, cells[4])
	}
	checkPrereleaseInventory(t, channel, id, versions["n4"])
}

func checkPrereleaseInventory(t *testing.T, channel api.Channel, id, rejectedVersion string) {
	t.Helper()
	if id == "64" {
		for _, release := range channel.Status.Releases {
			if release.Version == rejectedVersion {
				t.Fatal("a rejected nightly was listed")
			}
		}
	}
	if id == "63" && len(channel.Status.Releases) != 3 {
		t.Fatal("an accepted nightly without CI disappeared from the order")
	}
	if id == "67" {
		assertChannelCondition(t, channel, api.ChannelListed, metav1.ConditionTrue, "InReleaseSource")
		assertChannelCondition(t, channel, api.ChannelCatalogReady, metav1.ConditionFalse, "SourceUnreadable")
	}
}
