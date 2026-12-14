package handlers

import (
	"net/http"

	"github.com/gorilla/mux"
	"github.com/openshift-online/rosa-seaplane-api/api/iamauth"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clustertoken"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
)

var (
	errClusterTokenUnavailable = APIError{Code: "CLUSTER-TOKEN-001", HTTPStatus: http.StatusNotFound, Message: "AWS IAM login is unavailable for this cluster"}
	errClusterTokenIdentity    = APIError{Code: "CLUSTER-TOKEN-002", HTTPStatus: http.StatusForbidden, Message: "Cluster login requires an IAM user or role identity"}
	errClusterTokenSigning     = APIError{Code: "CLUSTER-TOKEN-003", HTTPStatus: http.StatusServiceUnavailable, Message: "Could not issue the cluster login token"}
)

func WithLoginIssuer(issuer *clustertoken.Issuer) ClusterHandlerOption {
	return func(h *ClusterHandler) { h.loginIssuer = issuer }
}

func (h *ClusterHandler) Token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	const action = authz.ClusterAuthenticate
	attempt := authz.DefaultMetrics.Start(action)
	prepared, err := prepareResourceAuthz(r, h.authorizer)
	if err != nil {
		writeResourceAuthzError(w, r, attempt, action, err, h.logger)
		return
	}
	cluster, err := h.db.GetCluster(ctx, mux.Vars(r)["id"])
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrClusterGetNotFound, h.logger)
			return
		}
		attempt.Finish(authz.OutcomeError, authz.StageResourceLoading)
		h.logger.Error("failed to load cluster for login", "error", err)
		writeAPIError(w, ErrClusterGetFailed, h.logger)
		return
	}

	decision, err := prepared.Check(ctx, action, h.clusterResource(cluster))
	if err != nil {
		writeResourceAuthzError(w, r, attempt, action, err, h.logger)
		return
	}
	if !decision.Allowed {
		writeAuthzDenied(w, r, attempt, action, action, decision, h.logger)
		return
	}
	// The operator renders AWS IAM login onto every cluster from the same
	// regional issuer configuration. Record the allow only once the request
	// can actually be served, so an unavailable login does not count as an
	// authorized issuance.
	if h.loginIssuer == nil || !cluster.DeletionTimestamp.IsZero() {
		writeAPIError(w, errClusterTokenUnavailable, h.logger)
		return
	}
	attempt.Finish(authz.OutcomeAllow, authz.StageNone)

	subject, err := iamauth.Subject(middleware.GetCallerARN(ctx), middleware.GetAccountID(ctx))
	if err != nil {
		writeAPIError(w, errClusterTokenIdentity, h.logger)
		return
	}
	token, err := h.loginIssuer.Issue(ctx, subject, string(cluster.UID))
	if err != nil {
		h.logger.Error("failed to issue cluster login token", "error", err, "cluster_uid", cluster.UID)
		writeAPIError(w, errClusterTokenSigning, h.logger)
		return
	}
	if err := api.Write(w, http.StatusOK, token); err != nil {
		h.logger.Error("failed to write cluster login response", "error", err)
	}
}
