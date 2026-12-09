package handlers

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
)

const kubeconfigPermit = `permit(principal, action == Seaplane::Action::"GetClusterKubeconfig", resource);`

type stubKubeconfigIssuer struct {
	calls                     int
	managementCluster         string
	namespace, secret, result string
	err                       error
}

func (s *stubKubeconfigIssuer) Issue(_ context.Context, managementCluster, namespace, secretName string) (string, error) {
	s.calls++
	s.managementCluster = managementCluster
	s.namespace = namespace
	s.secret = secretName
	return s.result, s.err
}

func TestKubeconfig_WhenCallerMayGetIt_ItShouldReturnTheFileAndNotLogTheToken(t *testing.T) {
	const token = "one-hour-service-account-token"
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	var logs bytes.Buffer
	issuer := &stubKubeconfigIssuer{result: "token: " + token}
	handler := kubeconfigHandler(t, &logs, issuer, kubeconfigPermit, cluster)

	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), token) {
		t.Fatal("response missing the token")
	}
	if strings.Contains(logs.String(), token) {
		t.Fatalf("logs contain the token: %s", logs.String())
	}
	if issuer.calls != 1 || issuer.managementCluster != "mc01" || issuer.namespace != "cluster-cluster-uid" || issuer.secret != "demo-admin-kubeconfig" {
		t.Fatalf("issuer %#v", issuer)
	}
}

func TestKubeconfig_WhenHostedClusterNameIsSet_ItShouldRequestThatSecret(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	cluster.Spec.HostedClusterName = "hc-authoritative"
	issuer := &stubKubeconfigIssuer{result: "token: ok"}
	handler := kubeconfigHandler(t, nil, issuer, kubeconfigPermit, cluster)

	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.secret != "hc-authoritative-admin-kubeconfig" || issuer.namespace != "cluster-cluster-uid" {
		t.Fatalf("issuer %#v", issuer)
	}
}

func TestKubeconfig_WhenHostedClusterNameIsPending_ItShouldUseTheCustomerName(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	cluster.Spec.HostedClusterName = seaplanev1alpha1.HostedClusterNamePending
	issuer := &stubKubeconfigIssuer{result: "token: ok"}
	handler := kubeconfigHandler(t, nil, issuer, kubeconfigPermit, cluster)

	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.secret != "demo-admin-kubeconfig" {
		t.Fatalf("issuer %#v", issuer)
	}
}

func TestKubeconfig_WhenCallerIsReadOnly_ItShouldDenyBeforeMinting(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	issuer := &stubKubeconfigIssuer{result: "token: secret"}
	handler := kubeconfigHandler(t, nil, issuer, clusterReadPermit, cluster)

	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.calls != 0 {
		t.Fatal("minter ran for a read-only caller")
	}
}

func TestKubeconfig_WhenAccountDoesNotOwnTheCluster_ItShouldNotFindIt(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	issuer := &stubKubeconfigIssuer{result: "token: secret"}
	handler := kubeconfigHandler(t, nil, issuer, kubeconfigPermit, cluster)

	w := kubeconfigRequest(handler, "demo", "210987654321")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.calls != 0 {
		t.Fatal("minter ran for another account")
	}
}

func TestKubeconfig_WhenCallerCanOnlyDescribe_ItShouldDeny(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	issuer := &stubKubeconfigIssuer{result: "token: secret"}
	handler := kubeconfigHandler(t, nil, issuer, `permit(principal, action == Seaplane::Action::"DescribeCluster", resource);`, cluster)
	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.calls != 0 {
		t.Fatal("minter ran for a describe-only caller")
	}
}

func TestKubeconfig_WhenClusterIsNotPlaced_ItShouldConflict(t *testing.T) {
	cluster := testClusterCR("cluster-uid", "demo", testAccountID)
	issuer := &stubKubeconfigIssuer{result: "token: secret"}
	handler := kubeconfigHandler(t, nil, issuer, kubeconfigPermit, cluster)
	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if issuer.calls != 0 {
		t.Fatal("minter ran for an unplaced cluster")
	}
}

func TestKubeconfig_WhenMintingIsNotConfigured_ItShouldBeUnavailable(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	handler := kubeconfigHandler(t, nil, nil, kubeconfigPermit, cluster)
	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func TestKubeconfig_WhenMintFails_ItShouldNotLogTheError(t *testing.T) {
	const token = "leaked-token-value"
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	var logs bytes.Buffer
	issuer := &stubKubeconfigIssuer{err: errContainsToken(token)}
	handler := kubeconfigHandler(t, &logs, issuer, kubeconfigPermit, cluster)
	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if strings.Contains(logs.String(), token) || strings.Contains(w.Body.String(), token) {
		t.Fatalf("token escaped logs=%s body=%s", logs.String(), w.Body.String())
	}
}

type errContainsToken string

func (e errContainsToken) Error() string { return "mint failed: " + string(e) }

func TestKubeconfig_WhenAllActionsIncludesTheAction_ItShouldAllow(t *testing.T) {
	cluster := placedCluster("cluster-uid", "demo", testAccountID, "mc01")
	issuer := &stubKubeconfigIssuer{result: "token: ok"}
	handler := kubeconfigHandler(t, nil, issuer, clusterAdminPermit, cluster)
	w := kubeconfigRequest(handler, "demo", testAccountID)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func kubeconfigHandler(t *testing.T, logs *bytes.Buffer, issuer *stubKubeconfigIssuer, policy string, cluster *seaplanev1alpha1.Cluster) *ClusterHandler {
	t.Helper()
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	fc := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(cluster).Build()
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, policy), logger)
	if issuer != nil {
		handler.SetKubeconfigIssuer(issuer)
	}
	return handler
}

func kubeconfigRequest(handler *ClusterHandler, name, accountID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v0/clusters/"+name+"/kubeconfig", nil)
	req = req.WithContext(testContext(accountID))
	req = mux.SetURLVars(req, map[string]string{"id": name})
	w := httptest.NewRecorder()
	handler.Kubeconfig(w, req)
	return w
}

func placedCluster(id, name, accountID, managementCluster string) *seaplanev1alpha1.Cluster {
	cluster := testClusterCR(id, name, accountID)
	cluster.Status.PlacementRef = &seaplanev1alpha1.PlacementReference{ManagementCluster: managementCluster}
	return cluster
}
