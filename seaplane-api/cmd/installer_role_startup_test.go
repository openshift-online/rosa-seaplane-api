package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerRoleStartup(t *testing.T) {
	valid, err := filepath.Abs("../pkg/config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	invalid := startupFile(t, "formatVersion: 2\n")
	for _, tc := range []struct {
		name, file, wantError string
		args                  []string
		wantNil               bool
	}{
		{name: "configuration omitted disables account access", wantNil: true},
		{name: "missing file", file: filepath.Join(t.TempDir(), "missing"), wantError: "load installer-role"},
		{name: "invalid config", file: invalid, wantError: "formatVersion"},
		{name: "valid config", file: valid},
		{name: "file flag overrides env", file: invalid, args: []string{"--installer-role-config-file=" + valid}},
		{name: "empty flag disables despite env", file: valid, args: []string{"--installer-role-config-file="}, wantNil: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("INSTALLER_ROLE_CONFIG_FILE", tc.file)
			cfg, err := loadInstallerRoleConfig(startupCommand(t, tc.args...))
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || cfg != nil {
					t.Fatalf("want error %q and no config, got config=%+v, err=%v", tc.wantError, cfg, err)
				}
				return
			}
			if tc.wantNil {
				if err != nil || cfg != nil {
					t.Fatalf("want disabled config and nil error, got config=%+v, err=%v", cfg, err)
				}
				return
			}
			if err != nil || cfg == nil {
				t.Fatalf("unexpected installer-role config: %+v, %v", cfg, err)
			}
		})
	}
}

func TestInvalidInstallerRoleConfigStopsServeBeforeDatabase(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("INSTALLER_ROLE_CONFIG_FILE", startupFile(t, "formatVersion: 2\n"))
	t.Setenv("POSTGRES_DSN", "")
	if err := runServe(startupCommand(t), nil); err == nil || !strings.Contains(err.Error(), "formatVersion") {
		t.Fatalf("expected configuration failure before database setup, got %v", err)
	}
}

func TestRunServeRequiresDetectedAWSRegion(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(configDir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(configDir, "credentials"))

	if err := runServe(startupCommand(t), nil); err == nil || !strings.Contains(err.Error(), "AWS region could not be detected") {
		t.Fatalf("runServe() error = %v, want missing-region error", err)
	}
}
