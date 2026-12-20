package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

type fakeDiscovery struct {
	t     *testing.T
	calls int
}

func (f *fakeDiscovery) DescribeVpcs(ctx context.Context, in *ec2.DescribeVpcsInput, _ ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	f.calls++
	if _, ok := ctx.Deadline(); !ok {
		f.t.Fatal("missing deadline")
	}
	if in.NextToken == nil {
		return &ec2.DescribeVpcsOutput{NextToken: aws.String("more"), Vpcs: []types.Vpc{{State: types.VpcStatePending}}}, nil
	}
	return &ec2.DescribeVpcsOutput{Vpcs: []types.Vpc{{
		State: types.VpcStateAvailable, VpcId: aws.String("vpc-00000001"), IsDefault: aws.Bool(true),
		CidrBlock: aws.String("10.0.0.0/16"), Tags: []types.Tag{
			{Key: aws.String("Other"), Value: aws.String("private")},
			{Key: aws.String("Name"), Value: aws.String("example")},
		},
	}}}, nil
}

func (f *fakeDiscovery) DescribeSubnets(_ context.Context, in *ec2.DescribeSubnetsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	f.calls++
	if len(in.Filters) != 1 || aws.ToString(in.Filters[0].Name) != "vpc-id" || len(in.Filters[0].Values) != 1 {
		f.t.Fatal("expected a single VPC filter")
	}
	if in.Filters[0].Values[0] != "vpc-00000001" {
		return nil, errors.New("private AWS error")
	}
	return &ec2.DescribeSubnetsOutput{Subnets: []types.Subnet{
		{State: types.SubnetStateAvailable, VpcId: aws.String("vpc-00000002")},
		{State: types.SubnetStatePending, VpcId: aws.String("vpc-00000001")},
		{State: types.SubnetStateAvailable, VpcId: aws.String("vpc-00000001"), SubnetId: aws.String("subnet-abc"), AvailabilityZone: aws.String("us-east-1b")},
	}}, nil
}

func (f *fakeDiscovery) ListRoles(_ context.Context, in *iam.ListRolesInput, _ ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	f.calls++
	page := &iam.ListRolesOutput{}
	suffixes := []string{"ingress", "image-registry", "ebs-csi", "network-config", "cloud-controller-manager", "node-pool-management"}
	path := "/teams/"
	if in.Marker == nil {
		page.IsTruncated = true
		page.Marker = aws.String("more")
	} else {
		suffixes = []string{"control-plane-operator"}
		path = "/different/"
	}
	for _, suffix := range suffixes {
		page.Roles = append(page.Roles,
			iamtypes.Role{Path: aws.String("/teams/rosa/"), RoleName: aws.String("dev-" + suffix)},
			iamtypes.Role{Path: aws.String("/"), RoleName: aws.String("another-" + suffix)},
			iamtypes.Role{Path: aws.String(path), RoleName: aws.String("split-" + suffix)})
	}
	if in.Marker == nil {
		// A duplicate cannot stand in for the missing role under /teams/.
		page.Roles = append(page.Roles, iamtypes.Role{Path: aws.String("/teams/"), RoleName: aws.String("split-ingress")})
	}
	return page, nil
}

func TestAWSSuggestions(t *testing.T) {
	f := &fakeDiscovery{t: t}
	s := session{Host: "127.0.0.1:8282", Token: "local", discovery: &awsDiscovery{network: f, roles: f}}
	h := s.handler("", nil)
	for _, tc := range []struct {
		path        string
		code, calls int
		want        string
	}{
		{"vpcs", 200, 2, `[{"id":"vpc-00000001","name":"example","cidr":"10.0.0.0/16","isDefault":true}]`},
		{"subnets?vpc=vpc-00000001", 200, 1, `[{"id":"subnet-abc","vpc":"vpc-00000001","zone":"us-east-1b"}]`},
		{"role-prefixes", 200, 2, `["another","teams/rosa/dev"]`},
		{"subnets", 400, 0, "A VPC ID is required"},
		{"subnets?vpc=*", 400, 0, "A VPC ID is required"},
		{"subnets?vpc=vpc-0123456789abcdef0", 502, 1, "AWS suggestions unavailable"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f.calls = 0
			r := httptest.NewRequest("GET", "http://"+s.Host+"/local/aws/"+tc.path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 403 || f.calls != 0 {
				t.Fatal("missing session token must block discovery")
			}
			r.Header.Set("X-OpenAPI-Token", s.Token)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code || f.calls != tc.calls || strings.TrimSpace(w.Body.String()) != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("got %d %q after %d calls", w.Code, w.Body.String(), f.calls)
			}
		})
	}
}
