/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package oidc

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // SHA-1 required by AWS IAM OIDC provider API contract
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/smithy-go"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
)

func TestSecretName(t *testing.T) {
	got := SecretName("123456789012", "my-config")
	want := "/seaplane/oidc/123456789012/my-config/signing-key"
	if got != want {
		t.Errorf("expected %q, got %q", want, got)
	}

	// Different accounts must not collide on the same configID.
	if SecretName("111111111111", "my-config") == SecretName("222222222222", "my-config") {
		t.Error("expected SecretName to be account-scoped, got the same path for two different accounts")
	}
}

func rsaKeyPEM(t *testing.T, bits int) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
}

func TestValidateRSAPrivateKey(t *testing.T) {
	t.Run("accepts a key at the minimum size", func(t *testing.T) {
		if _, err := SigningKeyPEM(rsaKeyPEM(t, minKeyBits)); err != nil {
			t.Errorf("expected no error, got %v", err)
		}
	})

	t.Run("rejects a key below the minimum size", func(t *testing.T) {
		if _, err := SigningKeyPEM(rsaKeyPEM(t, 1024)); err == nil {
			t.Error("expected an error for a key below the minimum size, got nil")
		}
	})
}

func TestResolveIssuerHost(t *testing.T) {
	// IP literals resolve without a real DNS lookup, so these cases don't
	// require network access.
	tests := []struct {
		name      string
		issuerURL string
		wantErr   bool
		wantAddr  string
	}{
		{"rejects non-https scheme", "http://93.184.216.34", true, ""},
		{"rejects loopback", "https://127.0.0.1", true, ""},
		{"rejects IPv6 loopback", "https://[::1]", true, ""},
		{"rejects link-local (cloud metadata)", "https://169.254.169.254", true, ""},
		{"rejects private range", "https://10.0.0.1", true, ""},
		{"rejects unspecified", "https://0.0.0.0", true, ""},
		{"accepts a public address", "https://93.184.216.34", false, "93.184.216.34:443"},
		{"accepts a public address with explicit port", "https://93.184.216.34:8443", false, "93.184.216.34:8443"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, dialAddr, err := resolveIssuerHost(context.Background(), tt.issuerURL)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %q, got nil", tt.issuerURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no error for %q, got %v", tt.issuerURL, err)
			}
			if dialAddr != tt.wantAddr {
				t.Errorf("expected dial address %q, got %q", tt.wantAddr, dialAddr)
			}
		})
	}
}

func TestThumbprintFromChain(t *testing.T) {
	t.Run("fails when no certificates are presented", func(t *testing.T) {
		if _, err := thumbprintFromChain(nil); err == nil {
			t.Error("expected an error for an empty certificate chain, got nil")
		}
	})

	t.Run("succeeds and returns the root certificate's SHA-1 fingerprint", func(t *testing.T) {
		root := selfSignedCert(t)
		thumbprint, err := thumbprintFromChain([]*x509.Certificate{root})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		want := fmt.Sprintf("%x", sha1.Sum(root.Raw)) //nolint:gosec // test asserts against the same algorithm under test
		if thumbprint != want {
			t.Errorf("expected thumbprint %q, got %q", want, thumbprint)
		}
	})
}

func selfSignedCert(t *testing.T) *x509.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return cert
}

func TestSigningKeyPEM(t *testing.T) {
	original := rsaKeyPEM(t, minKeyBits)
	block, _ := pem.Decode(original)
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range [][]byte{original, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})} {
		got, err := SigningKeyPEM(input)
		if err != nil || !bytes.Equal(got, original) {
			t.Fatal("expected the same RSA key in the original PKCS#1 encoding")
		}
	}
}

type associationLookup func(context.Context, string) (seaplanecommon.Association, error)

func (f associationLookup) Get(ctx context.Context, owner string) (seaplanecommon.Association, error) {
	return f(ctx, owner)
}

type assumeInstaller func(context.Context, seaplanecommon.Association, string) (aws.Config, error)

func (f assumeInstaller) Assume(ctx context.Context, a seaplanecommon.Association, owner string) (aws.Config, error) {
	return f(ctx, a, owner)
}

type awsTransport func(*http.Request) (*http.Response, error)

