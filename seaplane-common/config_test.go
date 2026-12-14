package seaplanecommon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validInstallerRoleConfig = `formatVersion: 1
environmentId: ephemeral-example-123
jumpRoleArn: arn:aws:iam::123456789012:role/platform/ephemeral-example-123-jump
installerManagedPolicyArn: arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy
trustTemplateVersion: "1"
accountAccess:
  tableArn: arn:aws:dynamodb:us-west-2:210987654321:table/example-account-access
  tableRegion: us-west-2
`

func TestLoadInstallerRoleConfigStrict(t *testing.T) {
	for _, tc := range []struct {
		name, content, wantError string
	}{
		{"valid", validInstallerRoleConfig, ""},
		{"unknown top-level field", validInstallerRoleConfig + "externalId: bad\n", "field externalId"},
		{"unknown nested field", validInstallerRoleConfig + "  tableName: bad\n", "field tableName"},
		{"multiple YAML documents", validInstallerRoleConfig + "---\n{}\n", "exactly one"},
		{"anchor", strings.Replace(validInstallerRoleConfig, "environmentId: ephemeral", "environmentId: &env ephemeral", 1), "anchors"},
		{"numeric format version", strings.Replace(validInstallerRoleConfig, "formatVersion: 1", `formatVersion: "1"`, 1), "YAML type"},
		{"unsupported policy", strings.Replace(validInstallerRoleConfig, "service-role/ROSAInstallerPolicy", "AdministratorAccess", 1), "installerManagedPolicyArn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "installer-role.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadInstallerRoleConfig(path)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || cfg != nil {
					t.Fatalf("want %q and nil config; got cfg=%+v err=%v", tc.wantError, cfg, err)
				}
				return
			}
			if err != nil || cfg == nil {
				t.Fatalf("valid config rejected: %+v %v", cfg, err)
			}
		})
	}
}

func TestConfigurationRevisionIsStableAndIncludesPolicy(t *testing.T) {
	cfg, err := LoadInstallerRoleConfig(writeConfig(t, validInstallerRoleConfig))
	if err != nil {
		t.Fatal(err)
	}
	revision := ConfigurationRevision(*cfg)
	if len(revision) != 64 || revision != ConfigurationRevision(*cfg) {
		t.Fatalf("unstable or invalid revision %q", revision)
	}
	changed := *cfg
	changed.InstallerManagedPolicyARN = "other"
	if ConfigurationRevision(changed) == revision {
		t.Fatal("managed policy ARN was omitted from the association revision")
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "installer-role.yaml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
