package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// One console process has one AWS identity and one Platform API target.
type clusterShell struct {
	platform        *url.URL
	profile, region string
	signer, guest   http.RoundTripper
	mu              sync.Mutex
	sessions        map[string]*login
}

type login struct {
	mu                  sync.Mutex
	Token               string
	ExpirationTimestamp time.Time
	catalog             []resource
}

type shellRequest struct {
	Cluster, UID, Namespace, Command string
}

type result struct {
	Text      string        `json:"text,omitempty"`
	Resources []resource    `json:"resources,omitempty"`
	Table     *printedTable `json:"table,omitempty"`
	Resource  string        `json:"resource,omitempty"`
	Wide      bool          `json:"wide,omitempty"`
	All       bool          `json:"all,omitempty"`
	More      bool          `json:"more,omitempty"`
	Notice    string        `json:"notice,omitempty"`
}

func (s *clusterShell) serve(w http.ResponseWriter, r *http.Request) {
	var input shellRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || json.Unmarshal(body, &input) != nil || !dnsLabel.MatchString(input.Cluster) || input.UID == "" {
		http.Error(w, "Invalid cluster or command.", http.StatusBadRequest)
		return
	}
	cmd, err := parseCommand(input.Command, input.Namespace)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	output, err := s.run(ctx, input, cmd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, output)
}

// Use RoundTrip directly so neither AWS signatures nor bearer tokens follow redirects.
func send(transport http.RoundTripper, req *http.Request) ([]byte, int, error) {
	if transport == nil {
		transport = http.DefaultTransport
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return nil, 0, err
	}
	defer closeResponse(res)
	const maxSize = 8 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > maxSize {
		return nil, 0, errors.New("response exceeds 8 MiB. Narrow the query by name, namespace or label")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var status struct{ Message string }
		if err := json.Unmarshal(data, &status); err != nil || status.Message == "" {
			return nil, res.StatusCode, fmt.Errorf("HTTP %d", res.StatusCode)
		}
		return nil, res.StatusCode, fmt.Errorf("HTTP %d %s", res.StatusCode, status.Message)
	}
	return data, res.StatusCode, nil
}

func (s *clusterShell) platformRequest(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, s.platform.JoinPath("api/v0/clusters", path).String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	data, code, err := send(s.signer, req)
	if err != nil {
		if method == http.MethodGet && code == 403 {
			return fmt.Errorf("cannot read the cluster. Check your DescribeCluster grant: %w", err)
		}
		if method == http.MethodPost && code == 403 {
			return fmt.Errorf("cluster login denied. Check the IAM identity and ClusterAuthenticate grant: %w", err)
		}
		return fmt.Errorf("request to Platform API failed: %w", err)
	}
	return json.Unmarshal(data, out)
}

type endpoint struct {
	Host string
	Port int
}

func (ep endpoint) origin(domain string) (string, error) {
	host := strings.ToLower(ep.Host)
	if host == "" {
		return "", errors.New("this cluster has no control plane endpoint yet")
	}
	// Seaplane renders api.<hosted cluster name>.<assigned base domain>.
	if domain == "" {
		return "", errors.New("the cluster has no assigned base domain yet")
	}
	name, ok := strings.CutSuffix(strings.TrimPrefix(host, "api."), "."+strings.ToLower(domain))
	if !ok || !strings.HasPrefix(host, "api.") || !dnsLabel.MatchString(name) {
		return "", errors.New("unexpected hosted API hostname")
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return "", errors.New("invalid hosted API hostname")
		}
	}
	if ep.Port == 0 {
		ep.Port = 6443
	}
	if ep.Port < 1 || ep.Port > 65535 {
		return "", errors.New("invalid hosted API port")
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(ep.Port)), nil
}

func (s *clusterShell) session(uid, origin string) *login {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = make(map[string]*login)
	}
	key := uid + "@" + origin
	if s.sessions[key] == nil {
		s.sessions[key] = &login{}
	}
	return s.sessions[key]
}

