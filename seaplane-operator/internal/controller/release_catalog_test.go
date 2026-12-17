package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultReleaseUsesOffsetsAndHotfixFloor(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	releases := []api.ChannelRelease{{Version: "4.20.9", Image: "old"}, {Version: "4.20.11", Image: "new"}, {Version: "4.20.10", Image: "middle"}}
	evidence := map[string]PromotionEvidence{
		"4.20.9":  {Image: "old", Passed: true, ReleasedAt: now.AddDate(0, 0, -4)},
		"4.20.10": {Image: "middle", Passed: true, ReleasedAt: now.AddDate(0, 0, -2)},
		"4.20.11": {Image: "new", Passed: true, ReleasedAt: now},
	}
	listed := make(map[string]metav1.Time)
	for release, proof := range evidence {
		listed[release] = metav1.NewTime(proof.ReleasedAt)
	}
	for _, tc := range []struct {
		name     string
		z, days  int
		floor    string
		excluded []string
		want     string
	}{
		{name: "numeric ordering", want: "4.20.11"},
		{name: "exact age boundary", days: 2, want: "4.20.10"},
		{name: "offset then exclusion", z: 1, excluded: []string{"4.20.10"}, want: "4.20.9"},
		{name: "floor bypasses both offsets", z: 1, days: 4, floor: "4.20.10", want: "4.20.10"},
		{name: "excluded floor keeps normal candidate", floor: "4.20.11", excluded: []string{"4.20.11"}, want: "4.20.10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, _ := chooseDefaultRelease(api.ChannelStatus{Releases: releases, ExcludedVersions: tc.excluded, ListedSince: listed}, evidence, tc.z, tc.days, tc.floor, now, false, false)
			if tc.want == "" {
				if target != nil {
					t.Fatalf("unexpected target %+v", target)
				}
				return
			}
			if target == nil || target.Version != tc.want {
				t.Fatalf("target = %+v, want %s", target, tc.want)
			}
		})
	}
	wrongImage := evidence["4.20.11"]
	wrongImage.Image = "different-digest"
	evidence["4.20.11"] = wrongImage
	if got, _ := chooseDefaultRelease(api.ChannelStatus{Releases: releases}, evidence, 0, 0, "", now, false, false); got == nil || got.Version != "4.20.10" {
		t.Fatalf("used evidence for a different payload: %+v", got)
	}
}

func TestCatalogCanAllowMissingCIEvidence(t *testing.T) {
	const latest = "4.20.15"
	const previous = "4.20.14"
	const latestImage = "example.test/release:" + latest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(`{"nodes":[
			{"version":"4.20.15","payload":"example.test/release:4.20.15"},
			{"version":"4.20.14","payload":"example.test/release:4.20.14"}
		]}`))
		if err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		name         string
		allowMissing bool
		evidence     map[string]PromotionEvidence
		zOffset      int
		want         string
	}{
		{name: "requires evidence by default"},
		{name: "allows missing evidence", allowMissing: true, want: latest},
		{name: "rejects failed evidence for the exact payload", allowMissing: true, evidence: map[string]PromotionEvidence{latest: {Image: latestImage}}, want: previous},
		{name: "ignores failed evidence for a different payload", allowMissing: true, evidence: map[string]PromotionEvidence{latest: {Image: "wrong-image"}}, want: latest},
		{name: "still honors Z-offset", allowMissing: true, zOffset: 1, want: previous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, err := NewReleaseCatalog(ReleaseCatalogConfig{
				CincinnatiURL: server.URL, DiscoveryChannels: []string{"stable-4.20"},
				Rules:    []ReleaseChannelRule{{Match: `stable-4\.20`, ZOffset: tc.zOffset}},
				Evidence: tc.evidence, AllowMissingCIEvidence: tc.allowMissing,
			}, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			channels, err := source.Channels(t.Context(), time.Now(), nil)
			if err != nil || len(channels) != 1 {
				t.Fatalf("expected one channel, got %v, %v", channels, err)
			}
			got := channels[0].Status.Default
			if (tc.want == "" && got != nil) || (tc.want != "" && (got == nil || got.Version != tc.want)) {
				t.Fatalf("default = %+v, want %q", got, tc.want)
			}
		})
	}
}

