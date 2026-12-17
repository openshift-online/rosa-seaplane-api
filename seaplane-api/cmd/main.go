package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clustertoken"
	"github.com/spf13/cobra"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/awsaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/server"
)

var (
	// Config flags
	logLevel                 string
	logFormat                string
	postgresDSN              string
	oidcIssuerBaseURL        string
	defaultClusterExpiration time.Duration
	apiPort                  int
	healthPort               int
	metricsPort              int
)

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

var rootCmd = &cobra.Command{
	Use:   "rosa-seaplane-api",
	Short: "Seaplane Platform API",
	Long:  "Seaplane platform API for ROSA HCP regional cluster management",
}

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the API server",
	RunE:  runServe,
}

func init() {
	serveCmd.Flags().StringVar(&logLevel, "log-level", "info", "Log level (debug, info, warn, error)")
	serveCmd.Flags().StringVar(&logFormat, "log-format", "json", "Log format (json, text)")
	serveCmd.Flags().String("installer-role-config-file", "", "Approved installer-role PoC configuration (required)")
	serveCmd.Flags().StringVar(&postgresDSN, "postgres-dsn", "", "PostgreSQL connection string (required)")
	serveCmd.Flags().StringVar(&oidcIssuerBaseURL, "oidc-issuer-base-url", "", "Base URL for OIDC issuer (e.g. https://<cloudfront-domain>)")
	serveCmd.Flags().DurationVar(&defaultClusterExpiration, "default-cluster-expiration", 0, "Default cluster lifetime (e.g. 24h). Clusters created without an explicit expirationTimestamp get one stamped at creation. Zero means no default.")
	serveCmd.Flags().IntVar(&apiPort, "api-port", 8000, "API server port")
	serveCmd.Flags().IntVar(&healthPort, "health-port", 8080, "Health check server port")
	serveCmd.Flags().IntVar(&metricsPort, "metrics-port", 9090, "Metrics server port")

	rootCmd.AddCommand(serveCmd)
}

func runServe(cmd *cobra.Command, args []string) error {
	// Create logger
	logger := createLogger(logLevel, logFormat)

	logger.Info(
		"starting rosa-seaplane-api",
		"log_level", logLevel,
		"log_format", logFormat,
	)

	// Detect AWS region from SDK default chain (IMDS, AWS_REGION env var, etc.)
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background())
	if err != nil {
		return fmt.Errorf("failed to detect AWS region: %w", err)
	}
	if awsCfg.Region == "" {
		return fmt.Errorf("AWS region could not be detected from environment; set AWS_REGION")
	}
	logger.Info("detected AWS region", "region", awsCfg.Region)

	// Validate authorization before database connections or serving listeners.
	cfg := loadStartupConfig(awsCfg.Region)
	installerRole, err := loadInstallerRoleConfig(cmd)
	if err != nil {
		return fmt.Errorf("installer-role configuration failed: %w", err)
	}
	cfg.InstallerRole = installerRole
	issuerURL := os.Getenv("AWS_IAM_LOGIN_ISSUER_URL")
	signingKeyARN := os.Getenv("AWS_IAM_LOGIN_SIGNING_KEY_ARN")
	if issuerURL != "" || signingKeyARN != "" {
		cfg.Regional.LoginIssuer, err = clustertoken.NewIssuer(issuerURL, signingKeyARN, awsCfg.Region, kms.NewFromConfig(awsCfg))
		if err != nil {
			return fmt.Errorf("configure cluster token issuer: %w", err)
		}
	}
	authorization, err := loadAuthorization(awsCfg)
	if err != nil {
		logger.Error("authorization startup failed", "error", err)
		return err
	}
	var accountAccess *accountaccess.Backend
	var customerAWS *awsaccess.Access
	if cfg.InstallerRole != nil {
		accountAccess, err = accountaccess.NewBackend(awsCfg, *cfg.InstallerRole)
		if err != nil {
			return fmt.Errorf("failed to initialize installer-role backend: %w", err)
		}
		customerAWS, err = awsaccess.New(awsCfg, *cfg.InstallerRole)
		if err != nil {
			return fmt.Errorf("failed to initialize customer AWS access: %w", err)
		}
	} else {
		logger.Info("installer-role account access is disabled because no config file was provided")
	}
	if err := configureAccountID(cfg); err != nil {
		return err
	}

	// Management clusters to register on startup, replacing the registration endpoint.
	mgmtClusters, err := managementClusters(os.Getenv("MANAGEMENT_CLUSTERS"), awsCfg.Region)
	if err != nil {
		return err
	}

	if err := configureServerSettings(cfg, logger); err != nil {
		return err
	}

	// Create seaplane DB client (Postgres via pgruntime)
	dbClient, err := seaplanedb.NewClient(context.Background(), cfg.DB.DSN, logger)
	if err != nil {
		return fmt.Errorf("failed to create seaplanedb client: %w", err)
	}
	defer dbClient.Close()

	if err := registerManagementClusters(context.Background(), dbClient, mgmtClusters, logger); err != nil {
		return err
	}

	// Create server
	serverOptions := []server.Option{}
	if accountAccess != nil && customerAWS != nil {
		serverOptions = append(serverOptions, server.WithAccountAccess(accountAccess, customerAWS))
	}
	srv, err := server.New(cfg, dbClient, authorization, logger, serverOptions...)
	if err != nil {
		return fmt.Errorf("failed to create server: %w", err)
	}

	// Setup signal handling
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Run server
	logger.Info(
		"server configuration",
		"api_port", cfg.Server.APIPort,
		"health_port", cfg.Server.HealthPort,
		"metrics_port", cfg.Server.MetricsPort,
		"aws_region", awsCfg.Region,
	)

	if err := srv.Run(ctx); err != nil {
		return fmt.Errorf("server error: %w", err)
	}

	return nil
}

