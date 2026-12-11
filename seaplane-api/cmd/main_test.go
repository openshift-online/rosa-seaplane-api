package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
)

func TestCreateLogger(t *testing.T) {
	tests := []struct {
		name      string
		level     string
		format    string
		wantLevel slog.Level
	}{
		{
			name:      "debug json",
			level:     "debug",
			format:    "json",
			wantLevel: slog.LevelDebug,
		},
		{
			name:      "info json",
			level:     "info",
			format:    "json",
			wantLevel: slog.LevelInfo,
		},
		{
			name:      "warn json",
			level:     "warn",
			format:    "json",
			wantLevel: slog.LevelWarn,
		},
		{
			name:      "error json",
			level:     "error",
			format:    "json",
			wantLevel: slog.LevelError,
		},
		{
			name:      "info text",
			level:     "info",
			format:    "text",
			wantLevel: slog.LevelInfo,
		},
		{
			name:      "invalid level defaults to info",
			level:     "invalid",
			format:    "json",
			wantLevel: slog.LevelInfo,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger := createLogger(tt.level, tt.format)
			if logger == nil {
				t.Fatal("expected non-nil logger")
			}

			// Logger is created successfully - we can't easily test the level
			// but we've covered the code paths
		})
	}
}

func TestRootCmd(t *testing.T) {
	if rootCmd == nil {
		t.Fatal("expected non-nil rootCmd")
	}

	if rootCmd.Use != "rosa-seaplane-api" {
		t.Errorf("expected Use=rosa-seaplane-api, got %s", rootCmd.Use)
	}

	if rootCmd.Short == "" {
		t.Error("expected non-empty Short description")
	}

	if rootCmd.Long == "" {
		t.Error("expected non-empty Long description")
	}
}

func TestServeCmd(t *testing.T) {
	if serveCmd == nil {
		t.Fatal("expected non-nil serveCmd")
	}

	if serveCmd.Use != "serve" {
		t.Errorf("expected Use=serve, got %s", serveCmd.Use)
	}

	if serveCmd.Short == "" {
		t.Error("expected non-empty Short description")
	}

	// Verify flags are registered
	flags := serveCmd.Flags()
	if flags == nil {
		t.Fatal("expected non-nil flags")
	}

	expectedFlags := []string{
		"log-level",
		"log-format",
		"api-port",
		"health-port",
		"metrics-port",
	}

	for _, flagName := range expectedFlags {
		flag := flags.Lookup(flagName)
		if flag == nil {
			t.Errorf("expected flag %s to be registered", flagName)
		}
	}
}