func TestCincinnatiSnapshotsPublishAndExclude(t *testing.T) {
	var fixture struct {
		Cincinnati map[string]map[string]json.RawMessage `json:"cincinnati"`
	}
	bytes, err := os.ReadFile("../../test/testdata/fleet-simulation.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bytes, &fixture); err != nil {
		t.Fatal(err)
	}
	var step atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write(fixture.Cincinnati[step.Load().(string)][r.URL.Query().Encode()]); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	proof := make(map[string]PromotionEvidence)
	var graph cincinnatiGraph
	if err := json.Unmarshal(fixture.Cincinnati["published"]["arch=amd64&channel=stable-4.20"], &graph); err != nil {
		t.Fatal(err)
	}
	for _, node := range graph.Nodes {
		proof[node.Version] = PromotionEvidence{Image: node.Payload, Passed: true}
	}
	source, err := NewReleaseCatalog(ReleaseCatalogConfig{
		CincinnatiURL: server.URL, DiscoveryChannels: []string{"stable-4.20"},
		Rules: []ReleaseChannelRule{{Match: `stable-4\.20`}}, Evidence: proof,
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []struct{ snapshot, want string }{{"baseline", "4.20.13"}, {"published", "4.20.14"}, {"excluded", "4.20.13"}, {"published", "4.20.14"}} {
		step.Store(event.snapshot)
		channels, err := source.Channels(context.Background(), time.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(channels) != 1 || channels[0].Status.Default == nil || channels[0].Status.Default.Version != event.want {
			t.Fatalf("%s: channels = %+v, want default %s", event.snapshot, channels, event.want)
		}
	}
}

func TestSippyNightlySkipsRejectedPayloadAndRequiresEvidence(t *testing.T) {
	var fixture struct {
		Sippy map[string]map[string]json.RawMessage `json:"sippy"`
	}
	bytes, err := os.ReadFile("../../test/testdata/fleet-simulation.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bytes, &fixture); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write(fixture.Sippy["mixed"][r.URL.Query().Encode()]); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	const accepted = "4.20.0-0.nightly-2026-12-10-201610"
	const rejected = "4.20.0-0.nightly-2026-12-11-194705"
	now := time.Date(2026, 12, 12, 20, 16, 10, 0, time.UTC)
	proof := map[string]PromotionEvidence{rejected: {Image: "rejected-image", Passed: true}}
	source, err := NewReleaseCatalog(ReleaseCatalogConfig{
		SippyURL: server.URL, NightlyChannels: []string{"nightly-4.20"},
		Rules: []ReleaseChannelRule{{Match: `nightly-4\.20`}}, Evidence: proof, RegionalDayOffset: 2,
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	channels, err := source.Channels(context.Background(), now, nil)
	if err != nil || len(channels) != 1 || channels[0].Status.Default != nil {
		t.Fatalf("before accepted evidence: %v, %v", channels, err)
	}
	proof[accepted] = PromotionEvidence{Image: "accepted-image", Passed: true}
	channels, err = source.Channels(context.Background(), now.Add(48*time.Hour), channels)
	if err != nil || len(channels) != 1 || channels[0].Status.Default == nil || channels[0].Status.Default.Version != accepted {
		t.Fatalf("after accepted evidence: %v, %v", channels, err)
	}
}

func TestCatalogMinimumReleaseVersion(t *testing.T) {
	const name = "candidate-5.1"
	const minimum = "5.1.0-ec.2"
	var graph atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(graph.Load()); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	config := ReleaseCatalogConfig{
		CincinnatiURL: server.URL, DiscoveryChannels: []string{name},
		Rules:                  []ReleaseChannelRule{{Match: `candidate-5\.1`}},
		AllowMissingCIEvidence: true, MinimumReleaseVersion: "invalid",
	}
	if _, err := NewReleaseCatalog(config, server.Client()); err == nil {
		t.Fatal("invalid support minimum accepted")
	}
	config.MinimumReleaseVersion = minimum
	for _, tc := range []struct {
		name, newer, want string
		failed            bool
	}{
		{name: "below minimum only"},
		{name: "minimum included", newer: minimum, want: minimum},
		{name: "numeric prerelease ordering", newer: "5.1.0-ec.10", want: "5.1.0-ec.10"},
		{name: "release candidate", newer: "5.1.0-rc.1", want: "5.1.0-rc.1"},
		{name: "general availability", newer: "5.1.0", want: "5.1.0"},
		{name: "failed minimum never falls back", newer: minimum, failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodes := []map[string]string{{"version": "5.1.0-ec.1", "payload": "old"}}
			if tc.newer != "" {
				nodes = append(nodes, map[string]string{"version": tc.newer, "payload": "supported"})
			}
			graph.Store(map[string]any{"nodes": nodes})
			cfg := config
			if tc.failed {
				cfg.Evidence = map[string]PromotionEvidence{tc.newer: {Image: "supported", Passed: false}}
			}
			catalog, err := NewReleaseCatalog(cfg, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			channels, err := catalog.Channels(t.Context(), time.Now(), nil)
			if err != nil || len(channels) != 1 {
				t.Fatalf("channels: %+v, error: %v", channels, err)
			}
			if _, found := api.RegionalChannelReleases(channels)["5.1.0-ec.1"]; found {
				t.Fatal("unsupported release still available for a pin")
			}
			got := channels[0].Status.Default
			if (got == nil) != (tc.want == "") || (got != nil && got.Version != tc.want) {
				t.Fatalf("default = %+v, want %q", got, tc.want)
			}
		})
	}
}

func TestCincinnatiRequiresNodeList(t *testing.T) {
	const name = "candidate-5.1"
	release := api.ChannelRelease{Version: "5.1.0-rc.1", Image: "example.test/release"}
	cached := api.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{channelCatalogLabel: "true"}},
		Status:     api.ChannelStatus{Default: &release, Releases: []api.ChannelRelease{release}},
	}
	for _, tc := range []struct {
		body       string
		unreadable bool
	}{
		{`null`, true},
		{`{}`, true},
		{`{"nodes":null}`, true},
		{`{"nodes":[]}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte(tc.body)); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			catalog, err := NewReleaseCatalog(ReleaseCatalogConfig{
				CincinnatiURL: server.URL, DiscoveryChannels: []string{name},
				Rules: []ReleaseChannelRule{{Match: `candidate-5\.1`}},
			}, server.Client())
			if err != nil {
				t.Fatal(err)
			}
			channels, err := catalog.Channels(t.Context(), time.Now(), []api.Channel{cached})
			if (err != nil) != tc.unreadable || len(channels) != 1 {
				t.Fatalf("channels: %+v, error: %v", channels, err)
			}
			got := channels[0].Status.Default
			if tc.unreadable && (got == nil || *got != release) {
				t.Fatalf("malformed graph lost cached default: %+v", got)
			}
			if !tc.unreadable && (got != nil || len(channels[0].Status.Releases) != 0) {
				t.Fatalf("empty graph retained stale releases: %+v", channels[0].Status)
			}
		})
	}
}

func TestCatalogMinimumOnSourceFailure(t *testing.T) {
	const name = "candidate-5.1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	catalog, err := NewReleaseCatalog(ReleaseCatalogConfig{
		CincinnatiURL: server.URL, DiscoveryChannels: []string{name},
		Rules: []ReleaseChannelRule{{Match: `candidate-5\.1`}}, MinimumReleaseVersion: "5.1.0-ec.2",
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version string
		usable  bool
	}{{"5.1.0-ec.1", false}, {"5.1.0-rc.1", true}} {
		release := api.ChannelRelease{Version: tc.version, Image: "example.test/release"}
		listedAt := metav1.NewTime(exampleEpoch)
		old := &api.Channel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace, Labels: map[string]string{channelCatalogLabel: "true"}},
			Status: api.ChannelStatus{
				Default: &release, Releases: []api.ChannelRelease{release},
				ListedSince: map[string]metav1.Time{tc.version: listedAt},
			},
		}
		db := exampleClient(t, old)
		r := ChannelReconciler{Client: db, Catalog: catalog}
		if err := r.Reconcile(t.Context()); err == nil {
			t.Fatal("expected source failure")
		}
		var current api.Channel
		if err := db.Get(t.Context(), api.ChannelKey(name), &current); err != nil {
			t.Fatal(err)
		}
		_, pinnable := api.RegionalChannelReleases([]api.Channel{current})[tc.version]
		since, listed := current.Status.ListedSince[tc.version]
		if listed != tc.usable || (listed && !since.Equal(&listedAt)) {
			t.Fatalf("cached %s: unexpected listing time %v", tc.version, since)
		}
		if current.HasUsableDefault() != tc.usable || pinnable != tc.usable {
			t.Fatalf("cached %s: default=%+v, pinnable=%t", tc.version, current.Status.Default, pinnable)
		}
	}
}
