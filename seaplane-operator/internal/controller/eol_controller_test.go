package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type recordingNotifier struct {
	notices []EOLNotification
	err     error
}

func (n *recordingNotifier) Notify(_ context.Context, notice EOLNotification) error {
	n.notices = append(n.notices, notice)
	return n.err
}

func TestEOLMigrationNotifiesAndChecksBothLegs(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	now := start.Add(-24 * time.Hour)
	deadline := metav1.NewTime(start.Add(72 * time.Hour))
	channel := func(name, version string) *api.Channel {
		return &api.Channel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace},
			Spec:       api.ChannelSpec{RequiredAcknowledgements: []string{"ack"}},
			Status:     api.ChannelStatus{Default: &api.ChannelRelease{Version: version, Image: "image-" + version}},
		}
	}
	current := channel("eus-4.20", "4.20.14")
	current.Spec.EOLDate = &deadline
	intermediate := channel("stable-4.21", "4.21.7")
	destination := channel("eus-4.22", "4.22.1")
	cluster := &api.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "account", UID: "cluster-uid"}}
	cluster.Spec.Channel = current.Name
	cluster.Spec.HostedCluster.Release.Image = current.Status.Default.Image
	cluster.Status.Version = current.Status.Default.Version
	cluster.Status.Phase = api.ClusterPhaseReady
	cluster.Status.Conditions = []metav1.Condition{{Type: "Available", Status: metav1.ConditionTrue}}
	pool := &api.NodePool{ObjectMeta: metav1.ObjectMeta{Name: "workers", Namespace: cluster.Namespace, Labels: map[string]string{api.ClusterUIDLabel: string(cluster.UID)}}}
	pool.Status.Version = "4.19.12"
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	db := fake.NewClientBuilder().WithScheme(scheme).WithObjects(current, intermediate, destination, cluster, pool).
		WithStatusSubresource(cluster).Build()
	notifier := &recordingNotifier{err: errors.New("unavailable")}
	reconciler := &EOLReconciler{Client: db, Notifier: notifier, Clock: func() time.Time { return now }, NoticeLead: 24 * time.Hour, MigrationWindow: 72 * time.Hour}
	reconcile := func() {
		t.Helper()
		if err := reconciler.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if err := db.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil || cluster.Spec.Channel != want {
			t.Fatalf("channel = %s, error = %v, want %s", cluster.Spec.Channel, err, want)
		}
	}
	if err := reconciler.Reconcile(ctx); !errors.Is(err, notifier.err) {
		t.Fatalf("expected the failed notification to be retried: %v", err)
	}
	notifier.err = nil
	reconcile()
	reconcile()
	if len(notifier.notices) != 2 || notifier.notices[0] != notifier.notices[1] || !notifier.notices[0].ScheduledAt.Equal(start) {
		t.Fatalf("notices = %+v", notifier.notices)
	}
	check(current.Name)
	now = start
	reconcile()
	check(current.Name)
	pool.Status.Version = "4.20.14"
	if err := db.Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cluster.Labels = map[string]string{api.PinVersionLabel: current.Status.Default.Version}
	if err := db.Update(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	reconcile()
	check(current.Name)
	delete(cluster.Labels, api.PinVersionLabel)
	if err := db.Update(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	reconcile()
	check(destination.Name)
}
