package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/gorilla/mux"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	apphandlers "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/handlers"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/ratelimit"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

// Server represents the API server
type Server struct {
	cfg           *config.Config
	logger        *slog.Logger
	apiServer     *http.Server
	healthServer  *http.Server
	metricsServer *http.Server
	healthHandler *apphandlers.HealthHandler
	redisCloser   io.Closer
	accountAccess *accountaccess.Backend
	customerAWS   apphandlers.CustomerAWSAccess
}

// Option supplies optional server dependencies.
type Option func(*Server)

// WithAccountAccess supplies storage and customer AWS dependencies explicitly.
func WithAccountAccess(backend *accountaccess.Backend, customerAWS apphandlers.CustomerAWSAccess) Option {
	return func(s *Server) { s.accountAccess, s.customerAWS = backend, customerAWS }
}

// platformImageContentSources returns the effective platform-owned inventory
// used by both admission and rendering: configured service sources plus one
// entry per ECR mirror source.
func platformImageContentSources(cfg *config.Config) []hypershiftv1beta1.ImageContentSource {
	sources := append([]hypershiftv1beta1.ImageContentSource(nil), cfg.Regional.ServiceImageContentSources...)
	if len(cfg.Regional.ECRMirrorSources) == 0 {
		return sources
	}
	mirror := fmt.Sprintf("%s.dkr.ecr.%s.amazonaws.com/%s",
		cfg.Regional.ECRMirrorRegistryAccount,
		cfg.Regional.ECRMirrorRegistryRegion,
		cfg.Regional.ECRMirrorRepository,
	)
	for _, source := range cfg.Regional.ECRMirrorSources {
		sources = append(sources, hypershiftv1beta1.ImageContentSource{Source: source, Mirrors: []string{mirror}})
	}
	return sources
}

