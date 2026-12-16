package upgradelab

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLabMonitoringShowsMetricsAndLastKnownAlerts(t *testing.T) {
	tests := []struct {
		name, body, problem string
		status, samples     int
	}{
		{"success", `{"status":"success","data":{"result":[{"metric":{"__name__":"test_metric"},"value":[1,"3"]}]}}`, "", http.StatusOK, 1},
		{"HTTP failure", `{}`, "HTTP 503", http.StatusServiceUnavailable, 0},
		{"invalid query", `{"status":"error","error":"bad expression"}`, "bad expression", http.StatusOK, 0},
		{"malformed response", `<html>`, "invalid character", http.StatusOK, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != labMetricsQuery {
					t.Errorf("unexpected Prometheus request %s", r.URL)
				}
				w.WriteHeader(tt.status)
				if _, err := w.Write([]byte(tt.body)); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			instance := newHTTPTestLab(t)
			instance.monitor = &labMonitor{client: server.Client(), url: server.URL}
			instance.monitor.updateAlerts(time.Now(), []monitoredAlert{{Labels: map[string]string{"alertname": "HCPUpgradeStuck"}, State: "firing"}}, nil)
			w := labRequest(t, instance.routes(), http.MethodGet, "/lab/monitoring", "", http.StatusOK)
			view := parseResponse[monitoringView](t, w)
			if len(view.Alerts) != 1 || view.Alerts[0].State != "firing" || len(view.Metrics) != tt.samples ||
				(tt.problem == "" && view.MetricsError != "") || !strings.Contains(view.MetricsError, tt.problem) {
				t.Fatalf("unexpected monitoring response: %+v", view)
			}
		})
	}
}

func TestAlertRecoveryRequiresScrapesAndRuleEvaluation(t *testing.T) {
	for _, tc := range []struct {
		name, samples, health string
		age                   time.Duration
		recovered             bool
	}{
		{"failed scrape", "[]", "ok", 0, false},
		{"stale evaluation", "[{}]", "ok", time.Minute, false},
		{"failed evaluation", "[{}]", "err", 0, false},
		{"healthy evaluation", "[{}]", "ok", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				switch r.URL.Path {
				case "/api/v1/rules":
					_, err = fmt.Fprintf(w, `{"status":"success","data":{"groups":[{"rules":[{"health":%q,"lastEvaluation":%q,"alerts":[]}]}]}}`, tc.health, time.Now().Add(-tc.age).Format(time.RFC3339Nano))
				case "/api/v1/query":
					if !strings.Contains(r.URL.Query().Get("query"), `up{job="upgrade-lab"}`) {
						t.Error("missing lab scrape check")
					}
					_, err = fmt.Fprintf(w, `{"status":"success","data":{"result":%s}}`, tc.samples)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
				if err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			m := &labMonitor{client: server.Client(), url: server.URL}
			m.updateAlerts(time.Now(), []monitoredAlert{{Labels: map[string]string{"alertname": "HCPUpgradeStuck"}, State: "firing"}}, nil)
			alerts, err := m.readAlerts(t.Context())
			m.updateAlerts(time.Now(), alerts, err)
			view := m.snapshot()
			if len(view.Alerts) != 1 || (view.Alerts[0].State == "resolved") != tc.recovered || (view.AlertError == "") != tc.recovered {
				t.Fatalf("unexpected recovery: %+v", view)
			}
		})
	}
}

func TestMonitorKeepsAlertHistoryAfterRecovery(t *testing.T) {
	m := &labMonitor{}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	alert := monitoredAlert{
		Labels:   map[string]string{"alertname": "HCPUpgradeStuck", "uuid": "cluster-uid"},
		State:    "pending",
		ActiveAt: now,
	}
	m.updateAlerts(now, []monitoredAlert{alert}, nil)
	if view := m.snapshot(); len(view.Alerts) != 1 || view.Alerts[0].State != "pending" {
		t.Fatalf("expected a pending alert: %+v", view)
	}
	alert.State = "firing"
	m.updateAlerts(now.Add(time.Second), []monitoredAlert{alert}, nil)
	m.updateAlerts(now.Add(2*time.Second), nil, errors.New("Prometheus unavailable"))
	if view := m.snapshot(); view.AlertError == "" || len(view.Alerts) != 1 || view.Alerts[0].State != "firing" {
		t.Fatalf("a failed poll changed the last known alert: %+v", view)
	}
	recovered := now.Add(3 * time.Second)
	m.updateAlerts(recovered, nil, nil)
	if view := m.snapshot(); view.AlertError != "" || len(view.Alerts) != 1 || view.Alerts[0].State != "resolved" || view.Alerts[0].ResolvedAt == nil || !view.Alerts[0].ResolvedAt.Equal(recovered) {
		t.Fatalf("expected the recovered alert in the history: %+v", view)
	}
}
