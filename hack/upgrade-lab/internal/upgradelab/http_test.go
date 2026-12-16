package upgradelab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newHTTPTestLab(t *testing.T) *lab {
	t.Helper()
	source, versions, err := newSources()
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return &lab{
		source: source, sim: fleetsim.New(nil, "", versions, source.capturedAt), started: source.capturedAt,
		settings: defaultSettings(), ready: true,
		client:    fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&api.Channel{}).Build(),
		timelines: make(map[string][]timelineEvent), previous: make(map[string]string),
	}
}

func labRequest(t *testing.T, handler http.Handler, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: HTTP %d, want %d, body: %s", method, path, w.Code, status, w.Body)
	}
	return w
}

func parseResponse[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response %s: %v", response.Body, err)
	}
	return body
}

func TestLabHostProtectsAllWrites(t *testing.T) {
	host := &labHost{address: "127.0.0.1:8086", csrfToken: "test-token"}
	host.active.Store(&labRun{handler: newHTTPTestLab(t).routes()})
	state := labRequest(t, host, http.MethodGet, host.base()+"/lab/state", "", http.StatusOK)
	for _, response := range []*httptest.ResponseRecorder{
		state,
		labRequest(t, host, http.MethodGet, host.base()+"/", "", http.StatusOK),
		labRequest(t, host, http.MethodGet, "http://wrong.invalid/", "", http.StatusForbidden),
	} {
		policy := response.Header().Get("Content-Security-Policy")
		if !strings.Contains(policy, "default-src 'self'") || !strings.Contains(policy, "frame-ancestors 'none'") {
			t.Fatalf("missing lab content restrictions: %q", policy)
		}
	}
	token := state.Header().Get(csrfHeader)
	if token != host.csrfToken || state.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("state must provide a non-cacheable token")
	}
	for _, path := range []string{"/lab/action", "/lab/clock", "/lab/scenario", "/lab/reset"} {
		t.Run(path, func(t *testing.T) {
			for _, test := range []struct {
				token, origin string
				want          int
			}{
				{"", host.base(), http.StatusForbidden},
				{"wrong", "", http.StatusForbidden},
				{token, "https://example.invalid", http.StatusForbidden},
				// With the correct token the handler can reject the invalid JSON.
				{token, host.base(), http.StatusBadRequest},
			} {
				r := httptest.NewRequest(http.MethodPost, host.base()+path, strings.NewReader("{"))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", test.origin)
				r.Header.Set(csrfHeader, test.token)
				w := httptest.NewRecorder()
				host.ServeHTTP(w, r)
				if w.Code != test.want {
					t.Errorf("got HTTP %d, want %d", w.Code, test.want)
				}
			}
		})
	}
}

func TestLabResponseEncodingFailure(t *testing.T) {
	w := httptest.NewRecorder()
	respond(w, http.StatusOK, make(chan int))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("committed HTTP %d before encoding succeeded", w.Code)
	}
}

