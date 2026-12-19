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
	"strconv"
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
	guidedChannel = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9.-]{0,62}$")
	instanceName  = regexp.MustCompile("^[a-z0-9]+[a-z0-9-]*[.][a-z0-9]+$")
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
		Type, IssuerURL, OIDCConfigID, Channel string
		HostedCluster                          struct {
			Platform struct {
				AWS struct {
					Region              string
					CloudProviderConfig struct {
						VPC    string
						Subnet struct{ ID string }
					}
					RolesRef map[string]string
				}
			}
		}
		NodePool struct {
			ClusterName string
			Replicas    int
			Platform    struct {
				AWS struct {
					InstanceType, InstanceProfile string
					Subnet                        struct{ ID string }
				}
			}
		}
	}
	Status struct {
		Phase      string
		Conditions []struct{ Type, Status, Reason, Message string }
	}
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
	if _, err := cliPath(); err != nil {
		return guidedResult{}, err
	}
	if in.Step == "account" {
		return verified("The console verified this caller with AWS STS. ROSA will use the same credentials.", e.s.ARN), nil
	}
	if !clusterLabel.MatchString(in.Name) || !guidedChannel.MatchString(in.Channel) {
		return guidedResult{}, errors.New("use a lowercase cluster name starting with a letter (up to 18 characters) and choose an available channel")
	}
	switch in.Step {
	case "configuration":
		if err := e.checkChannel(ctx, in.Channel); err != nil {
			return guidedResult{}, err
		}
		resource, err := e.resource(ctx, "clusters", in.Name)
		if err != nil {
			return guidedResult{}, err
		}
		if resource != nil && resource.Metadata.UID != in.ClusterUID {
			return guidedResult{}, errors.New("this cluster name is already in use. Choose a different name")
		}
		return verified("Name and channel checked in " + e.s.Region + "."), nil
	case "oidc":
		return e.checkOIDC(ctx, in)
	case "roles":
		return e.checkRoles(ctx, in)
	case "network":
		return e.checkNetwork(ctx, in)
	case "cluster":
		return e.checkCluster(ctx, in)
	case "pool", "access":
		return e.checkPool(ctx, in)
	default:
		return guidedResult{}, errors.New("unknown step")
	}
}

