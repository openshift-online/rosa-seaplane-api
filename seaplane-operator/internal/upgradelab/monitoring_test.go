package upgradelab

import (
	"errors"
	"testing"
	"time"
)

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
