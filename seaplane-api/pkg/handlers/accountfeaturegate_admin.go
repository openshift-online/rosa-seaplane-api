package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

// AccountFeatureGateAdminHandler manages the configuration for an explicitly
// selected account. Authorization is enforced by Cedar.
type AccountFeatureGateAdminHandler struct {
	db                *seaplanedb.Client
	platformAccountID string
	authorizer        authz.Resolver
	logger            *slog.Logger
}

func NewAccountFeatureGateAdminHandler(db *seaplanedb.Client, platformAccountID string, authorizer authz.Resolver, logger *slog.Logger) *AccountFeatureGateAdminHandler {
	if authorizer == nil {
		panic("account feature-gate admin authorizer is required")
	}
	return &AccountFeatureGateAdminHandler{db: db, platformAccountID: platformAccountID, authorizer: authorizer, logger: logger}
}

func (h *AccountFeatureGateAdminHandler) Create(w http.ResponseWriter, r *http.Request) {
	accountID, ok := h.targetAccount(w, r)
	if !ok {
		return
	}
	var req public.AccountFeatureGate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, ErrAccountFeatureGateCreateInvalidBody, h.logger)
		return
	}
	if apiErr := validateAdminFeatureGateRequest(&req, accountID, false); apiErr.Code != "" {
		writeAPIError(w, apiErr, h.logger)
		return
	}
	if req.Spec.FeatureSet == "" {
		req.Spec.FeatureSet = public.AccountFeatureSet(seaplanev1alpha1.AccountFeatureSetDefault)
	}
	cfg := seaplanedb.PublicToInternalAccountFeatureGate(&req, accountID)
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.ManageAccountFeatureGate, candidateResource(accountFeatureGateResource(cfg), cfg.Name)) {
		return
	}
	if err := h.db.CreateAccountFeatureGateForAccount(r.Context(), accountID, cfg); err != nil {
		if seaplanedb.IsAlreadyExists(err) {
			writeAPIError(w, ErrAccountFeatureGateCreateNameConflict, h.logger)
			return
		}
		if seaplanedb.IsInvalid(err) {
			writeAPIError(w, ErrAccountFeatureGateCreateInvalidBody.WithErrors(storageValidationErrors(err)), h.logger)
			return
		}
		h.logger.Error("failed to create account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateCreateFailed, h.logger)
		return
	}
	if err := api.Write(w, http.StatusCreated, seaplanedb.InternalToPublicAccountFeatureGate(cfg)); err != nil {
		h.logger.Error("failed to write account feature-gate response", "error", err)
	}
}

func (h *AccountFeatureGateAdminHandler) Get(w http.ResponseWriter, r *http.Request) {
	accountID, ok := h.targetAccount(w, r)
	if !ok {
		return
	}
	cfg, err := h.db.GetAccountFeatureGateForAccount(r.Context(), accountID, accountFeatureGateName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrAccountFeatureGateGetNotFound, h.logger)
			return
		}
		h.logger.Error("failed to get account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateGetFailed, h.logger)
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.ManageAccountFeatureGate, accountFeatureGateResource(cfg)) {
		return
	}
	if err := api.Write(w, http.StatusOK, seaplanedb.InternalToPublicAccountFeatureGate(cfg)); err != nil {
		h.logger.Error("failed to write account feature-gate response", "error", err)
	}
}

