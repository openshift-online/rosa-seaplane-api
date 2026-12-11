// Package awsaccess resolves customer credentials through the configured jump role.
// It is independent of HTTP, enrollment, and Cedar authorization.
package awsaccess

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	accountv1 "github.com/openshift-online/rosa-seaplane-api/api/accountaccess/v1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
)

var (
	ErrAssumeRole = seaplanecommon.ErrAssumeRole
	ErrDiscovery  = errors.New("customer VPC discovery failed")
)

type STSAPI = seaplanecommon.STSAPI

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
	assumer  *seaplanecommon.Assumer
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
	assumer, err := seaplanecommon.NewAssumer(workload, cfg, clients.STS)
	if err != nil {
		return nil, err
	}
	return &Access{workload: workload.Copy(), config: cfg, clients: clients, assumer: assumer}, nil
}

// customer constructs fresh, refreshable providers per request. The verified
// account determines ExternalId; the target ARN can never select its own owner.
func (a *Access) customer(ctx context.Context, record accountaccess.AWSAccountAccess, account string) (aws.Config, error) {
	return a.assumer.Assume(ctx, commonAssociation(record), account)
}

func commonAssociation(record accountaccess.AWSAccountAccess) seaplanecommon.Association {
	return seaplanecommon.Association{
		AssignmentID: record.AssignmentID, ResourceVersion: record.ResourceVersion,
		AccountID: record.AccountID, EnvironmentID: record.EnvironmentID,
		Prefix: record.Prefix, Path: record.Path, InstallerRoleARN: record.InstallerRoleARN,
		ConfigurationRevision: record.ConfigurationRevision,
	}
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

// AssumeInstallerRole validates the stored association and proves that the
// workload can complete the jump-role and customer-installer-role STS chain.
// It deliberately returns no credentials; callers that need AWS operations
// should use the corresponding service method, such as ListVPCs.
func (a *Access) AssumeInstallerRole(ctx context.Context, record accountaccess.AWSAccountAccess, account string) error {
	return a.assumer.AssumeInstallerRole(ctx, commonAssociation(record), account)
}
