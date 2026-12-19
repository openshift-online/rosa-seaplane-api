package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clustertoken"
	requestfeaturegate "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/featuregate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

const (
	clusterUIDLabel         = seaplanev1alpha1.ClusterUIDLabel
	clusterCleanupFinalizer = "seaplane.io/cluster" // keep in sync with the operator's Cluster finalizer
)

// clusterCreateCleanupTimeout bounds a detached best-effort delete after a create failure.
const clusterCreateCleanupTimeout = 5 * time.Second

// ClusterHandler handles cluster-related HTTP requests
type ClusterHandler struct {
	loginIssuer              *clustertoken.Issuer
	db                       *seaplanedb.Client
	oidcIssuerBaseURL        string
	defaultClusterExpiration time.Duration
	validator                *validation.FieldValidator
	logger                   *slog.Logger
	authorizer               authz.Resolver
	gateResolver             *requestfeaturegate.Resolver
	upgradeTestControls      bool
	// serviceImageContentSources are platform-owned sources customer mirrors
	// must not collide with; the set is used for O(1) collision checks.
	serviceImageContentSources []hypershiftv1beta1.ImageContentSource
	serviceImageSourceSet      map[string]struct{}
	// protectedRepositoryPrefixes overrides the built-in protected registry
	// namespaces; nil falls back to imagecontent.DefaultProtectedRepositoryPrefixes.
	protectedRepositoryPrefixes []string
}

