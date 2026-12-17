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