func (e *guidedEnvironment) checkChannel(ctx context.Context, channel string) error {
	var list struct{ Items []struct{ Name string } }
	_, err := e.get(ctx, "channels", &list)
	if err != nil {
		return err
	}
	for _, item := range list.Items {
		if item.Name == channel {
			return nil
		}
	}
	return errors.New("channel unavailable for this account. Refresh the list or check PrivateUpgradeChannels access")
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
func (e *guidedEnvironment) cliLookup(ctx context.Context, kind, name, uid string) error {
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
	if conf.Metadata.Labels["seaplane.io/claimed-by-cluster-uid"] != "" || conf.Spec.Type != "managed" || conf.Status.Phase == "Error" {
		return guidedResult{}, errors.New("select an unclaimed managed OIDC config without errors")
	}
	if err = e.cliLookup(ctx, "oidc_configs", in.OIDC, conf.Metadata.UID); err != nil {
		return guidedResult{}, err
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

func (e *guidedEnvironment) checkCluster(ctx context.Context, in guidedInput) (guidedResult, error) {
	item, err := e.resource(ctx, "clusters", in.Name)
	if err != nil {
		return guidedResult{}, err
	}
	if item != nil {
		if err := e.matchCluster(in, item); err != nil {
			return guidedResult{}, err
		}
		return guidedResult{Ready: true, UID: item.Metadata.UID, Message: "Cluster accepted. You can add workers while it provisions.", Details: []string{"Phase · " + item.Status.Phase}}, nil
	}
	if in.ClusterUID != "" || in.Step != "cluster" {
		return guidedResult{}, errors.New("the original cluster is missing. Refresh the cluster inventory")
	}
	if err := e.checkChannel(ctx, in.Channel); err != nil {
		return guidedResult{}, err
	}
	roles, err := e.checkRoles(ctx, in)
	if err != nil {
		return guidedResult{}, err
	}
	if !roles.Ready {
		return guidedResult{}, errors.New("verify your operator roles first")
	}
	net, err := e.checkNetwork(ctx, in)
	if err != nil {
		return guidedResult{}, err
	}
	if !net.Ready || net.VPC != in.VPC || net.Subnet != in.Subnet {
		return guidedResult{}, errors.New("your network changed. Verify the private subnet again")
	}
	result := e.create("Create cluster", "Creates a hosted control plane. Workers are a separate step.", "cluster", "--cluster-name", in.Name, "--region", e.s.Region, "--hosted-cp", "--channel", in.Channel, "--operator-roles-prefix", in.Prefix, "--oidc-config-id", in.OIDCUID, "--subnet-id", in.Subnet, "--yes")
	result.Details = []string{in.Channel, in.OIDC, in.Prefix, in.VPC, in.Subnet}
	return result, nil
}

func (e *guidedEnvironment) matchCluster(in guidedInput, item *guidedResource) error {
	platform := item.Spec.HostedCluster.Platform.AWS
	network := platform.CloudProviderConfig
	if (in.ClusterUID != "" && item.Metadata.UID != in.ClusterUID) || item.Spec.OIDCConfigID != in.OIDCUID ||
		item.Spec.Channel != in.Channel || network.VPC != in.VPC || network.Subnet.ID != in.Subnet ||
		platform.Region != e.s.Region || in.OIDCUID == "" || !rolePrefix.MatchString(in.Prefix) {
		return errors.New("a cluster with this name has different settings or a different UID. Inspect it before continuing")
	}
	suffixes, err := roleSuffixes()
	if err != nil {
		return err
	}
	for field, suffix := range suffixes {
		if platform.RolesRef[field] != "arn:aws:iam::"+e.s.Account+":role/"+in.Prefix+"-"+suffix {
			return fmt.Errorf("cluster role %s differs from the selected role set", field)
		}
	}
	return nil
}

func (e *guidedEnvironment) checkPool(ctx context.Context, in guidedInput) (guidedResult, error) {
	if !resourceLabel.MatchString(in.Pool) || in.Pool[0] < 'a' || !instanceName.MatchString(in.Instance) || in.Replicas < 1 || in.Replicas > 100 || !subnetID.MatchString(in.Subnet) || in.ClusterUID == "" {
		return guidedResult{}, errors.New("check the cluster, worker name, instance type, subnet and replica count (1–100)")
	}
	cluster, err := e.resource(ctx, "clusters", in.Name)
	if err != nil {
		return guidedResult{}, err
	}
	if cluster == nil {
		return guidedResult{}, errors.New("cluster no longer exists")
	}
	if err := e.matchCluster(in, cluster); err != nil {
		return guidedResult{}, err
	}
	pool, err := e.resource(ctx, "nodepools", in.Name+"."+in.Pool)
	if err != nil {
		return guidedResult{}, err
	}
	if pool == nil {
		if in.Step == "access" {
			return guidedResult{}, errors.New("worker pool not found. Return to Machine pool and refresh")
		}
		if err := e.cliLookup(ctx, "clusters", in.Name, in.ClusterUID); err != nil {
			return guidedResult{}, err
		}
		result := e.create("Create machine pool", "EC2 charges apply when instances start.", "machinepool", "--cluster", in.ClusterUID, "--name", in.Pool, "--replicas", strconv.Itoa(in.Replicas), "--instance-type", in.Instance, "--subnet", in.Subnet, "--region", e.s.Region, "--yes")
		result.UID = in.ClusterUID
		return result, nil
	}
	np := pool.Spec.NodePool
	if (in.PoolUID != "" && pool.Metadata.UID != in.PoolUID) || pool.Metadata.Labels["seaplane.io/cluster-uid"] != in.ClusterUID ||
		np.Platform.AWS.InstanceProfile != in.Prefix+"-"+workerSuffix || np.Platform.AWS.Subnet.ID != in.Subnet ||
		np.Platform.AWS.InstanceType != in.Instance || np.Replicas != in.Replicas {
		return guidedResult{}, errors.New("this pool exists with different settings. Review it in the cluster or choose another name")
	}
	result := verified("Machine pool accepted.", "Control plane · "+cluster.Status.Phase, "Machine pool · "+pool.Status.Phase)
	result.UID = pool.Metadata.UID
	if in.Step == "access" {
		result.Ready = cluster.Status.Phase == "Ready"
		result.Message = "The control plane is still provisioning. Refresh for status."
		for _, c := range cluster.Status.Conditions {
			if c.Status == "False" && (c.Type == "ValidConfiguration" || c.Type == "SupportedHostedCluster") {
				result.Ready = false
				result.Message = "Check the cluster conditions before continuing."
				result.Details = append(result.Details, c.Type+" · "+c.Reason+" "+c.Message)
			}
		}
		if result.Ready {
			path, err := cliPath()
			if err != nil {
				return guidedResult{}, err
			}
			result.Message = "The control plane is ready. Use the same AWS identity for cluster access."
			result.Command = accessCommand(e.s, path, in.Name)
		}
	}
	return result, nil
}