func (f awsTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestSigningKeyCredentialsAndRegion(t *testing.T) {
	const owner = "123456789012"
	const source = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:team/key-aBc123"
	const local = "/seaplane/oidc/123456789012/team/signing-key"
	calls := 0
	operations := []struct{ region, credential, operation, identifier, response string }{
		{"us-west-2", "WORKLOAD", "DescribeSecret", local, "{}"},
		{"eu-west-1", "CUSTOMER", "GetSecretValue", source, `{"SecretString":"fixture"}`},
		{"eu-west-1", "CUSTOMER", "GetSecretValue", source, `{"SecretBinary":"Zml4dHVyZQ=="}`},
		{"us-west-2", "WORKLOAD", "CreateSecret", local, "{}"},
		{"us-west-2", "WORKLOAD", "DeleteSecret", local, "{}"},
	}
	transport := awsTransport(func(req *http.Request) (*http.Response, error) {
		if calls >= len(operations) {
			t.Fatal("unexpected AWS call")
		}
		want := operations[calls]
		calls++
		if req.URL.Hostname() != "secretsmanager."+want.region+".amazonaws.com" ||
			!strings.Contains(req.Header.Get("Authorization"), "Credential="+want.credential+"/") ||
			req.Header.Get("X-Amz-Target") != "secretsmanager."+want.operation {
			t.Fatalf("unexpected credential, endpoint or operation at call %d", calls)
		}
		var input struct {
			SecretID string `json:"SecretId"`
			Name     string
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		if input.Name != want.identifier && input.SecretID != want.identifier {
			t.Fatalf("wrong secret at call %d", calls)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-amz-json-1.1"}}, Body: io.NopCloser(strings.NewReader(want.response))}, nil
	})
	workload := aws.Config{Region: "us-west-2", Credentials: credentials.NewStaticCredentialsProvider("WORKLOAD", "fixture", ""), HTTPClient: transport}
	customer := workload.Copy()
	customer.Credentials = credentials.NewStaticCredentialsProvider("CUSTOMER", "fixture", "")
	// Preflight owns the revision comparison. A structurally valid previous revision is eligible for import.
	record := seaplanecommon.Association{AccountID: owner, EnvironmentID: "test", Prefix: "Example", Path: "/",
		InstallerRoleARN: "arn:aws:iam::123456789012:role/Example-HCP-ROSA-Installer-Role",
		AssignmentID:     "550e8400-e29b-41d4-a716-446655440000", ResourceVersion: "550e8400-e29b-41d4-a716-446655440001", ConfigurationRevision: strings.Repeat("a", 64)}
	lookups := 0
	client := NewAWSClient(workload, associationLookup(func(_ context.Context, id string) (seaplanecommon.Association, error) {
		lookups++
		if id != owner {
			t.Fatal("wrong association owner")
		}
		return record, nil
	}), assumeInstaller(func(_ context.Context, a seaplanecommon.Association, id string) (aws.Config, error) {
		if a != record || a.Validate("test", id) != nil {
			t.Fatal("wrong association passed to assumer")
		}
		return customer, nil
	}))
	ctx := t.Context()
	if _, err := client.ReadCustomerSecret(ctx, "000000000000", source); !errors.Is(err, seaplanecommon.ErrInvalidOIDCSecret) || lookups != 0 {
		t.Fatal("foreign source did not fail before account lookup")
	}
	if _, err := client.PrivateKeyExists(ctx, owner, "team"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		payload, err := client.ReadCustomerSecret(ctx, owner, source)
		if err != nil || string(payload) != "fixture" {
			t.Fatal("source read failed")
		}
	}
	if err := client.StorePrivateKey(ctx, owner, "team", []byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := client.DeletePrivateKey(ctx, owner, "team"); err != nil {
		t.Fatal(err)
	}
	if calls != len(operations) || lookups != 2 {
		t.Fatalf("calls=%d lookups=%d", calls, lookups)
	}
}

func TestImportFailure(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{errInstallerConfig, "InstallerRoleNotConfigured"},
		{fmt.Errorf("%w: %w", errAssociationRead, seaplanecommon.ErrSetupRequired), "InstallerRoleSetupRequired"},
		{seaplanecommon.ErrCorruptRecord, "InvalidInstallerRoleAssociation"},
		{errAssociationRead, "AssociationReadFailed"},
		{seaplanecommon.ErrAssumeRole, "InstallerRoleAssumptionFailed"},
		{&smithy.GenericAPIError{Code: "AccessDeniedException", Message: "private diagnostic"}, "SourceSecretAccessDenied"},
		{&smithy.GenericAPIError{Code: "ResourceNotFoundException"}, "SourceSecretNotFound"},
	} {
		reason, message := ImportFailure(tc.err)
		if reason != tc.reason || strings.Contains(message, "private diagnostic") {
			t.Errorf("unexpected public failure for %s: %s", tc.reason, reason)
		}
	}
}
