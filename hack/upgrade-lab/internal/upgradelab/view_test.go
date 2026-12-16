package upgradelab

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestLabFleetStateAndTimeline(t *testing.T) {
	instance := newHTTPTestLab(t)
	instance.scheduler.Client = instance.client
	cluster := &api.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "cluster-1", UID: "uid-1"}}
	cluster.Spec.Channel = seedChannel
	mock := instance.sim.AddCluster(string(cluster.UID), fleetsim.Behavior{})
	if err := instance.client.Create(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	handler := instance.routes()
	checkState := func(status string, stable int) {
		t.Helper()
		instance.updateView(t.Context())
		w := labRequest(t, handler, http.MethodGet, "/lab/state", "", http.StatusOK)
		view := parseResponse[viewState](t, w)
		if len(view.Clusters) != 1 || view.Clusters[0].Status != status || view.Stable != stable {
			t.Fatalf("fleet view: clusters=%+v, stable=%d, want %s and stable=%d", view.Clusters, view.Stable, status, stable)
		}
	}
	checkState("Installing", 0)

	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"arm","name":"cluster-1","failure":"during-soak"}`, http.StatusOK)
	if mock.Armed != fleetsim.DuringSoak {
		t.Fatalf("fault did not arm: %s", mock.Armed)
	}
	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"recover","name":"cluster-1"}`, http.StatusUnprocessableEntity)
	labRequest(t, handler, http.MethodPost, "/lab/action", `{"kind":"arm","name":"cluster-1"}`, http.StatusOK)
	if mock.Armed != "" {
		t.Fatalf("disarming left pending fault %s", mock.Armed)
	}
	cluster.Status.Version = "4.20.48"
	cluster.Status.CompletedRelease = &api.CompletedRelease{}
	cluster.Status.UpgradeQueue = &api.UpgradeQueue{WaitingSince: &metav1.Time{Time: instance.sim.Clock.Now()}}
	if err := instance.client.Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	checkState("Queued", 0)
	checkState("Queued", 0)
	cluster.Status.Version = "4.20.49"
	cluster.Status.UpgradeQueue = nil
	if err := instance.client.Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	checkState("Stable", 1)

	w := labRequest(t, handler, http.MethodGet, "/lab/timeline/cluster-1", "", http.StatusOK)
	events := parseResponse[[]timelineEvent](t, w)
	if len(events) != 3 || !strings.Contains(events[0].Message, "Installing") ||
		!strings.Contains(events[1].Message, "Queued") || !strings.Contains(events[2].Message, "running 4.20.49") {
		t.Fatalf("timeline should contain each transition once: %+v", events)
	}
	if err := instance.client.Delete(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	instance.updateView(t.Context())
	if len(instance.view.Clusters) != 0 || len(instance.sim.Clusters) != 0 || instance.view.Stable != 0 {
		t.Fatalf("deleted cluster remains in the fleet: %+v", instance.view.Clusters)
	}
}

func TestLabClusterStatusDuringUpgrade(t *testing.T) {
	instance := newHTTPTestLab(t)
	now := metav1.NewTime(instance.sim.Clock.Now())
	past := metav1.NewTime(now.Add(-seconds(instance.settings.TimeoutSeconds)))
	tests := []struct {
		name    string
		slot    bool
		status  api.ClusterStatus
		deleted bool
		pinned  bool
		paused  bool
	}{
		{name: "Deleting", deleted: true},
		{name: "Targeting", slot: true},
		{name: "Upgrading", slot: true, status: api.ClusterStatus{Upgrade: &api.ClusterUpgrade{TargetedAt: now}}},
		{name: "Stuck", slot: true, status: api.ClusterStatus{Upgrade: &api.ClusterUpgrade{TargetedAt: past}}},
		{name: "Soaking", slot: true, status: api.ClusterStatus{Upgrade: &api.ClusterUpgrade{TargetedAt: past, SuccessfulAt: &now, HealthySince: &now}}},
		{name: "Soak interrupted", slot: true, status: api.ClusterStatus{Upgrade: &api.ClusterUpgrade{SuccessfulAt: &now, HealthySince: &now, SoakInterrupted: true}}},
		{name: "Pinned", pinned: true},
		{name: "Automatic disabled", paused: true},
		{name: "Unhealthy", status: api.ClusterStatus{UpgradeQueue: &api.UpgradeQueue{UnhealthySince: &now, WaitingSince: &now}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster := &api.Cluster{Status: tt.status}
			cluster.Status.CompletedRelease = &api.CompletedRelease{}
			if tt.deleted {
				cluster.DeletionTimestamp = &now
			}
			if tt.pinned {
				cluster.Labels = map[string]string{api.PinVersionLabel: "4.20.48"}
			}
			cluster.Spec.DisableUpgrades = tt.paused
			if got := instance.clusterStatus(cluster, tt.slot); got != tt.name {
				t.Fatalf("cluster status = %q, want %q", got, tt.name)
			}
		})
	}
}

func TestLabReleaseViewShowsEvidenceWhileRerunIsPending(t *testing.T) {
	instance := newHTTPTestLab(t)
	handler := instance.routes()
	newest := instance.source.releases(seedChannel)[0]
	for _, ci := range []string{"failed", "pending"} {
		body := fmt.Sprintf(`{"kind":"release","channel":%q,"version":%q,"ci":%q,"excluded":true}`, seedChannel, newest.Version, ci)
		labRequest(t, handler, http.MethodPost, "/lab/action", body, http.StatusOK)
	}
	w := labRequest(t, handler, http.MethodGet, "/lab/releases/"+seedChannel, "", http.StatusOK)
	rows := parseResponse[[]releaseView](t, w)
	if len(rows) == 0 || rows[0].Version != newest.Version || rows[0].CI != "pending" || rows[0].Evidence != "failed" || !rows[0].Excluded {
		t.Fatalf("release view lost Cincinnati exclusion or CI result: %+v", rows)
	}
	labRequest(t, handler, http.MethodGet, "/lab/releases/unknown", "", http.StatusBadRequest)
}
