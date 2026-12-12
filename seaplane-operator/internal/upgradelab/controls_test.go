package upgradelab

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestAdvanceDateAgesNewlyListedRelease(t *testing.T) {
	s, versions, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	s.dayOffset = 2
	initialDate := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	l := lab{source: s, sim: fleetsim.New(nil, "", versions, initialDate)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+graphPath, s.serveGraph)
	mux.HandleFunc("GET "+evidencePath, func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, s.current.Load().evidence)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	l.client = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Channel{}).Build()
	catalog, err := s.catalog(server.URL, initialDate)
	if err != nil {
		t.Fatal(err)
	}
	l.publisher = controller.ChannelReconciler{Client: l.client, Catalog: catalog, Clock: l.catalogNow}
	checkVersions := func(latest, stable, fast string) {
		t.Helper()
		if err := l.publisher.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		rows, err := l.readChannels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defaults := map[string]string{seedChannel: stable, "fast-4.20": fast, "eus-4.20": stable}
		for _, row := range rows {
			want, relevant := defaults[row.Name]
			if !relevant {
				continue
			}
			if row.LatestVersion != latest {
				t.Errorf("%s Latest Z = %q, want %q", row.Name, row.LatestVersion, latest)
			}
			got := ""
			if row.Default != nil {
				got = row.Default.Version
			}
			if got != want {
				t.Errorf("%s Default Z on %s = %q, want %q", row.Name, l.catalogNow(), got, want)
			}
		}
	}
	advance := func(days int) {
		t.Helper()
		if _, err := l.perform(t.Context(), action{Kind: "advance-date", Days: days}); err != nil {
			t.Fatal(err)
		}
		if !l.sim.Clock.Now().Equal(initialDate) {
			t.Fatal("catalog date advance changed the upgrade clock")
		}
	}
	newest, previous := s.releases(seedChannel)[0].Version, s.releases(seedChannel)[1].Version
	checkVersions(newest, "", "")
	advance(2)
	checkVersions(newest, previous, newest)
	const next = "4.20.50"
	if _, err := l.perform(t.Context(), action{Kind: "add-release", Channel: seedChannel, Version: next, CI: "passed"}); err != nil {
		t.Fatal(err)
	}
	// Advance immediately, before the next scheduled catalog publication.
	advance(1)
	checkVersions(next, newest, newest)
	advance(1)
	checkVersions(next, newest, next)
}

func TestPublishToFastThenPromoteTheSamePayload(t *testing.T) {
	s, versions, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	l := lab{source: s, sim: fleetsim.New(nil, "", versions, time.Now())}
	const next = "4.20.50"
	const image = "registry.example.invalid/fast:" + next
	add := func(channel, payload string) error {
		_, err := l.perform(t.Context(), action{Kind: "add-release", Channel: channel, Version: next, Image: payload, CI: "passed"})
		return err
	}
	if err := add("fast-4.20", image); err != nil {
		t.Fatal(err)
	}
	if err := add(seedChannel, "registry.example.invalid/other:"+next); err == nil {
		t.Fatal("promotion accepted a different payload from fast")
	}
	for _, name := range []string{seedChannel, "eus-4.20"} {
		if _, found := s.release(name, next); found {
			t.Errorf("%s appeared on %s before promotion", next, name)
		}
	}
	if err := add("eus-4.20", ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fast-4.20", seedChannel, "eus-4.20"} {
		if node, _ := s.release(name, next); node.Image != image {
			t.Errorf("%s image = %q, want %q", name, node.Image, image)
		}
	}
}

func TestTimingSettingsWithoutProvisionCountPreserveDefault(t *testing.T) {
	l := lab{settings: defaultSettings(), sim: fleetsim.New(nil, "", nil, time.Now())}
	legacy := l.settings
	legacy.DefaultProvisionCount = 0
	legacy.Slots = 7
	if _, err := l.perform(t.Context(), action{Kind: "settings", Settings: &legacy}); err != nil {
		t.Fatal(err)
	}
	if l.settings.DefaultProvisionCount != 10 || l.scheduler.MaxConcurrent != 7 {
		t.Fatalf("unexpected settings after an older action: %+v", l.settings)
	}
	legacy.DefaultProvisionCount = 12
	if _, err := l.perform(t.Context(), action{Kind: "settings", Settings: &legacy}); err != nil {
		t.Fatal(err)
	}
	if l.settings.DefaultProvisionCount != 12 {
		t.Fatalf("unexpected provision count %d", l.settings.DefaultProvisionCount)
	}
}

func TestResetRequiresConfirmation(t *testing.T) {
	host := &labHost{address: "127.0.0.1:8086"}
	run := &labRun{}
	host.active.Store(run)
	request := httptest.NewRequest(http.MethodPost, host.base()+"/lab/reset", strings.NewReader(`{"confirmed":false}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	host.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || host.active.Load() != run {
		t.Fatalf("unconfirmed reset returned %d and left run %p, want 400 and %p", response.Code, host.active.Load(), run)
	}
}
