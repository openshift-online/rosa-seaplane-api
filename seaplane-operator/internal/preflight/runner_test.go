package preflight

import (
	"errors"
	"fmt"
	"testing"

	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-common/mocks"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const testAccountID = "123456789012"

func testInstallerRoleConfig() seaplanecommon.InstallerRoleConfig {
	return seaplanecommon.InstallerRoleConfig{
		FormatVersion: 1, EnvironmentID: "ephemeral-test",
		JumpRoleARN:               "arn:aws:iam::123456789012:role/installer-jump",
		InstallerManagedPolicyARN: seaplanecommon.InstallerManagedPolicyARN,
		TrustTemplateVersion:      seaplanecommon.TrustTemplateVersion,
		AccountAccess: seaplanecommon.AccountAccessConfig{
			TableARN:    "arn:aws:dynamodb:us-east-1:123456789012:table/test-account-access",
			TableRegion: "us-east-1",
		},
	}
}

func testAssociation(t *testing.T, cfg seaplanecommon.InstallerRoleConfig) seaplanecommon.Association {
	t.Helper()
	_, roleARN, err := seaplanecommon.DeriveRole(testAccountID, "Example", "/custom/")
	if err != nil {
		t.Fatal(err)
	}
	return seaplanecommon.Association{
		AssignmentID: "550e8400-e29b-41d4-a716-446655440000", ResourceVersion: "550e8400-e29b-41d4-a716-446655440001",
		AccountID: testAccountID, EnvironmentID: cfg.EnvironmentID, Prefix: "Example", Path: "/custom/",
		InstallerRoleARN: roleARN, ConfigurationRevision: seaplanecommon.ConfigurationRevision(cfg),
	}
}

func TestRunnerChecksAssociationThenAssumption(t *testing.T) {
	ctrl := gomock.NewController(t)
	cfg := testInstallerRoleConfig()
	association := testAssociation(t, cfg)
	store := mocks.NewMockAssociationReader(ctrl)
	store.EXPECT().Get(gomock.Any(), testAccountID).Return(association, nil)
	assumer := mocks.NewMockRoleAssumer(ctrl)
	assumer.EXPECT().AssumeInstallerRole(gomock.Any(), association, testAccountID).Return(nil)

	runner, err := NewRunner(cfg, assumer)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := ResolveAssociationSnapshot(t.Context(), store, testAccountID)
	checks := runner.Run(t.Context(), testAccountID, snapshot)
	if len(checks) != 2 || checks[0].Name != CheckInstallerRoleAssociation ||
		checks[0].Status != metav1.ConditionTrue ||
		checks[1].Name != CheckAssumeInstallerRole || checks[1].Status != metav1.ConditionTrue {
		t.Fatalf("unexpected validation results: %+v", checks)
	}
}

func TestRunnerDoesNotAssumeWhenAssociationIsMissingOrStale(t *testing.T) {
	cfg := testInstallerRoleConfig()
	for _, tc := range []struct {
		name       string
		record     seaplanecommon.Association
		readErr    error
		wantReason string
	}{
		{name: "missing", readErr: seaplanecommon.ErrSetupRequired, wantReason: "AssociationNotFound"},
		{
			name: "stale configuration",
			record: func() seaplanecommon.Association {
				record := testAssociation(t, cfg)
				record.ConfigurationRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				return record
			}(),
			wantReason: "AssociationInvalid",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			store := mocks.NewMockAssociationReader(ctrl)
			store.EXPECT().Get(gomock.Any(), testAccountID).Return(tc.record, tc.readErr)
			assumer := mocks.NewMockRoleAssumer(ctrl)

			runner, err := NewRunner(cfg, assumer)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := ResolveAssociationSnapshot(t.Context(), store, testAccountID)
			checks := runner.Run(t.Context(), testAccountID, snapshot)
			if checks[0].Reason != tc.wantReason || checks[0].Status != metav1.ConditionFalse ||
				checks[1].Status != metav1.ConditionUnknown || checks[1].Reason != "AssociationUnavailable" {
				t.Fatalf("unexpected validation results: %+v", checks)
			}
		})
	}
}

func TestRunnerRetriesWhenAssociationReadFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	store := mocks.NewMockAssociationReader(ctrl)
	store.EXPECT().Get(gomock.Any(), testAccountID).Return(seaplanecommon.Association{}, errors.New("temporary storage outage"))
	assumer := mocks.NewMockRoleAssumer(ctrl)
	runner, err := NewRunner(testInstallerRoleConfig(), assumer)
	if err != nil {
		t.Fatal(err)
	}

	snapshot := ResolveAssociationSnapshot(t.Context(), store, testAccountID)
	checks := runner.Run(t.Context(), testAccountID, snapshot)
	if len(checks) != 2 ||
		checks[0].Status != metav1.ConditionUnknown || checks[0].Reason != "AssociationReadFailed" ||
		checks[1].Status != metav1.ConditionUnknown || checks[1].Reason != "AssociationUnavailable" {
		t.Fatalf("unexpected retry results: %+v", checks)
	}
}

func TestResolveAssociationSnapshotWithoutStore(t *testing.T) {
	snapshot := ResolveAssociationSnapshot(t.Context(), nil, testAccountID)
	if snapshot.ReadStatus != metav1.ConditionUnknown ||
		snapshot.ReadReason != "AssociationReadFailed" ||
		snapshot.ReadMessage == "" {
		t.Fatalf("nil store snapshot = %+v", snapshot)
	}
}

func TestNewRunnerRejectsInvalidConfigurationOrMissingAssumer(t *testing.T) {
	cfg := testInstallerRoleConfig()
	cfg.EnvironmentID = ""
	if _, err := NewRunner(cfg, nil); err == nil {
		t.Fatal("NewRunner() accepted invalid installer-role configuration")
	}

	if _, err := NewRunner(testInstallerRoleConfig(), nil); err == nil {
		t.Fatal("NewRunner() accepted a nil role assumer")
	}
}

type stsAPIError struct{ code string }

func (e stsAPIError) Error() string     { return e.code }
func (e stsAPIError) ErrorCode() string { return e.code }

func TestRunnerClassifiesRoleAssumptionErrors(t *testing.T) {
	cfg := testInstallerRoleConfig()
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus metav1.ConditionStatus
		wantReason string
	}{
		{"access denied", fmt.Errorf("%w: %w", seaplanecommon.ErrAssumeRole, stsAPIError{code: "AccessDenied"}), metav1.ConditionFalse, "AssumeRoleDenied"},
		{"transient", fmt.Errorf("%w: %w", seaplanecommon.ErrAssumeRole, errors.New("timeout")), metav1.ConditionUnknown, "AssumeRoleFailed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			association := testAssociation(t, cfg)
			store := mocks.NewMockAssociationReader(ctrl)
			store.EXPECT().Get(gomock.Any(), testAccountID).Return(association, nil)
			assumer := mocks.NewMockRoleAssumer(ctrl)
			assumer.EXPECT().AssumeInstallerRole(gomock.Any(), association, testAccountID).Return(tc.err)

			runner, err := NewRunner(cfg, assumer)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := ResolveAssociationSnapshot(t.Context(), store, testAccountID)
			checks := runner.Run(t.Context(), testAccountID, snapshot)
			if checks[0].Status != metav1.ConditionTrue ||
				checks[1].Status != tc.wantStatus || checks[1].Reason != tc.wantReason {
				t.Fatalf("unexpected validation results: %+v", checks)
			}
		})
	}
}