// NewClusterHandler creates a new cluster handler
func NewClusterHandler(db *seaplanedb.Client, oidcIssuerBaseURL string, defaultClusterExpiration time.Duration, authorizer authz.Resolver, logger *slog.Logger, opts ...ClusterHandlerOption) *ClusterHandler {
	if authorizer == nil {
		panic("cluster authorizer is required")
	}
	h := &ClusterHandler{
		db:                       db,
		oidcIssuerBaseURL:        oidcIssuerBaseURL,
		defaultClusterExpiration: defaultClusterExpiration,
		validator:                validation.NewFieldValidator("Cluster"),
		logger:                   logger,
		authorizer:               authorizer,
		gateResolver:             requestfeaturegate.NewResolver(db),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// ClusterHandlerOption customizes ClusterHandler behavior.
type ClusterHandlerOption func(*ClusterHandler)

// WithServiceImageContentSources configures platform-owned image content
// sources that customer-configured mirrors must not collide with.
// WithProtectedRepositoryPrefixes overrides the protected registry namespaces
// that customer image mirrors must not reference. A nil or empty list keeps the
// built-in defaults.
func WithProtectedRepositoryPrefixes(prefixes []string) ClusterHandlerOption {
	return func(h *ClusterHandler) {
		if len(prefixes) == 0 {
			return
		}
		h.protectedRepositoryPrefixes = append([]string(nil), prefixes...)
	}
}

func WithUpgradeTestControls(enabled bool) ClusterHandlerOption {
	return func(h *ClusterHandler) { h.upgradeTestControls = enabled }
}

func WithServiceImageContentSources(sources []hypershiftv1beta1.ImageContentSource) ClusterHandlerOption {
	return func(h *ClusterHandler) {
		if len(sources) == 0 {
			return
		}
		h.serviceImageContentSources = append([]hypershiftv1beta1.ImageContentSource(nil), sources...)
		set := make(map[string]struct{}, len(sources))
		for _, source := range sources {
			set[source.Source] = struct{}{}
		}
		h.serviceImageSourceSet = set
	}
}

// List handles GET /api/v0/clusters
func (h *ClusterHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	prepared, attempt := authorizeCollection(w, r, h.authorizer, h.logger, authz.ListClusters, authz.Resource{
		Kind: authz.Collection, CollectionKind: authz.Cluster, AccountID: accountID,
	})
	if prepared == nil {
		return
	}

	limitStr := r.URL.Query().Get("limit")
	offsetStr := r.URL.Query().Get("offset")

	limit := 50
	offset := 0

	if limitStr != "" {
		if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 100 {
			limit = l
		}
	}

	if offsetStr != "" {
		if o, err := strconv.Atoi(offsetStr); err == nil && o >= 0 {
			offset = o
		}
	}

	h.logger.Info("listing clusters", "account_id", accountID, "limit", limit, "offset", offset)

	list, err := h.db.ListClusters(ctx)
	if err != nil {
		h.logger.Error("failed to list clusters", "error", err, "account_id", accountID)
		attempt.Finish(authz.OutcomeError, authz.StageResourceLoading)
		writeAPIError(w, ErrClusterList, h.logger)
		return
	}

	// List permission returns every item in full; Describe is not checked per item.
	clusters := make([]*public.Cluster, 0, len(list.Items))
	for i := range list.Items {
		clusters = append(clusters, seaplanedb.InternalToPublicCluster(&list.Items[i]))
	}
	attempt.Finish(authz.OutcomeAllow, authz.StageNone)

	total := len(clusters)
	if offset >= total {
		clusters = []*public.Cluster{}
	} else {
		end := offset + min(limit, total-offset)
		clusters = clusters[offset:end]
	}

	response := map[string]any{
		"items":  clusters,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	}

	if err := api.Write(w, http.StatusOK, response); err != nil {
		h.logger.Error("failed to write response", "error", err)
	}
}

// Create handles POST /api/v0/clusters
// Request body: public.Cluster (K8s-native). Name comes from metadata.name;
// accountID is taken from the authenticated identity (middleware), not from the body.
func (h *ClusterHandler) Create(w http.ResponseWriter, r *http.Request) {
	r, finish := withAuthzOutcome(r)
	defer finish()
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, ErrClusterCreateInvalidBody, h.logger)
		return
	}

	featureGateContext, err := h.gateResolver.Resolve(ctx, accountID)
	if err != nil {
		h.logger.Error("failed to resolve account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrClusterCreateFailed, h.logger)
		return
	}

	req, requestErr := h.decodeClusterCreateRequest(accountID, body, featureGateContext)
	if requestErr != nil {
		writeAPIError(w, *requestErr, h.logger)
		return
	}

	if !h.authorizeCreate(w, r, req, accountID) {
		return
	}

	var dnsReservation *seaplanev1alpha1.DNSReservation
	var apiErr *APIError
	if req.Spec.DNSReservationID != "" {
		dnsReservation, apiErr = h.resolveDNSReservation(ctx, accountID, req.Spec.DNSReservationID)
		if apiErr != nil {
			writeAPIError(w, *apiErr, h.logger)
			return
		}
	}
	oidcConfig, apiErr := h.resolveOidcConfig(ctx, accountID, req.Spec.OidcConfigID)
	if apiErr != nil {
		writeAPIError(w, *apiErr, h.logger)
		return
	}
	if !h.authorizeReferences(w, r, dnsReservation, oidcConfig) {
		return
	}

	queueURL, region := requestedTerminationHandlerQueue(req.Spec.HostedCluster.Platform.AWS)
	if apiErr := h.validateTerminationHandlerQueue(ctx, accountID, queueURL, region); apiErr != nil {
		writeAPIError(w, *apiErr, h.logger)
		return
	}

	h.logger.Info("creating cluster", "account_id", accountID, "cluster_name", req.Name)

	if h.defaultClusterExpiration > 0 && req.Spec.ExpirationTimestamp == nil {
		expiry := metav1.NewTime(time.Now().Add(h.defaultClusterExpiration))
		req.Spec.ExpirationTimestamp = &expiry
	}

	req.Namespace = "account-" + accountID
	if dnsReservation != nil {
		req.Spec.DNSReservationID = string(dnsReservation.UID)
	}
	if oidcConfig != nil {
		req.Spec.OidcConfigID = string(oidcConfig.UID)
	}
	cr := seaplanedb.PublicToInternalCluster(req, accountID)
	if apiErr := h.resolveInstallRelease(ctx, cr, featureGateContext, req.Spec.HostedCluster.Release.Image != ""); apiErr != nil {
		writeAPIError(w, *apiErr, h.logger)
		return
	}
	cr.Spec.HostedClusterName = req.Name
	if dnsReservation != nil {
		cr.Spec.HostedClusterName = dnsReservation.Status.InternalHostedClusterName
		if cr.Spec.HostedClusterName == "" {
			writeAPIError(w, ErrClusterCreateDNSReservationNotReady, h.logger)
			return
		}
	}
	// Persist the operator cleanup finalizer with the initial Cluster so a failed
	// post-create claim cannot delete the object before the operator can release claims.
	cr.Finalizers = []string{clusterCleanupFinalizer}

	// Set service-set fields on the internal CRD (not visible in public request/response)
	if callerARN := middleware.GetCallerARN(ctx); callerARN != "" {
		cr.Spec.CreatorARN = callerARN
	}
	// issuerURL is service-set; derive it here rather than accept it from the caller.
	if oidcConfig != nil {
		cr.Spec.HostedCluster.IssuerURL = oidcConfig.Spec.IssuerUrl
	}

	// Reserve the queue only after validation and Cedar authorization succeed.
	queueClaimCreated := false
	if queueURL != "" {
		queueClaimCreated, err = h.db.ClaimSpotTerminationQueue(ctx, queueURL, req.Name)
		if err != nil {
			if seaplanedb.IsAlreadyExists(err) {
				writeAPIError(w, ErrClusterValidation.WithErrors(validation.SpotTerminationHandlerQueueAlreadyInUse()), h.logger)
				return
			}
			h.logger.Error("failed to claim Spot termination handler queue URL", "error", err, "account_id", accountID)
			writeAPIError(w, ErrClusterCreateFailed, h.logger)
			return
		}
	}

	if err := h.db.CreateCluster(ctx, cr); err != nil {
		if queueClaimCreated {
			if releaseErr := h.db.ReleaseSpotTerminationQueue(context.WithoutCancel(ctx), queueURL, req.Name); releaseErr != nil {
				h.logger.Warn("failed to release Spot termination handler queue claim after cluster create failure", "error", releaseErr, "account_id", accountID)
			}
		}
		writeStorageCreateError(w, err,
			ErrClusterCreateNameConflict.WithReason(req.Name),
			ErrClusterValidation,
			ErrClusterCreateFailed,
			h.logger, "failed to create cluster", "account_id", accountID,
		)
		return
	}
	cr, apiErr = h.completeClusterCreate(ctx, accountID, req.Name, cr, dnsReservation, oidcConfig)
	if apiErr != nil {
		if queueClaimCreated {
			if releaseErr := h.db.ReleaseSpotTerminationQueue(context.WithoutCancel(ctx), queueURL, req.Name); releaseErr != nil {
				h.logger.Warn("failed to release Spot termination handler queue claim after cluster create completion failure", "error", releaseErr, "account_id", accountID)
			}
		}
		writeAPIError(w, *apiErr, h.logger)
		return
	}
	if err := api.Write(w, http.StatusCreated, seaplanedb.InternalToPublicCluster(cr)); err != nil {
		h.logger.Error("failed to write response", "error", err)
	}
}

func (h *ClusterHandler) validateTerminationHandlerQueue(ctx context.Context, accountID, queueURL, region string) *APIError {
	if queueURL == "" {
		return nil
	}

	existing, err := h.db.ListClusters(ctx)
	if err != nil {
		h.logger.Error("failed to check Spot termination handler queue URL uniqueness", "error", err, "account_id", accountID)
		return &ErrClusterCreateNameCheck
	}
	if errs := validation.ValidateSpotTerminationHandlerQueueURL(queueURL, region, terminationHandlerQueueURLs(existing.Items, "")); errs != nil {
		apiErr := ErrClusterValidation.WithErrors(errs)
		return &apiErr
	}
	return nil
}

func (h *ClusterHandler) decodeClusterCreateRequest(accountID string, body []byte, featureGateContext validation.FeatureGateContext) (*public.Cluster, *APIError) {
	var req public.Cluster
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, &ErrClusterCreateInvalidBody
	}

	var envelope struct {
		Spec json.RawMessage `json:"spec"`
	}
	_ = json.Unmarshal(body, &envelope)
	specStr := string(envelope.Spec)
	if req.Name == "" || len(envelope.Spec) == 0 || specStr == "{}" || specStr == "null" {
		return nil, &ErrClusterCreateMissingFields
	}

	var rawSpec map[string]any
	if err := json.Unmarshal(envelope.Spec, &rawSpec); err != nil {
		return nil, &ErrClusterCreateInvalidBody
	}
	if len(rawSpec) == 0 {
		return nil, &ErrClusterCreateMissingFields
	}
	if err := validation.ValidateClusterNameForDNSReservation(req.Name, req.Spec.DNSReservationID != ""); err != nil {
		return nil, &ErrClusterCreateInvalidName
	}
	if err := validation.ValidateAccountNamespace(req.Namespace, accountID); err != nil {
		return nil, &ErrClusterCreateNamespaceMismatch
	}
	errs := h.validator.ValidateCreate(&req.Spec, featureGateContext)
	errs = append(errs, validation.ValidateClusterPlatformCreate(req.Spec.HostedCluster.Platform)...)
	// The public type omits platform-managed authentication. Check the raw
	// request so an explicit setting gets the same validation error as a PATCH
	// rather than being dropped silently.
	hostedCluster, _ := rawSpec["hostedCluster"].(map[string]any)
	configuration, _ := hostedCluster["configuration"].(map[string]any)
	if _, supplied := configuration["authentication"]; supplied {
		errs = append(errs, &validation.ValidationError{
			Field:  "spec.hostedCluster.configuration.authentication",
			Reason: "field is platform-managed and cannot be set by customers",
		})
	}
	errs = append(errs, validation.ValidateCustomerAWSTags(req.Spec.Tags, "spec.tags")...)
	errs = append(errs, validation.ValidateClusterAWSTagBudget(req.Spec.Tags)...)
	errs = append(errs, validation.ValidateEtcdBackupKMSKeyARN(req.Spec)...)
	errs = append(errs, validation.ValidateZeroEgressPropertyCreate(req.Spec.Properties, "spec.properties.zero_egress", len(h.serviceImageContentSources) > 0)...)
	if len(errs) > 0 {
		apiErr := ErrClusterValidation.WithErrors(errs)
		return nil, &apiErr
	}

	cidrValidator := validation.NewNetworkCIDRValidator()
	if errs := cidrValidator.ValidateNetworkCIDRs(&req.Spec.HostedCluster.Networking); errs != nil {
		apiErr := ErrClusterValidation.WithErrors(errs)
		return nil, &apiErr
	}

	// Validate image configuration if provided
	if req.Spec.HostedCluster.Configuration != nil && req.Spec.HostedCluster.Configuration.Image != nil {
		if err := validation.ValidateImageConfiguration(req.Spec.HostedCluster.Configuration.Image); err != nil {
			h.logger.Error("invalid image configuration", "error", err, "account_id", accountID, "cluster_name", req.Name)
			validationErr := ErrClusterValidation.WithErrors(validation.ValidationErrors{
				&validation.ValidationError{
					Field:  "spec.hostedCluster.configuration.image",
					Reason: err.Error(),
				},
			})
			return nil, &validationErr
		}
	}

	// Validate registry additional trusted CA if provided
	if len(req.Spec.RegistryAdditionalTrustedCA) > 0 {
		if err := validation.ValidateRegistryAdditionalTrustedCA(req.Spec.RegistryAdditionalTrustedCA); err != nil {
			h.logger.Error("invalid registry additional trusted CA", "error", err, "account_id", accountID, "cluster_name", req.Name)
			validationErr := ErrClusterValidation.WithErrors(validation.ValidationErrors{
				&validation.ValidationError{
					Field:  "spec.registryAdditionalTrustedCA",
					Reason: err.Error(),
				},
			})
			return nil, &validationErr
		}
	}

	if raw, present := req.Spec.Properties[validation.ZeroEgressPropertyKey]; present {
		if canonical, ok := validation.CanonicalZeroEgressProperty(raw); ok {
			req.Spec.Properties[validation.ZeroEgressPropertyKey] = canonical
		}
	}

	return &req, nil
}

