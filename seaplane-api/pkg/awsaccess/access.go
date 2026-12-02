// Package awsaccess resolves customer credentials through the configured jump role.
// It is independent of HTTP, enrollment, and Cedar authorization.
package awsaccess

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
	accountv1 "github.com/openshift-online/rosa-seaplane-api/api/accountaccess/v1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
)

var (
	ErrAssumeRole = errors.New("customer role assumption failed")
	ErrDiscovery  = errors.New("customer VPC discovery failed")
)

type STSAPI interface {
	AssumeRole(context.Context, *sts.AssumeRoleInput, ...func(*sts.Options)) (*sts.AssumeRoleOutput, error)
}

type EC2API interface {
	DescribeVpcs(context.Context, *ec2.DescribeVpcsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error)
}

// Clients permits fake AWS clients while exercising the real credential providers.
type Clients struct {
	STS func(aws.Config) STSAPI
	EC2 func(aws.Config) EC2API
}

type Access struct {
	workload aws.Config
	config   config.InstallerRoleConfig
	clients  Clients
}

func New(workload aws.Config, cfg config.InstallerRoleConfig) (*Access, error) {
	return NewWithClients(workload, cfg, Clients{
		STS: func(c aws.Config) STSAPI { return sts.NewFromConfig(c) },
		EC2: func(c aws.Config) EC2API { return ec2.NewFromConfig(c) },
	})
}

func NewWithClients(workload aws.Config, cfg config.InstallerRoleConfig, clients Clients) (*Access, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if workload.Region == "" || clients.STS == nil || clients.EC2 == nil {
		return nil, fmt.Errorf("service region and AWS client factories are required")
	}
	return &Access{workload: workload.Copy(), config: cfg, clients: clients}, nil
}

func assumeOptions(externalID *string) func(*stscreds.AssumeRoleOptions) {
	return func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = "seaplane-" + uuid.NewString()
		o.Duration = time.Hour // Maximum for role chaining.
		o.ExternalID = externalID
	}
}

// customer constructs fresh, refreshable providers per request. The verified
// account determines ExternalId; the target ARN can never select its own owner.
func (a *Access) customer(ctx context.Context, record accountaccess.AWSAccountAccess, account string) (aws.Config, error) {
	if err := record.Validate(a.config.EnvironmentID, account); err != nil {
		return aws.Config{}, err
	}
	jump := a.workload.Copy()
	jump.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(a.clients.STS(a.workload.Copy()), a.config.JumpRoleARN, assumeOptions(nil)))
	if _, err := jump.Credentials.Retrieve(ctx); err != nil {
		return aws.Config{}, fmt.Errorf("%w: jump hop: %w", ErrAssumeRole, err)
	}
	jumpSTS := a.clients.STS(jump)
	customer := a.workload.Copy()
	customer.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(jumpSTS, record.InstallerRoleARN, assumeOptions(aws.String(account))))
	if _, err := customer.Credentials.Retrieve(ctx); err != nil {
		return aws.Config{}, fmt.Errorf("%w: installer hop: %w", ErrAssumeRole, err)
	}
	return customer, nil
}

func (a *Access) ListVPCs(ctx context.Context, record accountaccess.AWSAccountAccess, account string) ([]accountv1.VPC, error) {
	customer, err := a.customer(ctx, record, account)
	if err != nil {
		return nil, err
	}
	client := a.clients.EC2(customer) // Region remains the API's region.
	items := []accountv1.VPC{}
	var token *string
	seen := map[string]bool{}
	for {
		out, err := client.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{NextToken: token})
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrDiscovery, err)
		}
		if out == nil {
			return nil, fmt.Errorf("%w: missing EC2 response", ErrDiscovery)
		}
		for _, vpc := range out.Vpcs {
			items = append(items, accountv1.VPC{ID: aws.ToString(vpc.VpcId), CIDRBlock: aws.ToString(vpc.CidrBlock), IsDefault: aws.ToBool(vpc.IsDefault)})
		}
		token = out.NextToken
		if aws.ToString(token) == "" {
			return items, nil
		}
		if seen[*token] {
			return nil, fmt.Errorf("%w: invalid EC2 pagination", ErrDiscovery)
		}
		seen[*token] = true
	}
}
