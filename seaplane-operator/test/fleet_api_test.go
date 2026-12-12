package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"github.com/gorilla/mux"
	. "github.com/onsi/gomega"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/handlers"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func postWalkthroughCluster(ctx context.Context, template *api.Cluster, channel string) *httptest.ResponseRecorder {
	handler := newWalkthroughHandler(ctx, template, `permit(principal, action == Seaplane::Action::"CreateCluster", resource);`)
	return postWalkthroughInstall(ctx, handler, template, channel, "", false)
}

func postWalkthroughInstall(ctx context.Context, handler *handlers.ClusterHandler, template *api.Cluster, channel, pin string, disable bool) *httptest.ResponseRecorder {
	request := seaplanedb.InternalToPublicCluster(template)
	request.ObjectMeta = metav1.ObjectMeta{Name: template.Name}
	request.Spec.Channel = channel
	request.Spec.PinVersion = pin
	request.Spec.DisableUpgrades = disable
	request.Spec.HostedCluster.Release.Image = ""
	request.Spec.HostedCluster.IssuerURL = ""
	body, err := json.Marshal(request)
	Expect(err).NotTo(HaveOccurred())
	post := httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(body)).WithContext(ctx)
	return serveWalkthroughRequest(template, handler.Create, post)
}

func patchWalkthroughChannel(ctx context.Context, handler *handlers.ClusterHandler, cluster *api.Cluster, channel string, acknowledgements ...string) *httptest.ResponseRecorder {
	type channelChange struct {
		Channel          string   `json:"channel"`
		Acknowledgements []string `json:"upgradeAcknowledgements,omitempty"`
	}
	body, err := json.Marshal(struct {
		Spec channelChange `json:"spec"`
	}{Spec: channelChange{Channel: channel, Acknowledgements: acknowledgements}})
	Expect(err).NotTo(HaveOccurred())
	patch := httptest.NewRequest(http.MethodPatch, "/api/v0/clusters/"+cluster.Name, bytes.NewReader(body)).WithContext(ctx)
	patch = mux.SetURLVars(patch, map[string]string{"id": cluster.Name})
	return serveWalkthroughRequest(cluster, handler.Update, patch)
}

func patchWalkthroughPin(ctx context.Context, handler *handlers.ClusterHandler, cluster *api.Cluster, version string) *httptest.ResponseRecorder {
	body, err := json.Marshal(map[string]any{"spec": map[string]string{"pinVersion": version}})
	Expect(err).NotTo(HaveOccurred())
	patch := httptest.NewRequest(http.MethodPatch, "/api/v0/clusters/"+cluster.Name, bytes.NewReader(body)).WithContext(ctx)
	patch = mux.SetURLVars(patch, map[string]string{"id": cluster.Name})
	return serveWalkthroughRequest(cluster, handler.Update, patch)
}

func newWalkthroughHandler(ctx context.Context, cluster *api.Cluster, policy string, opts ...handlers.ClusterHandlerOption) *handlers.ClusterHandler {
	authorizer := seedFleetAuthorizer(ctx, cluster.Spec.AccountID, cluster.Spec.CreatorARN, policy)
	logger := slog.Default()
	return handlers.NewClusterHandler(seaplanedb.NewClientFrom(k8sClient, logger), "https://oidc.e2e.example.com", 0, authorizer, logger, opts...)
}

func serveWalkthroughRequest(cluster *api.Cluster, handler http.HandlerFunc, request *http.Request) *httptest.ResponseRecorder {
	request.Header.Set(middleware.HeaderAccountID, cluster.Spec.AccountID)
	request.Header.Set(middleware.HeaderCallerARN, cluster.Spec.CreatorARN)
	result := httptest.NewRecorder()
	middleware.Identity(handler).ServeHTTP(result, request)
	return result
}

func seedFleetAuthorizer(ctx context.Context, account, arn, content string) *authz.Service {
	service, err := fleetsim.SeedAuthorizer(ctx, dynamoDBCli, account, arn, content)
	Expect(err).NotTo(HaveOccurred())
	return service
}
