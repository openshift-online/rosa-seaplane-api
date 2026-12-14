package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// clusterTokenGrant covers the Cedar wiring behind the cluster token endpoint:
// who may ask for a token, that a grant covers only the cluster it names, and
// that revoking it takes effect. It does not issue a real token and needs no
// cluster, because this suite runs the API without a regional signer.
//
// That is also why "authorized" shows up as 404: authorization passes and the
// handler then fails the issuer-availability check. The two helpers below name
// the behaviour so the status codes do not have to be read as a proxy for it.
func clusterTokenGrant(t *testing.T, p *authzProcess, store client.Client) {
	t.Helper()

	granted := authzStoredClusters[1].name
	var cluster v1.Cluster
	if err := store.Get(t.Context(), client.ObjectKey{Namespace: "account-" + authzAccount, Name: granted}, &cluster); err != nil {
		t.Fatal(err)
	}
	ungranted := authzStoredClusters[0].name

	roleARN := "arn:aws:iam::" + authzAccount + ":role/token-test"
	sessionARN := "arn:aws:sts::" + authzAccount + ":assumed-role/token-test/session"

	requestToken := func(t *testing.T, clusterName string) *APIResponse {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, p.apiURL+authzClustersPath+"/"+clusterName+"/token", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Amz-Account-Id", authzAccount)
		request.Header.Set("X-Amz-Caller-Arn", sessionARN)
		return authzRawRequest(t, request)
	}
	expectDenied := func(t *testing.T, clusterName string) {
		t.Helper()
		authzAssertStatus(t, requestToken(t, clusterName), http.StatusForbidden)
	}
	// Authorization succeeded if the request got past Cedar and failed only
	// because this suite configures no signer.
	expectAuthorized := func(t *testing.T, clusterName string) {
		t.Helper()
		response := requestToken(t, clusterName)
		authzAssertStatus(t, response, http.StatusNotFound)
		var status struct{ Message string }
		if err := json.Unmarshal(response.Body, &status); err != nil ||
			status.Message != "CLUSTER-TOKEN-001: AWS IAM login is unavailable for this cluster" {
			t.Fatalf("expected the issuer availability error that follows a successful authorization, got %s (%v)", response.Body, err)
		}
	}

	t.Run("denies a principal with no grant", func(t *testing.T) {
		expectDenied(t, granted)
	})

	const policyID = "cluster-token-test"
	content := fmt.Sprintf(`permit(principal, action == Seaplane::Action::"ClusterAuthenticate", resource == Seaplane::Cluster::"%s/%s/%s");`,
		authzAccount, authzRegion, cluster.UID)
	response := authzManagementRequest(t, p, authzAccount, http.MethodPost, "/api/v0/authz/policies", "",
		map[string]string{"id": policyID, "content": content}, http.StatusCreated)
	var policy authzPolicy
	if err := json.Unmarshal(response.Body, &policy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		authzManagementRequest(t, p, authzAccount, http.MethodDelete, "/api/v0/authz/policies/"+policyID, policy.Revision, nil, http.StatusOK)
	})

	response = authzManagementRequest(t, p, authzAccount, http.MethodPost, "/api/v0/authz/attachments", "",
		map[string]any{"policy": map[string]string{"id": policyID, "type": "custom"}, "principalArn": roleARN, "scope": "global"}, http.StatusCreated)
	var attachment authzAttachment
	if err := json.Unmarshal(response.Body, &attachment); err != nil {
		t.Fatal(err)
	}
	attachmentPath := "/api/v0/authz/attachments/" + attachment.ID + "?scope=global"
	revoked := false
	revoke := func(t *testing.T) {
		t.Helper()
		if !revoked {
			authzManagementRequest(t, p, authzAccount, http.MethodDelete, attachmentPath, attachment.Revision, nil, http.StatusOK)
			revoked = true
		}
	}
	t.Cleanup(func() { revoke(t) })

	t.Run("allows the granted principal on the granted cluster", func(t *testing.T) {
		expectAuthorized(t, granted)
	})
	t.Run("does not extend the grant to another cluster", func(t *testing.T) {
		expectDenied(t, ungranted)
	})
	t.Run("stops allowing once the attachment is revoked", func(t *testing.T) {
		revoke(t)
		expectDenied(t, granted)
	})
}
