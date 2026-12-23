package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
)

type guidedEnvironment struct {
	s      session
	cfg    aws.Config
	signer http.RoundTripper
	iam    *iam.Client
	ec2    *ec2.Client
	cf     *cloudformation.Client
}

func newGuidedEnvironment(s session, cfg aws.Config, signer http.RoundTripper) *guidedEnvironment {
	return &guidedEnvironment{s: s, cfg: cfg, signer: signer,
		iam: iam.NewFromConfig(cfg, func(o *iam.Options) { o.BaseEndpoint = nil }),
		ec2: ec2.NewFromConfig(cfg, func(o *ec2.Options) { o.BaseEndpoint = nil }),
		cf:  cloudformation.NewFromConfig(cfg, func(o *cloudformation.Options) { o.BaseEndpoint = nil })}
}

var (
	clusterLabel  = regexp.MustCompile("^[a-z]([a-z0-9-]{0,16}[a-z0-9])?$")
	resourceLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	rolePrefix    = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$")
	stackName     = regexp.MustCompile("^[A-Za-z][A-Za-z0-9-]{0,127}$")
	subnetID      = regexp.MustCompile("^subnet-[0-9a-f]{8}([0-9a-f]{9})?$")
)

// Keep readbacks small. In particular, never persist or forward an OIDC secret.
type guidedResource struct {
	Metadata struct {
		Name, UID         string
		DeletionTimestamp *string
		Labels            map[string]string
	}
	Spec struct {
		Type, IssuerURL string
	}
	Status struct{ Phase string }
}

