package e2e_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	. "github.com/onsi/gomega"
)

// oidcSigningKeySecretPath mirrors seaplane-operator/internal/oidc.SecretName, which the e2e-api
// test module can't import directly (different module, internal package).
func oidcSigningKeySecretPath(accountID, configName string) string {
	return fmt.Sprintf("/seaplane/oidc/%s/%s/signing-key", accountID, configName)
}

// The fixture owns only its customer secret. Account-role setup is shared across configs.
type customerOidcFixture struct {
	sm     *secretsmanager.Client
	KeyPEM []byte
	Secret string
}

func provisionCustomerOidcFixture(ctx context.Context, name, profile string) *customerOidcFixture {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithSharedConfigProfile(profile))
	Expect(err).NotTo(HaveOccurred(), "load customer AWS profile")

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	Expect(err).NotTo(HaveOccurred(), "generating RSA key for customer OIDC fixture")
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	f := &customerOidcFixture{
		sm:     secretsmanager.NewFromConfig(cfg),
		KeyPEM: keyPEM,
	}

	secretOut, err := f.sm.CreateSecret(ctx, &secretsmanager.CreateSecretInput{
		Name:         aws.String("e2e-" + name),
		SecretString: aws.String(string(keyPEM)),
		Description:  aws.String("e2e-api OIDC lifecycle test fixture - safe to delete"),
	})
	Expect(err).NotTo(HaveOccurred(), "create untagged customer signing-key secret")
	f.Secret = aws.ToString(secretOut.ARN)
	return f
}

func (f *customerOidcFixture) cleanup(ctx context.Context) {
	_, err := f.sm.DeleteSecret(ctx, &secretsmanager.DeleteSecretInput{SecretId: aws.String(f.Secret), ForceDeleteWithoutRecovery: aws.Bool(true)})
	Expect(err).NotTo(HaveOccurred(), "delete customer fixture secret")
}
