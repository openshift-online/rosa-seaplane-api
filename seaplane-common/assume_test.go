package seaplanecommon_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-common/mocks"
	"go.uber.org/mock/gomock"
)

const testAccount = "123456789012"

type assumeLogEntry struct {
	message string
	err     error
	fields  map[string]any
}

type assumeLogCapture struct {
	entries []assumeLogEntry
}

func (l *assumeLogCapture) Info(message string, keysAndValues ...any) {
	l.record(message, nil, keysAndValues...)
}

func (l *assumeLogCapture) Error(err error, message string, keysAndValues ...any) {
	l.record(message, err, keysAndValues...)
}

func (l *assumeLogCapture) record(message string, err error, keysAndValues ...any) {
	fields := make(map[string]any, len(keysAndValues)/2)
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		if key, ok := keysAndValues[i].(string); ok {
			fields[key] = keysAndValues[i+1]
		}
	}
	l.entries = append(l.entries, assumeLogEntry{message: message, err: err, fields: fields})
}

func testConfig() Config {
	return Config{
		FormatVersion: 1, EnvironmentID: "ephemeral-example-123",
		JumpRoleARN:               "arn:aws:iam::123456789012:role/platform/ephemeral-example-123-jump",
		InstallerManagedPolicyARN: InstallerManagedPolicyARN,
		TrustTemplateVersion:      TrustTemplateVersion,
		AccountAccess: AccountAccessConfig{
			TableARN:    "arn:aws:dynamodb:us-west-2:210987654321:table/example-account-access",
			TableRegion: "us-west-2",
		},
	}
}

func testAssociation(t *testing.T, cfg Config) Association {
	t.Helper()
	_, roleARN, err := DeriveRole(testAccount, "Example", "/custom/")
	if err != nil {
		t.Fatal(err)
	}
	return Association{
		AssignmentID: "550e8400-e29b-41d4-a716-446655440000", ResourceVersion: "550e8400-e29b-41d4-a716-446655440001",
		AccountID: testAccount, EnvironmentID: cfg.EnvironmentID, Prefix: "Example", Path: "/custom/",
		InstallerRoleARN: roleARN, ConfigurationRevision: ConfigurationRevision(cfg),
	}
}