func (h *ClusterHandler) completeClusterCreate(ctx context.Context, accountID, clusterName string, cluster *seaplanev1alpha1.Cluster, reservation *seaplanev1alpha1.DNSReservation, oidcConfig *seaplanev1alpha1.OidcConfig) (*seaplanev1alpha1.Cluster, *APIError) {
	clusterUID := string(cluster.UID)
	deleteClusterForCleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clusterCreateCleanupTimeout)
		defer cancel()
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current, err := h.db.GetCluster(cleanupCtx, clusterName)
			if err != nil {
				if seaplanedb.IsNotFound(err) {
					return nil
				}
				return err
			}
			if string(current.UID) != clusterUID {
				return nil
			}
			return h.db.DeleteClusterObject(cleanupCtx, current)
		}); err != nil {
			h.logger.Error("failed to delete Cluster after create failure; operator cleanup will retry", "error", err, "cluster_uid", clusterUID)
		}
	}

	if oidcConfig == nil && h.oidcIssuerBaseURL != "" {
		issuerURL := strings.TrimRight(h.oidcIssuerBaseURL, "/") + "/" + clusterUID
		if err := h.updateManagedIssuerURL(ctx, clusterName, clusterUID, issuerURL); err != nil {
			deleteClusterForCleanup()
			h.logger.Error("failed to set managed issuer URL", "error", err, "cluster_uid", clusterUID)
			return nil, &ErrClusterCreateFailed
		}
		cluster.Spec.HostedCluster.IssuerURL = issuerURL
	}

	if reservation != nil {
		if apiErr := h.claimDNSReservation(ctx, accountID, string(reservation.UID), clusterUID); apiErr != nil {
			deleteClusterForCleanup()
			return nil, apiErr
		}
	}
	if oidcConfig != nil {
		if apiErr := h.claimOidcConfig(ctx, accountID, string(oidcConfig.UID), clusterUID); apiErr != nil {
			deleteClusterForCleanup()
			return nil, apiErr
		}
		if err := h.db.UpdateOidcConfigLastUsedTimestamp(ctx, string(oidcConfig.UID), metav1.Now()); err != nil {
			h.logger.Warn("failed to update oidc config lastUsedTimestamp", "error", err, "account_id", accountID, "oidc_config_uid", oidcConfig.UID)
		}
	}

	if latest, err := h.db.GetCluster(ctx, clusterName); err == nil {
		cluster = latest
	}
	return cluster, nil
}
func (h *ClusterHandler) updateManagedIssuerURL(ctx context.Context, clusterName, clusterUID, issuerURL string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cluster, err := h.db.GetCluster(ctx, clusterName)
		if err != nil {
			return err
		}
		if string(cluster.UID) != clusterUID {
			return fmt.Errorf("cluster UID changed from %s to %s during create", clusterUID, cluster.UID)
		}
		cluster.Spec.HostedCluster.IssuerURL = issuerURL
		return h.db.UpdateCluster(ctx, cluster)
	})
}