func configureAccountID(cfg *config.Config) error {
	cfg.Regional.AccountID = os.Getenv("AWS_ACCOUNT_ID")
	if cfg.Regional.AccountID != "" && !accountIDPattern.MatchString(cfg.Regional.AccountID) {
		return fmt.Errorf("AWS_ACCOUNT_ID must be a 12-digit AWS account ID")
	}
	return nil
}

func configureServerSettings(cfg *config.Config, logger *slog.Logger) error {
	cfg.Logging.Level = logLevel
	cfg.Logging.Format = logFormat
	if postgresDSN == "" {
		postgresDSN = os.Getenv("POSTGRES_DSN")
	}
	if postgresDSN == "" {
		return fmt.Errorf("--postgres-dsn or POSTGRES_DSN is required")
	}
	cfg.DB.DSN = postgresDSN

	cfg.Regional.OIDCIssuerBaseURL = oidcIssuerBaseURL
	cfg.Regional.DefaultClusterExpiration = defaultClusterExpiration
	if err := configureServiceImageContentSources(cfg, os.Getenv("SERVICE_IMAGE_CONTENT_SOURCES")); err != nil {
		return err
	}
	if err := loadProtectedRepositoryPrefixes(cfg); err != nil {
		return err
	}
	if err := configureECRMirror(cfg); err != nil {
		return err
	}
	cfg.Server.APIPort = apiPort
	cfg.Server.HealthPort = healthPort
	cfg.Server.MetricsPort = metricsPort

	configureRateLimit(cfg, logger)
	applyServerLimitConfig(cfg, logger)
	return nil
}

func configureServiceImageContentSources(cfg *config.Config, raw string) error {
	if raw == "" {
		return nil
	}
	sources, err := imagecontent.ParseJSON([]byte(raw))
	if err != nil {
		return fmt.Errorf("invalid SERVICE_IMAGE_CONTENT_SOURCES: %w", err)
	}
	cfg.Regional.ServiceImageContentSources = sources
	return nil
}

func configureRateLimit(cfg *config.Config, logger *slog.Logger) {
	if os.Getenv("RATE_LIMIT_ENABLED") != "true" {
		return
	}
	cfg.RateLimit.Enabled = true
	cfg.RateLimit.RedisAddr = os.Getenv("REDIS_ENDPOINT")
	cfg.RateLimit.InMemory = os.Getenv("RATE_LIMIT_IN_MEMORY") == "true"
	cfg.RateLimit.ConfigFile = os.Getenv("RATE_LIMIT_CONFIG_FILE")
	if v := os.Getenv("RATE_LIMIT_DEFAULT_RATE"); v != "" {
		rate, err := strconv.Atoi(v)
		if err != nil {
			logger.Warn("ignoring malformed RATE_LIMIT_DEFAULT_RATE", "value", v, "error", err)
		} else {
			cfg.RateLimit.DefaultRate = rate
		}
	}
	if v := os.Getenv("RATE_LIMIT_DEFAULT_BURST"); v != "" {
		burst, err := strconv.Atoi(v)
		if err != nil {
			logger.Warn("ignoring malformed RATE_LIMIT_DEFAULT_BURST", "value", v, "error", err)
		} else {
			cfg.RateLimit.DefaultBurst = burst
		}
	}
	if v := os.Getenv("RATE_LIMIT_DEFAULT_WINDOW"); v != "" {
		window, err := strconv.Atoi(v)
		if err != nil {
			logger.Warn("ignoring malformed RATE_LIMIT_DEFAULT_WINDOW", "value", v, "error", err)
		} else {
			cfg.RateLimit.DefaultWindow = window
		}
	}
	if os.Getenv("RATE_LIMIT_TEST_MODE") == "true" {
		cfg.RateLimit.DefaultRate = 3
		cfg.RateLimit.DefaultBurst = 6
		cfg.RateLimit.DefaultWindow = 1
		cfg.RateLimit.InMemory = true
		logger.Info("rate limiting in TEST MODE (rate=3, burst=6, window=1s, in-memory)")
		return
	}
	logger.Info(
		"rate limiting enabled",
		"in_memory", cfg.RateLimit.InMemory,
		"config_file", cfg.RateLimit.ConfigFile,
	)
}

