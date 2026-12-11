package awsaccess

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/google/uuid"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
)

const customerAccount = "123456789012"

type stsFunc func(context.Context, *sts.AssumeRoleInput) (*sts.AssumeRoleOutput, error)

func (f stsFunc) AssumeRole(ctx context.Context, in *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	return f(ctx, in)
}

type awsFixture struct {
	record                         accountaccess.AWSAccountAccess
	jumpCalls, roleCalls, ec2Calls int
	jumpErr, roleErr, ec2Err       error
}

func fixture(t *testing.T, region string) (*awsFixture, *Access) {
	t.Helper()
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, roleARN, _ := accountaccess.DeriveRole(customerAccount, "Example", "/custom/")
	f := &awsFixture{record: accountaccess.AWSAccountAccess{
		AssignmentID: uuid.NewString(), ResourceVersion: uuid.NewString(), AccountID: customerAccount, EnvironmentID: cfg.EnvironmentID,
		Prefix: "Example", Path: "/custom/", InstallerRoleARN: roleARN,
		// Setup provenance is not a readiness gate, even if configuration changes.
		ConfigurationRevision: strings.Repeat("0", 64),
	}}
	workload := aws.Config{Region: region, Credentials: credentials.NewStaticCredentialsProvider("workload", "secret", "")}
	access, err := NewWithClients(workload, *cfg, Clients{
		STS: func(c aws.Config) STSAPI {
			return stsFunc(func(ctx context.Context, in *sts.AssumeRoleInput) (*sts.AssumeRoleOutput, error) {
				creds, err := c.Credentials.Retrieve(ctx)
				if err != nil {
					return nil, err
				}
				if c.Region != region || aws.ToInt32(in.DurationSeconds) != 3600 || len(aws.ToString(in.RoleSessionName)) > 64 {
					t.Error("invalid STS region or session settings")
				}
				key := "customer"
				if aws.ToString(in.RoleArn) == cfg.JumpRoleARN {
					f.jumpCalls++
					if creds.AccessKeyID != "workload" || in.ExternalId != nil {
						t.Error("jump hop must use workload credentials without ExternalId")
					}
					if f.jumpErr != nil {
						return nil, f.jumpErr
					}
					key = "jump"
				} else {
					f.roleCalls++
					if creds.AccessKeyID != "jump" || aws.ToString(in.RoleArn) != roleARN || aws.ToString(in.ExternalId) != customerAccount {
						t.Error("installer hop must use jump credentials, registered role and owning account ExternalId")
					}
					if f.roleErr != nil {
						return nil, f.roleErr
					}
				}
				return &sts.AssumeRoleOutput{Credentials: &ststypes.Credentials{AccessKeyId: aws.String(key), SecretAccessKey: aws.String("secret"), SessionToken: aws.String("token"), Expiration: aws.Time(time.Now().Add(time.Hour))}}, nil
			})
		},
		EC2: func(c aws.Config) EC2API {
			creds, err := c.Credentials.Retrieve(t.Context())
			if err != nil || creds.AccessKeyID != "customer" || c.Region != region {
				t.Fatal("EC2 must use installer-role credentials and the API region")
			}
			return f
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, access
}

func (f *awsFixture) DescribeVpcs(_ context.Context, in *ec2.DescribeVpcsInput, _ ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	f.ec2Calls++
	if f.ec2Err != nil {
		return nil, f.ec2Err
	}
	if in.NextToken == nil {
		return &ec2.DescribeVpcsOutput{NextToken: aws.String("next"), Vpcs: []ec2types.Vpc{{VpcId: aws.String("vpc-first"), CidrBlock: aws.String("10.0.0.0/16"), IsDefault: aws.Bool(true)}}}, nil
	}
	return &ec2.DescribeVpcsOutput{Vpcs: []ec2types.Vpc{{VpcId: aws.String("vpc-second"), CidrBlock: aws.String("10.1.0.0/16")}}}, nil
}

func TestTwoHopsAndDiscoveryAcrossRegions(t *testing.T) {
	for _, region := range []string{"us-east-1", "eu-west-1"} {
		t.Run(region, func(t *testing.T) {
			f, access := fixture(t, region)
			for attempt := 1; attempt <= 2; attempt++ {
				items, err := access.ListVPCs(t.Context(), f.record, customerAccount)
				if err != nil || len(items) != 2 || !items[0].IsDefault || items[1].ID != "vpc-second" || f.ec2Calls != 2*attempt || f.jumpCalls != attempt || f.roleCalls != attempt {
					t.Fatalf("fresh discovery credentials/pagination failed: %+v %v", items, err)
				}
			}
		})
	}
}

func TestNewAndNewWithClientsValidation(t *testing.T) {
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	workload := aws.Config{
		Region:      "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("workload", "secret", ""),
	}
	if _, err := New(workload, *cfg); err != nil {
		t.Fatalf("New() with valid workload/config: %v", err)
	}

	clients := Clients{
		STS: func(aws.Config) STSAPI { return nil },
		EC2: func(aws.Config) EC2API { return nil },
	}
	if _, err := NewWithClients(aws.Config{}, *cfg, clients); err == nil {
		t.Fatal("NewWithClients() accepted a missing workload region")
	}
	if _, err := NewWithClients(workload, *cfg, Clients{}); err == nil {
		t.Fatal("NewWithClients() accepted missing AWS client factories")
	}
	invalidConfig := *cfg
	invalidConfig.EnvironmentID = ""
	if _, err := NewWithClients(workload, invalidConfig, clients); err == nil {
		t.Fatal("NewWithClients() accepted an invalid installer-role config")
	}
}

func TestAssumeInstallerRoleOnlyPerformsRoleChain(t *testing.T) {
	f, access := fixture(t, "us-east-1")
	if err := access.AssumeInstallerRole(t.Context(), f.record, customerAccount); err != nil {
		t.Fatalf("AssumeInstallerRole(): %v", err)
	}
	if f.jumpCalls != 1 || f.roleCalls != 1 || f.ec2Calls != 0 {
		t.Fatalf("role calls=(jump %d, installer %d), EC2 calls=%d", f.jumpCalls, f.roleCalls, f.ec2Calls)
	}
}

func TestAccountAndEnvironmentChecksBeforeAssumption(t *testing.T) {
	for _, name := range []string{"wrong account", "wrong role account", "wrong environment", "wrong path"} {
		t.Run(name, func(t *testing.T) {
			f, access := fixture(t, "us-east-1")
			account := customerAccount
			switch name {
			case "wrong account":
				account = "999999999999"
			case "wrong role account":
				f.record.InstallerRoleARN = strings.Replace(f.record.InstallerRoleARN, customerAccount, "999999999999", 1)
			case "wrong environment":
				f.record.EnvironmentID = "other"
			case "wrong path":
				f.record.Path = "/other/"
			}
			if _, err := access.ListVPCs(t.Context(), f.record, account); !errors.Is(err, accountaccess.ErrCorruptRecord) || f.jumpCalls != 0 || f.roleCalls != 0 || f.ec2Calls != 0 {
				t.Fatalf("unsafe assumption attempted: %v", err)
			}
		})
	}
}

func TestAWSFailuresAreReturnedByDiscovery(t *testing.T) {
	for _, name := range []string{"jump denied", "customer denied", "EC2 failed"} {
		t.Run(name, func(t *testing.T) {
			f, access := fixture(t, "us-east-1")
			want := ErrAssumeRole
			cause := errors.New("AWS failure")
			switch name {
			case "jump denied":
				f.jumpErr = cause
			case "customer denied":
				f.roleErr = cause
			case "EC2 failed":
				f.ec2Err, want = cause, ErrDiscovery
			}
			if _, err := access.ListVPCs(t.Context(), f.record, customerAccount); !errors.Is(err, want) || !errors.Is(err, cause) {
				t.Fatalf("expected %v, got %v", want, err)
			}
			if name != "EC2 failed" && f.ec2Calls != 0 {
				t.Fatal("EC2 called after failed assumption")
			}
		})
	}
}
