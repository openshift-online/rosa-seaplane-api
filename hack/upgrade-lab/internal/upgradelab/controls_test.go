package upgradelab

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestLabRetriesFailedStatusBeforeScheduling(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.Scan":
			// Both desire tables refer to the same simulated HostedCluster.
			_, err := fmt.Fprintf(w, `{"Items":[{"documentID":{"S":"id"},"spec":{"M":{
				"clusterID":{"S":"cluster"},"targetItem":{"M":{"resource":{"S":"hostedclusters"}}},"type":{"S":%q}}},
				"spec_kubeContent":{"S":"{\"spec\":{\"release\":{\"image\":\"image\"}}}"}}]}`, dynamo.ApplyDesireTypeServerSideApply)
			if err != nil {
				t.Error(err)
			}
		case "DynamoDB_20120810.PutItem":
			// Accept Progressing. Fail the next status twice, then recover.
			if n := writes.Add(1); n == 2 || n == 3 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}
		default:
			t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
		}
	}))
	defer server.Close()
	db := dynamodb.New(dynamodb.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(server.URL),
		Credentials: aws.AnonymousCredentials{}, Retryer: aws.NopRetryer{},
	})
	start := time.Now()
	sim := fleetsim.New(db, managementCluster, map[string]string{"image": "4.20.13"}, start)
	sim.AddCluster("cluster", fleetsim.Behavior{InstallAfter: tickSize})
	// No scheduler client is configured. Scheduling during a failed tick or
	// before the retried status can be observed would fail this test.
	l := &lab{sim: sim, dynamo: db, acknowledged: map[string]string{"id": "/"}}
	for i := 0; i < 3; i++ {
		err := l.driveControllers(t.Context())
		if (err != nil) != (i < 2) || !sim.Clock.Now().Equal(start.Add(tickSize)) {
			t.Fatalf("tick %d: err=%v, clock=%v", i, err, sim.Clock.Now())
		}
	}
	if writes.Load() != 4 || l.retryAdvance {
		t.Fatalf("status retry did not finish: writes=%d retry=%v", writes.Load(), l.retryAdvance)
	}
}

func TestAdvanceDateRequiresSuccessfulPublication(t *testing.T) {
	l := newHTTPTestLab(t)
	handler := l.routes()
	server := httptest.NewServer(handler)
	defer server.Close()
	start := l.catalogNow()
	catalog, err := l.source.catalog(server.URL, start)
	if err != nil {
		t.Fatal(err)
	}
	l.publisher = controller.ChannelReconciler{Client: l.client, Catalog: catalog, Clock: l.catalogNow}
	setMode := func(mode string) {
		t.Helper()
		if _, err := l.perform(t.Context(), action{Kind: "channel-source", Channel: seedChannel, Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	setMode("offline")
	const body = `{"kind":"advance-date","days":2}`
	// A second submission before the next scheduled publish must also fail.
	for range 2 {
		labRequest(t, handler, http.MethodPost, "/lab/action", body, http.StatusUnprocessableEntity)
		if !l.catalogNow().Equal(start) || len(l.actions) != 0 || l.sourceError == "" {
			t.Fatal("failed publication should keep the date and replay history unchanged")
		}
	}
	setMode("online")
	labRequest(t, handler, http.MethodPost, "/lab/action", body, http.StatusOK)
	if !l.catalogNow().Equal(start.AddDate(0, 0, 2)) || len(l.actions) != 1 || l.sourceError != "" {
		t.Fatal("expected exactly one advance after recovery")
	}
}

func TestAdvanceDateAgesNewlyListedRelease(t *testing.T) {
	s, versions, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	s.dayOffset = 2
	initialDate := s.capturedAt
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
	if err := s.seedReleaseListingHistory(t.Context(), l.client); err != nil {
		t.Fatal(err)
	}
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
	checkVersions(newest, previous, newest)
	var stable, eus api.Channel
	for name, channel := range map[string]*api.Channel{seedChannel: &stable, "eus-4.20": &eus} {
		if err := l.client.Get(t.Context(), api.ChannelKey(name), channel); err != nil {
			t.Fatal(err)
		}
	}
	stableListed, eusListed := stable.Status.ListedSince[newest], eus.Status.ListedSince[newest]
	if want := time.Date(2026, 12, 8, 19, 27, 33, 0, time.UTC); !stableListed.Time.Equal(want) || !eusListed.After(stableListed.Time) {
		t.Fatalf("seeded listing times for %s: stable %s, EUS %s", newest, stableListed.Time, eusListed.Time)
	}
	const next = "4.20.50"
	if _, err := l.perform(t.Context(), action{Kind: "add-release", Channel: seedChannel, Version: next, CI: "passed"}); err != nil {
		t.Fatal(err)
	}
	// Advance immediately, before the next scheduled catalog publication.
	advance(1)
	checkVersions(next, newest, newest)
	observed := initialDate
	rows, err := l.releaseRows(t.Context(), seedChannel)
	if err != nil {
		t.Fatal(err)
	}
	if latest := rows[0]; latest.Version != next || latest.ListedSince == nil || !latest.ListedSince.Time.Equal(observed) {
		t.Fatalf("release view lost first observation %s: %+v", observed, latest)
	}
	channels, err := l.readChannels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range channels {
		if row.Name == seedChannel && (row.LatestVersion != next || row.LatestListedSince == nil || !row.LatestListedSince.Time.Equal(observed)) {
			t.Errorf("fleet view lost first observation %s: %+v", observed, row)
		}
	}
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

func TestPublishToSelectedTiers(t *testing.T) {
	s, versions, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	l := lab{source: s, sim: fleetsim.New(nil, "", versions, time.Now())}
	const next = "4.20.50"
	const image = "registry.example.invalid/fast:" + next
	add := func(channel string, targets []string, payload string) error {
		_, err := l.perform(t.Context(), action{
			Kind: "add-release", Channel: channel, Channels: targets, Version: next, Image: payload, CI: "passed",
		})
		return err
	}
	for _, targets := range [][]string{{}, {"fast-4.20", "stable-4.22"}} {
		if err := add(seedChannel, targets, image); err == nil {
			t.Fatalf("accepted invalid targets %v", targets)
		}
	}
	if err := add(seedChannel, []string{"fast-4.20"}, image); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{seedChannel, "eus-4.20"} {
		if _, present := s.release(name, next); present {
			t.Errorf("release was published to the unchecked channel %s", name)
		}
	}
	if err := add("fast-4.20", []string{seedChannel}, ""); err != nil {
		t.Fatal(err)
	}
	if stable, _ := s.release(seedChannel, next); stable.Image != image {
		t.Errorf("stable promotion image = %q, want %q", stable.Image, image)
	}
	if _, present := s.release("eus-4.20", next); present {
		t.Error("the promotion published to the unchecked EUS channel")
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
	host := &labHost{address: "127.0.0.1:8086", csrfToken: "test-token"}
	run := &labRun{}
	host.active.Store(run)
	request := httptest.NewRequest(http.MethodPost, host.base()+"/lab/reset", strings.NewReader(`{"confirmed":false}`))
	request.Header.Set(csrfHeader, host.csrfToken)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	host.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || host.active.Load() != run {
		t.Fatalf("unconfirmed reset returned %d and left run %p, want 400 and %p", response.Code, host.active.Load(), run)
	}
}
