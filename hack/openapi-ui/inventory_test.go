package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cf "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	et "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	it "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

const testProvider = "arn:aws:iam::123456789012:oidc-provider/issuer.example.com/test"

type fakeInventory struct {
	*fakeDiscovery
	split bool
}

func (f *fakeInventory) ListRoles(ctx context.Context, in *iam.ListRolesInput, opts ...func(*iam.Options)) (*iam.ListRolesOutput, error) {
	page, err := f.fakeDiscovery.ListRoles(ctx, in, opts...)
	arn := testProvider
	if f.split && in.Marker != nil {
		arn += "-other"
	}
	for i := range page.Roles {
		page.Roles[i].AssumeRolePolicyDocument = aws.String(url.PathEscape(`{"Statement":[{"Effect":"Allow","Principal":{"Federated":["` + arn + `"]},"Action":"sts:AssumeRoleWithWebIdentity","Condition":{"private":"never-return"}}]}`))
	}
	page.Roles = append(page.Roles, it.Role{RoleName: aws.String("another-" + workerSuffix), Path: aws.String("/")})
	return page, err
}

func (f *fakeInventory) ListOpenIDConnectProviders(context.Context, *iam.ListOpenIDConnectProvidersInput, ...func(*iam.Options)) (*iam.ListOpenIDConnectProvidersOutput, error) {
	f.calls++
	return &iam.ListOpenIDConnectProvidersOutput{OpenIDConnectProviderList: []it.OpenIDConnectProviderListEntry{{Arn: aws.String(testProvider)}}}, nil
}

func (f *fakeInventory) ListInstanceProfiles(_ context.Context, in *iam.ListInstanceProfilesInput, _ ...func(*iam.Options)) (*iam.ListInstanceProfilesOutput, error) {
	f.calls++
	if in.Marker == nil {
		return &iam.ListInstanceProfilesOutput{IsTruncated: true, Marker: aws.String("next")}, nil
	}
	name := aws.String("another-" + workerSuffix)
	return &iam.ListInstanceProfilesOutput{InstanceProfiles: []it.InstanceProfile{{InstanceProfileName: name, Roles: []it.Role{{RoleName: name}}}, {InstanceProfileName: aws.String("never-return")}}}, nil
}

func (f *fakeInventory) DescribeStacks(_ context.Context, in *cloudformation.DescribeStacksInput, _ ...func(*cloudformation.Options)) (*cloudformation.DescribeStacksOutput, error) {
	f.calls++
	if in.NextToken == nil {
		return &cloudformation.DescribeStacksOutput{NextToken: aws.String("next"), Stacks: []cf.Stack{{StackName: aws.String("never-return")}}}, nil
	}
	s := cf.Stack{StackName: aws.String("demo-vpc"), StackId: aws.String("stack-id"), StackStatus: cf.StackStatusCreateComplete}
	for k, v := range map[string]string{"VPCId": "vpc-00000001", "PrivateSubnets": "subnet-00000001, subnet-00000002", "HostedZoneName": "demo.hypershift.local.", "Credentials": "never-return"} {
		s.Outputs = append(s.Outputs, cf.Output{OutputKey: aws.String(k), OutputValue: aws.String(v)})
	}
	return &cloudformation.DescribeStacksOutput{Stacks: []cf.Stack{s}}, nil
}

func (f *fakeInventory) DescribeSubnets(_ context.Context, in *ec2.DescribeSubnetsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	f.calls++
	if len(in.Filters) != 0 {
		f.t.Fatal("expected regional lookup")
	}
	return &ec2.DescribeSubnetsOutput{Subnets: []et.Subnet{{State: et.SubnetStateAvailable, SubnetId: aws.String("subnet-00000001"), VpcId: aws.String("vpc-00000001")}}}, nil
}

func TestInventory(t *testing.T) {
	f := &fakeInventory{fakeDiscovery: &fakeDiscovery{t: t}}
	d := &awsDiscovery{network: f, roles: f, identity: f, stacks: f}
	s := session{Host: "127.0.0.1:8282", Token: "local", discovery: d}
	h := s.handler("", nil)
	for _, tc := range []struct {
		path, want string
		calls      int
	}{
		{"role-sets", `"providers":["` + testProvider + `"]`, 2},
		{"oidc-providers", testProvider, 1},
		{"worker-profiles", `"prefix":"another","matches":true`, 2},
		{"network-stacks", `"private":["subnet-00000001","subnet-00000002"],"internal":"demo"`, 2},
		{"regional-subnets", `"vpc":"vpc-00000001"`, 1},
	} {
		f.calls = 0
		r := httptest.NewRequest("GET", "http://"+s.Host+"/local/aws/"+tc.path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 || f.calls != 0 {
			t.Fatal(tc.path, "missing token")
		}
		r.Header.Set("X-OpenAPI-Token", s.Token)
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != 200 || f.calls != tc.calls || !strings.Contains(body, tc.want) || strings.Contains(body, "never-return") || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s returned %d %q after %d calls", tc.path, w.Code, body, f.calls)
		}
	}
	f.split = true
	sets, err := d.roleSets(t.Context())
	if err != nil || len(sets) == 0 || !sets[0].Complete || !sets[0].Worker || len(sets[0].Providers) != 0 {
		t.Fatal(sets, err)
	}
}