func TestAssumerUsesJumpRoleThenCustomerRoleWithAccountExternalID(t *testing.T) {
	cfg := testConfig()
	association := testAssociation(t, cfg)
	ctrl := gomock.NewController(t)
	jumpSTS := mocks.NewMockSTSAPI(ctrl)
	customerSTS := mocks.NewMockSTSAPI(ctrl)
	logger := &assumeLogCapture{}
	var calls []*sts.AssumeRoleInput
	workload := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("workload", "secret", "")}
	jumpSTS.EXPECT().AssumeRole(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, input *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
		calls = append(calls, input)
		if aws.ToString(input.RoleArn) != cfg.JumpRoleARN || input.ExternalId != nil ||
			aws.ToInt32(input.DurationSeconds) != 3600 {
			t.Errorf("invalid jump-role request: %+v", input)
		}
		return &sts.AssumeRoleOutput{Credentials: &types.Credentials{
			AccessKeyId: aws.String("jump"), SecretAccessKey: aws.String("secret"),
			SessionToken: aws.String("token"), Expiration: aws.Time(time.Now().Add(time.Hour)),
		}}, nil
	})
	customerSTS.EXPECT().AssumeRole(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, input *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
		calls = append(calls, input)
		if aws.ToString(input.RoleArn) != association.InstallerRoleARN || aws.ToString(input.ExternalId) != testAccount ||
			aws.ToInt32(input.DurationSeconds) != 3600 {
			t.Errorf("invalid installer-role request: %+v", input)
		}
		return &sts.AssumeRoleOutput{Credentials: &types.Credentials{
			AccessKeyId: aws.String("customer"), SecretAccessKey: aws.String("secret"),
			SessionToken: aws.String("token"), Expiration: aws.Time(time.Now().Add(time.Hour)),
		}}, nil
	})
	var factoryCalls int
	assumer, err := NewAssumerWithLogger(workload, cfg, func(c aws.Config) STSAPI {
		factoryCalls++
		creds, err := c.Credentials.Retrieve(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		switch factoryCalls {
		case 1:
			if creds.AccessKeyID != "workload" {
				t.Fatalf("jump STS client did not use workload credentials: %q", creds.AccessKeyID)
			}
			return jumpSTS
		case 2:
			if creds.AccessKeyID != "jump" {
				t.Fatalf("customer STS client did not use jump-role credentials: %q", creds.AccessKeyID)
			}
			return customerSTS
		default:
			t.Fatalf("unexpected STS client construction %d", factoryCalls)
			return nil
		}
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	customer, err := assumer.Assume(t.Context(), association, testAccount)
	if err != nil {
		t.Fatal(err)
	}
	if customer.Region != workload.Region || len(calls) != 2 {
		t.Fatalf("customer config=%+v STS calls=%d", customer, len(calls))
	}
	customerCredentials, err := customer.Credentials.Retrieve(t.Context())
	if err != nil || customerCredentials.AccessKeyID != "customer" {
		t.Fatalf("customer config does not retain assumed credentials: %+v %v", customerCredentials, err)
	}
	if aws.ToString(calls[0].RoleArn) != cfg.JumpRoleARN || calls[0].ExternalId != nil {
		t.Fatalf("first hop did not target the jump role: %+v", calls[0])
	}
	if aws.ToString(calls[1].RoleArn) != association.InstallerRoleARN || aws.ToString(calls[1].ExternalId) != association.AccountID {
		t.Fatalf("second hop did not bind the customer role to its account: %+v", calls[1])
	}
	wantMessages := []string{
		"assuming installer jump role",
		"installer jump role assumption succeeded",
		"assuming customer installer role",
		"customer installer role assumption succeeded",
	}
	if len(logger.entries) != len(wantMessages) {
		t.Fatalf("log entries = %d, want %d: %+v", len(logger.entries), len(wantMessages), logger.entries)
	}
	for i, want := range wantMessages {
		if logger.entries[i].message != want {
			t.Errorf("log[%d] message = %q, want %q", i, logger.entries[i].message, want)
		}
	}
	if logger.entries[0].fields["hop"] != "workload-to-jump" ||
		logger.entries[0].fields["role_arn"] != cfg.JumpRoleARN ||
		logger.entries[2].fields["hop"] != "jump-to-installer" ||
		logger.entries[2].fields["role_arn"] != association.InstallerRoleARN {
		t.Fatalf("unexpected hop log fields: %+v", logger.entries)
	}
}

func TestAssumerRejectsMismatchedAssociationBeforeSTS(t *testing.T) {
	cfg := testConfig()
	ctrl := gomock.NewController(t)
	unexpectedSTS := mocks.NewMockSTSAPI(ctrl)
	assumer, err := NewAssumer(aws.Config{Region: "us-east-1"}, cfg, func(aws.Config) STSAPI {
		return unexpectedSTS
	})
	if err != nil {
		t.Fatal(err)
	}
	association := testAssociation(t, cfg)
	if _, err := assumer.Assume(t.Context(), association, "111111111111"); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("mismatched account accepted: %v", err)
	}
	// The generated mock has no expectations, so any STS request fails the test.
}

func TestAssumerReturnsAssumeRoleFailure(t *testing.T) {
	cfg := testConfig()
	association := testAssociation(t, cfg)
	ctrl := gomock.NewController(t)
	jumpSTS := mocks.NewMockSTSAPI(ctrl)
	customerSTS := mocks.NewMockSTSAPI(ctrl)
	logger := &assumeLogCapture{}
	jumpSTS.EXPECT().AssumeRole(gomock.Any(), gomock.Any()).Return(&sts.AssumeRoleOutput{Credentials: &types.Credentials{
		AccessKeyId: aws.String("jump"), SecretAccessKey: aws.String("secret"),
		SessionToken: aws.String("token"), Expiration: aws.Time(time.Now().Add(time.Hour)),
	}}, nil)
	customerSTS.EXPECT().AssumeRole(gomock.Any(), gomock.Any()).Return(nil, errors.New("denied"))
	var factoryCalls int
	assumer, err := NewAssumerWithLogger(aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("workload", "secret", "")}, cfg, func(aws.Config) STSAPI {
		factoryCalls++
		if factoryCalls == 1 {
			return jumpSTS
		}
		return customerSTS
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assumer.Assume(t.Context(), association, association.AccountID); !errors.Is(err, ErrAssumeRole) {
		t.Fatalf("expected shared assume-role error, got %v", err)
	}
	last := logger.entries[len(logger.entries)-1]
	if last.message != "customer installer role assumption failed" ||
		last.fields["hop"] != "jump-to-installer" || last.fields["role_arn"] != association.InstallerRoleARN ||
		last.err == nil {
		t.Fatalf("unexpected installer-hop failure log: %+v", last)
	}
}

func TestAssumerLogsJumpRoleAssumptionFailure(t *testing.T) {
	cfg := testConfig()
	association := testAssociation(t, cfg)
	ctrl := gomock.NewController(t)
	jumpSTS := mocks.NewMockSTSAPI(ctrl)
	jumpSTS.EXPECT().AssumeRole(gomock.Any(), gomock.Any()).Return(nil, errors.New("jump denied"))
	logger := &assumeLogCapture{}
	assumer, err := NewAssumerWithLogger(
		aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("workload", "secret", "")},
		cfg,
		func(aws.Config) STSAPI { return jumpSTS },
		logger,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assumer.Assume(t.Context(), association, association.AccountID); !errors.Is(err, ErrAssumeRole) {
		t.Fatalf("expected shared assume-role error, got %v", err)
	}
	last := logger.entries[len(logger.entries)-1]
	if last.message != "installer jump role assumption failed" ||
		last.fields["hop"] != "workload-to-jump" || last.fields["role_arn"] != cfg.JumpRoleARN ||
		last.err == nil {
		t.Fatalf("unexpected jump-hop failure log: %+v", last)
	}
}
