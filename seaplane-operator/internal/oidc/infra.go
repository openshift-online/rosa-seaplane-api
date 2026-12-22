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
	"crypto/rsa"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/aws/smithy-go"

	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
)

const (
	minKeyBits = 2048
)

// SecretName returns the AWS Secrets Manager path for accountID's configID OIDC signing key
func SecretName(accountID, configID string) string {
	return "/seaplane/oidc/" + accountID + "/" + configID + "/signing-key"
}

// InfraClient abstracts the OIDC infrastructure operations needed by the
// OidcConfig controller.
type InfraClient interface {
	StorePrivateKey(ctx context.Context, accountID, configID string, privateKeyPEM []byte) error
	PrivateKeyExists(ctx context.Context, accountID, configID string) (bool, error)
	ReadCustomerSecret(ctx context.Context, owner, secretARN string) ([]byte, error)
	DeletePrivateKey(ctx context.Context, accountID, configID string) error
	ComputeThumbprint(ctx context.Context, issuerURL string) (string, error)
}

// SigningKeyPEM returns the PKCS#1 format consumed by HyperShift.
func SigningKeyPEM(data []byte) ([]byte, error) {
	block, rest := pem.Decode(data)
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("expected one PEM-encoded RSA private key")
	}
	key, parsePKCS1Err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if parsePKCS1Err != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("expected a PKCS#1 or PKCS#8 RSA private key")
		}
		var ok bool
		key, ok = parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("expected an RSA private key")
		}
	}
	if key.N.BitLen() < minKeyBits {
		return nil, fmt.Errorf("RSA key must contain at least %d bits", minKeyBits)
	}
	if block.Type == "RSA PRIVATE KEY" && parsePKCS1Err == nil {
		return data, nil
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), nil
}

type InstallerRoleAssumer interface {
	Assume(context.Context, seaplanecommon.Association, string) (aws.Config, error)
}

// AWSClient uses workload credentials for the regional copy and installer credentials for import.
type AWSClient struct {
	sm           *secretsmanager.Client
	associations seaplanecommon.AssociationReader
	assumer      InstallerRoleAssumer
}

func NewAWSClient(cfg aws.Config, associations seaplanecommon.AssociationReader, assumer InstallerRoleAssumer) *AWSClient {
	return &AWSClient{sm: secretsmanager.NewFromConfig(cfg), associations: associations, assumer: assumer}
}

var errInstallerConfig = errors.New("installer-role configuration is unavailable")
var errAssociationRead = errors.New("installer-role association lookup failed")

// ImportFailure maps source failures to public status without disclosing SDK responses.
func ImportFailure(err error) (string, string) {
	var apiErr smithy.APIError
	switch {
	case errors.Is(err, errInstallerConfig):
		return "InstallerRoleNotConfigured", "Configure installer-role access on the regional operator."
	case errors.Is(err, seaplanecommon.ErrInvalidOIDCSecret):
		return "InvalidSecretARN", seaplanecommon.ErrInvalidOIDCSecret.Error()
	case errors.Is(err, seaplanecommon.ErrSetupRequired):
		return "InstallerRoleSetupRequired", "Register the installer role for the owning account."
	case errors.Is(err, seaplanecommon.ErrCorruptRecord):
		return "InvalidInstallerRoleAssociation", "Repair the installer-role association for the owning account."
	case errors.Is(err, errAssociationRead):
		return "AssociationReadFailed", "Check regional access to the installer-role association table."
	case errors.Is(err, seaplanecommon.ErrAssumeRole):
		return "InstallerRoleAssumptionFailed", "Check the jump role and registered installer role trust and permissions."
	case errors.As(err, &apiErr):
		switch apiErr.ErrorCode() {
		case "ResourceNotFoundException":
			return "SourceSecretNotFound", "Check that the signing-key secret exists in the specified region."
		case "AccessDenied", "AccessDeniedException", "DecryptionFailure":
			return "SourceSecretAccessDenied", "Check the signing-key secret tags and installer role read and decrypt permissions."
		}
	}
	return "CrossAccountReadFailed", "Could not read the customer signing-key secret."
}

// StorePrivateKey creates the Secrets Manager secret holding the OIDC
// signing key. A concurrent successful import owns the existing copy.
func (c *AWSClient) StorePrivateKey(ctx context.Context, accountID, configID string, privateKeyPEM []byte) error {
	secretName := SecretName(accountID, configID)
	_, err := c.sm.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
		Name:         aws.String(secretName),
		SecretString: aws.String(string(privateKeyPEM)),
		Description:  aws.String("OIDC signing key for config " + configID),
	})
	var existsErr *smtypes.ResourceExistsException
	if err != nil && !errors.As(err, &existsErr) {
		return fmt.Errorf("create secret: %w", err)
	}
	return nil
}

