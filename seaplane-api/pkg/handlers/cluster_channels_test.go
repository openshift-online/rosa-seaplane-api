package handlers

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/featuregate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestClusterChannelsListAndInstall(t *testing.T) {
	channel := &v1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "stable-4.20", Namespace: v1.ChannelNamespace},
		Status:     v1.ChannelStatus{Default: &v1.ChannelRelease{Version: "4.20.14", Image: "example.test/release:4.20.14"}},
	}
	private := channel.DeepCopy()
	private.Name = "private-nightly-4.20"
	closed := channel.DeepCopy()
	closed.Name = "fast-4.20"
	yesterday := metav1.NewTime(time.Now().Add(-24 * time.Hour))
	closed.Spec.InstallsClosedDate = &yesterday
	missing := channel.DeepCopy()
	missing.Name = "eus-4.20"
	missing.Status.Default = nil
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channel, private, closed, missing).Build()
	logger := slog.Default()
	h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	ctx := testContext(testAccountID)
	list := httptest.NewRecorder()
	h.ListChannels(list, httptest.NewRequest(http.MethodGet, "/api/v0/channels", nil).WithContext(ctx))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), channel.Name) || strings.Contains(list.Body.String(), private.Name) || strings.Contains(list.Body.String(), closed.Name) || strings.Contains(list.Body.String(), missing.Name) {
		t.Fatalf("list channels returned %d: %s", list.Code, list.Body)
	}
	for _, tc := range []struct {
		name, channel, image string
		want                 int
	}{
		{name: "default", channel: channel.Name, want: http.StatusCreated},
		{name: "raw-image", channel: channel.Name, image: "example.test/other:1", want: http.StatusUnprocessableEntity},
		{name: "missing-target", channel: missing.Name, want: http.StatusUnprocessableEntity},
		{name: "closed", channel: closed.Name, want: http.StatusUnprocessableEntity},
		{name: "private", channel: private.Name, want: http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channel, private, closed, missing).Build()
			h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
			spec := map[string]any{
				"channel": tc.channel, "dnsReservationId": testDNSReservationUID,
				"hostedCluster": map[string]any{"release": map[string]any{"image": tc.image}, "networking": map[string]any{}},
			}
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(clusterBody(tc.name, spec))).WithContext(ctx)
			h.Create(response, request)
			if response.Code != tc.want {
				t.Fatalf("create returned %d, want %d: %s", response.Code, tc.want, response.Body)
			}
			if tc.want == http.StatusCreated {
				var stored v1.Cluster
				if err := db.Get(ctx, client.ObjectKey{Namespace: "account-" + testAccountID, Name: tc.name}, &stored); err != nil || stored.Spec.HostedCluster.Release.Image != channel.Status.Default.Image {
					t.Fatalf("stored image = %q, err = %v", stored.Spec.HostedCluster.Release.Image, err)
				}
			}
		})
	}
}

func TestClusterInstallPinRequiresBothControls(t *testing.T) {
	channel := &v1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "stable-4.20", Namespace: v1.ChannelNamespace},
		Status: v1.ChannelStatus{
			Default:  &v1.ChannelRelease{Version: "4.20.14", Image: "default-image"},
			Releases: []v1.ChannelRelease{{Version: "4.20.13", Image: "pin-image"}},
		},
	}
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channel).Build()
	logger := slog.Default()
	h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	ctx := testContext(testAccountID)
	cluster := &v1.Cluster{Spec: v1.ClusterSpec{Channel: channel.Name, InstallPinVersion: "4.20.13"}}
	allowed := validation.NewFeatureGateContext(featuregate.Default, map[string]bool{clusterUpgradeTestControls: true})
	if err := h.resolveInstallRelease(ctx, cluster, allowed, false); err == nil {
		t.Fatal("an entitled account bypassed the deployment gate")
	}
	h.upgradeTestControls = true
	if err := h.resolveInstallRelease(ctx, cluster, validation.DefaultFeatureGateContext(), false); err == nil {
		t.Fatal("a test deployment bypassed the account gate")
	}
	if err := h.resolveInstallRelease(ctx, cluster, allowed, false); err != nil {
		t.Fatalf("valid pin: %+v", err)
	}
	if cluster.Spec.HostedCluster.Release.Image != "pin-image" || cluster.Labels[v1.PinVersionLabel] != "4.20.13" {
		t.Fatalf("resolved pin = %q, labels = %v", cluster.Spec.HostedCluster.Release.Image, cluster.Labels)
	}
}

func TestEligibleChannelsChecksTheEUSIntermediate(t *testing.T) {
	cluster := &v1.Cluster{Spec: v1.ClusterSpec{Channel: "stable-4.20"}, Status: v1.ClusterStatus{Version: "4.20.14"}}
	channels := []v1.Channel{
		{ObjectMeta: metav1.ObjectMeta{Name: "fast-4.20"}, Status: v1.ChannelStatus{Default: &v1.ChannelRelease{Version: "4.20.15", Image: "fast"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "stable-4.21"}, Status: v1.ChannelStatus{Default: &v1.ChannelRelease{Version: "4.21.7", Image: "intermediate"}}, Spec: v1.ChannelSpec{RequiredAcknowledgements: []string{"ack"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "eus-4.22"}, Status: v1.ChannelStatus{Default: &v1.ChannelRelease{Version: "4.22.1", Image: "final"}}},
	}
	pools := []v1.NodePool{{Status: v1.NodePoolStatus{Version: "4.19.12"}}}
	gates := validation.DefaultFeatureGateContext()
	now := time.Now()
	check := func(size int) {
		t.Helper()
		targets := eligibleChannelTargets(cluster, channels, gates, pools, now)
		if len(targets) != size {
			t.Fatalf("eligible = %v, want %d channels", targets, size)
		}
	}
	check(1) // Both minor moves are blocked on the intermediate acknowledgement.
	cluster.Spec.UpgradeAcknowledgements = []string{"ack"}
	check(2) // Workers can tolerate the first leg.
	pools[0].Status.Version = "4.20.14"
	check(3)
	channels[1].Status.ExcludedVersions = []string{"4.21.7"}
	check(1) // A platform exclusion also blocks the full EUS move.
}