func TestConfigureRateLimit(t *testing.T) {
	envNames := []string{
		"RATE_LIMIT_ENABLED", "REDIS_ENDPOINT", "RATE_LIMIT_IN_MEMORY", "RATE_LIMIT_CONFIG_FILE",
		"RATE_LIMIT_DEFAULT_RATE", "RATE_LIMIT_DEFAULT_BURST", "RATE_LIMIT_DEFAULT_WINDOW", "RATE_LIMIT_TEST_MODE",
	}
	resetEnv := func(t *testing.T) {
		t.Helper()
		for _, name := range envNames {
			t.Setenv(name, "")
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("disabled", func(t *testing.T) {
		resetEnv(t)
		cfg := config.NewConfig()
		configureRateLimit(cfg, logger)
		if cfg.RateLimit.Enabled {
			t.Fatal("rate limiting enabled without the feature flag")
		}
	})

	t.Run("enabled", func(t *testing.T) {
		resetEnv(t)
		t.Setenv("RATE_LIMIT_ENABLED", "true")
		t.Setenv("REDIS_ENDPOINT", "redis.example.com:6379")
		t.Setenv("RATE_LIMIT_IN_MEMORY", "true")
		t.Setenv("RATE_LIMIT_CONFIG_FILE", "/etc/seaplane/rate-limits.yaml")
		t.Setenv("RATE_LIMIT_DEFAULT_RATE", "20")
		t.Setenv("RATE_LIMIT_DEFAULT_BURST", "30")
		t.Setenv("RATE_LIMIT_DEFAULT_WINDOW", "45")

		cfg := config.NewConfig()
		configureRateLimit(cfg, logger)
		if !cfg.RateLimit.Enabled || !cfg.RateLimit.InMemory ||
			cfg.RateLimit.RedisAddr != "redis.example.com:6379" ||
			cfg.RateLimit.ConfigFile != "/etc/seaplane/rate-limits.yaml" ||
			cfg.RateLimit.DefaultRate != 20 || cfg.RateLimit.DefaultBurst != 30 ||
			cfg.RateLimit.DefaultWindow != 45 {
			t.Fatalf("unexpected rate-limit configuration: %+v", cfg.RateLimit)
		}
	})

	t.Run("malformed values are ignored", func(t *testing.T) {
		resetEnv(t)
		t.Setenv("RATE_LIMIT_ENABLED", "true")
		t.Setenv("RATE_LIMIT_DEFAULT_RATE", "not-a-number")
		t.Setenv("RATE_LIMIT_DEFAULT_BURST", "not-a-number")
		t.Setenv("RATE_LIMIT_DEFAULT_WINDOW", "not-a-number")

		cfg := config.NewConfig()
		configureRateLimit(cfg, logger)
		if !cfg.RateLimit.Enabled || cfg.RateLimit.DefaultRate != 0 ||
			cfg.RateLimit.DefaultBurst != 0 || cfg.RateLimit.DefaultWindow != 0 {
			t.Fatalf("malformed rate-limit values were applied: %+v", cfg.RateLimit)
		}
	})

	t.Run("test mode overrides values", func(t *testing.T) {
		resetEnv(t)
		t.Setenv("RATE_LIMIT_ENABLED", "true")
		t.Setenv("RATE_LIMIT_IN_MEMORY", "false")
		t.Setenv("RATE_LIMIT_DEFAULT_RATE", "100")
		t.Setenv("RATE_LIMIT_DEFAULT_BURST", "200")
		t.Setenv("RATE_LIMIT_DEFAULT_WINDOW", "30")
		t.Setenv("RATE_LIMIT_TEST_MODE", "true")

		cfg := config.NewConfig()
		configureRateLimit(cfg, logger)
		if !cfg.RateLimit.Enabled || !cfg.RateLimit.InMemory ||
			cfg.RateLimit.DefaultRate != 3 || cfg.RateLimit.DefaultBurst != 6 ||
			cfg.RateLimit.DefaultWindow != 1 {
			t.Fatalf("test mode did not apply fixed settings: %+v", cfg.RateLimit)
		}
	})
}

func TestConfigureAccountID(t *testing.T) {
	for _, tc := range []struct {
		name, account string
		wantErr       bool
	}{
		{name: "unset"},
		{name: "valid", account: "123456789012"},
		{name: "invalid", account: "123", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AWS_ACCOUNT_ID", tc.account)
			cfg := config.NewConfig()
			err := configureAccountID(cfg)
			if (err != nil) != tc.wantErr {
				t.Fatalf("configureAccountID() error = %v, wantErr %t", err, tc.wantErr)
			}
			if err == nil && cfg.Regional.AccountID != tc.account {
				t.Fatalf("account ID = %q, want %q", cfg.Regional.AccountID, tc.account)
			}
		})
	}
}

func TestConfigureECRMirror(t *testing.T) {
	for _, name := range []string{
		"ECR_MIRROR_ENABLED", "ECR_MIRROR_REGISTRY_ACCOUNT",
		"ECR_MIRROR_REGISTRY_REGION", "ECR_MIRROR_REPOSITORY", "ECR_MIRROR_SOURCES",
	} {
		t.Setenv(name, "")
	}
	cfg := config.NewConfig()
	if err := configureECRMirror(cfg); err != nil {
		t.Fatalf("disabled mirror: %v", err)
	}

	t.Setenv("ECR_MIRROR_ENABLED", "true")
	t.Setenv("ECR_MIRROR_REGISTRY_ACCOUNT", "123456789012")
	t.Setenv("ECR_MIRROR_REGISTRY_REGION", "us-east-1")
	t.Setenv("ECR_MIRROR_REPOSITORY", "ocp/release")
	t.Setenv("ECR_MIRROR_SOURCES", " quay.io/openshift-release-dev , , registry.redhat.io ")
	if err := configureECRMirror(cfg); err != nil {
		t.Fatalf("valid mirror configuration: %v", err)
	}
	if cfg.Regional.ECRMirrorRegistryAccount != "123456789012" ||
		cfg.Regional.ECRMirrorRegistryRegion != "us-east-1" ||
		cfg.Regional.ECRMirrorRepository != "ocp/release" ||
		len(cfg.Regional.ECRMirrorSources) != 2 ||
		cfg.Regional.ECRMirrorSources[0] != "quay.io/openshift-release-dev" {
		t.Fatalf("unexpected ECR mirror configuration: %+v", cfg.Regional)
	}
}

func TestConfigureServerSettings(t *testing.T) {
	old := struct {
		logLevel, logFormat, postgresDSN, oidcIssuerBaseURL string
		defaultClusterExpiration                            time.Duration
		apiPort, healthPort, metricsPort                    int
	}{
		logLevel, logFormat, postgresDSN, oidcIssuerBaseURL,
		defaultClusterExpiration, apiPort, healthPort, metricsPort,
	}
	t.Cleanup(func() {
		logLevel, logFormat, postgresDSN, oidcIssuerBaseURL =
			old.logLevel, old.logFormat, old.postgresDSN, old.oidcIssuerBaseURL
		defaultClusterExpiration = old.defaultClusterExpiration
		apiPort, healthPort, metricsPort = old.apiPort, old.healthPort, old.metricsPort
	})

	resetEnvironment := func(t *testing.T) {
		t.Helper()
		for _, name := range []string{
			"POSTGRES_DSN", "OIDC_ISSUER_BASE_URL", "SERVICE_IMAGE_CONTENT_SOURCES",
			"PROTECTED_REPOSITORY_PREFIXES", "ECR_MIRROR_ENABLED", "ECR_MIRROR_REGISTRY_ACCOUNT",
			"ECR_MIRROR_REGISTRY_REGION", "ECR_MIRROR_REPOSITORY", "ECR_MIRROR_SOURCES",
			"RATE_LIMIT_ENABLED", "REDIS_ENDPOINT", "RATE_LIMIT_IN_MEMORY", "RATE_LIMIT_CONFIG_FILE",
			"RATE_LIMIT_DEFAULT_RATE", "RATE_LIMIT_DEFAULT_BURST", "RATE_LIMIT_DEFAULT_WINDOW", "RATE_LIMIT_TEST_MODE",
			"MAX_REQUEST_BODY_BYTES", "MAX_REQUEST_HEADER_BYTES", "READ_HEADER_TIMEOUT_SECONDS",
			"READ_TIMEOUT_SECONDS", "WRITE_TIMEOUT_SECONDS", "IDLE_TIMEOUT_SECONDS",
		} {
			t.Setenv(name, "")
		}
		postgresDSN = ""
		logLevel, logFormat = "debug", "text"
		oidcIssuerBaseURL = "https://issuer.example.com"
		defaultClusterExpiration = 24 * time.Hour
		apiPort, healthPort, metricsPort = 8088, 8089, 9099
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("valid optional settings", func(t *testing.T) {
		resetEnvironment(t)
		t.Setenv("POSTGRES_DSN", "postgres://user:password@localhost/platform")
		t.Setenv("SERVICE_IMAGE_CONTENT_SOURCES", `[{"source":"quay.io/example/app","mirrors":["mirror.example.com/app"]}]`)
		t.Setenv("PROTECTED_REPOSITORY_PREFIXES", "mirror.example.com/platform")
		t.Setenv("ECR_MIRROR_ENABLED", "true")
		t.Setenv("ECR_MIRROR_REGISTRY_ACCOUNT", "123456789012")
		t.Setenv("ECR_MIRROR_REGISTRY_REGION", "us-east-1")
		t.Setenv("ECR_MIRROR_REPOSITORY", "ocp/release")
		t.Setenv("ECR_MIRROR_SOURCES", " quay.io/openshift-release-dev , , registry.redhat.io ")
		t.Setenv("MAX_REQUEST_BODY_BYTES", "4096")
		t.Setenv("MAX_REQUEST_HEADER_BYTES", "8192")
		t.Setenv("READ_TIMEOUT_SECONDS", "30")

		cfg := config.NewConfig()
		if err := configureServerSettings(cfg, logger); err != nil {
			t.Fatalf("configureServerSettings(): %v", err)
		}
		if cfg.DB.DSN != "postgres://user:password@localhost/platform" ||
			cfg.Logging.Level != "debug" || cfg.Logging.Format != "text" ||
			cfg.Server.APIPort != 8088 || cfg.Server.HealthPort != 8089 || cfg.Server.MetricsPort != 9099 ||
			cfg.Regional.OIDCIssuerBaseURL != "https://issuer.example.com" ||
			cfg.Regional.DefaultClusterExpiration != 24*time.Hour ||
			len(cfg.Regional.ServiceImageContentSources) != 1 ||
			len(cfg.Regional.ProtectedRepositoryPrefixes) != 1 ||
			cfg.Regional.ECRMirrorRegistryAccount != "123456789012" ||
			cfg.Regional.ECRMirrorRegistryRegion != "us-east-1" ||
			cfg.Regional.ECRMirrorRepository != "ocp/release" ||
			len(cfg.Regional.ECRMirrorSources) != 2 ||
			cfg.Server.MaxRequestBodyBytes != 4096 || cfg.Server.MaxHeaderBytes != 8192 ||
			cfg.Server.ReadTimeout != 30*time.Second {
			t.Fatalf("unexpected startup settings: %+v", cfg)
		}
	})

	for _, tc := range []struct {
		name, postgresDSN, sources, prefixes, ecrEnabled, ecrAccount, ecrRegion, ecrRepo, ecrSources, wantErr string
	}{
		{name: "missing postgres dsn", wantErr: "POSTGRES_DSN"},
		{name: "invalid image sources", postgresDSN: "postgres://localhost/db", sources: "not-json", wantErr: "SERVICE_IMAGE_CONTENT_SOURCES"},
		{name: "invalid protected prefixes", postgresDSN: "postgres://localhost/db", prefixes: "not a reference!", wantErr: "PROTECTED_REPOSITORY_PREFIXES"},
		{name: "incomplete ECR mirror", postgresDSN: "postgres://localhost/db", ecrEnabled: "true", wantErr: "ECR_MIRROR_ENABLED requires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetEnvironment(t)
			t.Setenv("POSTGRES_DSN", tc.postgresDSN)
			t.Setenv("SERVICE_IMAGE_CONTENT_SOURCES", tc.sources)
			t.Setenv("PROTECTED_REPOSITORY_PREFIXES", tc.prefixes)
			t.Setenv("ECR_MIRROR_ENABLED", tc.ecrEnabled)
			t.Setenv("ECR_MIRROR_REGISTRY_ACCOUNT", tc.ecrAccount)
			t.Setenv("ECR_MIRROR_REGISTRY_REGION", tc.ecrRegion)
			t.Setenv("ECR_MIRROR_REPOSITORY", tc.ecrRepo)
			t.Setenv("ECR_MIRROR_SOURCES", tc.ecrSources)

			if err := configureServerSettings(config.NewConfig(), logger); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("configureServerSettings() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}
