package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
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
	roles iam.ListRolesAPIClient
}

func newAWSDiscovery(cfg aws.Config) *awsDiscovery {
	// Discovery is limited to AWS service endpoints, even for profiles with local overrides.
	return &awsDiscovery{
		network: ec2.NewFromConfig(cfg, func(o *ec2.Options) { o.BaseEndpoint = nil }),
		roles:   iam.NewFromConfig(cfg, func(o *iam.Options) { o.BaseEndpoint = nil }),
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
	pages := ec2.NewDescribeSubnetsPaginator(d.network, &ec2.DescribeSubnetsInput{
		MaxResults: aws.Int32(100),
		Filters:    []types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpc}}},
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, s := range page.Subnets {
			if s.State == types.SubnetStateAvailable && aws.ToString(s.VpcId) == vpc {
				out = append(out, networkOption{
					ID: aws.ToString(s.SubnetId), Name: nameTag(s.Tags),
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
	// Share the form's naming convention. Matching names do not prove OIDC trust.
	suffixes, err := roleSuffixes()
	if err != nil {
		return nil, err
	}

	// Count complete sets across pages. Keep the IAM path for ARN construction.
	sets := map[string]map[string]bool{}
	pages := iam.NewListRolesPaginator(d.roles, &iam.ListRolesInput{MaxItems: aws.Int32(1000)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, role := range page.Roles {
			for _, suffix := range suffixes {
				prefix, ok := strings.CutSuffix(aws.ToString(role.RoleName), "-"+suffix)
				if ok && prefix != "" {
					key := strings.TrimPrefix(aws.ToString(role.Path), "/") + prefix
					if sets[key] == nil {
						sets[key] = map[string]bool{}
					}
					sets[key][suffix] = true
					break
				}
			}
		}
	}
	out := []string{}
	for prefix, roles := range sets {
		if len(roles) == len(suffixes) {
			out = append(out, prefix)
		}
	}
	slices.Sort(out)
	return out, nil
}
