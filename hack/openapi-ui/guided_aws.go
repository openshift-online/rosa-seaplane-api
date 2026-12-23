package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"
)

func missingIAM(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "NoSuchEntity"
}

func hasAudience(ids []string) bool { return slices.Contains(ids, "openshift") }

const workerSuffix = "ROSA-Worker-Role"

type roleDefinition struct {
	Kind, Name                         string
	ServiceAccounts, ManagedPolicyARNs []string
}

type roleSet struct {
	Version string
	Roles   []roleDefinition
}

// Compare the live CLI inputs with the convention used to generate cluster
// ARNs. Bind the ticket to the version, subjects and policies too.
func (e *guidedEnvironment) roleDefinitions(ctx context.Context) (roleSet, error) {
	var catalog struct{ Items []struct{ Spec roleSet } }
	if _, err := e.get(ctx, "seaplane_discovery/role_policy_mapping", &catalog); err != nil {
		return roleSet{}, err
	}
	if len(catalog.Items) != 1 {
		return roleSet{}, errors.New("missing platform role definitions")
	}
	expected, err := roleSuffixes()
	if err != nil {
		return roleSet{}, err
	}
	needed := map[string]string{workerSuffix: "WorkerRole"}
	for _, s := range expected {
		needed[s] = "OperatorRole"
	}
	set := roleSet{Version: catalog.Items[0].Spec.Version}
	for _, role := range catalog.Items[0].Spec.Roles {
		if role.Kind != "OperatorRole" && role.Kind != "WorkerRole" {
			continue
		}
		if needed[role.Name] != role.Kind {
			return roleSet{}, errors.New("role definitions changed. Review Account → AWS roles")
		}
		delete(needed, role.Name)
		set.Roles = append(set.Roles, role)
	}
	if len(needed) > 0 {
		return roleSet{}, errors.New("incomplete role definitions. Review Account → AWS roles")
	}
	return set, nil
}

func (e *guidedEnvironment) checkAttachments(ctx context.Context, name string, policies []string) error {
	seen := map[string]bool{}
	pages := iam.NewListAttachedRolePoliciesPaginator(e.iam, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(name)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return errors.New("cannot check role attachments. Verify iam:ListAttachedRolePolicies access")
		}
		for _, policy := range page.AttachedPolicies {
			seen[aws.ToString(policy.PolicyArn)] = true
		}
	}
	for _, arn := range policies {
		if !seen[arn] {
			return fmt.Errorf("%s is missing policy %s. Refresh or repair the role before reusing it", name, arn)
		}
	}
	return nil
}

// Verify a matching Allow statement for this provider. This checks the
// principal, not the effective permissions of the role or its service accounts.
func trustMatches(document, principal string, worker bool) bool {
	if worker {
		principal = "ec2.amazonaws.com"
	}
	return slices.Contains(trustPrincipals(document, worker), principal)
}

func trustPrincipals(document string, worker bool) []string {
	raw, err := url.PathUnescape(document)
	if err != nil {
		return nil
	}
	var policy struct {
		Statement []struct {
			Effect    string
			Principal map[string]any
			Action    any
		}
	}
	if json.Unmarshal([]byte(raw), &policy) != nil {
		return nil
	}
	kind, action := "Federated", "sts:AssumeRoleWithWebIdentity"
	if worker {
		kind, action = "Service", "sts:AssumeRole"
	}
	var out []string
	for _, s := range policy.Statement {
		if s.Effect == "Allow" && slices.Contains(policyStrings(s.Action), action) {
			out = append(out, policyStrings(s.Principal[kind])...)
		}
	}
	return out
}

