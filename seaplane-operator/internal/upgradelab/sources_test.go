package upgradelab

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

const seedChannel = "stable-4.20"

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
	if evidence := s.current.Load().evidence[evidenceKey(newest)]; evidence.Passed || s.pending[evidenceKey(newest)] {
		t.Fatal("the latest finished failure did not replace the pass")
	}
}

func TestStableAndEUSShareOffset(t *testing.T) {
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

	checkDefaults := func() {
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
		for _, name := range []string{"eus-4.20", "eus-4.22"} {
			pair := s.pairedChannel(name)
			if got, want := defaults[name], defaults[pair]; got.Version == "" || got.Version != want.Version {
				t.Errorf("%s default = %s, paired %s default = %s", name, got.Version, pair, want.Version)
			}
		}
	}

	for _, name := range s.names {
		want := 1
		if strings.HasPrefix(name, "fast-") {
			want = 0
		}
		if got := s.policies[name].ZOffset; got != want {
			t.Errorf("%s starts with Z-offset %d, want %d", name, got, want)
		}
	}
	checkDefaults()

	s.policies = s.policiesWithOffset("stable-4.20", channelPolicy{Allowed: true, ZOffset: 0})
	s.policies = s.policiesWithOffset("eus-4.22", channelPolicy{Allowed: true, ZOffset: 2})
	for name, want := range map[string]int{"eus-4.20": 0, "stable-4.20": 0, "eus-4.22": 2, "stable-4.22": 2, "fast-4.20": 0} {
		if got := s.policies[name].ZOffset; got != want {
			t.Errorf("%s offset = %d, want %d", name, got, want)
		}
	}
	checkDefaults()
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
