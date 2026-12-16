package upgradelab

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const prometheusImage = "docker.io/prom/prometheus:v3.5.0"
const labMetricsQuery = `{job="upgrade-lab"}`
const resolvedAlertLimit = 100

//go:embed hcp-upgrade-rules.yaml
var upgradeAlertRules string

type labMonitor struct {
	url     string
	client  *http.Client
	scraper *http.Server

	mu         sync.Mutex
	active     map[string]monitoredAlert
	resolved   []monitoredAlert
	alertError string
}

type monitoredAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
	ActiveAt    time.Time         `json:"activeAt"`
	ResolvedAt  *time.Time        `json:"resolvedAt,omitempty"`
}

type metricSample struct {
	Metric map[string]string  `json:"metric"`
	Value  [2]json.RawMessage `json:"value"`
}

type monitoringView struct {
	PrometheusURL string           `json:"prometheusUrl"`
	Alerts        []monitoredAlert `json:"alerts"`
	Metrics       []metricSample   `json:"metrics"`
	AlertError    string           `json:"alertError,omitempty"`
	MetricsError  string           `json:"metricsError,omitempty"`
}

func startMonitoring(ctx context.Context, services *localServices, metrics http.HandlerFunc) (*labMonitor, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for Prometheus scrapes: %w", err)
	}
	router := http.NewServeMux()
	router.HandleFunc("GET /metrics", metrics)
	server := &http.Server{Handler: router, ReadHeaderTimeout: time.Second, WriteTimeout: 5 * time.Second}
	startup, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fail(fmt.Errorf("serve Prometheus scrape endpoint: %w", err))
			services.logger.Error("Prometheus scrape endpoint stopped", "error", err)
		}
	}()
	m := &labMonitor{client: &http.Client{Timeout: 3 * time.Second}, scraper: server}
	if err := m.startPrometheus(startup, services, listener.Addr().String()); err != nil {
		// Serve owns the listener, even if shutdown races with startup.
		return nil, errors.Join(err, context.Cause(startup), server.Close())
	}
	return m, nil
}

func (m *labMonitor) startPrometheus(ctx context.Context, services *localServices, scrapeAddress string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	name := "upgrade-lab-prom-" + uuid.NewString()[:8]
	var endpoint string
	if runtime.GOOS == "linux" {
		// Host networking lets Prometheus scrape the loopback exporter on Linux.
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		endpoint = listener.Addr().String()
		if err := listener.Close(); err != nil {
			return fmt.Errorf("release Prometheus port: %w", err)
		}
		args := append([]string{"--network=host"}, prometheusArgs(scrapeAddress, endpoint)...)
		if err := services.startContainer(ctx, name, args...); err != nil {
			return fmt.Errorf("start Prometheus with host networking on %s: %w", services.engine, err)
		}
	} else {
		_, port, err := net.SplitHostPort(scrapeAddress)
		if err != nil {
			return err
		}
		host := "host.docker.internal"
		if strings.Contains(filepath.Base(services.engine), "podman") {
			host = "host.containers.internal"
		}
		endpoint, err = services.runContainer(ctx, name, "9090", prometheusArgs(net.JoinHostPort(host, port), "0.0.0.0:9090")...)
		if err != nil {
			return err
		}
	}
	m.url = "http://" + endpoint
	readyCtx, finish := context.WithTimeout(ctx, 15*time.Second)
	defer finish()
	if err := waitReady(readyCtx, func(ctx context.Context) error {
		return m.get(ctx, "/api/v1/alerts", nil)
	}); err != nil {
		return prometheusStartupError(services.engine, "rules", err)
	}
	if err := waitReady(readyCtx, func(ctx context.Context) error {
		result, err := m.query(ctx, `up{job="upgrade-lab"} == 1`)
		if err == nil && len(result) == 0 {
			return fmt.Errorf("waiting for a successful metrics scrape")
		}
		return err
	}); err != nil {
		return prometheusStartupError(services.engine, "scrape", err)
	}
	return nil
}

func prometheusStartupError(engine, step string, err error) error {
	if runtime.GOOS == "linux" {
		return fmt.Errorf("wait for Prometheus %s (check that %s supports host networking and can reach host loopback): %w", step, engine, err)
	}
	return fmt.Errorf("wait for Prometheus %s: %w", step, err)
}