// New creates a server using mandatory stored authorization.
func New(cfg *config.Config, dbClient *seaplanedb.Client, authorization *authz.Service, logger *slog.Logger, options ...Option) (*Server, error) {
	if authorization == nil {
		return nil, fmt.Errorf("authorization service is required")
	}
	logger = logger.With("region", cfg.Regional.AWSRegion)
	dependencies := &Server{}
	for _, option := range options {
		option(dependencies)
	}
	if cfg.InstallerRole != nil && (dependencies.accountAccess == nil || dependencies.accountAccess.Store == nil || dependencies.customerAWS == nil) {
		return nil, fmt.Errorf("installer-role storage and customer AWS dependencies are required")
	}

	// Create handlers
	healthHandler := apphandlers.NewHealthHandler(logger)
	infoHandler := apphandlers.NewInfoHandler(logger)
	clusterHandler := apphandlers.NewClusterHandler(dbClient, cfg.Regional.OIDCIssuerBaseURL, cfg.Regional.DefaultClusterExpiration, authorization, logger,
		apphandlers.WithLoginIssuer(cfg.Regional.LoginIssuer),
		apphandlers.WithServiceImageContentSources(platformImageContentSources(cfg)),
		apphandlers.WithUpgradeTestControls(os.Getenv("CLUSTER_UPGRADE_TEST_CONTROLS") == "true"),
		apphandlers.WithRequireUpgradeChannel(os.Getenv("REQUIRE_UPGRADE_CHANNEL") == "true"),
		apphandlers.WithProtectedRepositoryPrefixes(cfg.Regional.ProtectedRepositoryPrefixes))
	nodePoolHandler := apphandlers.NewNodePoolHandler(dbClient, authorization, logger)
	renderedHostedClusterHandler := apphandlers.NewRenderedHostedClusterHandler(dbClient, authorization, logger)
	renderedNodePoolHandler := apphandlers.NewRenderedNodePoolHandler(dbClient, authorization, logger)
	oidcConfigHandler := apphandlers.NewOidcConfigHandler(dbClient, cfg.Regional.OIDCIssuerBaseURL, authorization, logger, cfg.Regional.AWSRegion)
	dnsReservationHandler := apphandlers.NewDNSReservationHandler(dbClient, authorization, logger)
	accountFeatureGateHandler := apphandlers.NewAccountFeatureGateHandler(dbClient, logger)
	accountFeatureGateAdminHandler := apphandlers.NewAccountFeatureGateAdminHandler(dbClient, cfg.Regional.AccountID, authorization, logger)
	accountsHandler := apphandlers.NewAccountsHandler(dbClient, cfg.Regional.AccountID, logger)
	roleDiscoveryHandler := apphandlers.NewRoleDiscoveryHandler(authorization, cfg.InstallerRole, logger)

	// Create API router
	apiRouter := mux.NewRouter()
	// Override gorilla/mux plain-text fallbacks with metav1.Status responses so
	// unmatched routes and unsupported methods match the api.WriteError format.
	apiRouter.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := api.WriteError(w, apphandlers.ErrRouteNotFound); err != nil {
			logger.Error("failed to write 404 response", "error", err)
		}
	})
	apiRouter.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := api.WriteError(w, apphandlers.ErrRouteMethodNotAllowed); err != nil {
			logger.Error("failed to write 405 response", "error", err)
		}
	})
	apiRouter.Use(middleware.Identity)
	apiRouter.Use(middleware.LimitRequestBody(cfg.Server.MaxRequestBodyBytes))

	// Rate limiting middleware
	var redisCloser io.Closer
	rlCfg := &ratelimit.Config{}
	var limiter ratelimit.RateLimiter
	if cfg.RateLimit.Enabled {
		if cfg.RateLimit.ConfigFile != "" {
			var err error
			rlCfg, err = ratelimit.LoadConfig(cfg.RateLimit.ConfigFile)
			if err != nil {
				return nil, fmt.Errorf("failed to load rate limit config: %w", err)
			}
		} else {
			rlCfg = ratelimit.NewDefaultConfig(
				cfg.RateLimit.DefaultRate,
				cfg.RateLimit.DefaultBurst,
				cfg.RateLimit.DefaultWindow,
			)
		}

		if cfg.RateLimit.InMemory {
			limiter = ratelimit.NewLocalRateLimiter()
			logger.Info("rate limiting enabled", "backend", "in-memory")
		} else {
			if cfg.RateLimit.RedisAddr == "" {
				return nil, fmt.Errorf("REDIS_ENDPOINT is required when rate limiting is enabled and not in-memory mode")
			}
			rdb := redis.NewClient(&redis.Options{
				Addr: cfg.RateLimit.RedisAddr,
				TLSConfig: &tls.Config{
					MinVersion: tls.VersionTLS12,
				},
			})
			limiter = ratelimit.NewRedisLimiter(rdb)
			redisCloser = rdb
			logger.Info("rate limiting enabled", "backend", "redis")
		}
	}
	rl := ratelimit.New(limiter, rlCfg, logger)
	apiRouter.Use(rl.Middleware)

	// Management and resource routes both require database enrollment; lookup errors deny.
	isEnrolled := func(ctx context.Context, accountID string) bool {
		if dbClient == nil {
			return false
		}
		enrolled, err := dbClient.IsAccountEnrolled(ctx, accountID)
		if err != nil {
			logger.Error("account enrollment lookup failed", "error", err, "account_id", accountID)
			return false
		}
		return enrolled
	}

	managementRouter := apiRouter.PathPrefix("/api/v0/authz").Subrouter()
	managementRouter.Use(middleware.RequireIdentity(logger, isEnrolled))
	h := apphandlers.NewManagementHandler(authorization, logger)
	managementRouter.HandleFunc("/policies", h.CreatePolicy).Methods(http.MethodPost)
	managementRouter.HandleFunc("/policies", h.ListPolicies).Methods(http.MethodGet)
	managementRouter.HandleFunc("/policies/{id}", h.GetPolicy).Methods(http.MethodGet)
	managementRouter.HandleFunc("/policies/{id}", h.UpdatePolicy).Methods(http.MethodPut)
	managementRouter.HandleFunc("/policies/{id}", h.DeletePolicy).Methods(http.MethodDelete)
	managementRouter.HandleFunc("/attachments", h.CreateAttachment).Methods(http.MethodPost)
	managementRouter.HandleFunc("/attachments", h.ListAttachments).Methods(http.MethodGet)
	managementRouter.HandleFunc("/attachments/{id}", h.DeleteAttachment).Methods(http.MethodDelete)

	// Account-access setup is self-service for a gateway-authenticated AWS identity.
	if dependencies.accountAccess != nil && dependencies.customerAWS != nil {
		pocRouter := apiRouter.NewRoute().Subrouter()
		pocRouter.Use(middleware.RequireIdentity(logger, func(context.Context, string) bool { return true }))
		h := apphandlers.NewAccountAccessHandler(dependencies.accountAccess.Config, dependencies.accountAccess.Store, dependencies.customerAWS,
			durationOrDefault(cfg.Server.WriteTimeout, 30*time.Second)*9/10, logger)
		pocRouter.HandleFunc("/api/v0/cloud_discovery/aws-probe-role-association", h.Register).Methods(http.MethodPost)
		pocRouter.HandleFunc("/api/v0/cloud_discovery/vpcs", h.ListVPCs).Methods(http.MethodGet)
	}

	accountsRouter := apiRouter.PathPrefix("/api/v0/accounts").Subrouter()
	accountsRouter.Use(middleware.RequireIdentity(logger, func(context.Context, string) bool { return true }))
	accountsRouter.HandleFunc("", accountsHandler.Enroll).Methods(http.MethodPost)
	accountsRouter.HandleFunc("/{id}", accountsHandler.Unenroll).Methods(http.MethodDelete)

	resourceRouter := apiRouter.NewRoute().Subrouter()
	resourceRouter.Use(middleware.RequireIdentity(logger, isEnrolled))
	resourceRouter.HandleFunc("/api/v0/channels", clusterHandler.ListChannels).Methods(http.MethodGet)
	if callers := os.Getenv("UPGRADE_INVENTORY_CALLERS"); callers != "" {
		resourceRouter.HandleFunc("/api/v0/upgrade_inventory", apphandlers.NewUpgradeInventoryHandler(
			dbClient, cfg.Regional.AWSRegion, cfg.Regional.AccountID, callers, logger,
		)).Methods(http.MethodGet)
	}

	// Cluster routes
	clusterRouter := resourceRouter.PathPrefix("/api/v0/clusters").Subrouter()
	clusterRouter.HandleFunc("", clusterHandler.List).Methods(http.MethodGet)
	clusterRouter.HandleFunc("", clusterHandler.Create).Methods(http.MethodPost)
	clusterRouter.HandleFunc("/{id}", clusterHandler.Get).Methods(http.MethodGet)
	clusterRouter.HandleFunc("/{id}/token", clusterHandler.Token).Methods(http.MethodPost)
	clusterRouter.HandleFunc("/{id}/labels", clusterHandler.Labels).Methods(http.MethodGet, http.MethodPatch)
	clusterRouter.HandleFunc("/{id}/image_mirrors", clusterHandler.ListImageMirrors).Methods(http.MethodGet)
	clusterRouter.HandleFunc("/{id}/image_mirrors", clusterHandler.CreateImageMirror).Methods(http.MethodPost)
	clusterRouter.HandleFunc("/{id}/image_mirrors/{mirrorID}", clusterHandler.GetImageMirror).Methods(http.MethodGet)
	clusterRouter.HandleFunc("/{id}/image_mirrors/{mirrorID}", clusterHandler.UpdateImageMirror).Methods(http.MethodPatch)
	clusterRouter.HandleFunc("/{id}/image_mirrors/{mirrorID}", clusterHandler.DeleteImageMirror).Methods(http.MethodDelete)
	clusterRouter.HandleFunc("/{id}", clusterHandler.Update).Methods(http.MethodPatch, http.MethodPut)
	clusterRouter.HandleFunc("/{id}", clusterHandler.Delete).Methods(http.MethodDelete)

	// NodePool routes
	nodePoolRouter := resourceRouter.PathPrefix("/api/v0/nodepools").Subrouter()
	nodePoolRouter.HandleFunc("", nodePoolHandler.List).Methods(http.MethodGet)
	nodePoolRouter.HandleFunc("", nodePoolHandler.Create).Methods(http.MethodPost)
	nodePoolRouter.HandleFunc("/{id}", nodePoolHandler.Get).Methods(http.MethodGet)
	nodePoolRouter.HandleFunc("/{id}/labels", nodePoolHandler.Labels).Methods(http.MethodGet, http.MethodPatch)
	nodePoolRouter.HandleFunc("/{id}", nodePoolHandler.Update).Methods(http.MethodPatch, http.MethodPut)
	nodePoolRouter.HandleFunc("/{id}", nodePoolHandler.Delete).Methods(http.MethodDelete)

	// Read-only rendered HyperShift resources.
	renderedHostedClusterRouter := resourceRouter.PathPrefix("/api/v0/renderedhostedclusters").Subrouter()
	renderedHostedClusterRouter.HandleFunc("", renderedHostedClusterHandler.List).Methods(http.MethodGet)
	renderedHostedClusterRouter.HandleFunc("/{id}", renderedHostedClusterHandler.Get).Methods(http.MethodGet)
	renderedNodePoolRouter := resourceRouter.PathPrefix("/api/v0/renderednodepools").Subrouter()
	renderedNodePoolRouter.HandleFunc("", renderedNodePoolHandler.List).Methods(http.MethodGet)
	renderedNodePoolRouter.HandleFunc("/{id}", renderedNodePoolHandler.Get).Methods(http.MethodGet)

	// OidcConfig routes
	oidcConfigRouter := resourceRouter.PathPrefix("/api/v0/oidc_configs").Subrouter()
	oidcConfigRouter.HandleFunc("", oidcConfigHandler.List).Methods(http.MethodGet)
	oidcConfigRouter.HandleFunc("", oidcConfigHandler.Create).Methods(http.MethodPost)
	oidcConfigRouter.HandleFunc("/{id}", oidcConfigHandler.Get).Methods(http.MethodGet)
	oidcConfigRouter.HandleFunc("/{id}/labels", oidcConfigHandler.Labels).Methods(http.MethodGet, http.MethodPatch)
	oidcConfigRouter.HandleFunc("/{id}", oidcConfigHandler.Delete).Methods(http.MethodDelete)

	// DNSReservation routes
	dnsReservationRouter := resourceRouter.PathPrefix("/api/v0/dns_reservations").Subrouter()
	dnsReservationRouter.HandleFunc("", dnsReservationHandler.List).Methods(http.MethodGet)
	dnsReservationRouter.HandleFunc("", dnsReservationHandler.Create).Methods(http.MethodPost)
	dnsReservationRouter.HandleFunc("/{id}", dnsReservationHandler.Get).Methods(http.MethodGet)
	dnsReservationRouter.HandleFunc("/{id}/labels", dnsReservationHandler.Labels).Methods(http.MethodGet, http.MethodPatch)
	dnsReservationRouter.HandleFunc("/{id}", dnsReservationHandler.Delete).Methods(http.MethodDelete)

	// Customer account feature-gate access is a singular, read-only endpoint.
	// The account is derived from the authenticated identity.
	resourceRouter.HandleFunc("/api/v0/feature_gate", accountFeatureGateHandler.GetCurrent).Methods(http.MethodGet)

	// Role discovery is a singleton, read-only kube-like endpoint that
	// exposes the canonical V2 role-to-managed-policy mapping for rosa/tf/capa
	// behind Cedar. Single endpoint: the generated typed client (role_discovery)
	// is rewritten by the transport adapter to the PR 1016 canonical path
	// seaplane_discovery/role_policy_mapping via +bridge:resource-path.
	resourceRouter.HandleFunc("/api/v0/seaplane_discovery/role_policy_mapping", roleDiscoveryHandler.List).Methods(http.MethodGet)

	// Platform-admin feature-gate management is deliberately separate from the
	// customer read-only routes above. The account ID is an explicit target and
	// authorization is enforced by the ManageAccountFeatureGate Cedar action.
	accountFeatureGateAdminRouter := apiRouter.PathPrefix("/api/v0/account_feature_gates").Subrouter()
	accountFeatureGateAdminRouter.Use(middleware.RequireIdentity(logger, func(context.Context, string) bool { return true }))
	accountFeatureGateAdminRouter.HandleFunc("/{accountID}", accountFeatureGateAdminHandler.Create).Methods(http.MethodPost)
	accountFeatureGateAdminRouter.HandleFunc("/{accountID}", accountFeatureGateAdminHandler.Get).Methods(http.MethodGet)
	accountFeatureGateAdminRouter.HandleFunc("/{accountID}", accountFeatureGateAdminHandler.Update).Methods(http.MethodPut)
	accountFeatureGateAdminRouter.HandleFunc("/{accountID}", accountFeatureGateAdminHandler.Delete).Methods(http.MethodDelete)
	accountFeatureGateAdminRouter.HandleFunc("/{accountID}", accountFeatureGateAdminHandler.Patch).Methods(http.MethodPatch)

	// Health and info routes on API server (no auth required)
	apiRouter.HandleFunc("/api/v0/live", healthHandler.Liveness).Methods(http.MethodGet)
	apiRouter.HandleFunc("/api/v0/ready", healthHandler.Readiness).Methods(http.MethodGet)
	apiRouter.HandleFunc("/api/v0/info", infoHandler.Info).Methods(http.MethodGet)

	// ROSAENG-1236: CORS disabled for machine-to-machine API
	apiHandler := apiRouter

	// Create health router
	healthRouter := mux.NewRouter()
	healthRouter.HandleFunc("/healthz", healthHandler.Liveness).Methods(http.MethodGet)
	healthRouter.HandleFunc("/readyz", healthHandler.Readiness).Methods(http.MethodGet)

	// Create metrics router
	metricsRouter := mux.NewRouter()
	metricsRouter.Handle("/metrics", promhttp.Handler()).Methods(http.MethodGet)

	srv := &Server{
		cfg:         cfg,
		logger:      logger,
		redisCloser: redisCloser,
		apiServer: &http.Server{
			Addr:              fmt.Sprintf("%s:%d", cfg.Server.APIBindAddress, cfg.Server.APIPort),
			Handler:           apiHandler,
			ReadHeaderTimeout: min(durationOrDefault(cfg.Server.ReadHeaderTimeout, 10*time.Second), durationOrDefault(cfg.Server.ReadTimeout, 30*time.Second)),
			ReadTimeout:       durationOrDefault(cfg.Server.ReadTimeout, 30*time.Second),
			WriteTimeout:      durationOrDefault(cfg.Server.WriteTimeout, 30*time.Second),
			IdleTimeout:       durationOrDefault(cfg.Server.IdleTimeout, 60*time.Second),
			MaxHeaderBytes:    intOrDefault(cfg.Server.MaxHeaderBytes, 1<<14),
		},
		healthServer: &http.Server{
			Addr:              fmt.Sprintf("%s:%d", cfg.Server.HealthBindAddress, cfg.Server.HealthPort),
			Handler:           healthRouter,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      10 * time.Second,
			IdleTimeout:       30 * time.Second,
		},
		metricsServer: &http.Server{
			Addr:              fmt.Sprintf("%s:%d", cfg.Server.MetricsBindAddress, cfg.Server.MetricsPort),
			Handler:           metricsRouter,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      10 * time.Second,
			IdleTimeout:       30 * time.Second,
		},
		healthHandler: healthHandler,
		accountAccess: dependencies.accountAccess,
		customerAWS:   dependencies.customerAWS,
	}
	return srv, nil
}

