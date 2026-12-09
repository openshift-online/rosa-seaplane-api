package handlers

import (
	"net/http"

	"github.com/gorilla/mux"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
)

// Kubeconfig handles GET /api/v0/clusters/{id}/kubeconfig.
// Temporary: delete this route when creators authenticate with their own AWS identity.
func (h *ClusterHandler) Kubeconfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	callerARN := middleware.GetCallerARN(ctx)
	clusterName := mux.Vars(r)["id"]

	attempt := authz.DefaultMetrics.Start(authz.GetClusterKubeconfig)
	prepared, err := prepareResourceAuthz(r, h.authorizer)
	if err != nil {
		writeResourceAuthzError(w, r, attempt, authz.GetClusterKubeconfig, err, h.logger)
		return
	}
	cr, err := h.db.GetCluster(ctx, clusterName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			h.logger.Info("kubeconfig request denied", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "result", "not_found")
			writeAPIError(w, ErrClusterKubeconfigNotFound, h.logger)
			return
		}
		h.logger.Error("failed to get cluster for kubeconfig", "error", err, "account_id", accountID, "cluster", clusterName)
		attempt.Finish(authz.OutcomeError, authz.StageResourceLoading)
		writeAPIError(w, ErrClusterKubeconfigFailed, h.logger)
		return
	}
	decision, err := prepared.Check(ctx, authz.GetClusterKubeconfig, h.clusterResource(cr))
	if err != nil {
		writeResourceAuthzError(w, r, attempt, authz.GetClusterKubeconfig, err, h.logger)
		return
	}
	if !decision.Allowed {
		h.logger.Info("kubeconfig request denied", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "result", "denied")
		writeAuthzDenied(w, r, attempt, authz.GetClusterKubeconfig, authz.GetClusterKubeconfig, decision, h.logger)
		return
	}
	if h.kubeconfigIssuer == nil {
		h.logger.Info("kubeconfig request denied", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "result", "unavailable")
		attempt.Finish(authz.OutcomeError, authz.StageNone)
		writeAPIError(w, ErrClusterKubeconfigUnavailable, h.logger)
		return
	}
	if cr.Status.PlacementRef == nil || cr.Status.PlacementRef.ManagementCluster == "" || cr.UID == "" {
		h.logger.Info("kubeconfig request denied", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "result", "not_placed")
		attempt.Finish(authz.OutcomeError, authz.StageNone)
		writeAPIError(w, ErrClusterKubeconfigNotPlaced, h.logger)
		return
	}

	namespace := "cluster-" + string(cr.UID)
	secret := adminKubeconfigSecretName(cr)
	file, err := h.kubeconfigIssuer.Issue(ctx, cr.Status.PlacementRef.ManagementCluster, namespace, secret)
	if err != nil {
		h.logger.Info("kubeconfig mint failed", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "management_cluster", cr.Status.PlacementRef.ManagementCluster)
		attempt.Finish(authz.OutcomeError, authz.StageNone)
		writeAPIError(w, ErrClusterKubeconfigMintFailed, h.logger)
		return
	}
	h.logger.Info("kubeconfig request allowed", "account_id", accountID, "caller_arn", callerARN, "cluster", clusterName, "management_cluster", cr.Status.PlacementRef.ManagementCluster)
	attempt.Finish(authz.OutcomeAllow, authz.StageNone)
	w.Header().Set("Content-Type", "application/yaml")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(file)); err != nil {
		h.logger.Error("failed to write kubeconfig response", "error", err, "account_id", accountID, "cluster", clusterName)
	}
}

// adminKubeconfigSecretName matches the secret HyperShift creates from the
// HostedCluster name. Legacy clusters with no internal name use the customer name.
func adminKubeconfigSecretName(cr *seaplanev1alpha1.Cluster) string {
	name := cr.Name
	if hosted := cr.Spec.HostedClusterName; hosted != "" && hosted != seaplanev1alpha1.HostedClusterNamePending {
		name = hosted
	}
	return name + "-admin-kubeconfig"
}
