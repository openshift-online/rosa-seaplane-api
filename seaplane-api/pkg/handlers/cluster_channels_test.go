package handlers

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/featuregate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	disabled := channel.DeepCopy()
	disabled.Name = "stable-alt-4.20"
	disabled.Status.Conditions = []metav1.Condition{{Type: v1.ChannelAllowed, Status: metav1.ConditionFalse}}
	channels := []client.Object{channel, private, closed, missing, disabled}
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channels...).Build()
	logger := slog.Default()
	h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	ctx := testContext(testAccountID)
	list := httptest.NewRecorder()
	h.ListChannels(list, httptest.NewRequest(http.MethodGet, "/api/v0/channels", nil).WithContext(ctx))
	var listing public.ChannelListing
	if err := json.Unmarshal(list.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(listing.Items))
	for _, item := range listing.Items {
		got = append(got, item.Name)
	}
	slices.Sort(got)
	if list.Code != http.StatusOK || !slices.Equal(got, []string{channel.Name, testDefaultChannel}) {
		t.Fatalf("list channels returned %d: %s", list.Code, list.Body)
	}
	// I24: submitting a channel outside the selectable list cannot create a
	// cluster, including a disabled channel with a stale default.
	for _, tc := range []struct {
		name, channel, image string
		want                 int
		field                string
		cause                metav1.CauseType
	}{
		{name: "default", channel: channel.Name, want: http.StatusCreated},
		{name: "raw-image", channel: channel.Name, image: "example.test/other:1", want: http.StatusUnprocessableEntity, field: "spec.hostedCluster.release.image", cause: "UpgradeControlGrantRequired"},
		{name: "missing-target", channel: missing.Name, want: http.StatusUnprocessableEntity, field: "spec.channel", cause: "ChannelNoDefault"},
		{name: "closed", channel: closed.Name, want: http.StatusUnprocessableEntity, field: "spec.channel", cause: "ChannelInstallsClosed"},
		{name: "private", channel: private.Name, want: http.StatusUnprocessableEntity, field: "spec.channel", cause: "ChannelGrantRequired"},
		{name: "disabled", channel: disabled.Name, want: http.StatusUnprocessableEntity, field: "spec.channel", cause: "ChannelUnavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channels...).Build()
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
			var stored v1.Cluster
			err := db.Get(ctx, client.ObjectKey{Namespace: "account-" + testAccountID, Name: tc.name}, &stored)
			if tc.cause != "" {
				assertUpgradeRejection(t, response, tc.field, tc.cause)
				if !apierrors.IsNotFound(err) {
					t.Fatalf("rejected install should leave no cluster, get returned %v", err)
				}
			} else if err != nil || stored.Spec.Channel != channel.Name || stored.Spec.HostedCluster.Release.Image != channel.Status.Default.Image {
				t.Fatalf("stored channel = %q, image = %q, err = %v", stored.Spec.Channel, stored.Spec.HostedCluster.Release.Image, err)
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
	cluster := &v1.Cluster{Spec: v1.ClusterSpec{Channel: channel.Name, PinVersion: "4.20.13"}}
	allowed := validation.NewFeatureGateContext(featuregate.Default, map[string]bool{clusterUpgradeVersionPin: true})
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
		targets := eligibleChannelTargets(cluster, channels, gates, pools, false, now)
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
