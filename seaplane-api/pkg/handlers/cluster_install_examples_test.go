package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestUpgradeDesignInstallAndPin(t *testing.T) {
	document := readUpgradeExampleTables(t)
	count := 0
	for line := range strings.SplitSeq(document, "\n") {
		suffix, found := strings.CutPrefix(line, "| A")
		if !found || len(suffix) == 0 || suffix[0] < '0' || suffix[0] > '9' {
			continue
		}
		cells := strings.SplitN(strings.Trim(line, "|"), "|", 4)
		if len(cells) != 4 {
			t.Fatalf("invalid install row %q", line)
		}
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		count++
		if cells[0] != fmt.Sprintf("A%d", count) {
			t.Fatalf("missing install row A%d", count)
		}
		t.Run(cells[0], func(t *testing.T) { runInstallExample(t, cells) })
	}
	if count != 14 {
		t.Fatalf("read %d install rows, want A1–A14", count)
	}
}

func readUpgradeExampleTables(t *testing.T) string {
	t.Helper()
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
	return string(document)
}

func runInstallExample(t *testing.T, cells []string) {
	t.Helper()
	const raw = "registry.example/unvalidated:nightly"
	const name = "example"
	ctx := testContext(testAccountID)
	id, outcome := cells[0], cells[2]
	accountNamespace := "account-" + testAccountID
	initial := v1.ChannelRelease{Version: "4.20.13", Image: "example.test/release:4.20.13"}
	selected := v1.ChannelRelease{Version: "4.20.15", Image: "example.test/release:4.20.15"}
	channel := &v1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "stable-4.20", Namespace: v1.ChannelNamespace},
		Status:     v1.ChannelStatus{Default: &selected, Releases: []v1.ChannelRelease{initial, selected}},
	}
	release := make(map[string]any)
	spec := map[string]any{
		"channel": channel.Name, "dnsReservationId": testDNSReservationUID,
		"hostedCluster": map[string]any{"release": release, "networking": map[string]any{}},
	}
	grants := make(map[string]bool)
	wantImage, patch := selected.Image, ""
	switch id {
	case "A1":
	case "A2":
		delete(spec, "channel")
	case "A3":
		release["image"], grants[rawInstallReleaseImage], wantImage = raw, true, raw
	case "A4":
		delete(spec, "channel")
		release["image"], grants[rawInstallReleaseImage] = raw, true
	case "A5":
		release["image"] = raw
	case "A6":
		spec["pinVersion"], grants[clusterUpgradeVersionPin], wantImage = initial.Version, true, initial.Image
	case "A7":
		spec["pinVersion"], grants[clusterUpgradeVersionPin] = "4.20.99", true
	case "A8":
		release["image"], spec["pinVersion"] = raw, initial.Version
		grants[rawInstallReleaseImage], grants[clusterUpgradeVersionPin] = true, true
	case "A9":
		release["image"], grants[rawInstallReleaseImage], channel.Status.Default = raw, true, nil
	case "A10":
		spec["disableUpgrades"], grants[disableAutomaticUpgrades] = true, true
	case "A11":
		channel.Name, spec["channel"] = "fast-4.21", "fast-4.21"
		channel.Spec.FeatureGates = []string{privateUpgradeChannels}
		channel.Status.Default = &v1.ChannelRelease{Version: "4.21.15", Image: "example.test/release:4.21.15"}
	case "A12":
		spec["pinVersion"], grants[clusterUpgradeVersionPin], wantImage = initial.Version, true, initial.Image
		patch = selected.Version
	case "A13":
		patch = selected.Version
	case "A14":
		grants[clusterUpgradeVersionPin], patch = true, "4.20.99"
	default:
		t.Fatalf("unhandled install example %s", id)
	}
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channel, &v1.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{Name: "features", Namespace: accountNamespace},
		Spec:       v1.AccountFeatureGateSpec{FeatureGates: grants, AccountID: testAccountID},
	}).Build()
	logger := slog.Default()
	h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger, WithUpgradeTestControls(true))
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{"name": name}, "spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.Create(w, httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(body)).WithContext(ctx))
	wantStatus := http.StatusCreated
	if patch == "" && strings.HasPrefix(outcome, "rejected") {
		wantStatus = http.StatusUnprocessableEntity
	}
	if w.Code != wantStatus {
		t.Fatalf("%s: create returned %d, want %d: %s", cells[1], w.Code, wantStatus, w.Body)
	}
	if wantStatus != http.StatusCreated {
		return
	}
	read := func() v1.Cluster {
		t.Helper()
		var cluster v1.Cluster
		if err := db.Get(ctx, client.ObjectKey{Namespace: accountNamespace, Name: name}, &cluster); err != nil {
			t.Fatal(err)
		}
		return cluster
	}
	cluster := read()
	initialPin, _ := spec["pinVersion"].(string)
	if cluster.Spec.Channel != channel.Name || cluster.Spec.HostedCluster.Release.Image != wantImage ||
		cluster.Labels[v1.PinVersionLabel] != initialPin || cluster.Spec.DisableUpgrades != (id == "A10") {
		t.Fatalf("%s: wrong stored installation: %+v", outcome, cluster)
	}
	if patch == "" {
		return
	}
	patchPin := func(rawJSON string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPatch, "/api/v0/clusters/"+name, strings.NewReader(`{"spec":{"pinVersion":`+rawJSON+`}}`)).WithContext(ctx)
		req = mux.SetURLVars(req, map[string]string{"id": name})
		result := httptest.NewRecorder()
		h.Update(result, req)
		return result
	}
	patched := patchPin(fmt.Sprintf("%q", patch))
	wantStatus, wantPin := http.StatusOK, patch
	if strings.HasPrefix(outcome, "rejected") {
		wantStatus, wantPin = http.StatusUnprocessableEntity, initialPin
	}
	if patched.Code != wantStatus {
		t.Fatalf("%s: patch returned %d, want %d: %s", cells[1], patched.Code, wantStatus, patched.Body)
	}
	cluster = read()
	if cluster.Labels[v1.PinVersionLabel] != wantPin || cluster.Spec.HostedCluster.Release.Image != wantImage {
		t.Fatal("patch did not update only the pin for the operator")
	}
	if id == "A12" {
		if cleared := patchPin(`""`); cleared.Code != http.StatusOK {
			t.Fatalf("clear pin: %d %s", cleared.Code, cleared.Body)
		}
		if _, exists := read().Labels[v1.PinVersionLabel]; exists {
			t.Fatal("clearing the pin left the SRE pin label")
		}
	}
}