// Get handles GET /api/v0/clusters/{id}
func (h *ClusterHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	vars := mux.Vars(r)
	clusterName := vars["id"]

	h.logger.Info("getting cluster", "account_id", accountID, "cluster_name", clusterName)

	attempt := authz.DefaultMetrics.Start(authz.DescribeCluster)
	prepared, err := prepareResourceAuthz(r, h.authorizer)
	if err != nil {
		writeResourceAuthzError(w, r, attempt, authz.DescribeCluster, err, h.logger)
		return
	}
	cr, err := h.db.GetCluster(ctx, clusterName)
	if err != nil {
		// Not found is not an authorization outcome; other kinds record nothing either.
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrClusterGetNotFound, h.logger)
			return
		}
		h.logger.Error("failed to get cluster", "error", err, "account_id", accountID, "cluster_name", clusterName)
		attempt.Finish(authz.OutcomeError, authz.StageResourceLoading)
		writeAPIError(w, ErrClusterGetFailed, h.logger)
		return
	}

	decision, err := prepared.Check(ctx, authz.DescribeCluster, h.clusterResource(cr))
	if err != nil {
		writeResourceAuthzError(w, r, attempt, authz.DescribeCluster, err, h.logger)
		return
	}
	if !decision.Allowed {
		writeAuthzDenied(w, r, attempt, authz.DescribeCluster, authz.DescribeCluster, decision, h.logger)
		return
	}
	attempt.Finish(authz.OutcomeAllow, authz.StageNone)

	if cr.Spec.Channel != "" && cr.Status.Version != "" {
		cr.Status.EligibleChannels = h.eligibleChannels(ctx, cr)
	}
	if err := api.Write(w, http.StatusOK, seaplanedb.InternalToPublicCluster(cr)); err != nil {
		h.logger.Error("failed to write response", "error", err)
	}
}

