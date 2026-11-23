package config

import (
	"time"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

type Config struct {
	Server    ServerConfig
	DB        DBConfig
	Regional  RegionalConfig
	Logging   LoggingConfig
	RateLimit RateLimitConfig
	// InstallerRole is nil unless the isolated installer-role PoC is enabled.
	InstallerRole *InstallerRoleConfig
}

// InstallerRoleConfig is approved service configuration, never request input.
type InstallerRoleConfig struct {
	FormatVersion             int                 `yaml:"formatVersion"`
	EnvironmentID             string              `yaml:"environmentId"`
	JumpRoleARN               string              `yaml:"jumpRoleArn"`
	InstallerManagedPolicyARN string              `yaml:"installerManagedPolicyArn"`
	TrustTemplateVersion      string              `yaml:"trustTemplateVersion"`
	AccountAccess             AccountAccessConfig `yaml:"accountAccess"`
}

type AccountAccessConfig struct {
	TableARN    string `yaml:"tableArn"`
	TableRegion string `yaml:"tableRegion"`
}

type RateLimitConfig struct {
	Enabled       bool
	RedisAddr     string
	InMemory      bool
	ConfigFile    string
	DefaultRate   int
	DefaultBurst  int
	DefaultWindow int
}

type DBConfig struct {
	DSN string
}

type RegionalConfig struct {
	OIDCIssuerBaseURL        string
	DefaultClusterExpiration time.Duration
	// AWSRegion is the fixed service region used for authorization and logs.
	AWSRegion string
	// AccountID is the platform's own AWS account, the only caller of the account allowlist.
	AccountID string
	// ServiceImageContentSources are platform-owned image content sources that
	// customer-configured mirrors must not collide with.
	ServiceImageContentSources []hypershiftv1beta1.ImageContentSource
	// ECRMirrorSources are the source registries redirected to the platform ECR
	// mirror. They are reserved in admission so customer mirrors cannot exceed
	// the render-time entry limit.
	ECRMirrorSources []string
	// ECRMirrorRegistryAccount, ECRMirrorRegistryRegion and ECRMirrorRepository
	// identify the platform ECR mirror target used to build admission entries.
	ECRMirrorRegistryAccount string
	ECRMirrorRegistryRegion  string
	ECRMirrorRepository      string
	// ProtectedRepositoryPrefixes overrides the built-in protected registry
	// namespaces (PROTECTED_REPOSITORY_PREFIXES, comma-separated). Nil keeps
	// imagecontent.DefaultProtectedRepositoryPrefixes.
	ProtectedRepositoryPrefixes []string
}

type ServerConfig struct {
	APIBindAddress      string
	APIPort             int
	GRPCBindAddress     string
	GRPCPort            int
	HealthBindAddress   string
	HealthPort          int
	MetricsBindAddress  string
	MetricsPort         int
	ShutdownTimeout     time.Duration
	MaxRequestBodyBytes int64 // maximum request body size in bytes; 0 uses the middleware default (10 MiB)

	// API server timeout overrides — 0 means use the server package default.
	ReadHeaderTimeout time.Duration // default 10s; prevents Slowloris attacks
	ReadTimeout       time.Duration // default 30s; bounds total request read time
	WriteTimeout      time.Duration // default 30s; bounds total response write time
	IdleTimeout       time.Duration // default 60s; closes idle keep-alive connections

	MaxHeaderBytes int // maximum request header size in bytes; 0 uses the server package default (16 KiB)
}

type LoggingConfig struct {
	Level  string
	Format string
}

func NewConfig() *Config {
	return &Config{
		Server: ServerConfig{
			APIBindAddress:     "0.0.0.0",
			APIPort:            8000,
			GRPCBindAddress:    "0.0.0.0",
			GRPCPort:           8090,
			HealthBindAddress:  "0.0.0.0",
			HealthPort:         8080,
			MetricsBindAddress: "0.0.0.0",
			MetricsPort:        9090,
			ShutdownTimeout:    30 * time.Second,
		},
		Logging: LoggingConfig{
			Level:  "info",
			Format: "json",
		},
	}
}
