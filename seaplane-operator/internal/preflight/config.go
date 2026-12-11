package preflight

import (
	"fmt"
	"os"
	"strings"
	"time"

	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
)

const (
	DefaultTimeout       = 90 * time.Second
	DefaultRetryInterval = 2 * time.Minute
)

// Config loads the same InstallerRoleConfig mounted for the platform API.
// The operator consumes it for the shared association store and STS role chain.
type Config struct {
	InstallerRole *seaplanecommon.InstallerRoleConfig
	Timeout       time.Duration
	RetryInterval time.Duration
}

func ConfigFromEnv() (Config, error) {
	path := os.Getenv("INSTALLER_ROLE_CONFIG_FILE")
	if strings.TrimSpace(path) == "" {
		// TODO(ROSAENG-65209): Restore this requirement after every operator
		// deployment mounts the installer-role configuration file.
		return Config{}, nil
	}
	role, err := seaplanecommon.LoadInstallerRoleConfig(path)
	if err != nil {
		return Config{}, fmt.Errorf("load installer-role preflight configuration: %w", err)
	}
	result := Config{
		InstallerRole: role,
		Timeout:       DefaultTimeout,
		RetryInterval: DefaultRetryInterval,
	}
	if err := result.Validate(); err != nil {
		return Config{}, err
	}
	return result, nil
}

func (c Config) Validate() error {
	if c.InstallerRole == nil {
		return fmt.Errorf("installer-role preflight configuration is required")
	}
	if err := c.InstallerRole.Validate(); err != nil {
		return fmt.Errorf("invalid installer-role preflight configuration: %w", err)
	}
	if c.Timeout <= 0 || c.RetryInterval <= 0 {
		return fmt.Errorf("preflight timeout and retry interval must be positive")
	}
	return nil
}

func (c Config) Fingerprint() string {
	if c.InstallerRole == nil {
		return ""
	}
	return seaplanecommon.ConfigurationRevision(*c.InstallerRole)
}
