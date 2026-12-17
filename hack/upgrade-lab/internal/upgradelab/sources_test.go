package upgradelab

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
)

const seedChannel = "stable-4.20"

func TestReleasesSortValidChannelVersions(t *testing.T) {
	s := sources{graphs: map[string]graph{seedChannel: {Nodes: []graphNode{
		{Version: "4.20.9"}, {Version: "invalid"}, {Version: "4.21.1"},
		{Version: "4.20.10", Image: "b"}, {Version: "4.20.10", Image: "a"},
		{Version: "4.20.11", Metadata: map[string]string{membershipKey: "fast-4.20"}},
	}}}}
	got := s.releases(seedChannel)
	if len(got) != 3 || got[0].Image != "a" || got[1].Image != "b" || got[2].Version != "4.20.9" {
		t.Fatalf("unexpected releases: %+v", got)
	}
}

func TestSeedAndEvidence(t *testing.T) {
	s, _, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	for name, original := range s.graphs {
		want, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(s.current.Load().graphs[name], want) {
			t.Errorf("the lab changed the captured graph for %s", name)
		}
	}

	newest := s.releases(seedChannel)[0]
	s.setEvidence(newest, "pending")
	if err := s.publish(); err != nil {
		t.Fatal(err)
	}
	if evidence := s.current.Load().evidence[evidenceKey(newest)]; !evidence.Passed || !s.pending[evidenceKey(newest)] {
		t.Fatal("a pending retest lost the last finished pass")
	}
	s.setEvidence(newest, "failed")
	if err := s.publish(); err != nil {
		t.Fatal(err)
	}
	if evidence, found := s.current.Load().evidence[evidenceKey(newest)]; !found || evidence.Image != newest.Image || evidence.Passed || s.pending[evidenceKey(newest)] {
		t.Fatal("the latest finished failure did not replace the pass")
	}
}

func TestCatalogAppliesOffsetsByTier(t *testing.T) {
	s, _, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+graphPath, s.serveGraph)
	mux.HandleFunc("GET "+evidencePath, func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, s.current.Load().evidence)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	readDefaults := func() map[string]api.ChannelRelease {
		t.Helper()
		now := time.Now()
		catalog, err := s.catalog(server.URL, now)
		if err != nil {
			t.Fatal(err)
		}
		channels, err := catalog.Channels(t.Context(), now, nil)
		if err != nil {
			t.Fatal(err)
		}
		defaults := make(map[string]api.ChannelRelease)
		for _, channel := range channels {
			if channel.Status.Default != nil {
				defaults[channel.Name] = *channel.Status.Default
			}
		}
		return defaults
	}

	if got, want := s.zOffsets, (tierOffsets{Stable: 1, EUS: 1, Fast: 0}); got != want {
		t.Fatalf("initial tier offsets = %+v, want %+v", got, want)
	}
	initial := readDefaults()
	l := lab{base: server.URL, source: s, sim: fleetsim.New(nil, "", nil, time.Now())}
	if _, err := l.perform(t.Context(), action{Kind: "gitops", ZOffsets: &tierOffsets{Stable: 0, EUS: 1, Fast: 1}}); err != nil {
		t.Fatal(err)
	}
	updated := readDefaults()
	for _, name := range []string{"stable-4.20", "stable-4.21", "stable-4.22"} {
		if got, want := updated[name].Version, s.releases(name)[0].Version; got != want || got == initial[name].Version {
			t.Errorf("%s Default Z after changing Stable offset = %s, want %s", name, got, want)
		}
	}
	for _, name := range []string{"eus-4.20", "eus-4.22"} {
		if got, want := updated[name].Version, initial[name].Version; got == "" || got != want {
			t.Errorf("%s Default Z changed from %s to %s", name, want, got)
		}
	}
	if got, want := updated["fast-4.20"].Version, initial[seedChannel].Version; got == "" || got != want {
		t.Errorf("fast-4.20 Default Z after changing Fast offset = %s, want %s", got, want)
	}
}

func TestGitOpsChannelEditsAndLegacyOffsets(t *testing.T) {
	s, _, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	l := lab{base: "http://127.0.0.1:8086", source: s, sim: fleetsim.New(nil, "", nil, time.Now())}
	var legacy action
	if err := json.Unmarshal([]byte(`{"kind":"gitops","channel":"eus-4.22","policy":{"allowed":true,"zOffset":2},"dayOffset":3}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := l.perform(t.Context(), legacy); err != nil {
		t.Fatal(err)
	}
	want := tierOffsets{Stable: 2, EUS: 2, Fast: 0}
	if s.zOffsets != want || s.dayOffset != 3 || !s.policies["eus-4.22"].Allowed {
		t.Fatalf("replayed legacy rollout = %+v, day-offset %d", s.zOffsets, s.dayOffset)
	}
	if _, err := l.perform(t.Context(), action{Kind: "gitops", Channel: seedChannel, Policy: &channelPolicyEdit{
		channelPolicy: channelPolicy{Allowed: true, InstallsClosed: true},
	}}); err != nil {
		t.Fatal(err)
	}
	if s.zOffsets != want || s.dayOffset != 3 || !s.policies[seedChannel].InstallsClosed || s.policies["eus-4.20"].InstallsClosed {
		t.Fatal("the channel policy edit changed the tier or regional settings")
	}
}

func TestCincinnatiChannelSourceModes(t *testing.T) {
	s, _, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	for mode, status := range map[string]int{"online": http.StatusOK, "offline": http.StatusServiceUnavailable, "unlisted": http.StatusNotFound} {
		t.Run(mode, func(t *testing.T) {
			s.mode[seedChannel] = mode
			if err := s.publish(); err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			s.serveGraph(response, httptest.NewRequest(http.MethodGet, graphPath+"?arch=amd64&channel="+seedChannel, nil))
			if response.Code != status {
				t.Fatalf("got HTTP %d, want %d", response.Code, status)
			}
		})
	}
}
