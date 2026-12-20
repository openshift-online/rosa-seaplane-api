package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
)

// Temporary form suggestions using the same profile as the signing proxy.
// Account → VPCs continues to exercise Platform API discovery and registration.
type awsDiscovery struct {
	network interface {
		ec2.DescribeVpcsAPIClient
		ec2.DescribeSubnetsAPIClient
	}
	roles    iam.ListRolesAPIClient
	identity interface {
		iam.ListInstanceProfilesAPIClient
		ListOpenIDConnectProviders(context.Context, *iam.ListOpenIDConnectProvidersInput, ...func(*iam.Options)) (*iam.ListOpenIDConnectProvidersOutput, error)
	}
	stacks cloudformation.DescribeStacksAPIClient
}

func newAWSDiscovery(cfg aws.Config) *awsDiscovery {
	// Discovery is limited to AWS service endpoints, even for profiles with local overrides.
	identity := iam.NewFromConfig(cfg, func(o *iam.Options) { o.BaseEndpoint = nil })
	return &awsDiscovery{
		network: ec2.NewFromConfig(cfg, func(o *ec2.Options) { o.BaseEndpoint = nil }),
		roles:   identity, identity: identity, stacks: cloudformation.NewFromConfig(cfg, func(o *cloudformation.Options) { o.BaseEndpoint = nil }),
	}
}

var vpcID = regexp.MustCompile("^vpc-[0-9a-f]{8}([0-9a-f]{9})?$")

func (d *awsDiscovery) suggestions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var result any
	var err error
	switch r.URL.Path {
	case "/local/aws/vpcs":
		result, err = d.vpcs(ctx)
	case "/local/aws/subnets":
		vpc := r.URL.Query().Get("vpc")
		if !vpcID.MatchString(vpc) {
			http.Error(w, "A VPC ID is required", http.StatusBadRequest)
			return
		}
		result, err = d.subnets(ctx, vpc)
	case "/local/aws/role-prefixes":
		result, err = d.rolePrefixes(ctx)
	case "/local/aws/role-sets":
		result, err = d.roleSets(ctx)
	case "/local/aws/oidc-providers":
		result, err = d.providers(ctx)
	case "/local/aws/worker-profiles":
		result, err = d.profiles(ctx)
	case "/local/aws/network-stacks":
		result, err = d.networkStacks(ctx)
	case "/local/aws/regional-subnets":
		result, err = d.subnets(ctx, "")
	}
	if err != nil {
		http.Error(w, "AWS suggestions unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

type networkOption struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	CIDR    string `json:"cidr,omitempty"`
	Default bool   `json:"isDefault,omitempty"`
	VPC     string `json:"vpc,omitempty"`
	Zone    string `json:"zone,omitempty"`
}

func nameTag(tags []types.Tag) string {
	for _, tag := range tags {
		if aws.ToString(tag.Key) == "Name" {
			return aws.ToString(tag.Value)
		}
	}
	return ""
}

func (d *awsDiscovery) vpcs(ctx context.Context) ([]networkOption, error) {
	out := []networkOption{}
	pages := ec2.NewDescribeVpcsPaginator(d.network, &ec2.DescribeVpcsInput{MaxResults: aws.Int32(100)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range page.Vpcs {
			if v.State == types.VpcStateAvailable {
				out = append(out, networkOption{
					ID: aws.ToString(v.VpcId), Name: nameTag(v.Tags),
					CIDR: aws.ToString(v.CidrBlock), Default: aws.ToBool(v.IsDefault),
				})
			}
		}
	}
	return out, nil
}

func (d *awsDiscovery) subnets(ctx context.Context, vpc string) ([]networkOption, error) {
	out := []networkOption{}
	in := &ec2.DescribeSubnetsInput{MaxResults: aws.Int32(100)}
	if vpc != "" {
		in.Filters = []types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpc}}}
	}
	pages := ec2.NewDescribeSubnetsPaginator(d.network, in)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range page.Subnets {
			if s.State == types.SubnetStateAvailable && (vpc == "" || aws.ToString(s.VpcId) == vpc) {
				out = append(out, networkOption{
					ID: aws.ToString(s.SubnetId), VPC: aws.ToString(s.VpcId), Name: nameTag(s.Tags),
					CIDR: aws.ToString(s.CidrBlock), Zone: aws.ToString(s.AvailabilityZone),
				})
			}
		}
	}
	return out, nil
}

func roleSuffixes() (map[string]string, error) {
	data, err := ui.ReadFile("roles.json")
	if err != nil {
		return nil, err
	}
	var expected map[string]string
	err = json.Unmarshal(data, &expected)
	return expected, err
}

func (d *awsDiscovery) rolePrefixes(ctx context.Context) ([]string, error) {
	sets, err := d.roleSets(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, set := range sets {
		if set.Complete {
			out = append(out, set.Prefix)
		}
	}
	return out, nil
}
