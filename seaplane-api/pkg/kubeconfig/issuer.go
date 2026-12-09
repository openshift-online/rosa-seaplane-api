// Package kubeconfig calls the management-cluster helper that turns HyperShift's
// admin kubeconfig into a one-hour service-account kubeconfig.
//
// Temporary: remove this package when creators authenticate with their own AWS identity.
package kubeconfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// mintTimeout bounds the signed call to the management cluster. It stays inside
// the platform API's default 30s write timeout so a stalled minter returns an error.
var mintTimeout = 25 * time.Second

// Issuer asks one management cluster to mint a kubeconfig.
type Issuer interface {
	Issue(ctx context.Context, managementCluster, namespace, secretName string) (string, error)
}

type mintRequest struct {
	Namespace string `json:"namespace"`
	Secret    string `json:"secret"`
}

type mintResponse struct {
	Kubeconfig string `json:"kubeconfig"`
}

// ParseMinters reads MC_ID=https://function-url pairs separated by commas.
func ParseMinters(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, endpoint, ok := strings.Cut(part, "=")
		id = strings.TrimSpace(id)
		endpoint = strings.TrimSpace(endpoint)
		if !ok || id == "" || endpoint == "" {
			return nil, fmt.Errorf("kubeconfig minter %q must be id=url", part)
		}
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return nil, fmt.Errorf("kubeconfig minter %q must be an https URL", id)
		}
		out[id] = strings.TrimRight(endpoint, "/")
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("KUBECONFIG_MINTERS is empty")
	}
	return out, nil
}

// NewSigV4Issuer signs mint requests with the API's AWS credentials.
// Function URLs authenticate with the lambda service name.
func NewSigV4Issuer(cfg aws.Config, endpoints map[string]string, client *http.Client) (Issuer, error) {
	if cfg.Credentials == nil {
		return nil, fmt.Errorf("AWS credentials are required to call a kubeconfig minter")
	}
	if cfg.Region == "" {
		return nil, fmt.Errorf("AWS region is required to call a kubeconfig minter")
	}
	if client == nil {
		client = http.DefaultClient
	}
	copied := make(map[string]string, len(endpoints))
	for id, endpoint := range endpoints {
		copied[id] = endpoint
	}
	return &sigV4Issuer{
		endpoints: copied,
		client:    client,
		creds:     cfg.Credentials,
		region:    cfg.Region,
		now:       time.Now,
	}, nil
}

type sigV4Issuer struct {
	endpoints map[string]string
	client    *http.Client
	creds     aws.CredentialsProvider
	region    string
	now       func() time.Time
}

func (s *sigV4Issuer) Issue(ctx context.Context, managementCluster, namespace, secretName string) (string, error) {
	endpoint, ok := s.endpoints[managementCluster]
	if !ok {
		return "", fmt.Errorf("no kubeconfig minter configured for management cluster %s", managementCluster)
	}
	ctx, cancel := context.WithTimeout(ctx, mintTimeout)
	defer cancel()
	payload, err := json.Marshal(mintRequest{Namespace: namespace, Secret: secretName})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/api/v0/kubeconfig-mint", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	sum := sha256.Sum256(payload)
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return "", fmt.Errorf("retrieve AWS credentials: %w", err)
	}
	if err := v4.NewSigner().SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "lambda", s.region, s.now()); err != nil {
		return "", fmt.Errorf("sign kubeconfig mint request: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("call kubeconfig minter: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("read kubeconfig minter response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("kubeconfig minter returned %d", resp.StatusCode)
	}
	var parsed mintResponse
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.Kubeconfig == "" {
		return "", fmt.Errorf("kubeconfig minter returned an empty kubeconfig")
	}
	return parsed.Kubeconfig, nil
}
