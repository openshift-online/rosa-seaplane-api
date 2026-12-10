package preflight

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
)

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("INSTALLER_ROLE_CONFIG_FILE", "")
	if _, err := ConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "INSTALLER_ROLE_CONFIG_FILE") {
		t.Fatalf("ConfigFromEnv() without path error = %v, want required-path error", err)
	}

	t.Setenv("INSTALLER_ROLE_CONFIG_FILE", filepath.Join(t.TempDir(), "missing.yaml"))
	if _, err := ConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "load installer-role preflight configuration") {
		t.Fatalf("ConfigFromEnv() with missing file error = %v, want load error", err)
	}

	invalidPath := filepath.Join(t.TempDir(), "invalid.yaml")
	if err := os.WriteFile(invalidPath, []byte("formatVersion: 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INSTALLER_ROLE_CONFIG_FILE", invalidPath)
	if _, err := ConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "formatVersion") {
		t.Fatalf("ConfigFromEnv() with invalid file error = %v, want validation error", err)
	}

	validPath := filepath.Join("..", "..", "..", "seaplane-api", "pkg", "config", "testdata", "installer-role.yaml")
	t.Setenv("INSTALLER_ROLE_CONFIG_FILE", validPath)
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatalf("ConfigFromEnv() with valid file: %v", err)
	}
	if cfg.InstallerRole == nil || cfg.Timeout != DefaultTimeout || cfg.RetryInterval != DefaultRetryInterval {
		t.Fatalf("ConfigFromEnv() = %+v, want role config and default intervals", cfg)
	}
	if fingerprint := cfg.Fingerprint(); len(fingerprint) != 64 {
		t.Fatalf("Fingerprint() = %q, want SHA-256 hex", fingerprint)
	}
}

func TestConfigValidateAndFingerprint(t *testing.T) {
	validRole := testInstallerRoleConfig()
	valid := Config{
		InstallerRole: &validRole,
		Timeout:       time.Second,
		RetryInterval: time.Minute,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() rejected valid configuration: %v", err)
	}
	if got := valid.Fingerprint(); got == "" {
		t.Fatal("Fingerprint() returned empty for configured installer role")
	}

	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "missing installer role", cfg: Config{Timeout: time.Second, RetryInterval: time.Second}},
		{name: "invalid installer role", cfg: Config{InstallerRole: func() *seaplanecommon.InstallerRoleConfig {
			role := validRole
			role.EnvironmentID = ""
			return &role
		}(), Timeout: time.Second, RetryInterval: time.Second}},
		{name: "missing timeout", cfg: Config{InstallerRole: &validRole, RetryInterval: time.Second}},
		{name: "missing retry interval", cfg: Config{InstallerRole: &validRole, Timeout: time.Second}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatal("Validate() accepted invalid configuration")
			}
		})
	}

	if got := (Config{}).Fingerprint(); got != "" {
		t.Fatalf("Fingerprint() without installer role = %q, want empty", got)
	}
}
