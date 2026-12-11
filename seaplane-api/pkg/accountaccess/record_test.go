package accountaccess

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestAWSAccountAccessRecordHelpersAndProjection(t *testing.T) {
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	account := "123456789012"
	prefix, path := "Example", "/custom/"
	name, roleARN, err := DeriveRole(account, prefix, path)
	if err != nil {
		t.Fatalf("DeriveRole(): %v", err)
	}
	if name != prefix+InstallerRoleSuffix {
		t.Fatalf("role name = %q, want %q", name, prefix+InstallerRoleSuffix)
	}
	if _, _, err := DeriveRole(account, "bad prefix", path); err == nil {
		t.Fatal("DeriveRole() accepted an invalid prefix")
	}

	record := AWSAccountAccess{
		AssignmentID:          "550e8400-e29b-41d4-a716-446655440000",
		ResourceVersion:       "550e8400-e29b-41d4-a716-446655440001",
		AccountID:             account,
		EnvironmentID:         cfg.EnvironmentID,
		Prefix:                prefix,
		Path:                  path,
		InstallerRoleARN:      roleARN,
		ConfigurationRevision: ConfigurationRevision(*cfg),
		CreatedAt:             metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
	}
	if err := record.Validate(cfg.EnvironmentID, account); err != nil {
		t.Fatalf("Validate(): %v", err)
	}
	if err := record.Validate("another-environment", account); err == nil {
		t.Fatal("Validate() accepted a different environment")
	}
	if RoleName(record) != prefix+InstallerRoleSuffix {
		t.Fatalf("RoleName() = %q", RoleName(record))
	}
	if !ValidVersion(record.AssignmentID) || ValidVersion("not-a-uuid") {
		t.Fatal("ValidVersion() did not validate UUIDs")
	}
	if !ValidConfigurationRevision(record.ConfigurationRevision) ||
		ValidConfigurationRevision(strings.Repeat("z", 64)) {
		t.Fatal("ValidConfigurationRevision() did not validate lowercase hex revisions")
	}
	if got := RequiredTags(); got["red-hat-managed"] != "true" || got["seaplane-access"] != "true" {
		t.Fatalf("RequiredTags() = %v", got)
	}
	if revision := ConfigurationRevision(*cfg); len(revision) != 64 {
		t.Fatalf("ConfigurationRevision() = %q, want a SHA-256 hex revision", revision)
	}

	var trust struct {
		Version   string `json:"Version"`
		Statement []struct {
			Effect    string            `json:"Effect"`
			Principal map[string]string `json:"Principal"`
			Action    string            `json:"Action"`
			Condition map[string]any    `json:"Condition"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal(TrustPolicy(cfg.JumpRoleARN, account), &trust); err != nil {
		t.Fatal(err)
	}
	if trust.Version != "2012-10-17" || len(trust.Statement) != 1 ||
		trust.Statement[0].Principal["AWS"] != cfg.JumpRoleARN ||
		trust.Statement[0].Action != "sts:AssumeRole" {
		t.Fatalf("unexpected TrustPolicy(): %+v", trust)
	}

}

func TestAWSAccountAccessResourceProjection(t *testing.T) {
	account := "123456789012"
	record := AWSAccountAccess{
		AssignmentID:          "550e8400-e29b-41d4-a716-446655440000",
		ResourceVersion:       "550e8400-e29b-41d4-a716-446655440001",
		AccountID:             account,
		EnvironmentID:         "ephemeral-test",
		Prefix:                "Example",
		Path:                  "/custom/",
		InstallerRoleARN:      "arn:aws:iam::123456789012:role/custom/Example-HCP-ROSA-Installer-Role",
		ConfigurationRevision: strings.Repeat("a", 64),
		CreatedAt:             metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
	}
	resource := record.Resource()
	if resource.Name != "installer" || resource.Namespace != "account-"+account ||
		resource.UID != types.UID(record.AssignmentID) ||
		resource.ResourceVersion != record.ResourceVersion ||
		resource.CreationTimestamp != record.CreatedAt ||
		resource.Spec.Prefix != record.Prefix || resource.Spec.Path != record.Path ||
		resource.Spec.ConfigurationRevision != record.ConfigurationRevision ||
		resource.Status.AccountID != account || resource.Status.EnvironmentID != record.EnvironmentID ||
		resource.Status.InstallerRoleARN != record.InstallerRoleARN {
		t.Fatalf("Resource() = %+v", resource)
	}
}