func (s *clusterShell) run(ctx context.Context, input shellRequest, c command) (result, error) {
	var cluster struct {
		Metadata struct {
			UID               string
			DeletionTimestamp *time.Time
		}
		Status struct {
			ControlPlaneEndpoint endpoint
			BaseDomain           string
		}
	}
	// The browser supplies a selection, never an address or credential.
	if err := s.platformRequest(ctx, "GET", input.Cluster, &cluster); err != nil {
		return result{}, err
	}
	if cluster.Metadata.UID != input.UID || cluster.Metadata.DeletionTimestamp != nil {
		return result{}, errors.New("cluster changed or is being deleted. Refresh the cluster list")
	}
	origin, err := cluster.Status.ControlPlaneEndpoint.origin(cluster.Status.BaseDomain)
	if err != nil {
		return result{}, err
	}
	// Showing terminal instructions requires no guest token or subprocess.
	if c.verb == "connect" {
		return s.terminal(input.Cluster)
	}
	state := s.session(input.UID, origin)
	state.mu.Lock()
	defer state.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if state.Token == "" || time.Until(state.ExpirationTimestamp) < time.Minute {
			var token struct {
				Token               string
				ExpirationTimestamp time.Time
			}
			if err := s.platformRequest(ctx, "POST", input.Cluster+"/token", &token); err != nil {
				return result{}, err
			}
			if token.Token == "" || !time.Now().Before(token.ExpirationTimestamp) {
				return result{}, errors.New("invalid or expired cluster login")
			}
			state.Token, state.ExpirationTimestamp = token.Token, token.ExpirationTimestamp
			state.catalog = nil
		}
		k := guestClient{ctx, origin, s.guest, state}
		out, err := k.execute(c)
		if !errors.Is(err, errUnauthorized) {
			return out, err
		}
		state.Token = ""
	}
	return result{}, errUnauthorized
}

// Only the user’s terminal runs this snippet. Shared profiles live in
// temporary files owned by the launcher and must persist for the exec plugin.
func (s *clusterShell) terminal(name string) (result, error) {
	path, err := cliPath()
	var notice string
	if err != nil {
		path = "./bin/rosa-seaplane-v2"
		notice = "Set ROSA_CLI_BIN to your seaplane-v2 ROSA executable and restart the console, or replace ./bin/rosa-seaplane-v2 below with its absolute path."
	}
	lines := []string{"("}
	for _, key := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		if path := os.Getenv(key); path != "" {
			abs, err := filepath.Abs(path)
			if err != nil {
				return result{}, fmt.Errorf("cannot resolve %s. Restart the console with an absolute path", key)
			}
			lines = append(lines, "  export "+key+"="+displayCommand([]string{abs}))
		}
	}
	cmd := displayCommand([]string{path, "create", "kubeconfig", "--cluster", name, "--seaplane-url", s.platform.String(), "--region", s.region, "--profile", s.profile})
	lines = append(lines,
		"  KUBECONFIG=$(mktemp) || exit 1",
		"  export KUBECONFIG",
		`  trap 'rm -f -- "$KUBECONFIG"' EXIT`,
		"  "+cmd+` > "$KUBECONFIG" || exit 1`,
		`  "${SHELL:-/bin/sh}" -i`,
		")")
	return result{Text: strings.Join(lines, "\n"), Notice: notice}, nil
}

var errUnauthorized = errors.New("the Kubernetes API rejected the cluster token")

type guestClient struct {
	ctx       context.Context
	origin    string
	transport http.RoundTripper
	*login
}

func (k guestClient) request(path string, query url.Values, accept string) ([]byte, error) {
	method := "GET"
	var body io.Reader
	// This identity review is non-persistent. No user-provided request bodies.
	if path == "/apis/authentication.k8s.io/v1/selfsubjectreviews" {
		method = "POST"
		body = bytes.NewBufferString(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`)
	}
	req, err := http.NewRequestWithContext(k.ctx, method, k.origin+path, body)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Authorization", "Bearer "+k.Token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	data, code, err := send(k.transport, req)
	switch code {
	case 401:
		return nil, errUnauthorized
	case 403:
		return nil, fmt.Errorf("request denied by Kubernetes RBAC: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("request to Kubernetes API failed: %w", err)
	}
	return data, nil
}