// validateRegistryConfigAfterMerge validates image configuration and registry CA after spec merge.
func (h *ClusterHandler) validateRegistryConfigAfterMerge(current *seaplanev1alpha1.Cluster, validationErr *validation.ValidationErrors) error {
	publicCluster := seaplanedb.InternalToPublicCluster(current)
	if publicCluster.Spec.HostedCluster.Configuration != nil && publicCluster.Spec.HostedCluster.Configuration.Image != nil {
		if err := validation.ValidateImageConfiguration(publicCluster.Spec.HostedCluster.Configuration.Image); err != nil {
			*validationErr = validation.ValidationErrors{
				&validation.ValidationError{
					Field:  "spec.hostedCluster.configuration.image",
					Reason: err.Error(),
				},
			}
			return fmt.Errorf("invalid image configuration")
		}
	}
	if len(publicCluster.Spec.RegistryAdditionalTrustedCA) > 0 {
		if err := validation.ValidateRegistryAdditionalTrustedCA(publicCluster.Spec.RegistryAdditionalTrustedCA); err != nil {
			*validationErr = validation.ValidationErrors{
				&validation.ValidationError{
					Field:  "spec.registryAdditionalTrustedCA",
					Reason: err.Error(),
				},
			}
			return fmt.Errorf("invalid registry additional trusted CA")
		}
	}
	return nil
}

