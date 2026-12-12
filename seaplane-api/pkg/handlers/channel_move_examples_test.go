package handlers

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestUpgradeDesignChannelMoves(t *testing.T) {
	path := os.Getenv("SEAPLANE_UPGRADE_EXAMPLES")
	var document []byte
	var err error
	if path == "" {
		document, err = os.ReadFile("../../../../rosa-seaplane-cluster-ugprades/docs/design/cluster-upgrades-examples.md")
		if os.IsNotExist(err) {
			document, err = os.ReadFile("../../../seaplane-operator/internal/controller/testdata/cluster-upgrades-examples.md")
		}
	} else {
		document, err = os.ReadFile(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for line := range strings.SplitSeq(string(document), "\n") {
		if !strings.HasPrefix(line, "| M") {
			continue
		}
		cells := strings.SplitN(strings.Trim(line, "|"), "|", 7)
		if len(cells) != 7 {
			t.Fatalf("invalid channel-change row: %s", line)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		count++
		if cells[0] != fmt.Sprintf("M%d", count) {
			t.Fatalf("missing channel-change row M%d", count)
		}
		t.Run(cells[0], func(t *testing.T) { testChannelMoveExample(t, cells) })
	}
	if count == 0 {
		t.Fatal("document has no channel change examples")
	}
}

func testChannelMoveExample(t *testing.T, cells []string) {
	t.Helper()
	running, from, to, situation, expected := cells[1], cells[2], cells[3], cells[4], cells[5]
	channel := func(name string) *v1.Channel {
		_, major, minor, ok := v1.ChannelMinor(name)
		if !ok {
			t.Fatalf("invalid fixture channel %q", name)
		}
		version := fmt.Sprintf("%d.%d.7", major, minor)
		return &v1.Channel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: v1.ChannelNamespace},
			Status:     v1.ChannelStatus{Default: &v1.ChannelRelease{Version: version, Image: "example.test/release:" + version}},
			Spec:       v1.ChannelSpec{RequiredAcknowledgements: []string{"target-ack"}},
		}
	}
	final := channel(to)
	intermediate := channel("stable-4.21")
	intermediate.Spec.RequiredAcknowledgements = []string{"intermediate-ack"}
	cluster := &v1.Cluster{ObjectMeta: metav1.ObjectMeta{UID: "example"}}
	cluster.Status.Version = running
	cluster.Spec.Channel = from
	pool := &v1.NodePool{ObjectMeta: metav1.ObjectMeta{
		Name: "workers", Namespace: "account-" + testAccountID,
		Labels: map[string]string{v1.ClusterUIDLabel: string(cluster.UID)},
	}}
	pool.Status.Version = "4.20.1"
	ack := []string{"target-ack", "intermediate-ack"}
	closed := metav1.NewTime(time.Now().Add(-time.Hour))
	admin := strings.HasPrefix(situation, "SRE override;")
	switch situation {
	case "–":
	case "no acknowledgements given", "a required acknowledgement is missing", "SRE override; a required acknowledgement is missing":
		ack = nil
	case "fast-4.20 has no Default Z":
		final.Status.Default = nil
	case "a node pool runs 4.18", "SRE override; a node pool runs 4.18":
		pool.Status.Version = "4.18.1"
	case "a node pool reports no version":
		pool.Status.Version = ""
	case "no node pools":
		pool = nil
	case "the account lacks the channel's feature gate":
		final.Spec.FeatureGates = []string{"PrivateUpgradeChannels"}
	case "stable-4.21's installs have closed":
		if final.Name == intermediate.Name {
			final.Spec.InstallsClosedDate = &closed
		} else {
			intermediate.Spec.InstallsClosedDate = &closed
		}
	case "stable-4.21 has no Default Z":
		intermediate.Status.Default = nil
	case "a node pool runs 4.19":
		pool.Status.Version = "4.19.1"
	case "an upgrade to 4.20.14 is in flight":
		cluster.Status.Upgrade = &v1.ClusterUpgrade{Target: v1.ChannelRelease{Version: "4.20.14", Image: "old-target"}, Channel: from}
	default:
		t.Fatalf("unhandled situation %q", situation)
	}
	objects := []client.Object{final}
	if intermediate.Name != final.Name {
		objects = append(objects, intermediate)
	}
	if pool != nil {
		objects = append(objects, pool)
	}
	updated := cluster.DeepCopy()
	updated.Spec.Channel = to
	updated.Spec.UpgradeAcknowledgements = ack
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(objects...).Build()
	logger := slog.Default()
	handler := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	gates := validation.DefaultFeatureGateContext()
	ctx := testContext(testAccountID)
	var result *APIError
	if admin {
		result = handler.validateChannelChange(ctx, cluster, to, ack, gates, true)
	} else {
		result = handler.validateChannelUpdate(ctx, cluster, updated, gates)
	}
	if (result != nil) != (expected == "rejected") {
		t.Errorf("%s: channel validation = %+v, want %s (%s)", cells[0], result, expected, cells[6])
	}
	if cluster.Status.Upgrade != nil && (updated.Status.Upgrade == nil || updated.Status.Upgrade.Target != cluster.Status.Upgrade.Target) {
		t.Error("channel change replaced an active attempt")
	}
}