func prometheusArgs(scrapeAddress, listenAddress string) []string {
	config := fmt.Sprintf(`global:
  scrape_interval: 1s
  scrape_timeout: 1s
  evaluation_interval: 1s
rule_files:
  - /tmp/upgrade-lab-rules.yml
scrape_configs:
  - job_name: upgrade-lab
    static_configs:
      - targets: [%q]
`, scrapeAddress)
	const start = `printf '%s' "$1" > /tmp/upgrade-lab.yml
printf '%s' "$2" > /tmp/upgrade-lab-rules.yml
exec /bin/prometheus --config.file=/tmp/upgrade-lab.yml --storage.tsdb.path=/prometheus --storage.tsdb.retention.time=1d --web.listen-address="$3"`
	return []string{"--entrypoint", "/bin/sh", prometheusImage, "-ec", start, "upgrade-lab", config, upgradeAlertRules, listenAddress}
}

func (m *labMonitor) get(ctx context.Context, path string, result any) (retErr error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.url+path, nil)
	if err != nil {
		return err
	}
	response, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("query returned HTTP %d", response.StatusCode)
	}
	var payload struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
		Error  string          `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return err
	}
	if payload.Status != "success" {
		return fmt.Errorf("query failed: %s", payload.Error)
	}
	if result != nil {
		return json.Unmarshal(payload.Data, result)
	}
	return nil
}

func (m *labMonitor) query(ctx context.Context, expression string) ([]metricSample, error) {
	var response struct {
		Result []metricSample `json:"result"`
	}
	err := m.get(ctx, "/api/v1/query?query="+url.QueryEscape(expression), &response)
	return response.Result, err
}

func (m *labMonitor) trackAlerts(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		alerts, err := m.readAlerts(ctx)
		m.updateAlerts(time.Now().UTC(), alerts, err)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// A successful alerts response can be empty because a scrape timed out.
// Read the alerts with their rule evaluations, and require healthy scrapes
// spanning those evaluations before treating a disappearance as recovery.
func (m *labMonitor) readAlerts(ctx context.Context) ([]monitoredAlert, error) {
	var response struct {
		Groups []struct {
			Rules []struct {
				Health         string           `json:"health"`
				LastEvaluation time.Time        `json:"lastEvaluation"`
				Alerts         []monitoredAlert `json:"alerts"`
			} `json:"rules"`
		} `json:"groups"`
	}
	if err := m.get(ctx, "/api/v1/rules?type=alert", &response); err != nil {
		return nil, err
	}
	// Both intervals are one second. Allow for scheduling jitter and keep
	// the last known state until a failed scrape has left the window.
	const healthy = `min_over_time(up{job="upgrade-lab"}[4s]) == 1 and count_over_time(up{job="upgrade-lab"}[4s]) >= 3`
	samples, err := m.query(ctx, healthy)
	if err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("waiting for successful lab scrapes, showing last known alerts")
	}
	var alerts []monitoredAlert
	if len(response.Groups) != 1 || len(response.Groups[0].Rules) == 0 {
		return nil, fmt.Errorf("waiting for lab alert rules")
	}
	for _, rule := range response.Groups[0].Rules {
		if rule.Health != "ok" || time.Since(rule.LastEvaluation) > 2*time.Second {
			return nil, fmt.Errorf("waiting for a healthy rule evaluation, showing last known alerts")
		}
		alerts = append(alerts, rule.Alerts...)
	}
	return alerts, nil
}

func (m *labMonitor) updateAlerts(now time.Time, alerts []monitoredAlert, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.alertError = err.Error()
		return
	}
	m.alertError = ""
	active := make(map[string]monitoredAlert, len(alerts))
	for _, alert := range alerts {
		// Prometheus identifies an alert instance by its label set.
		key, err := json.Marshal(alert.Labels)
		if err != nil {
			m.alertError = fmt.Sprintf("encode alert labels: %v", err)
			return
		}
		active[string(key)] = alert
	}
	for key, previous := range m.active {
		if _, present := active[key]; !present && previous.State == "firing" {
			previous.State = "resolved"
			previous.ResolvedAt = &now
			m.resolved = append(m.resolved, previous)
		}
	}
	if excess := len(m.resolved) - resolvedAlertLimit; excess > 0 {
		m.resolved = m.resolved[excess:]
	}
	m.active = active
}

func (m *labMonitor) snapshot() monitoringView {
	m.mu.Lock()
	defer m.mu.Unlock()
	view := monitoringView{PrometheusURL: m.url, AlertError: m.alertError, Alerts: make([]monitoredAlert, 0, len(m.active)+len(m.resolved))}
	for _, alert := range m.active {
		view.Alerts = append(view.Alerts, alert)
	}
	view.Alerts = append(view.Alerts, m.resolved...)
	return view
}

func (l *lab) serveMonitoring(w http.ResponseWriter, r *http.Request) {
	view := l.monitor.snapshot()
	metrics, err := l.monitor.query(r.Context(), labMetricsQuery)
	if err != nil {
		view.MetricsError = err.Error()
	}
	view.Metrics = metrics
	respond(w, http.StatusOK, view)
}