// Run starts all servers and blocks until context is canceled
func (s *Server) Run(ctx context.Context) error {
	errCh := make(chan error, 3)

	// Start health server
	go func() {
		s.logger.Info("starting health server", "addr", s.healthServer.Addr)
		if err := s.healthServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("health server error: %w", err)
		}
	}()

	// Start metrics server
	go func() {
		s.logger.Info("starting metrics server", "addr", s.metricsServer.Addr)
		if err := s.metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("metrics server error: %w", err)
		}
	}()

	// Start API server
	go func() {
		s.logger.Info("starting API server", "addr", s.apiServer.Addr)
		if err := s.apiServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("API server error: %w", err)
		}
	}()

	// Wait for context cancellation or error
	select {
	case <-ctx.Done():
		s.logger.Info("shutting down servers")
		return s.shutdown()
	case err := <-errCh:
		return err
	}
}

func (s *Server) shutdown() error {
	// Mark as not ready to stop receiving traffic
	s.healthHandler.SetReady(false)

	// Give load balancers time to detect we're not ready
	time.Sleep(5 * time.Second)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.Server.ShutdownTimeout)
	defer cancel()

	// Shutdown servers in order
	if err := s.apiServer.Shutdown(shutdownCtx); err != nil {
		s.logger.Error("failed to shutdown API server", "error", err)
	}

	if err := s.metricsServer.Shutdown(shutdownCtx); err != nil {
		s.logger.Error("failed to shutdown metrics server", "error", err)
	}

	if err := s.healthServer.Shutdown(shutdownCtx); err != nil {
		s.logger.Error("failed to shutdown health server", "error", err)
	}

	if s.redisCloser != nil {
		if err := s.redisCloser.Close(); err != nil {
			s.logger.Error("failed to close Redis client", "error", err)
		}
	}

	s.logger.Info("all servers stopped")
	return nil
}

func durationOrDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func intOrDefault(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}
