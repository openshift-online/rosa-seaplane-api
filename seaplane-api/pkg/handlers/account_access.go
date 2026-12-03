package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/gorilla/mux"
	accountv1 "github.com/openshift-online/rosa-seaplane-api/api/accountaccess/v1"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/awsaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

type CustomerAWSAccess interface {
	ListVPCs(context.Context, accountaccess.AWSAccountAccess, string) ([]accountv1.VPC, error)
}

type AccountAccessHandler struct {
	config  config.InstallerRoleConfig
	store   accountaccess.Store
	aws     CustomerAWSAccess
	timeout time.Duration
	logger  *slog.Logger
}

func NewAccountAccessHandler(cfg config.InstallerRoleConfig, store accountaccess.Store, aws CustomerAWSAccess, timeout time.Duration, logger *slog.Logger) *AccountAccessHandler {
	return &AccountAccessHandler{config: cfg, store: store, aws: aws, timeout: timeout, logger: logger}
}

// prepare repeats identity validation at the handler boundary before any storage
// or customer calls. Headers are authenticated only by the private backend's
// gateway-only ingress; this code does not independently verify SigV4.
func (h *AccountAccessHandler) prepare(w http.ResponseWriter, r *http.Request, readOnly bool) (*http.Request, context.CancelFunc, bool) {
	identity := authz.Identity{AccountID: middleware.GetAccountID(r.Context()), CallerARN: middleware.GetCallerARN(r.Context())}
	if err := identity.Validate(); err != nil {
		writeAPIError(w, api.APIError{Code: "AUTH-001", HTTPStatus: 403, Message: "Caller identity is invalid"}, h.logger)
		return r, func() {}, false
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || (readOnly && (r.ContentLength != 0 || len(r.TransferEncoding) != 0)) {
		h.fail(w, r, accountaccess.ErrInvalidInput)
		return r, func() {}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	return r.WithContext(ctx), cancel, true
}

func (h *AccountAccessHandler) Register(w http.ResponseWriter, r *http.Request) {
	r, cancel, ok := h.prepare(w, r, false)
	defer cancel()
	if !ok {
		return
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input *public.AWSAccountAssociation
	if err := decoder.Decode(&input); err != nil || input == nil {
		h.fail(w, r, accountaccess.ErrInvalidInput)
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		h.fail(w, r, accountaccess.ErrInvalidInput)
		return
	}
	account := middleware.GetAccountID(r.Context())
	metadata := input.ObjectMeta
	metadata.Name, metadata.Namespace = "", ""
	if input.Name != seaplanev1alpha1.AWSAccountAssociationName || validation.ValidateAccountNamespace(input.Namespace, account) != nil ||
		!reflect.DeepEqual(metadata, metav1.ObjectMeta{}) || input.Status != (public.AWSAccountAssociationStatus{}) ||
		(input.Kind != "" && input.Kind != "AWSAccountAssociation") ||
		(input.APIVersion != "" && input.APIVersion != seaplanev1alpha1.SchemeGroupVersion.String()) {
		h.fail(w, r, accountaccess.ErrInvalidInput)
		return
	}
	if _, _, err := accountaccess.DeriveRole(middleware.GetAccountID(r.Context()), input.Spec.Prefix, input.Spec.Path); err != nil {
		h.fail(w, r, err)
		return
	}
	if !accountaccess.ValidConfigurationRevision(input.Spec.ConfigurationRevision) {
		h.fail(w, r, accountaccess.ErrInvalidInput)
		return
	}
	if input.Spec.ConfigurationRevision != accountaccess.ConfigurationRevision(h.config) {
		h.fail(w, r, accountaccess.ErrConflict)
		return
	}
	record, created, err := h.store.RegisterAWSAccountAccess(r.Context(), middleware.GetAccountID(r.Context()), input.Spec.Prefix, input.Spec.Path, input.Spec.ConfigurationRevision)
	if err == nil {
		err = record.Validate(h.config.EnvironmentID, middleware.GetAccountID(r.Context()))
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	h.respond(w, r, status, record.Resource())
}

func (h *AccountAccessHandler) Configuration(w http.ResponseWriter, r *http.Request) {
	r, cancel, ok := h.prepare(w, r, true)
	defer cancel()
	if !ok {
		return
	}
	name := mux.Vars(r)["name"]
	if name != "installer_role_config" && name != seaplanev1alpha1.InstallerRoleConfigName {
		h.fail(w, r, accountaccess.ErrNotFound)
		return
	}
	account := middleware.GetAccountID(r.Context())
	revision := accountaccess.ConfigurationRevision(h.config)
	h.respond(w, r, http.StatusOK, &public.SeaplaneConfig{
		TypeMeta:   metav1.TypeMeta{APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(), Kind: "SeaplaneConfig"},
		ObjectMeta: metav1.ObjectMeta{Name: seaplanev1alpha1.InstallerRoleConfigName, Namespace: "account-" + account, ResourceVersion: revision},
		Spec: public.SeaplaneConfigSpec{InstallerRole: public.InstallerRoleConfiguration{
			AccountID: account, EnvironmentID: h.config.EnvironmentID,
			ExternalID: account, JumpRoleARN: h.config.JumpRoleARN, InstallerManagedPolicyARN: h.config.InstallerManagedPolicyARN,
			TrustPolicy: runtime.RawExtension{Raw: accountaccess.TrustPolicy(h.config.JumpRoleARN, account)}, RequiredTags: accountaccess.RequiredTags(),
			ConfigurationRevision: revision,
		}},
	})
}

// Get returns the caller's association by its singleton name or stored UID.
func (h *AccountAccessHandler) Get(w http.ResponseWriter, r *http.Request) {
	r, cancel, ok := h.prepare(w, r, true)
	defer cancel()
	if !ok {
		return
	}
	account := middleware.GetAccountID(r.Context())
	record, err := h.store.GetAWSAccountAccess(r.Context(), account)
	if errors.Is(err, accountaccess.ErrSetupRequired) {
		err = accountaccess.ErrNotFound
	}
	if err == nil {
		err = record.Validate(h.config.EnvironmentID, account)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	id := mux.Vars(r)["id"]
	if id != seaplanev1alpha1.AWSAccountAssociationName && id != record.AssignmentID {
		h.fail(w, r, accountaccess.ErrNotFound)
		return
	}
	h.respond(w, r, http.StatusOK, record.Resource())
}

func (h *AccountAccessHandler) ListVPCs(w http.ResponseWriter, r *http.Request) {
	r, cancel, ok := h.prepare(w, r, true)
	defer cancel()
	if !ok {
		return
	}
	account := middleware.GetAccountID(r.Context())
	record, err := h.store.GetAWSAccountAccess(r.Context(), account)
	if err == nil {
		err = record.Validate(h.config.EnvironmentID, account)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	items, err := h.aws.ListVPCs(r.Context(), record, account)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if items == nil {
		items = []accountv1.VPC{}
	}
	h.respond(w, r, http.StatusOK, accountv1.ListVPCsResponse{Items: items})
}

func (h *AccountAccessHandler) respond(w http.ResponseWriter, r *http.Request, status int, value any) {
	h.log(r, status, "")
	if err := api.Write(w, status, value); err != nil {
		h.logger.Error("failed to write account-access response", "request_id", middleware.GetRequestID(r.Context()))
	}
}

func (h *AccountAccessHandler) fail(w http.ResponseWriter, r *http.Request, err error) {
	def := api.APIError{Code: "ACCOUNT-ACCESS-STORAGE", HTTPStatus: 503, Message: "Account-access storage is unavailable"}
	switch {
	case errors.Is(err, accountaccess.ErrInvalidInput):
		def = api.APIError{Code: "ACCOUNT-ACCESS-INPUT", HTTPStatus: 400, Message: "Invalid account-access request; supply only the documented required fields"}
	case errors.Is(err, accountaccess.ErrConflict):
		def = api.APIError{Code: "ACCOUNT-ACCESS-CONFLICT", HTTPStatus: 409, Message: "Role selection or approved configuration changed; read the configuration and retry"}
	case errors.Is(err, accountaccess.ErrSetupRequired):
		def = api.APIError{Code: "ACCOUNT-SETUP-REQUIRED", HTTPStatus: 409, Message: "Register this account's installer role before discovery"}
	case errors.Is(err, accountaccess.ErrNotFound):
		def = api.APIError{Code: "ACCOUNT-ACCESS-NOT-FOUND", HTTPStatus: 404, Message: "Account association or configuration was not found"}
	case errors.Is(err, accountaccess.ErrCorruptRecord):
		def = api.APIError{Code: "ACCOUNT-ACCESS-RECORD", HTTPStatus: 500, Message: "Stored assignment does not match the owning account and environment"}
	case errors.Is(err, awsaccess.ErrAssumeRole):
		def = api.APIError{Code: "ACCOUNT-ACCESS-ASSUME", HTTPStatus: 502, Message: "Unable to assume the jump or installer role"}
	case errors.Is(err, awsaccess.ErrDiscovery):
		def = api.APIError{Code: "ACCOUNT-ACCESS-EC2", HTTPStatus: 502, Message: "Customer EC2 VPC discovery failed"}
	}
	// SDK errors may contain sensitive request/response details. Log only the stage.
	h.log(r, def.HTTPStatus, def.Code)
	writeAPIError(w, def, h.logger)
}

func (h *AccountAccessHandler) log(r *http.Request, status int, code string) {
	h.logger.Info("account-access request", "method", r.Method, "path", r.URL.Path, "status", status, "code", code,
		"account_id", middleware.GetAccountID(r.Context()), "caller_arn", middleware.GetCallerARN(r.Context()),
		"environment_id", h.config.EnvironmentID, "request_id", middleware.GetRequestID(r.Context()))
}