func policyStrings(value any) []string {
	if s, ok := value.(string); ok {
		return []string{s}
	}
	list, _ := value.([]any)
	var out []string
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (e *guidedEnvironment) checkRoles(ctx context.Context, in guidedInput) (guidedResult, error) {
	if !rolePrefix.MatchString(in.Prefix) || in.OIDCUID == "" {
		return guidedResult{}, errors.New("verify your OIDC config and enter a role prefix of up to 32 letters, digits, underscores or hyphens")
	}
	issuer, err := e.checkOIDC(ctx, in)
	if err != nil {
		return guidedResult{}, err
	}
	if issuer.ClaimedBy != "" {
		return issuer, nil
	}
	if !issuer.Ready {
		return guidedResult{}, errors.New("complete the OIDC provider step first")
	}
	set, err := e.roleDefinitions(ctx)
	if err != nil {
		return guidedResult{}, err
	}
	worker := in.Prefix + "-" + workerSuffix
	names := []string{}
	details := []string{"Role definitions · " + set.Version}
	for _, role := range set.Roles {
		name := in.Prefix + "-" + role.Name
		names = append(names, name)
		details = append(details, role.Kind+" · "+name+" · "+strings.Join(append(slices.Clone(role.ServiceAccounts), role.ManagedPolicyARNs...), " · "))
	}
	// The CLI can update roles in place. Check every name, including partial sets
	// left by a previous run. A permissions error is never evidence of absence.
	exists := make([]bool, len(names))
	problems := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			role, err := e.iam.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(name)})
			if missingIAM(err) {
				return
			}
			if err != nil {
				problems[i] = errors.New("cannot inspect IAM roles. Check iam:GetRole access")
				return
			}
			exists[i] = true
			if role.Role == nil || aws.ToString(role.Role.Path) != "/" || !trustMatches(aws.ToString(role.Role.AssumeRolePolicyDocument), issuer.providerARN, name == worker) {
				problems[i] = fmt.Errorf("%s already exists with a different IAM path or trust principal. Choose a different prefix or issuer", name)
				return
			}
			problems[i] = e.checkAttachments(ctx, name, set.Roles[i].ManagedPolicyARNs)
		})
	}
	wg.Wait()
	for _, problem := range problems {
		if problem != nil {
			return guidedResult{}, problem
		}
	}
	profile, err := e.iam.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{InstanceProfileName: aws.String(worker)})
	if err != nil && !missingIAM(err) {
		return guidedResult{}, errors.New("cannot check the worker profile. Check iam:GetInstanceProfile access")
	}
	if !slices.Contains(exists, true) && missingIAM(err) {
		if in.Existing {
			return guidedResult{}, errors.New("no roles found for that prefix. Choose another prefix or create a set")
		}
		result := e.create("Create operator roles", "Creates seven operator roles, the EC2 worker role and its instance profile.", "operator-roles", "--hosted-cp", "--oidc-config-id", issuer.UID, "--prefix", in.Prefix, "--mode", "auto", "--yes")
		result.Details = details
		result.UID = issuer.UID
		return result, nil
	}
	if slices.Contains(exists, false) || profile == nil || profile.InstanceProfile == nil || len(profile.InstanceProfile.Roles) != 1 || aws.ToString(profile.InstanceProfile.Roles[0].RoleName) != worker {
		return guidedResult{}, errors.New("the prefix has a partial role set or a mismatched worker profile. Refresh after IAM propagation, repair it manually or use a new prefix. Existing roles will not be overwritten")
	}
	return verified("Role principals, policy attachments and worker profile checked.", names...), nil
}