// Update handles PUT/PATCH /api/v0/clusters/{id}
// Request body: public.Cluster (K8s-native). Only spec fields are merged; metadata is ignored.
func (h *ClusterHandler) Update(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	vars := mux.Vars(r)
	clusterName := vars["id"]

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeAPIError(w, ErrClusterUpdateInvalidBody, h.logger)
		return
	}

	// Extract raw "spec" JSON first so we know which fields the caller actually
	// sent. This is used for both the empty-spec guard and field-presence-aware
	// validation (avoids false positives from zero-valued absent fields in a
	// decoded struct).
	var envelope struct {
		Metadata struct {
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		writeAPIError(w, ErrClusterUpdateInvalidBody, h.logger)
		return
	}
	if err := validation.ValidateAccountNamespace(envelope.Metadata.Namespace, accountID); err != nil {
		writeAPIError(w, ErrClusterUpdateNamespaceMismatch, h.logger)
		return
	}

	// Reject absent spec (nil) and empty spec object ({}) — both are no-ops
	// that indicate a malformed request rather than a deliberate partial update.
	if len(envelope.Spec) == 0 || string(envelope.Spec) == "{}" {
		writeAPIError(w, ErrClusterUpdateMissingFields, h.logger)
		return
	}

	h.logger.Info("updating cluster", "account_id", accountID, "cluster_name", clusterName)

	// Validate using the raw spec map so only fields the client actually sent
	// are checked — avoids false positives from zero-valued absent fields when
	// the body is decoded into a full struct.
	var rawSpec map[string]any
	if err := json.Unmarshal(envelope.Spec, &rawSpec); err != nil {
		writeAPIError(w, ErrClusterUpdateInvalidBody, h.logger)
		return
	}
	// Reject semantically empty specs (nil, empty decoded maps, whitespace variants).
	if len(rawSpec) == 0 {
		writeAPIError(w, ErrClusterUpdateMissingFields, h.logger)
		return
	}
	// Retry conflicts like upstream. Each attempt re-reads, re-validates, and
	// re-authorizes, so no write uses a snapshot that was not checked.
	r, finish := withAuthzOutcome(r)
	defer finish()
	var updated *seaplanev1alpha1.Cluster
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var attemptErr error
		updated, attemptErr = h.updateOnce(w, r, clusterName, rawSpec, envelope.Spec)
		return attemptErr
	})
	if errors.Is(err, errResponded) {
		return
	}
	if err != nil {
		writeAPIError(w, ErrClusterUpdateConflict, h.logger)
		return
	}

	if err := api.Write(w, http.StatusOK, seaplanedb.InternalToPublicCluster(updated)); err != nil {
		h.logger.Error("failed to write response", "error", err)
	}
}

// errResponded ends a retry after an attempt has already written its response.
var errResponded = errors.New("response written")