// loadProtectedRepositoryPrefixes applies PROTECTED_REPOSITORY_PREFIXES to cfg,
// exiting with an error message when the value is invalid. Unset keeps the
// built-in protected registry namespaces.
func loadProtectedRepositoryPrefixes(cfg *config.Config) error {
	raw := os.Getenv("PROTECTED_REPOSITORY_PREFIXES")
	if raw == "" {
		return nil
	}
	prefixes, err := imagecontent.ParseProtectedRepositoryPrefixes(raw)
	if err != nil {
		return fmt.Errorf("invalid PROTECTED_REPOSITORY_PREFIXES: %w", err)
	}
	cfg.Regional.ProtectedRepositoryPrefixes = prefixes
	return nil
}

func configureECRMirror(cfg *config.Config) error {
	if os.Getenv("ECR_MIRROR_ENABLED") != "true" {
		return nil
	}
	cfg.Regional.ECRMirrorRegistryAccount = os.Getenv("ECR_MIRROR_REGISTRY_ACCOUNT")
	cfg.Regional.ECRMirrorRegistryRegion = os.Getenv("ECR_MIRROR_REGISTRY_REGION")
	cfg.Regional.ECRMirrorRepository = os.Getenv("ECR_MIRROR_REPOSITORY")
	for _, source := range strings.Split(os.Getenv("ECR_MIRROR_SOURCES"), ",") {
		if source = strings.TrimSpace(source); source != "" {
			cfg.Regional.ECRMirrorSources = append(cfg.Regional.ECRMirrorSources, source)
		}
	}
	if cfg.Regional.ECRMirrorRegistryAccount == "" || cfg.Regional.ECRMirrorRegistryRegion == "" ||
		cfg.Regional.ECRMirrorRepository == "" || len(cfg.Regional.ECRMirrorSources) == 0 {
		return fmt.Errorf("ECR_MIRROR_ENABLED requires ECR_MIRROR_REGISTRY_ACCOUNT, ECR_MIRROR_REGISTRY_REGION, ECR_MIRROR_REPOSITORY and ECR_MIRROR_SOURCES")
	}
	return nil
}

func createLogger(level, format string) *slog.Logger {
	var logLevel slog.Level
	switch level {
	case "debug":
		logLevel = slog.LevelDebug
	case "info":
		logLevel = slog.LevelInfo
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	default:
		logLevel = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{
		Level: logLevel,
	}

	var handler slog.Handler
	if format == "text" {
		handler = slog.NewTextHandler(os.Stdout, opts)
	} else {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	}

	return slog.New(handler)
}

// parseMaxRequestBodyBytes parses a MAX_REQUEST_BODY_BYTES string value.
// Returns (n, true) when v is a valid positive integer, (0, false) otherwise.
func parseMaxRequestBodyBytes(v string) (int64, bool) {
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// applyServerLimitConfig reads server limit env vars and applies them to cfg.
func applyServerLimitConfig(cfg *config.Config, logger *slog.Logger) {
	if n, ok := parseMaxRequestBodyBytes(os.Getenv("MAX_REQUEST_BODY_BYTES")); ok {
		cfg.Server.MaxRequestBodyBytes = n
	} else if os.Getenv("MAX_REQUEST_BODY_BYTES") != "" {
		logger.Warn("invalid MAX_REQUEST_BODY_BYTES, using default", "value", os.Getenv("MAX_REQUEST_BODY_BYTES"))
	}

	for _, t := range []struct {
		env string
		dst *time.Duration
	}{
		{"READ_HEADER_TIMEOUT_SECONDS", &cfg.Server.ReadHeaderTimeout},
		{"READ_TIMEOUT_SECONDS", &cfg.Server.ReadTimeout},
		{"WRITE_TIMEOUT_SECONDS", &cfg.Server.WriteTimeout},
		{"IDLE_TIMEOUT_SECONDS", &cfg.Server.IdleTimeout},
	} {
		if d, ok := parseDurationSeconds(os.Getenv(t.env)); ok {
			*t.dst = d
		} else if os.Getenv(t.env) != "" {
			logger.Warn("invalid timeout env var, using default", "env", t.env, "value", os.Getenv(t.env))
		}
	}

	if n, ok := parseMaxRequestBodyBytes(os.Getenv("MAX_REQUEST_HEADER_BYTES")); ok && n <= math.MaxInt {
		cfg.Server.MaxHeaderBytes = int(n)
	} else if os.Getenv("MAX_REQUEST_HEADER_BYTES") != "" {
		logger.Warn("invalid MAX_REQUEST_HEADER_BYTES, using default", "value", os.Getenv("MAX_REQUEST_HEADER_BYTES"))
	}
}

// parseDurationSeconds parses a whole-second duration string (e.g. "30").
// Returns (d, true) when v is a valid positive integer within the representable
// range of time.Duration, (0, false) otherwise.
func parseDurationSeconds(v string) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	const maxSeconds = int64(math.MaxInt64 / time.Second)
	if n > maxSeconds {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
}