func (e *guidedEnvironment) checkNetwork(ctx context.Context, in guidedInput) (guidedResult, error) {
	if in.Step == "network" && in.Existing && (in.StackID == "" || in.Stack == "") {
		return guidedResult{}, errors.New("select an existing HCP network stack")
	}
	if in.Stack == "" {
		if !vpcID.MatchString(in.VPC) || !subnetID.MatchString(in.Subnet) {
			return guidedResult{}, errors.New("select a VPC and private subnet")
		}
		return e.verifySubnet(ctx, in.VPC, in.Subnet)
	}
	if !stackName.MatchString(in.Stack) {
		return guidedResult{}, errors.New("use a stack name starting with a letter, followed by letters, digits or hyphens")
	}
	resp, err := e.cf.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(in.Stack)})
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "ValidationError" && strings.Contains(api.ErrorMessage(), "does not exist") {
		if in.StackID != "" || in.Step == "verify" {
			return guidedResult{}, errors.New("the saved network stack is missing")
		}
		return e.create("Create network", "Creates a CloudFormation stack with a VPC, subnets, hosted zone and a billable NAT gateway. This may take several minutes.", "network", "--mode", "auto", "--param", "Name="+in.Stack, "--param", "ClusterName="+in.Name, "--param", "Region="+e.s.Region, "--param", "VpcCidr=10.0.0.0/16", "--param", "AvailabilityZoneCount=1", "--param", "SingleNatGateway=true"), nil
	}
	if err != nil || len(resp.Stacks) != 1 {
		return guidedResult{}, errors.New("could not check the network stack. Check cloudformation:DescribeStacks access")
	}
	stack := resp.Stacks[0]
	if in.StackID != "" && aws.ToString(stack.StackId) != in.StackID {
		return guidedResult{}, errors.New("the saved network stack was replaced. Review the network step")
	}
	if stack.StackStatus != "CREATE_COMPLETE" && stack.StackStatus != "UPDATE_COMPLETE" {
		return guidedResult{Message: "Network stack · " + string(stack.StackStatus) + ". Check CloudFormation and refresh. Do not retry creation while this stack exists."}, nil
	}
	outputs := map[string]string{}
	for _, o := range stack.Outputs {
		outputs[aws.ToString(o.OutputKey)] = aws.ToString(o.OutputValue)
	}
	vpc := outputs["VPCId"]
	subnet := strings.TrimSpace(strings.Split(outputs["PrivateSubnets"], ",")[0])
	if !vpcID.MatchString(vpc) || !subnetID.MatchString(subnet) || strings.TrimSuffix(outputs["HostedZoneName"], ".") != in.Name+".hypershift.local" {
		return guidedResult{}, errors.New("this stack does not contain the expected HCP network for this cluster. Verify its outputs or choose a different stack name")
	}
	result, err := e.verifySubnet(ctx, vpc, subnet)
	result.UID = aws.ToString(stack.StackId)
	return result, err
}

func (e *guidedEnvironment) verifySubnet(ctx context.Context, vpc, subnet string) (guidedResult, error) {
	sub, err := e.ec2.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: []string{subnet}})
	if err != nil || len(sub.Subnets) != 1 || aws.ToString(sub.Subnets[0].VpcId) != vpc || sub.Subnets[0].State != "available" {
		return guidedResult{}, errors.New("could not verify an available subnet in this VPC. Check ec2:DescribeSubnets access")
	}
	pages := ec2.NewDescribeRouteTablesPaginator(e.ec2, &ec2.DescribeRouteTablesInput{Filters: []ec2types.Filter{{Name: aws.String("vpc-id"), Values: []string{vpc}}}})
	var tables []ec2types.RouteTable
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return guidedResult{}, errors.New("cannot verify subnet routing. Check ec2:DescribeRouteTables access")
		}
		tables = append(tables, page.RouteTables...)
	}
	if !privateSubnet(tables, subnet) {
		return guidedResult{}, errors.New("the subnet has a direct internet gateway route or its route table is missing. Choose a private subnet or create an HCP network")
	}
	result := verified("Subnet and routing checked. Verify DNS and egress separately for reused networks.", vpc, subnet, aws.ToString(sub.Subnets[0].AvailabilityZone))
	result.VPC, result.Subnet, result.Zone = vpc, subnet, aws.ToString(sub.Subnets[0].AvailabilityZone)
	return result, nil
}

func privateSubnet(tables []ec2types.RouteTable, subnet string) bool {
	var main, explicit *ec2types.RouteTable
	for i, t := range tables {
		for _, a := range t.Associations {
			if aws.ToBool(a.Main) {
				main = &tables[i]
			}
			if aws.ToString(a.SubnetId) == subnet {
				explicit = &tables[i]
			}
		}
	}
	if explicit == nil {
		explicit = main
	}
	if explicit == nil {
		return false
	}
	for _, route := range explicit.Routes {
		if strings.HasPrefix(aws.ToString(route.GatewayId), "igw-") {
			return false
		}
	}
	return true
}