func (e *guidedEnvironment) get(ctx context.Context, path string, out any) (bool, error) {
	u := e.s.Target.JoinPath("api/v0", path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := e.signer.RoundTrip(req)
	if err != nil {
		return false, errors.New("could not reach the selected Platform API. Check the profile and connection")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == 404 {
		return false, nil
	}
	if res.StatusCode != 200 {
		return false, fmt.Errorf("GET %s returned %d. Check your account and Cedar grants", path, res.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out); err != nil {
		return false, fmt.Errorf("invalid response for %s", path)
	}
	return true, nil
}

func (e *guidedEnvironment) resource(ctx context.Context, kind, name string) (*guidedResource, error) {
	var item guidedResource
	found, err := e.get(ctx, kind+"/"+name, &item)
	if err != nil || !found {
		return nil, err
	}
	if item.Metadata.Name != name || item.Metadata.UID == "" || item.Metadata.DeletionTimestamp != nil {
		return nil, fmt.Errorf("%s is being deleted or has changed. Check its identity", name)
	}
	return &item, nil
}

func verified(message string, details ...string) guidedResult {
	return guidedResult{Ready: true, Message: message, Details: details}
}

func (e *guidedEnvironment) create(action, message string, args ...string) guidedResult {
	args = append([]string{"create"}, args...)
	args = append(args, "--seaplane-url", e.s.Target.String())
	return guidedResult{Action: action, Message: message, args: args}
}

func (e *guidedEnvironment) inspect(ctx context.Context, in guidedInput) (guidedResult, error) {
	if in.Step == "account" {
		return verified("The console verified this caller with AWS STS. ROSA will use the same credentials.", e.s.ARN), nil
	}
	if !clusterLabel.MatchString(in.Name) {
		return guidedResult{}, errors.New("use a lowercase infrastructure name starting with a letter (up to 18 characters)")
	}
	var result guidedResult
	var err error
	switch in.Step {
	case "configuration":
		return verified("Resource names will use the prefix " + in.Name + "."), nil
	case "oidc":
		result, err = e.checkOIDC(ctx, in)
	case "roles":
		result, err = e.checkRoles(ctx, in)
	case "network":
		result, err = e.checkNetwork(ctx, in)
	case "verify":
		return e.verify(ctx, in)
	default:
		return guidedResult{}, errors.New("unknown infrastructure step")
	}
	if err == nil && len(result.args) > 0 {
		if _, err = cliPath(); err != nil {
			return guidedResult{}, err
		}
		if result.args[1] == "operator-roles" || result.args[1] == "oidc-provider" {
			err = e.cliLookup(ctx, in.OIDC, result.UID)
		}
	}
	return result, err
}

// Reuse is read-only. Missing prerequisites never produce a command or a ticket.
// Pin both the Seaplane issuer and any CloudFormation stack to their original IDs.
func (e *guidedEnvironment) verify(ctx context.Context, in guidedInput) (guidedResult, error) {
	if in.OIDCUID == "" || in.VPC == "" || in.Subnet == "" || (in.Stack != "" && in.StackID == "") {
		return guidedResult{}, errors.New("finish preparing the issuer and private network first")
	}
	in.Existing = true
	roles, err := e.checkRoles(ctx, in)
	if err != nil {
		return guidedResult{}, err
	}
	if roles.ClaimedBy != "" {
		return roles, nil
	}
	if !roles.Ready {
		return guidedResult{}, errors.New("verify the operator roles before continuing")
	}
	network, err := e.checkNetwork(ctx, in)
	if err != nil {
		return guidedResult{}, err
	}
	if !network.Ready || network.VPC != in.VPC || network.Subnet != in.Subnet || network.Zone == "" || network.UID != in.StackID {
		return guidedResult{}, errors.New("the saved network changed or is unavailable. Recheck the network step")
	}
	network.Message = "The issuer, IAM roles and private subnet are ready to use."
	network.Details = nil
	return network, nil
}

func issuerName(name string) bool {
	if len(name) > 253 {
		return false
	}
	for _, part := range strings.Split(name, ".") {
		if !resourceLabel.MatchString(part) {
			return false
		}
	}
	return true
}

// This CLI revision resolves UID arguments against the first list page. Fail
// before invoking it if the list grant is missing or the key is ambiguous.
func (e *guidedEnvironment) cliLookup(ctx context.Context, name, uid string) error {
	const kind = "oidc_configs"
	var list struct {
		Items []struct{ Metadata struct{ Name, UID string } }
	}
	if _, err := e.get(ctx, kind, &list); err != nil {
		return err
	}
	for _, i := range list.Items {
		if i.Metadata.UID == uid || i.Metadata.Name == uid {
			if i.Metadata.Name == name && i.Metadata.UID == uid {
				return nil
			}
			break
		}
	}
	return fmt.Errorf("ROSA cannot resolve %s on the first page of %s. Check List access or use the API form", name, kind)
}

func (e *guidedEnvironment) checkOIDC(ctx context.Context, in guidedInput) (guidedResult, error) {
	if !issuerName(in.OIDC) {
		return guidedResult{}, errors.New("choose an OIDC config or enter a DNS label for the new config")
	}
	conf, err := e.resource(ctx, "oidc_configs", in.OIDC)
	if err != nil {
		return guidedResult{}, err
	}
	if conf == nil {
		if in.Existing || in.OIDCUID != "" {
			return guidedResult{}, errors.New("the selected OIDC config no longer exists. Choose another config")
		}
		if len(in.OIDC) > 15 || !resourceLabel.MatchString(in.OIDC) {
			return guidedResult{}, errors.New("use at most 15 characters for the new ROSA OIDC prefix")
		}
		return e.create("Create config and provider", "Creates a managed Seaplane issuer and an AWS IAM OIDC provider.", "oidc-config", "--managed", "--prefix", in.OIDC, "--mode", "auto", "--yes"), nil
	}
	if in.OIDCUID != "" && conf.Metadata.UID != in.OIDCUID {
		return guidedResult{}, errors.New("the issuer was replaced. Choose it again")
	}
	if owner := conf.Metadata.Labels["seaplane.io/claimed-by-cluster-uid"]; owner != "" && in.Step == "verify" {
		return guidedResult{ClaimedBy: owner, Message: "This OIDC configuration is already in use by a cluster."}, nil
	}
	if conf.Metadata.Labels["seaplane.io/claimed-by-cluster-uid"] != "" || conf.Spec.Type != "managed" || conf.Status.Phase == "Error" {
		return guidedResult{}, errors.New("select an unclaimed managed OIDC config without errors")
	}

	u, err := url.Parse(conf.Spec.IssuerURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return guidedResult{}, errors.New("the managed issuer URL is not ready yet. Refresh this step")
	}
	arn := "arn:aws:iam::" + e.s.Account + ":oidc-provider/" + u.Host + u.Path
	provider, err := e.iam.GetOpenIDConnectProvider(ctx, &iam.GetOpenIDConnectProviderInput{OpenIDConnectProviderArn: aws.String(arn)})
	var result guidedResult
	switch {
	case missingIAM(err):
		result = e.create("Create AWS provider", "The OIDC config already exists. Only its AWS provider is missing.", "oidc-provider", "--oidc-config-id", conf.Metadata.UID, "--mode", "auto", "--yes")
	case err != nil:
		return result, errors.New("cannot verify the AWS provider. Check iam:GetOpenIDConnectProvider access")
	case !hasAudience(provider.ClientIDList):
		return result, errors.New("the AWS provider is missing the openshift audience")
	default:
		result = verified("Managed issuer and AWS provider found.")
	}
	result.UID = conf.Metadata.UID
	result.providerARN = arn
	result.Details = []string{conf.Spec.IssuerURL, arn}
	return result, nil
}
