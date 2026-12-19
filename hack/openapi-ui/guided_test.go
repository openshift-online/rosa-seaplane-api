package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func TestGuidedStepGate(t *testing.T) {
	var calls atomic.Int32
	target, _ := url.Parse("https://platform.example")
	s := session{Host: "127.0.0.1:8282", Token: "secret", Target: target}
	s.guided = newGuidedServer(s, aws.Config{}, nil)
	var changed atomic.Bool
	s.guided.inspect = func(_ context.Context, in guidedInput) (guidedResult, error) {
		return guidedResult{args: []string{"create", "network"}, Details: []string{fmt.Sprint(changed.Load())}}, nil
	}
	s.guided.execute = func(_ context.Context, args []string, w io.Writer) error {
		calls.Add(1)
		if !slices.Equal(args, []string{"create", "network"}) {
			return fmt.Errorf("unexpected command %v", args)
		}
		_, err := io.WriteString(w, "created")
		return err
	}
	h := s.handler("", nil)
	req := func(method, path, body, token string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+s.Host+"/local/guided/"+path, strings.NewReader(body))
		r.Header.Set("X-OpenAPI-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	req("POST", "run", "{}", "", 403)
	req("POST", "check", `{"args":["delete","cluster"]}`, s.Token, 400)
	req("POST", "run", `{"ticket":"bogus"}`, s.Token, 409)
	req("GET", "run", "", s.Token, 405)
	for _, alter := range []bool{false, true} {
		before := calls.Load()
		var review guidedResult
		text := req("POST", "check", `{"step":"network"}`, s.Token, 200)
		if err := json.Unmarshal([]byte(text), &review); err != nil || review.Ticket == "" || review.Command != "rosa create network" || calls.Load() != before {
			t.Fatalf("review %s", text)
		}
		changed.Store(alter)
		body := fmt.Sprintf(`{"ticket":%q}`, review.Ticket)
		req("POST", "run", body, s.Token, 200)
		req("POST", "run", body, s.Token, 409)
		deadline := time.Now().Add(2 * time.Second)
		var job guidedJob
		for !job.Done && time.Now().Before(deadline) {
			raw := req("GET", "status?ticket="+review.Ticket, "", s.Token, 200)
			if err := json.Unmarshal([]byte(raw), &job); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		if !job.Done || calls.Load() != 1 || (!alter && job.Output != "created") || (alter && job.Error == "") {
			t.Fatalf("unexpected job %#v", job)
		}
	}
}

func TestGuidedCLIIsolation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "rosa")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
set -eu
test "$#" = 2 && test "$1" = create && test "$2" = 'literal ; value' || exit 2
test -z "${AWS_PROFILE:-}" && test -z "${AWS_ENDPOINT_URL:-}" && test "$AWS_REGION" = us-east-1 || exit 3
test "$OCM_CONFIG" = "$HOME/ocm.json" && test . -ef "$HOME" || exit 4
echo "$AWS_ACCESS_KEY_ID $AWS_SECRET_ACCESS_KEY $AWS_SESSION_TOKEN"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROSA_CLI_BIN", bin)
	t.Setenv("AWS_PROFILE", "other")
	t.Setenv("AWS_ENDPOINT_URL", "https://example.invalid")
	var output strings.Builder
	keys := aws.Credentials{AccessKeyID: "key-id", SecretAccessKey: "key-secret", SessionToken: "key-session"}
	if err := runRosa(t.Context(), []string{"create", "literal ; value"}, "us-east-1", keys, &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != "[redacted] [redacted] [redacted]\n" {
		t.Fatal("expected credentials to be redacted")
	}
	output.Reset()
	w := cliOutput{w: &output, keys: keys}
	_, _ = w.Write([]byte(strings.Repeat("x", 8190) + "key"))
	_, _ = w.Write([]byte("-session\nkey-"))
	_, _ = w.Write([]byte("secret\n"))
	if strings.Contains(output.String(), "key") {
		t.Fatal("partial credential in output")
	}
}

type guidedTransport func(*http.Request) (*http.Response, error)

func (f guidedTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func guidedFixture(t *testing.T, data map[string]string) *guidedEnvironment {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROSA_CLI_BIN", bin)
	target, _ := url.Parse("https://api.example")
	tr := guidedTransport(func(r *http.Request) (*http.Response, error) {
		key := r.URL.Path
		if r.URL.Host != "api.example" {
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			key = r.Form.Get("Action")
			if !strings.HasPrefix(key, "Describe") && !strings.HasPrefix(key, "Get") && !strings.HasPrefix(key, "List") {
				return nil, fmt.Errorf("unexpected AWS write %s", key)
			}
		} else if r.Method != "GET" {
			return nil, fmt.Errorf("unexpected API write %s", r.Method)
		}
		body, ok := data[key]
		code := 200
		if !ok {
			code = 404
		}
		if strings.HasPrefix(body, "<ErrorResponse>") {
			code = 400
		}
		return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	cfg := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("key", "secret", ""), HTTPClient: &http.Client{Transport: tr}}
	return newGuidedEnvironment(session{Target: target, Account: "123456789012", Region: cfg.Region}, cfg, tr)
}

func TestGuidedOIDCRecovery(t *testing.T) {
	data := map[string]string{}
	env := guidedFixture(t, data)
	in := guidedInput{Step: "oidc", Name: "demo", Channel: "candidate-5.1", OIDC: "demo-oidc"}
	inspect := func(want string) {
		t.Helper()
		got, err := env.inspect(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if !got.Ready || len(got.args) > 0 || got.UID != "uid-1" {
				t.Fatal(got)
			}
			return
		}
		if len(got.args) < 2 || got.args[1] != want || !slices.Contains(got.args, "https://api.example") {
			t.Fatal(got)
		}
	}
	inspect("oidc-config")
	oidc := `{"metadata":{"name":"demo-oidc","uid":"uid-1"},"spec":{"type":"managed","issuerUrl":"https://issuer.example/a"}}`
	data["/api/v0/oidc_configs/demo-oidc"] = oidc
	data["/api/v0/oidc_configs"] = `{"items":[` + oidc + `]}`
	data["GetOpenIDConnectProvider"] = `<ErrorResponse><Error><Code>NoSuchEntity</Code><Message>missing</Message></Error></ErrorResponse>`
	inspect("oidc-provider")
	data["GetOpenIDConnectProvider"] = `<GetOpenIDConnectProviderResponse><GetOpenIDConnectProviderResult><ClientIDList><member>openshift</member></ClientIDList></GetOpenIDConnectProviderResult></GetOpenIDConnectProviderResponse>`
	inspect("")
	in.OIDCUID = "other"
	if _, err := env.inspect(t.Context(), in); err == nil {
		t.Fatal("replaced config accepted")
	}
}

func TestGuidedPrivateSubnetsAndStack(t *testing.T) {
	main := ec2types.RouteTable{Associations: []ec2types.RouteTableAssociation{{Main: aws.Bool(true)}}, Routes: []ec2types.Route{{GatewayId: aws.String("igw-example")}}}
	private := ec2types.RouteTable{Associations: []ec2types.RouteTableAssociation{{SubnetId: aws.String("subnet-b")}}, Routes: []ec2types.Route{{NatGatewayId: aws.String("nat-example")}}}
	tables := []ec2types.RouteTable{main, private}
	if privateSubnet(tables, "subnet-a") || !privateSubnet(tables, "subnet-b") || privateSubnet(nil, "subnet-b") {
		t.Fatal("incorrect subnet classification")
	}
	data := map[string]string{"DescribeStacks": `<ErrorResponse><Error><Code>ValidationError</Code><Message>Stack demo-net does not exist</Message></Error></ErrorResponse>`}
	env := guidedFixture(t, data)
	in := guidedInput{Step: "network", Name: "demo", Channel: "candidate-5.1", Stack: "demo-net"}
	result, err := env.inspect(t.Context(), in)
	if err != nil || !slices.Contains(result.args, "ClusterName=demo") || !slices.Contains(result.args, "Name=demo-net") {
		t.Fatalf("%v %v", result, err)
	}
	data["DescribeStacks"] = `<DescribeStacksResponse><DescribeStacksResult><Stacks><member><StackStatus>CREATE_IN_PROGRESS</StackStatus></member></Stacks></DescribeStacksResult></DescribeStacksResponse>`
	result, err = env.inspect(t.Context(), in)
	if err != nil || result.Ready || result.args != nil {
		t.Fatalf("in-progress stack was not protected %v %v", result, err)
	}
}

func TestGuidedTrustAndNames(t *testing.T) {
	doc := `{"Statement":[{"Effect":"Allow","Principal":{"Federated":"arn:issuer"},"Action":"sts:AssumeRoleWithWebIdentity"}]}`
	if !trustMatches(url.PathEscape(doc), "arn:issuer", false) || trustMatches(doc, "arn:other", false) || trustMatches(doc, "arn:issuer", true) {
		t.Fatal("trust principal mismatch")
	}
	env := guidedFixture(t, map[string]string{})
	for _, in := range []guidedInput{
		{Step: "cluster", Name: "--debug"}, {Step: "unknown", Name: "demo"}, {Step: "oidc", Name: "demo", OIDC: "../secret"},
		{Step: "network", Name: "demo", Stack: "test;echo"}, {Step: "roles", Name: "demo", Prefix: "-invalid"},
	} {
		in.Channel = "candidate-5.1"
		if _, err := env.inspect(t.Context(), in); err == nil {
			t.Fatalf("accepted %#v", in)
		}
	}
	if !issuerName("my.config") || issuerName("x//y") {
		t.Fatal("invalid OIDC name check")
	}
}

func TestGuidedWorkerAndAccess(t *testing.T) {
	data := map[string]string{}
	env := guidedFixture(t, data)
	env.s.Profile = "my profile"
	t.Setenv("AWS_CONFIG_FILE", "/tmp/dev config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/tmp/dev creds")
	in := guidedInput{Step: "pool", Name: "demo", Channel: "candidate-5.1", Prefix: "demo", OIDCUID: "oidc1",
		VPC: "vpc-12345678", Subnet: "subnet-12345678", ClusterUID: "cluster1", Pool: "workers", Instance: "m5.xlarge", Replicas: 2}

	suffixes, err := roleSuffixes()
	if err != nil {
		t.Fatal(err)
	}
	for name, suffix := range suffixes {
		suffixes[name] = "arn:aws:iam::123456789012:role/demo-" + suffix
	}
	roles, err := json.Marshal(suffixes)
	if err != nil {
		t.Fatal(err)
	}
	cluster := `{"metadata":{"name":"demo","uid":"cluster1"},"spec":{"oidcConfigId":"oidc1","channel":"candidate-5.1","hostedCluster":{"platform":{"aws":{"region":"us-east-1","cloudProviderConfig":{"vpc":"vpc-12345678","subnet":{"id":"subnet-12345678"}},"rolesRef":` + string(roles) + `}}}},"status":{"phase":"Ready"}}`
	const clusterPath = "/api/v0/clusters/demo"
	const poolPath = "/api/v0/nodepools/demo.workers"
	data[clusterPath] = cluster
	data["/api/v0/clusters"] = `{"items":[` + cluster + `]}`
	result, err := env.inspect(t.Context(), in)
	if err != nil || len(result.args) < 4 || result.args[1] != "machinepool" || result.args[3] != "cluster1" {
		t.Fatalf("unexpected pool preview %v %v", result, err)
	}

	pool := `{"metadata":{"name":"demo.workers","uid":"pool1","labels":{"seaplane.io/cluster-uid":"cluster1"}},"spec":{"nodePool":{"replicas":2,"platform":{"aws":{"instanceType":"m5.xlarge","instanceProfile":"demo-ROSA-Worker-Role","subnet":{"id":"subnet-12345678"}}}}}}`
	data[poolPath] = pool
	in.Step, in.PoolUID = "access", "pool1"
	result, err = env.inspect(t.Context(), in)
	if err != nil || !result.Ready || !strings.Contains(result.Command, "create kubeconfig --cluster demo") ||
		!strings.Contains(result.Command, "--profile 'my profile'") || !strings.Contains(result.Command, "export AWS_CONFIG_FILE='/tmp/dev config'") ||
		!strings.Contains(result.Command, "oc --kubeconfig kubeconfig.demo get nodes") || len(result.args) != 0 {
		t.Fatalf("unexpected access guidance %v %v", result, err)
	}
	for _, tc := range []struct{ path, original string }{
		{clusterPath, "demo-node-pool-management"}, {clusterPath, "us-east-1"}, {clusterPath, "cluster1"},
		{poolPath, "pool1"}, {poolPath, "cluster1"}, {poolPath, "demo-ROSA-Worker-Role"},
	} {
		saved := data[tc.path]
		data[tc.path] = strings.Replace(saved, tc.original, "replaced", 1)
		if _, err := env.inspect(t.Context(), in); err == nil {
			t.Errorf("accepted changed %s", tc.original)
		}
		data[tc.path] = saved
	}
}