// updateOnce makes one checked update attempt. It writes its own error
// response and returns errResponded, except for a write conflict, which it
// returns unwritten so the caller can retry.
func (h *ClusterHandler) updateOnce(w http.ResponseWriter, r *http.Request, clusterName string, rawSpec map[string]any, spec json.RawMessage) (*seaplanev1alpha1.Cluster, error) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	cr, err := h.db.GetCluster(ctx, clusterName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrClusterUpdateNotFound, h.logger)
			return nil, errResponded
		}
		h.logger.Error("failed to get cluster for update", "error", err, "account_id", accountID, "cluster_name", clusterName)
		writeAPIError(w, ErrClusterUpdateFailed, h.logger)
		return nil, errResponded
	}
	// Authorize before validation, so a caller without UpdateCluster learns no field details.
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.UpdateCluster, h.clusterResource(cr)) {
		return nil, errResponded
	}
	featureGateContext, err := h.gateResolver.Resolve(ctx, accountID)
	if err != nil {
		h.logger.Error("failed to resolve account feature gates", "error", err, "account_id", accountID)
		writeAPIError(w, ErrClusterUpdateFailed, h.logger)
		return nil, errResponded
	}
	if errs := h.validator.ValidateUpdate(rawSpec, &cr.Spec, featureGateContext); errs != nil {
		writeAPIError(w, ErrClusterValidation.WithErrors(errs), h.logger)
		return nil, errResponded
	}
	// The label is also writable by SRE, so it is the live pin when merging.
	cr.Spec.PinVersion = cr.Labels[seaplanev1alpha1.PinVersionLabel]
	candidate := cr.DeepCopy()
	if err := seaplanedb.MergeSpecJSON(&candidate.Spec, spec); err != nil {
		h.logger.Error("failed to merge cluster spec", "error", err)
		writeAPIError(w, ErrClusterUpdateInvalidSpec, h.logger)
		return nil, errResponded
	}
	if value, supplied := rawSpec["pinVersion"]; supplied && value == nil {
		candidate.Spec.PinVersion = ""
	}
	if err := h.validator.PreserveServiceSet(&candidate.Spec, &cr.Spec, featureGateContext); err != nil {
		h.logger.Error("failed to preserve service-set fields", "error", err, "account_id", accountID, "cluster_name", clusterName)
		writeAPIError(w, ErrClusterUpdateFailed, h.logger)
		return nil, errResponded
	}
	if errs := validation.ValidateZeroEgressPropertyUpdate(cr.Spec.Properties, candidate.Spec.Properties, "spec.properties.zero_egress"); len(errs) > 0 {
		writeAPIError(w, ErrClusterValidation.WithErrors(errs), h.logger)
		return nil, errResponded
	}
	// Authorize the stored snapshot and every changed-field action before its CAS write.
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.UpdateCluster, h.clusterResource(cr), clusterUpdateActions(&cr.Spec, &candidate.Spec)...) {
		return nil, errResponded
	}
	for _, control := range []struct{ field, gate string }{
		{"pinVersion", clusterUpgradeVersionPin}, {"disableUpgrades", disableAutomaticUpgrades},
	} {
		if _, supplied := rawSpec[control.field]; supplied && !h.internalUpgradeControl(featureGateContext, control.gate) {
			writeAPIError(w, *channelInputError("spec."+control.field, "this upgrade control requires a non-production account grant", upgradeControlGrantRequired), h.logger)
			return nil, errResponded
		}
	}
	if apiErr := h.validateChannelUpdate(ctx, cr, candidate, featureGateContext); apiErr != nil {
		writeAPIError(w, *apiErr, h.logger)
		return nil, errResponded
	}
	if clusterTagsSupplied(rawSpec) {
		errs, err := h.validateUpdatedClusterTags(ctx, candidate)
		if len(errs) > 0 {
			writeAPIError(w, ErrClusterValidation.WithErrors(errs), h.logger)
			return nil, errResponded
		}
		if err != nil {
			h.logger.Error("failed to validate cluster AWS tags", "error", err, "account_id", accountID, "cluster_name", clusterName)
			writeAPIError(w, ErrClusterUpdateFailed, h.logger)
			return nil, errResponded
		}
	}

	var registryErrors validation.ValidationErrors
	if err := h.validateRegistryConfigAfterMerge(candidate, &registryErrors); err != nil {
		writeAPIError(w, ErrClusterValidation.WithErrors(registryErrors), h.logger)
		return nil, errResponded
	}

	// Preserve queue uniqueness checks without writing before authorization.
	oldQueueURL, oldRegion := clusterTerminationHandlerQueue(cr)
	queueURL, region := clusterTerminationHandlerQueue(candidate)
	queueClaimCreated := false
	if (queueURL != oldQueueURL || region != oldRegion) && queueURL != "" {
		existing, err := h.db.ListClusters(ctx)
		if err != nil {
			h.logger.Error("failed to check Spot termination handler queue URL uniqueness", "error", err)
			writeAPIError(w, ErrClusterUpdateFailed, h.logger)
			return nil, errResponded
		}
		if errs := validation.ValidateSpotTerminationHandlerQueueURL(queueURL, region, terminationHandlerQueueURLs(existing.Items, cr.Name)); errs != nil {
			writeAPIError(w, ErrClusterValidation.WithErrors(errs), h.logger)
			return nil, errResponded
		}
		queueClaimCreated, err = h.db.ClaimSpotTerminationQueue(ctx, queueURL, clusterName)
		if err != nil {
			if seaplanedb.IsAlreadyExists(err) {
				writeAPIError(w, ErrClusterValidation.WithErrors(validation.SpotTerminationHandlerQueueAlreadyInUse()), h.logger)
				return nil, errResponded
			}
			h.logger.Error("failed to claim Spot termination handler queue", "error", err)
			writeAPIError(w, ErrClusterUpdateFailed, h.logger)
			return nil, errResponded
		}
	}

	if err := h.db.UpdateCluster(ctx, candidate); err != nil {
		return nil, h.handleClusterUpdateError(ctx, w, err, accountID, clusterName, queueClaimCreated, queueURL)
	}
	return candidate, nil
}

