package seaplanecommon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
)

var ErrAssumeRole = errors.New("customer role assumption failed")

// AssumeRoleLogger receives structured progress and failure logs for each
// installer-role STS hop. It is optional so callers can keep logging at their
// service boundary.
type AssumeRoleLogger interface {
	Info(msg string, keysAndValues ...any)
	Error(err error, msg string, keysAndValues ...any)
}

// Assumer implements the shared workload -> jump role -> customer installer
// role chain. The customer account is the only source of ExternalId.
type Assumer struct {
	workload aws.Config
	config   Config
	newSTS   STSFactory
	logger   AssumeRoleLogger
}

func NewAssumer(workload aws.Config, cfg Config, newSTS STSFactory) (*Assumer, error) {
	return NewAssumerWithLogger(workload, cfg, newSTS, nil)
}

// NewAssumerWithLogger is NewAssumer with optional per-hop STS logging.
func NewAssumerWithLogger(workload aws.Config, cfg Config, newSTS STSFactory, logger AssumeRoleLogger) (*Assumer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if workload.Region == "" {
		return nil, fmt.Errorf("service region is required for installer-role assumption")
	}
	if newSTS == nil {
		newSTS = func(c aws.Config) STSAPI { return sts.NewFromConfig(c) }
	}
	return &Assumer{workload: workload.Copy(), config: cfg, newSTS: newSTS, logger: logger}, nil
}

func (a *Assumer) Assume(ctx context.Context, association Association, accountID string) (aws.Config, error) {
	if err := association.Validate(a.config.EnvironmentID, accountID); err != nil {
		a.logError(err, "installer-role association validation failed", "validation", "", accountID)
		return aws.Config{}, err
	}
	jump := a.workload.Copy()
	a.logInfo("assuming installer jump role", "workload-to-jump", a.config.JumpRoleARN, accountID)
	jump.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(
		a.newSTS(a.workload.Copy()),
		a.config.JumpRoleARN,
		assumeRoleOptions(nil),
	))
	if _, err := jump.Credentials.Retrieve(ctx); err != nil {
		a.logError(err, "installer jump role assumption failed", "workload-to-jump", a.config.JumpRoleARN, accountID)
		return aws.Config{}, fmt.Errorf("%w: jump hop: %w", ErrAssumeRole, err)
	}
	a.logInfo("installer jump role assumption succeeded", "workload-to-jump", a.config.JumpRoleARN, accountID)

	customer := a.workload.Copy()
	a.logInfo("assuming customer installer role", "jump-to-installer", association.InstallerRoleARN, accountID)
	customer.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(
		a.newSTS(jump),
		association.InstallerRoleARN,
		assumeRoleOptions(aws.String(accountID)),
	))
	if _, err := customer.Credentials.Retrieve(ctx); err != nil {
		a.logError(err, "customer installer role assumption failed", "jump-to-installer", association.InstallerRoleARN, accountID)
		return aws.Config{}, fmt.Errorf("%w: installer hop: %w", ErrAssumeRole, err)
	}
	a.logInfo("customer installer role assumption succeeded", "jump-to-installer", association.InstallerRoleARN, accountID)
	return customer, nil
}

func (a *Assumer) logInfo(message, hop, roleARN, accountID string) {
	if a.logger == nil {
		return
	}
	a.logger.Info(message,
		"hop", hop,
		"role_arn", roleARN,
		"account_id", accountID,
		"environment_id", a.config.EnvironmentID,
	)
}

func (a *Assumer) logError(err error, message, hop, roleARN, accountID string) {
	if a.logger == nil {
		return
	}
	a.logger.Error(err, message,
		"hop", hop,
		"role_arn", roleARN,
		"account_id", accountID,
		"environment_id", a.config.EnvironmentID,
	)
}

func (a *Assumer) AssumeInstallerRole(ctx context.Context, association Association, accountID string) error {
	_, err := a.Assume(ctx, association, accountID)
	return err
}

func assumeRoleOptions(externalID *string) func(*stscreds.AssumeRoleOptions) {
	return func(options *stscreds.AssumeRoleOptions) {
		options.RoleSessionName = "seaplane-" + uuid.NewString()
		options.Duration = time.Hour
		options.ExternalID = externalID
	}
}
