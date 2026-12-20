package main

import (
	"context"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/iam"
)

// Return only resource identities and matching evidence. Never pass IAM policy
// documents, stack parameters, or arbitrary stack outputs to the browser.
type operatorSet struct {
	Prefix    string   `json:"prefix"`
	Count     int      `json:"count"`
	Complete  bool     `json:"complete"`
	Worker    bool     `json:"worker"`
	Providers []string `json:"providers"`
}

func (d *awsDiscovery) roleSets(ctx context.Context) ([]operatorSet, error) {
	suffixes, err := roleSuffixes()
	if err != nil {
		return nil, err
	}
	// A path is part of the role ARN. Never combine roles across IAM paths.
	byPrefix := map[string]map[string][]string{}
	pages := iam.NewListRolesPaginator(d.roles, &iam.ListRolesInput{MaxItems: aws.Int32(1000)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, role := range page.Roles {
			name := aws.ToString(role.RoleName)
			prefix, suffix := operatorPrefix(name, suffixes)
			if prefix == "" {
				continue
			}
			key := strings.TrimPrefix(aws.ToString(role.Path), "/") + prefix
			if byPrefix[key] == nil {
				byPrefix[key] = map[string][]string{}
			}
			byPrefix[key][suffix] = trustPrincipals(aws.ToString(role.AssumeRolePolicyDocument), suffix == workerSuffix)
		}
	}
	out := []operatorSet{}
	for prefix, roles := range byPrefix {
		_, worker := roles[workerSuffix]
		delete(roles, workerSuffix)
		set := operatorSet{Prefix: prefix, Worker: worker, Count: len(roles), Complete: len(roles) == len(suffixes)}
		if set.Complete {
			set.Providers = sharedProviders(roles)
		}
		// A single generic suffix such as "-ingress" can be unrelated to ROSA.
		if worker || len(roles) > 1 {
			out = append(out, set)
		}
	}
	slices.SortFunc(out, func(a, b operatorSet) int { return strings.Compare(a.Prefix, b.Prefix) })
	return out, nil
}

func operatorPrefix(name string, suffixes map[string]string) (string, string) {
	if prefix, ok := strings.CutSuffix(name, "-"+workerSuffix); ok {
		return prefix, workerSuffix
	}
	for _, suffix := range suffixes {
		if prefix, ok := strings.CutSuffix(name, "-"+suffix); ok {
			return prefix, suffix
		}
	}
	return "", ""
}

// A shared trust principal is a suggestion only. The guided check re-reads
// each role, its attached policies and the worker profile before reuse.
func sharedProviders(roles map[string][]string) []string {
	counts := map[string]int{}
	for _, principals := range roles {
		slices.Sort(principals)
		for _, arn := range slices.Compact(principals) {
			if strings.HasPrefix(arn, "arn:aws:iam::") && strings.Contains(arn, ":oidc-provider/") {
				counts[arn]++
			}
		}
	}
	out := []string{}
	for arn, n := range counts {
		if n == len(roles) {
			out = append(out, arn)
		}
	}
	slices.Sort(out)
	return out
}

func (d *awsDiscovery) providers(ctx context.Context) ([]string, error) {
	page, err := d.identity.ListOpenIDConnectProviders(ctx, &iam.ListOpenIDConnectProvidersInput{})
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, p := range page.OpenIDConnectProviderList {
		out = append(out, aws.ToString(p.Arn))
	}
	slices.Sort(out)
	return out, nil
}

type workerProfile struct {
	Prefix  string `json:"prefix"`
	Matches bool   `json:"matches"`
}

func (d *awsDiscovery) profiles(ctx context.Context) ([]workerProfile, error) {
	out := []workerProfile{}
	pages := iam.NewListInstanceProfilesPaginator(d.identity, &iam.ListInstanceProfilesInput{MaxItems: aws.Int32(1000)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, profile := range page.InstanceProfiles {
			name := aws.ToString(profile.InstanceProfileName)
			prefix, ok := strings.CutSuffix(name, "-"+workerSuffix)
			if !ok {
				continue
			}
			path := aws.ToString(profile.Path)
			out = append(out, workerProfile{Prefix: strings.TrimPrefix(path, "/") + prefix,
				Matches: len(profile.Roles) == 1 && aws.ToString(profile.Roles[0].RoleName) == name && aws.ToString(profile.Roles[0].Path) == path})
		}
	}
	return out, nil
}

type networkStack struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	VPC      string   `json:"vpc"`
	Private  []string `json:"private"`
	Internal string   `json:"internal"`
}

func (d *awsDiscovery) networkStacks(ctx context.Context) ([]networkStack, error) {
	out := []networkStack{}
	pages := cloudformation.NewDescribeStacksPaginator(d.stacks, &cloudformation.DescribeStacksInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, stack := range page.Stacks {
			n := networkStack{ID: aws.ToString(stack.StackId), Name: aws.ToString(stack.StackName), Status: string(stack.StackStatus)}
			for _, o := range stack.Outputs {
				v := aws.ToString(o.OutputValue)
				switch aws.ToString(o.OutputKey) {
				case "VPCId":
					n.VPC = v
				case "HostedZoneName":
					if internal, ok := strings.CutSuffix(strings.TrimSuffix(v, "."), ".hypershift.local"); ok {
						n.Internal = internal
					}
				case "PrivateSubnets":
					for _, id := range strings.Split(v, ",") {
						if id = strings.TrimSpace(id); subnetID.MatchString(id) {
							n.Private = append(n.Private, id)
						}
					}
				}
			}
			if n.ID != "" && stackName.MatchString(n.Name) && resourceLabel.MatchString(n.Internal) && vpcID.MatchString(n.VPC) && len(n.Private) > 0 {
				out = append(out, n)
			}
		}
	}
	return out, nil
}
