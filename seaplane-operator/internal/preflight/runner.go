package preflight

import (
	"context"
	"errors"
	"strings"
	"time"

	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type AssociationStore interface {
	Get(context.Context, string) (seaplanecommon.Association, error)
}

type InstallerRoleAssumer interface {
	AssumeInstallerRole(context.Context, seaplanecommon.Association, string) error
}

type Runner struct {
	config  seaplanecommon.InstallerRoleConfig
	assumer InstallerRoleAssumer
}

func NewRunner(cfg seaplanecommon.InstallerRoleConfig, assumer InstallerRoleAssumer) (*Runner, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if assumer == nil {
		return nil, errors.New("installer-role assumer is required")
	}
	return &Runner{config: cfg, assumer: assumer}, nil
}

// ResolveAssociationSnapshot loads and sanitizes the account-access input for
// the owning controller to persist on PreflightResource.spec.
func ResolveAssociationSnapshot(ctx context.Context, store AssociationStore, accountID string) AssociationSnapshot {
	if store == nil {
		return AssociationSnapshot{
			ReadStatus:  metav1.ConditionUnknown,
			ReadReason:  "AssociationReadFailed",
			ReadMessage: "The installer-role association could not be read; preflight will retry",
		}
	}
	association, err := store.Get(ctx, accountID)
	if err != nil {
		status, reason, message := associationFailure(err)
		return AssociationSnapshot{
			ReadStatus: status, ReadReason: reason, ReadMessage: message,
		}
	}
	return AssociationSnapshot{
		ReadStatus:  metav1.ConditionTrue,
		Association: association,
	}
}

// Run reports association and STS validation results from the owner-resolved
// snapshot. It performs no account-access reads of its own.
func (r *Runner) Run(ctx context.Context, accountID string, snapshot AssociationSnapshot) []CheckStatus {
	checkedAt := metav1.NewTime(time.Now().UTC())
	if snapshot.ReadStatus != metav1.ConditionTrue {
		status := snapshot.ReadStatus
		if status == "" {
			status = metav1.ConditionUnknown
		}
		reason := snapshot.ReadReason
		if reason == "" {
			reason = "AssociationReadFailed"
		}
		message := snapshot.ReadMessage
		if message == "" {
			message = "The installer-role association could not be read; preflight will retry"
		}
		return []CheckStatus{
			{Name: CheckInstallerRoleAssociation, Status: status, Reason: reason, Message: message, LastCheckTime: checkedAt},
			{Name: CheckAssumeInstallerRole, Status: metav1.ConditionUnknown, Reason: "AssociationUnavailable", Message: "Role assumption was not attempted because the installer-role association is unavailable", LastCheckTime: checkedAt},
		}
	}
	association := snapshot.Association
	if err := association.Validate(r.config.EnvironmentID, accountID); err != nil ||
		association.ConfigurationRevision != seaplanecommon.ConfigurationRevision(r.config) {
		return []CheckStatus{
			{Name: CheckInstallerRoleAssociation, Status: metav1.ConditionFalse, Reason: "AssociationInvalid", Message: "The installer-role association does not match this account, environment, or approved configuration", LastCheckTime: checkedAt},
			{Name: CheckAssumeInstallerRole, Status: metav1.ConditionUnknown, Reason: "AssociationUnavailable", Message: "Role assumption was not attempted because the installer-role association is invalid", LastCheckTime: checkedAt},
		}
	}

	associationStatus := CheckStatus{
		Name: CheckInstallerRoleAssociation, Status: metav1.ConditionTrue,
		Reason: "AssociationValid", Message: "A current installer-role association is registered for this account",
		LastCheckTime: checkedAt,
	}
	err := r.assumer.AssumeInstallerRole(ctx, association, accountID)
	if err == nil {
		return []CheckStatus{
			associationStatus,
			{Name: CheckAssumeInstallerRole, Status: metav1.ConditionTrue, Reason: "RoleAssumable", Message: "The installer role can be assumed using the configured jump role and account ExternalId", LastCheckTime: checkedAt},
		}
	}
	status, reason, message := assumptionFailure(err)
	return []CheckStatus{
		associationStatus,
		{Name: CheckAssumeInstallerRole, Status: status, Reason: reason, Message: message, LastCheckTime: checkedAt},
	}
}

func associationFailure(err error) (metav1.ConditionStatus, string, string) {
	switch {
	case errors.Is(err, seaplanecommon.ErrSetupRequired), errors.Is(err, seaplanecommon.ErrNotFound):
		return metav1.ConditionFalse, "AssociationNotFound", "No installer-role association is registered for this account"
	case errors.Is(err, seaplanecommon.ErrInvalidInput), errors.Is(err, seaplanecommon.ErrCorruptRecord), errors.Is(err, seaplanecommon.ErrConflict):
		return metav1.ConditionFalse, "AssociationInvalid", "The installer-role association is invalid or uses stale configuration"
	default:
		return metav1.ConditionUnknown, "AssociationReadFailed", "The installer-role association could not be read; preflight will retry"
	}
}

func assumptionFailure(err error) (metav1.ConditionStatus, string, string) {
	if errors.Is(err, seaplanecommon.ErrAssumeRole) && isAccessDenied(err) {
		return metav1.ConditionFalse, "AssumeRoleDenied", "The configured jump role could not assume the associated installer role; verify trust and ExternalId"
	}
	return metav1.ConditionUnknown, "AssumeRoleFailed", "The installer-role assumption could not be completed; preflight will retry"
}

type codedError interface {
	ErrorCode() string
}

func isAccessDenied(err error) bool {
	var apiError codedError
	if !errors.As(err, &apiError) {
		return false
	}
	code := apiError.ErrorCode()
	return strings.Contains(code, "AccessDenied") || code == "UnauthorizedOperation"
}
