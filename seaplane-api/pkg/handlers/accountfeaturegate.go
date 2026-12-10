package handlers

import (
	"log/slog"
	"net/http"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/audit"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const accountFeatureGateName = "features"

// AccountFeatureGateHandler serves the read-only account-scoped feature-gate
// endpoint. There is one canonical object per account, named "features".
type AccountFeatureGateHandler struct {
	db     *seaplanedb.Client
	logger *slog.Logger
}

func NewAccountFeatureGateHandler(db *seaplanedb.Client, logger *slog.Logger) *AccountFeatureGateHandler {
	return &AccountFeatureGateHandler{db: db, logger: logger}
}

// GetCurrent returns the feature-gate configuration for the authenticated
// account. When the account has no stored configuration, the implicit Default
// configuration is returned without creating a database object.
func (h *AccountFeatureGateHandler) GetCurrent(w http.ResponseWriter, r *http.Request) {
	audit.RecordDecision(r.Context(), audit.Allow) // Admission is sufficient for this account-scoped read.
	accountID := middleware.GetAccountID(r.Context())
	cfg, err := h.db.GetAccountFeatureGate(r.Context(), accountFeatureGateName)
	if err == nil {
		audit.RecordResource(r.Context(), string(cfg.UID))
		if writeErr := api.Write(w, http.StatusOK, seaplanedb.InternalToPublicAccountFeatureGate(cfg)); writeErr != nil {
			h.logger.Error("failed to write account feature-gate response", "error", writeErr)
		}
		return
	}
	if !seaplanedb.IsNotFound(err) {
		h.logger.Error("failed to get account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateGetFailed, h.logger)
		return
	}

	defaultConfig := &public.AccountFeatureGate{
		TypeMeta: metav1.TypeMeta{Kind: "AccountFeatureGate", APIVersion: "seaplane.io/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{
			Name: accountFeatureGateName,
			// This synthesized object is read-only and intentionally has no UID or
			// resourceVersion; it must not be used for CAS updates.
			Namespace: seaplanedb.AccountNamespace(accountID),
		},
		Spec: public.AccountFeatureGateSpec{
			FeatureSet: public.AccountFeatureSetDefault,
		},
	}
	if writeErr := api.Write(w, http.StatusOK, defaultConfig); writeErr != nil {
		h.logger.Error("failed to write default account feature-gate response", "error", writeErr)
	}
}

func validAccountFeatureSet(set public.AccountFeatureSet) bool {
	return set == "" || set == public.AccountFeatureSet(seaplanev1alpha1.AccountFeatureSetDefault) ||
		set == public.AccountFeatureSet(seaplanev1alpha1.AccountFeatureSetTechPreviewNoUpgrade) ||
		set == public.AccountFeatureSet(seaplanev1alpha1.AccountFeatureSetDevPreviewNoUpgrade)
}