func (h *ClusterHandler) handleClusterUpdateError(
	ctx context.Context, w http.ResponseWriter, err error,
	accountID, clusterName string, queueClaimCreated bool, queueURL string,
) error {
	if queueClaimCreated {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clusterCreateCleanupTimeout)
		defer cancel()
		if releaseErr := h.db.ReleaseSpotTerminationQueue(cleanupCtx, queueURL, clusterName); releaseErr != nil {
			h.logger.Warn("failed to release Spot termination handler queue claim after cluster update failure", "error", releaseErr, "account_id", accountID, "cluster_name", clusterName)
		}
	}
	if seaplanedb.IsConflict(err) {
		return err
	}
	if seaplanedb.IsNotFound(err) {
		writeAPIError(w, ErrClusterUpdateNotFound, h.logger)
		return errResponded
	}
	if seaplanedb.IsInvalid(err) {
		writeAPIError(w, ErrClusterValidation.WithErrors(storageValidationErrors(err)), h.logger)
		return errResponded
	}
	h.logger.Error("failed to update cluster", "error", err, "account_id", accountID, "cluster_name", clusterName)
	writeAPIError(w, ErrClusterUpdateFailed, h.logger)
	return errResponded
}

func requestedTerminationHandlerQueue(aws *public.AWSPlatformSpec) (queueURL, region string) {
	if aws == nil {
		return "", ""
	}
	return aws.TerminationHandlerQueueURL, aws.Region
}

func clusterTerminationHandlerQueue(cluster *seaplanev1alpha1.Cluster) (queueURL, region string) {
	if cluster == nil {
		return "", ""
	}
	aws := cluster.Spec.HostedCluster.Platform.AWS
	if aws == nil {
		return "", ""
	}
	return aws.TerminationHandlerQueueURL, aws.Region
}

// validateUpdatedClusterTags checks the cluster's AWS tags and each NodePool's tag budget under it.
func (h *ClusterHandler) validateUpdatedClusterTags(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (validation.ValidationErrors, error) {
	errs := validation.ValidateCustomerAWSTags(cluster.Spec.Tags, "spec.tags")
	errs = append(errs, validation.ValidateClusterAWSTagBudget(cluster.Spec.Tags)...)
	if len(errs) > 0 {
		return errs, nil
	}

	nodePools, err := h.db.ListNodePools(ctx, string(cluster.UID))
	if err != nil {
		return nil, fmt.Errorf("list NodePools for AWS tag validation: %w", err)
	}
	for i := range nodePools.Items {
		nodePool := &nodePools.Items[i]
		if nodePool.Spec.NodePool.ClusterName != cluster.Name && !strings.HasPrefix(nodePool.Name, cluster.Name+".") {
			continue
		}
		poolErrs := validation.ValidateNodePoolAWSTagBudget(cluster.Spec.Tags, nodePool.Spec.Tags, "spec.tags")
		for _, tagErr := range poolErrs {
			tagErr.Reason = fmt.Sprintf("NodePool %q: %s", nodePool.Name, tagErr.Reason)
		}
		errs = append(errs, poolErrs...)
	}
	return errs, nil
}

func clusterTagsSupplied(rawSpec map[string]any) bool {
	_, exists := rawSpec["tags"]
	return exists
}

func terminationHandlerQueueURLs(clusters []seaplanev1alpha1.Cluster, excludeName string) []string {
	var queueURLs []string
	for i := range clusters {
		cluster := &clusters[i]
		if excludeName != "" && cluster.Name == excludeName {
			continue
		}
		if queueURL, _ := clusterTerminationHandlerQueue(cluster); queueURL != "" {
			queueURLs = append(queueURLs, queueURL)
		}
	}
	return queueURLs
}

// Delete handles DELETE /api/v0/clusters/{id}
func (h *ClusterHandler) Delete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	vars := mux.Vars(r)
	clusterName := vars["id"]

	h.logger.Info("deleting cluster", "account_id", accountID, "cluster_name", clusterName)

	cr, err := h.db.GetCluster(ctx, clusterName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrClusterDeleteNotFound, h.logger)
			return
		}
		h.logger.Error("failed to get cluster for delete", "error", err, "account_id", accountID, "cluster_name", clusterName)
		writeAPIError(w, ErrClusterDeleteFailed, h.logger)
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DeleteCluster, h.clusterResource(cr)) {
		return
	}
	err = h.db.DeleteClusterObject(ctx, cr)
	if err != nil {
		if seaplanedb.IsConflict(err) {
			writeAPIError(w, ErrResourceConflict, h.logger)
			return
		}
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, ErrClusterDeleteNotFound, h.logger)
			return
		}
		h.logger.Error("failed to delete cluster", "error", err, "account_id", accountID, "cluster_name", clusterName)
		writeAPIError(w, ErrClusterDeleteFailed, h.logger)
		return
	}

	response := map[string]any{
		"message":      "Cluster deletion initiated",
		"cluster_name": clusterName,
	}

	if err := api.Write(w, http.StatusAccepted, response); err != nil {
		h.logger.Error("failed to write response", "error", err)
	}
}
