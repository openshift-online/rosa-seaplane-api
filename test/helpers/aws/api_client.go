package aws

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
	"regexp"
	"strings"
	"time"

	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
)

// SHA256 of empty string (for GET/empty body). Used for SigV4 payload hash.
const emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	awsRegionPattern = `[a-z]{2}(?:-[a-z]+)+-[0-9]+`
	dnsLabelPattern  = `[a-z0-9](?:[a-z0-9-]*[a-z0-9])?`
)

var (
	executeAPIHost = regexp.MustCompile(`^` + dnsLabelPattern + `\.execute-api\.(` + awsRegionPattern + `)\.amazonaws\.com(?:\.cn)?$`)
	rosaAPIHost    = regexp.MustCompile(`^api\.(` + awsRegionPattern + `)(?:-` + dnsLabelPattern + `)?\.` + dnsLabelPattern + `\.rosa\.devshift\.(?:net|org)$`)
)

func apiGatewayRegionFromURL(baseURL string) string {
	endpoint, err := url.Parse(baseURL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(endpoint.Hostname()), ".")
	if match := executeAPIHost.FindStringSubmatch(host); match != nil {
		region := match[1]
		if strings.HasPrefix(region, "cn-") != strings.HasSuffix(host, ".com.cn") {
			return ""
		}
		return region
	}
	if match := rosaAPIHost.FindStringSubmatch(host); match != nil {
		return match[1]
	}
	return ""
}

// APIClient provides methods for making requests to the ROSA API
type APIClient struct {
	baseURL    string
	httpClient *http.Client
	CallerARN  string
	AWSProfile string
}

// APIResponse wraps an HTTP response with convenience methods
type APIResponse struct {
	StatusCode int
	Body       []byte
	Headers    http.Header
}

// NewAPIClient creates a new API client
func NewAPIClient(baseURL string) *APIClient {
	return &APIClient{
		baseURL:    baseURL,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// DoContext performs an HTTP request with the given context. When baseURL is an API Gateway URL, the request is signed with SigV4 using default AWS credentials.
func (c *APIClient) DoContext(ctx context.Context, method, path string, body interface{}, accountID string) (*APIResponse, error) {
	var bodyBytes []byte
	var bodyReader io.Reader
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal body: %w", err)
		}
		bodyReader = bytes.NewReader(bodyBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if accountID != "" {
		req.Header.Set("X-Amz-Account-Id", accountID)
	}
	if c.CallerARN != "" {
		req.Header.Set("X-Amz-Caller-Arn", c.CallerARN)
	}

	// Sign with SigV4 when targeting API Gateway (avoids 403 Missing Authentication Token)
	if region := apiGatewayRegionFromURL(c.baseURL); region != "" {
		var loadOpts []func(*config.LoadOptions) error
		if c.AWSProfile != "" {
			loadOpts = append(loadOpts, config.WithSharedConfigProfile(c.AWSProfile))
		}
		cfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
		if err != nil {
			return nil, fmt.Errorf("loading AWS config for SigV4: %w", err)
		}
		creds, err := cfg.Credentials.Retrieve(ctx)
		if err != nil {
			return nil, fmt.Errorf("retrieving AWS credentials for SigV4: %w", err)
		}
		payloadHash := emptyPayloadHash
		if len(bodyBytes) > 0 {
			sum := sha256.Sum256(bodyBytes)
			payloadHash = hex.EncodeToString(sum[:])
		}
		signer := v4.NewSigner()
		if err := signer.SignHTTP(ctx, creds, req, payloadHash, "execute-api", region, time.Now()); err != nil {
			return nil, fmt.Errorf("signing request with SigV4: %w", err)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	return &APIResponse{
		StatusCode: resp.StatusCode,
		Body:       respBody,
		Headers:    resp.Header,
	}, nil
}

// Get performs a GET request
func (c *APIClient) Get(path, accountID string) (*APIResponse, error) {
	return c.Do(http.MethodGet, path, nil, accountID)
}

// Post performs a POST request
func (c *APIClient) Post(path string, body interface{}, accountID string) (*APIResponse, error) {
	return c.Do(http.MethodPost, path, body, accountID)
}

// Put performs a PUT request
func (c *APIClient) Put(path string, body interface{}, accountID string) (*APIResponse, error) {
	return c.Do(http.MethodPut, path, body, accountID)
}

// Patch performs a PATCH request
func (c *APIClient) Patch(path string, body interface{}, accountID string) (*APIResponse, error) {
	return c.Do(http.MethodPatch, path, body, accountID)
}

// Do performs an HTTP request with a background context. When baseURL is an API Gateway URL, the request is signed with SigV4 using default AWS credentials.
func (c *APIClient) Do(method, path string, body interface{}, accountID string) (*APIResponse, error) {
	return c.DoContext(context.Background(), method, path, body, accountID)
}

// Delete performs a DELETE request
func (c *APIClient) Delete(path, accountID string) (*APIResponse, error) {
	return c.DeleteContext(context.Background(), path, accountID)
}

// DeleteContext performs a DELETE request with the given context
func (c *APIClient) DeleteContext(ctx context.Context, path, accountID string) (*APIResponse, error) {
	return c.DoContext(ctx, http.MethodDelete, path, nil, accountID)
}

// JSON parses the response body as JSON
func (r *APIResponse) JSON() (map[string]interface{}, error) {
	var result map[string]interface{}
	if err := json.Unmarshal(r.Body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// JSONArray parses the response body as a JSON array
func (r *APIResponse) JSONArray() ([]map[string]interface{}, error) {
	var result []map[string]interface{}
	if err := json.Unmarshal(r.Body, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// CheckReady checks if the service is ready
func (c *APIClient) CheckReady() error {
	resp, err := c.Get("/api/v0/ready", "")
	if err != nil {
		return err
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("service not ready: status %d", resp.StatusCode)
	}

	return nil
}