func (c *AWSClient) PrivateKeyExists(ctx context.Context, accountID, configID string) (bool, error) {
	secretName := SecretName(accountID, configID)
	desc, err := c.sm.DescribeSecret(ctx, &secretsmanager.DescribeSecretInput{
		SecretId: aws.String(secretName),
	})
	if err != nil {
		var notFoundErr *smtypes.ResourceNotFoundException
		if errors.As(err, &notFoundErr) {
			return false, nil
		}
		return false, fmt.Errorf("describe secret: %w", err)
	}
	if desc.DeletedDate != nil {
		return false, errors.New("regional signing key is scheduled for deletion")
	}
	return true, nil
}

func (c *AWSClient) ReadCustomerSecret(ctx context.Context, owner, secretARN string) ([]byte, error) {
	region, err := seaplanecommon.OIDCSecretRegion(secretARN, owner)
	if err != nil {
		return nil, err
	}
	if c.associations == nil || c.assumer == nil {
		return nil, errInstallerConfig
	}
	association, err := c.associations.Get(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAssociationRead, err)
	}
	cfg, err := c.assumer.Assume(ctx, association, owner)
	if err != nil {
		return nil, err
	}
	cfg.Region = region
	crossSM := secretsmanager.NewFromConfig(cfg)

	result, err := crossSM.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{
		SecretId: aws.String(secretARN),
	})
	if err != nil {
		return nil, fmt.Errorf("read cross-account secret: %w", err)
	}
	if result.SecretBinary != nil {
		return result.SecretBinary, nil
	}
	return []byte(aws.ToString(result.SecretString)), nil
}

func (c *AWSClient) DeletePrivateKey(ctx context.Context, accountID, configID string) error {
	secretName := SecretName(accountID, configID)
	_, err := c.sm.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{
		SecretId:                   aws.String(secretName),
		ForceDeleteWithoutRecovery: aws.Bool(true),
	})
	if err != nil {
		var notFoundErr *smtypes.ResourceNotFoundException
		if errors.As(err, &notFoundErr) {
			return nil
		}
		return fmt.Errorf("delete secret: %w", err)
	}
	return nil
}

// ComputeThumbprint confirms issuerURL is TLS-reachable and returns its root CA certificate's SHA-1 thumbprint.
func (c *AWSClient) ComputeThumbprint(ctx context.Context, issuerURL string) (string, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	hostname, dialAddr, err := resolveIssuerHost(dialCtx, issuerURL)
	if err != nil {
		return "", err
	}

	return dialThumbprint(dialCtx, hostname, dialAddr)
}

// dialThumbprint TLS-dials dialAddr and returns the peer's root CA certificate SHA-1 thumbprint.
func dialThumbprint(ctx context.Context, hostname, dialAddr string) (string, error) {
	tlsDialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: hostname,
		},
	}
	conn, err := tlsDialer.DialContext(ctx, "tcp", dialAddr)
	if err != nil {
		return "", fmt.Errorf("TLS dial %s: %w", hostname, err)
	}
	defer conn.Close()

	tlsConn, ok := conn.(*tls.Conn)
	if !ok {
		return "", fmt.Errorf("unexpected connection type for %s", hostname)
	}

	return thumbprintFromChain(tlsConn.ConnectionState().PeerCertificates)
}

// thumbprintFromChain returns the SHA-1 fingerprint of certs' root CA certificate.
func thumbprintFromChain(certs []*x509.Certificate) (string, error) {
	if len(certs) == 0 {
		return "", fmt.Errorf("no TLS certificates presented")
	}
	root := certs[len(certs)-1]
	fingerprint := sha1.Sum(root.Raw) //nolint:gosec // SHA-1 required by AWS IAM OIDC provider API contract
	return fmt.Sprintf("%x", fingerprint[:]), nil
}

// resolveIssuerHost validates issuerURL against SSRF and resolves it to a concrete dial address
func resolveIssuerHost(ctx context.Context, issuerURL string) (hostname, dialAddr string, err error) {
	u, err := url.Parse(issuerURL)
	if err != nil {
		return "", "", fmt.Errorf("parse issuer URL: %w", err)
	}
	if u.Scheme != "https" {
		return "", "", fmt.Errorf("issuer URL must use https scheme, got %q", u.Scheme)
	}

	hostname = u.Hostname()
	if hostname == "" {
		return "", "", fmt.Errorf("issuer URL has no host")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}

	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, hostname)
	if err != nil {
		return "", "", fmt.Errorf("resolve issuer host %s: %w", hostname, err)
	}
	if len(addrs) == 0 {
		return "", "", fmt.Errorf("issuer host %s did not resolve to any address", hostname)
	}
	for _, addr := range addrs {
		if isDisallowedIssuerIP(addr.IP) {
			return "", "", fmt.Errorf("issuer host %s resolves to disallowed address %s", hostname, addr.IP)
		}
	}

	return hostname, net.JoinHostPort(addrs[0].IP.String(), port), nil
}

func isDisallowedIssuerIP(ip net.IP) bool {
	return ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsPrivate() ||
		ip.IsUnspecified()
}