func TestLabScenarioExportAndReplay(t *testing.T) {
	first := newHTTPTestLab(t)
	handler := first.routes()
	for _, step := range []struct {
		at   time.Duration
		body string
	}{
		{3 * time.Second, `{"kind":"settings","settings":{"slots":3,"installSeconds":3,"upgradeSeconds":5,"soakSeconds":6,"timeoutSeconds":15}}`},
		{2 * time.Second, `{"kind":"channel-source","channel":"stable-4.20","mode":"offline"}`},
	} {
		first.sim.Clock.Step(step.at)
		labRequest(t, handler, http.MethodPost, "/lab/action", step.body, http.StatusOK)
	}
	exported := labRequest(t, handler, http.MethodGet, "/lab/scenario", "", http.StatusOK)
	actions := parseResponse[scenario](t, exported).Actions
	if len(actions) != 2 || actions[0].AfterMS != 3000 || actions[1].AfterMS != 5000 ||
		!strings.Contains(exported.Header().Get("Content-Disposition"), "upgrade-lab-scenario.json") {
		t.Fatalf("export did not preserve action timestamps: %+v", actions)
	}

	fresh := newHTTPTestLab(t)
	handler = fresh.routes()
	labRequest(t, handler, http.MethodPost, "/lab/clock", `{"mode":"pause"}`, http.StatusOK)
	labRequest(t, handler, http.MethodPost, "/lab/scenario", exported.Body.String(), http.StatusAccepted)
	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"settings"}`, http.StatusConflict)
	fresh.applyReplay(t.Context())
	if fresh.paused || fresh.scheduler.MaxConcurrent != 3 || fresh.source.mode[seedChannel] == "offline" {
		t.Fatal("first action was not applied on resume, or the second action ran early")
	}
	fresh.sim.Clock.Step(2 * time.Second)
	fresh.applyReplay(t.Context())
	if len(fresh.replay) != 0 || len(fresh.actions) != 2 || fresh.source.mode[seedChannel] != "offline" {
		t.Fatal("replay did not preserve the interval or apply the source outage")
	}
	labRequest(t, handler, http.MethodPost, "/lab/scenario", exported.Body.String(), http.StatusConflict)
}

func TestScenarioValidationAndRetry(t *testing.T) {
	l := newHTTPTestLab(t)
	handler := l.routes()
	upload := func(status int, actions ...action) {
		t.Helper()
		saved := scenario{Version: scenarioVersion, Seed: l.source.capturedAt.Format(time.RFC3339)}
		for _, action := range actions {
			saved.Actions = append(saved.Actions, recordedAction{Action: action})
		}
		body, err := json.Marshal(saved)
		if err != nil {
			t.Fatal(err)
		}
		labRequest(t, handler, http.MethodPost, "/lab/scenario", string(body), status)
	}
	upload(http.StatusAccepted, action{Kind: "settings"})
	l.applyReplay(t.Context())
	previous := l.replayError
	if previous == "" {
		t.Fatal("expected invalid settings to stop replay")
	}
	valid := action{Kind: "channel-source", Channel: seedChannel, Mode: "offline"}
	upload(http.StatusBadRequest, valid, action{Kind: "bogus"})
	if len(l.replay) != 0 || len(l.actions) != 0 || l.replayError != previous {
		t.Fatal("invalid upload changed the replay state")
	}
	l.replayWait = time.Minute
	upload(http.StatusAccepted, valid)
	if l.replayError != "" || l.replayWait != 0 {
		t.Fatal("previous replay failure survived a valid replacement")
	}
	l.applyReplay(t.Context())
	if len(l.actions) != 1 || l.source.mode[seedChannel] != "offline" {
		t.Fatal("corrected scenario did not run")
	}
}

func TestLabRejectsInvalidRequests(t *testing.T) {
	instance := newHTTPTestLab(t)
	handler := instance.routes()
	for _, tt := range []struct {
		name, path, body, problem string
		status                    int
	}{
		{"unknown field", "/lab/action", `{"other":true}`, "unknown field", http.StatusBadRequest},
		{"multiple objects", "/lab/action", `{} {}`, "expected one JSON object", http.StatusBadRequest},
		{"invalid action", "/lab/action", `{"kind":"bogus"}`, "unknown action", http.StatusUnprocessableEntity},
		{"invalid clock mode", "/lab/clock", `{"mode":"bogus"}`, "unknown clock mode", http.StatusBadRequest},
		{"wrong seed", "/lab/scenario", `{"version":2,"seed":"other"}`, "lab seed", http.StatusBadRequest},
		{"empty scenario", "/lab/scenario", `{"version":2,"seed":"` + instance.source.capturedAt.Format(time.RFC3339) + `","actions":[]}`, "between 1 and 1000", http.StatusBadRequest},
		{"unordered scenario", "/lab/scenario", `{"version":2,"seed":"` + instance.source.capturedAt.Format(time.RFC3339) + `","actions":[{"afterMs":9},{"afterMs":3}]}`, "must be ordered", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := labRequest(t, handler, http.MethodPost, tt.path, tt.body, tt.status)
			if got := parseResponse[map[string]string](t, response)["error"]; !strings.Contains(got, tt.problem) {
				t.Fatalf("error %q does not contain %q", got, tt.problem)
			}
		})
	}
	if len(instance.actions) != 0 || len(instance.replay) != 0 {
		t.Fatal("invalid request altered scenario state")
	}
}

func TestLabRecordsOnlySuccessfulProvisionRequests(t *testing.T) {
	instance := newHTTPTestLab(t)
	instance.nextName = 1
	created := 0
	instance.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v0/clusters" ||
			r.Header.Get(middleware.HeaderAccountID) != account || r.Header.Get(middleware.HeaderCallerARN) != principal {
			t.Fatalf("unexpected Platform API request %s %s", r.Method, r.URL.Path)
		}
		var cluster public.Cluster
		if err := json.NewDecoder(r.Body).Decode(&cluster); err != nil {
			t.Fatal(err)
		}
		if cluster.Spec.Channel != seedChannel || cluster.Spec.HostedCluster.Release.Image != "" {
			t.Fatalf("unexpected install request: channel=%s, image=%s", cluster.Spec.Channel, cluster.Spec.HostedCluster.Release.Image)
		}
		if cluster.Name == "cluster-002" {
			respond(w, http.StatusConflict, map[string]string{"message": "no available placement"})
			return
		}
		created++
		cluster.UID = "uid-1"
		respond(w, http.StatusCreated, cluster)
	})
	handler := instance.routes()
	w := labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"provision","channel":"stable-4.20","count":2}`, http.StatusUnprocessableEntity)
	if got := parseResponse[map[string]string](t, w)["error"]; !strings.Contains(got, "created 1 clusters") || !strings.Contains(got, "no available placement") {
		t.Fatalf("unexpected partial provisioning error: %s", got)
	}
	if created != 1 || len(instance.sim.Clusters) != 1 || instance.sim.Clusters["uid-1"] == nil {
		t.Fatalf("successful install was not registered with its API UID: %+v", instance.sim.Clusters)
	}
	if len(instance.actions) != 1 || instance.actions[0].Action.Count != 1 {
		t.Fatalf("scenario would replay a rejected install: %+v", instance.actions)
	}
}

func TestLabSendsUpgradeControlsAndDeleteToPlatformAPI(t *testing.T) {
	instance := newHTTPTestLab(t)
	requests := 0
	instance.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/v0/clusters/test" {
			t.Fatalf("unexpected cluster path %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodPatch:
			var body struct {
				Spec struct {
					Channel                 string   `json:"channel"`
					PinVersion              string   `json:"pinVersion"`
					DisableUpgrades         bool     `json:"disableUpgrades"`
					UpgradeAcknowledgements []string `json:"upgradeAcknowledgements"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			spec := body.Spec
			if spec.Channel != "eus-4.20" || !spec.DisableUpgrades || spec.PinVersion != "4.20.49" ||
				len(spec.UpgradeAcknowledgements) != 1 || spec.UpgradeAcknowledgements[0] != "ack" {
				t.Fatalf("lost upgrade controls in request: %+v", spec)
			}
		case http.MethodDelete:
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	handler := instance.routes()
	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"cluster","name":"test","channel":"eus-4.20","pin":"4.20.49","disable":true,"acknowledgements":["ack"]}`, http.StatusOK)
	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"delete","name":"test"}`, http.StatusOK)
	if requests != 2 || len(instance.actions) != 2 {
		t.Fatalf("requests sent %d, actions recorded %d, want two each", requests, len(instance.actions))
	}
}
