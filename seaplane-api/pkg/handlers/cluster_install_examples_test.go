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
		document, err = os.ReadFile("../../../../rosa-seaplane-cluster-ugprades/docs/design/cluster-upgrades-examples.md") //nolint:misspell // The sibling worktree has this literal directory name.
		if os.IsNotExist(err) {
			document, err = os.ReadFile("../../../seaplane-operator/internal/controller/testdata/cluster-upgrades-examples.md")
		}
	} else {
		document, err = os.ReadFile(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(document), "\r\n", "\n")
}

func runInstallExample(t *testing.T, cells []string) {
	t.Helper()
	const raw = "registry.example/unvalidated:nightly"
	const name = "example"
	ctx := testContext(testAccountID)
	request, outcome := cells[1], cells[2]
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
	patch := ""
	switch request {
	case "channel stable-4.20":
	case "no channel":
		delete(spec, "channel")
	case "channel stable-4.20 and a raw image; the account has the raw-image gate":
		release["image"], grants[rawInstallReleaseImage] = raw, true
	case "a raw image and no channel; the account has the raw-image gate":
		delete(spec, "channel")
		release["image"], grants[rawInstallReleaseImage] = raw, true
	case "channel stable-4.20 and a raw image":
		release["image"] = raw
	case "channel stable-4.20 and pin 4.20.13; the account has the pin gate":
		spec["pinVersion"], grants[clusterUpgradeVersionPin] = initial.Version, true
	case "channel stable-4.20 and pin 4.20.99; the account has the pin gate":
		spec["pinVersion"], grants[clusterUpgradeVersionPin] = "4.20.99", true
	case "channel stable-4.20, a raw image and a pin; the account has both gates":
		release["image"], spec["pinVersion"] = raw, initial.Version
		grants[rawInstallReleaseImage], grants[clusterUpgradeVersionPin] = true, true
	case "channel stable-4.20 and a raw image; stable-4.20 has no Default Z; the account has the raw-image gate":
		release["image"], grants[rawInstallReleaseImage], channel.Status.Default = raw, true, nil
	case "channel stable-4.20 with upgrades disabled; the account has that gate":
		spec["disableUpgrades"], grants[disableAutomaticUpgrades] = true, true
	case "channel fast-4.21, which requires a feature gate the account lacks":
		channel.Name, spec["channel"] = "fast-4.21", "fast-4.21"
		channel.Spec.FeatureGates = []string{privateUpgradeChannels}
		channel.Status.Default = &v1.ChannelRelease{Version: "4.21.15", Image: "example.test/release:4.21.15"}
	case "after install, the account changes the pin to 4.20.15 through the API; it has the pin gate":
		spec["pinVersion"], grants[clusterUpgradeVersionPin] = initial.Version, true
		patch = selected.Version
	case "after install, a customer account tries to set the pin through the API":
		patch = selected.Version
	case "after install, the account pins 4.20.99 through the API; it has the pin gate":
		grants[clusterUpgradeVersionPin], patch = true, "4.20.99"
	default:
		t.Fatalf("unsupported install request %q", request)
	}
	want := installExampleOutcome(t, request, outcome, cells[3], raw, initial, selected)
	db := newClusterTestClientBuilder(newTestScheme()).WithObjects(channel, &v1.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{Name: "features", Namespace: accountNamespace},
		Spec:       v1.AccountFeatureGateSpec{FeatureGates: grants, AccountID: testAccountID},
	}).Build()
	logger := slog.Default()
	h := NewClusterHandler(seaplanedb.NewClientFrom(db, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger,
		WithUpgradeTestControls(true), WithRequireUpgradeChannel(true))
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{"name": name}, "spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.Create(w, httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(body)).WithContext(ctx))
	wantStatus := http.StatusCreated
	if patch == "" && want.cause != "" {
		wantStatus = http.StatusUnprocessableEntity
	}
	if w.Code != wantStatus {
		t.Fatalf("%s: create returned %d, want %d: %s", cells[1], w.Code, wantStatus, w.Body)
	}
	if wantStatus != http.StatusCreated {
		assertUpgradeRejection(t, w, want.field, want.cause)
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
	if cluster.Spec.Channel != channel.Name || cluster.Spec.HostedCluster.Release.Image != want.image ||
		cluster.Labels[v1.PinVersionLabel] != want.pin || cluster.Spec.DisableUpgrades != want.disabled {
		t.Fatalf("%s: wrong stored installation: %+v", outcome, cluster)
	}
	if patch == "" {
		return
	}
	checkInstallExamplePatch(t, h, read, request, outcome, selected.Version, patch, want)
}

func checkInstallExamplePatch(t *testing.T, h *ClusterHandler, read func() v1.Cluster, request, outcome, selectedVersion, patch string, want installExpectation) {
	t.Helper()
	const name = "example"
	ctx := testContext(testAccountID)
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
	if want.cause != "" {
		wantStatus, wantPin = http.StatusUnprocessableEntity, want.pin
	}
	if patched.Code != wantStatus {
		t.Fatalf("%s: patch returned %d, want %d: %s", request, patched.Code, wantStatus, patched.Body)
	}
	if want.cause != "" {
		if got := assertUpgradeRejection(t, patched, want.field, want.cause); want.message != "" && got.Message != want.message {
			t.Fatalf("pin rejected for %q, want %q", got.Message, want.message)
		}
	}
	cluster := read()
	if cluster.Labels[v1.PinVersionLabel] != wantPin || cluster.Spec.HostedCluster.Release.Image != want.image {
		t.Fatal("patch did not update only the pin for the operator")
	}
	if outcome == "the cluster is upgraded to 4.20.15" {
		if wantPin != selectedVersion {
			t.Fatalf("documented patch must pin %s, got %s", selectedVersion, wantPin)
		}
		if cleared := patchPin(`""`); cleared.Code != http.StatusOK {
			t.Fatalf("clear pin: %d %s", cleared.Code, cleared.Body)
		}
		if _, exists := read().Labels[v1.PinVersionLabel]; exists {
			t.Fatal("clearing the pin left the SRE pin label")
		}
	}
}

type installExpectation struct {
	image, pin, field, message string
	cause                      metav1.CauseType
	disabled                   bool
}

func installExampleOutcome(t *testing.T, request, outcome, rules, raw string, initial, selected v1.ChannelRelease) installExpectation {
	t.Helper()
	var cause metav1.CauseType
	var field, rule, initialPin, message string
	wantImage, disabled := selected.Image, false
	switch outcome {
	case "installs 4.20.15":
	case "installs the raw image":
		wantImage = raw
	case "installs 4.20.13 with the pin label", "the cluster is upgraded to 4.20.15":
		wantImage, initialPin = initial.Image, initial.Version
	case "installs 4.20.15 and is never upgraded automatically":
		disabled = true
	case "rejected: no raw-image gate":
		field, cause, rule = "spec.hostedCluster.release.image", "UpgradeControlGrantRequired", "N3"
	case "rejected: unknown release":
		field, cause, rule = "spec.pinVersion", "PinReleaseUnknown", "N3"
	case "rejected: the channel is not selectable":
		field, cause, rule = "spec.channel", "ChannelNoDefault", "N1"
	case "rejected: no pin gate. Only SRE can pin the cluster, through a ZOA TA":
		field, cause, rule = "spec.pinVersion", metav1.CauseTypeFieldValueInvalid, "N3"
		message = "requires feature gate ClusterUpgradeVersionPin which is not enabled in Default feature set"
	case "rejected":
		field, cause, rule = "spec.channel", "ChannelRequired", "N1"
		switch request {
		case "channel stable-4.20, a raw image and a pin; the account has both gates":
			field, cause, rule = "spec.pinVersion", "ReleaseInputsConflict", "N4"
		case "channel fast-4.21, which requires a feature gate the account lacks":
			cause = "ChannelGrantRequired"
		}
	default:
		t.Fatalf("unsupported install result %q", outcome)
	}
	if cause != "" && firstExampleRule(rules) != rule {
		t.Fatalf("fixture expects rejection under %s, documented rules are %s", rule, rules)
	}
	return installExpectation{image: wantImage, pin: initialPin, disabled: disabled, field: field, cause: cause, message: message}
}

func firstExampleRule(rules string) string {
	first, _, _ := strings.Cut(rules, ",")
	first, _, _ = strings.Cut(first, ":")
	return first
}

func assertUpgradeRejection(t *testing.T, response *httptest.ResponseRecorder, field string, cause metav1.CauseType) metav1.StatusCause {
	t.Helper()
	var status metav1.Status
	if err := json.Unmarshal(response.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Details == nil || len(status.Details.Causes) != 1 ||
		status.Details.Causes[0].Field != field || status.Details.Causes[0].Type != cause {
		t.Fatalf("want rejection %s on %s, got %s", cause, field, response.Body)
	}
	return status.Details.Causes[0]
}