func (h *AccountFeatureGateAdminHandler) Update(w http.ResponseWriter, r *http.Request) {
	accountID, ok := h.targetAccount(w, r)
	if !ok {
		return
	}
	var req public.AccountFeatureGate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, ErrAccountFeatureGateUpdateInvalidBody, h.logger)
		return
	}
	if apiErr := validateAdminFeatureGateRequest(&req, accountID, true); apiErr.Code != "" {
		writeAPIError(w, apiErr, h.logger)
		return
	}
	existing, err := h.db.GetAccountFeatureGateForAccount(r.Context(), accountID, accountFeatureGateName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrAccountFeatureGateUpdateNotFound, h.logger)
			return
		}
		h.logger.Error("failed to get account feature gates for update", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateUpdateFailed, h.logger)
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.ManageAccountFeatureGate, accountFeatureGateResource(existing)) {
		return
	}
	if req.ResourceVersion != "" && req.ResourceVersion != existing.ResourceVersion {
		writeAPIError(w, ErrAccountFeatureGateUpdateConflict, h.logger)
		return
	}
	if req.Spec.FeatureSet == "" {
		req.Spec.FeatureSet = public.AccountFeatureSet(seaplanev1alpha1.AccountFeatureSetDefault)
	}
	candidate := seaplanedb.PublicToInternalAccountFeatureGate(&req, accountID)
	candidate.Name = existing.Name
	candidate.Namespace = existing.Namespace
	candidate.UID = existing.UID
	candidate.ResourceVersion = existing.ResourceVersion
	candidate.Generation = existing.Generation
	candidate.CreationTimestamp = existing.CreationTimestamp
	candidate.Status = existing.Status
	if err := h.db.UpdateAccountFeatureGateForAccount(r.Context(), accountID, candidate); err != nil {
		if seaplanedb.IsConflict(err) {
			writeAPIError(w, ErrAccountFeatureGateUpdateConflict, h.logger)
			return
		}
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrAccountFeatureGateUpdateNotFound, h.logger)
			return
		}
		if seaplanedb.IsInvalid(err) {
			writeAPIError(w, ErrAccountFeatureGateUpdateInvalidBody.WithErrors(storageValidationErrors(err)), h.logger)
			return
		}
		h.logger.Error("failed to update account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateUpdateFailed, h.logger)
		return
	}
	if err := api.Write(w, http.StatusOK, seaplanedb.InternalToPublicAccountFeatureGate(candidate)); err != nil {
		h.logger.Error("failed to write account feature-gate response", "error", err)
	}
}

func (h *AccountFeatureGateAdminHandler) Delete(w http.ResponseWriter, r *http.Request) {
	accountID, ok := h.targetAccount(w, r)
	if !ok {
		return
	}
	cfg, err := h.db.GetAccountFeatureGateForAccount(r.Context(), accountID, accountFeatureGateName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrAccountFeatureGateDeleteNotFound, h.logger)
			return
		}
		h.logger.Error("failed to delete account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateDeleteFailed, h.logger)
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.ManageAccountFeatureGate, accountFeatureGateResource(cfg)) {
		return
	}
	if err := h.db.DeleteAccountFeatureGateObjectForAccount(r.Context(), accountID, cfg); err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrAccountFeatureGateDeleteNotFound, h.logger)
			return
		}
		h.logger.Error("failed to delete account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrAccountFeatureGateDeleteFailed, h.logger)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *AccountFeatureGateAdminHandler) Patch(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.targetAccount(w, r); !ok {
		return
	}
	writeAPIError(w, ErrAccountFeatureGatePatchUnsupported, h.logger)
}

func (h *AccountFeatureGateAdminHandler) targetAccount(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.platformAccountID == "" || middleware.GetAccountID(r.Context()) != h.platformAccountID {
		h.logger.Warn("account feature-gate administration denied", "account_id", middleware.GetAccountID(r.Context()), "caller_arn", middleware.GetCallerARN(r.Context()))
		writeAPIError(w, ErrAccountFeatureGatePlatformForbidden, h.logger)
		return "", false
	}
	accountID := mux.Vars(r)["accountID"]
	if !accountIDPattern.MatchString(accountID) {
		writeAPIError(w, ErrAccountsInvalidID, h.logger)
		return "", false
	}
	return accountID, true
}

func validateAdminFeatureGateRequest(req *public.AccountFeatureGate, accountID string, update bool) APIError {
	missingName := ErrAccountFeatureGateCreateMissingName
	invalidName := ErrAccountFeatureGateCreateInvalidName
	namespaceMismatch := ErrAccountFeatureGateCreateNamespaceMismatch
	invalidFeatureSet := ErrAccountFeatureGateCreateInvalidFeatureSet
	if update {
		invalidName = ErrAccountFeatureGateUpdateInvalidName
		namespaceMismatch = ErrAccountFeatureGateUpdateNamespaceMismatch
		invalidFeatureSet = ErrAccountFeatureGateUpdateInvalidFeatureSet
	}
	if req.Name == "" {
		return missingName
	}
	if req.Name != accountFeatureGateName || validation.ValidateResourceName(req.Name) != nil {
		return invalidName
	}
	if req.Namespace != "" && req.Namespace != "account-"+accountID {
		return namespaceMismatch
	}
	if !validAccountFeatureSet(req.Spec.FeatureSet) {
		return invalidFeatureSet
	}
	return APIError{}
}
