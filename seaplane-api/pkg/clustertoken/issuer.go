// Package clustertoken issues hosted-cluster login tokens using an AWS KMS key.
package clustertoken

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/openshift-online/rosa-seaplane-api/api/iamauth"
)

const tokenLifetime = 15 * time.Minute

type Signer interface {
	Sign(context.Context, *kms.SignInput, ...func(*kms.Options)) (*kms.SignOutput, error)
}

type Issuer struct {
	url    string
	keyARN string
	keyID  string
	signer Signer
}

type Token struct {
	Token               string    `json:"token"`
	ExpirationTimestamp time.Time `json:"expirationTimestamp"`
}

func NewIssuer(issuerURL, keyARN, region string, signer Signer) (*Issuer, error) {
	issuer, err := url.Parse(issuerURL)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil ||
		issuer.Path != "" || issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" {
		return nil, fmt.Errorf("login issuer must be an HTTPS origin")
	}
	key, err := arn.Parse(keyARN)
	if err != nil || key.Partition != "aws" || key.Service != "kms" || key.Region != region || key.AccountID == "" {
		return nil, fmt.Errorf("login signing key must be a regional AWS KMS key ARN")
	}
	keyID, ok := strings.CutPrefix(key.Resource, "key/")
	if !ok || keyID == "" || strings.Contains(keyID, "/") || signer == nil {
		return nil, fmt.Errorf("login signing requires a KMS key and signer")
	}
	return &Issuer{url: issuerURL, keyARN: keyARN, keyID: keyID, signer: signer}, nil
}

func (i *Issuer) URL() string { return i.url }

func (i *Issuer) Issue(ctx context.Context, subject, clusterUID string) (Token, error) {
	if subject == "" || clusterUID == "" {
		return Token{}, fmt.Errorf("login token requires a subject and cluster UID")
	}
	issued := time.Now().UTC().Truncate(time.Second)
	expires := issued.Add(tokenLifetime)
	header, err := json.Marshal(struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"kid"`
	}{"RS256", i.keyID})
	if err != nil {
		return Token{}, err
	}
	claims, err := json.Marshal(struct {
		Issuer   string `json:"iss"`
		Subject  string `json:"sub"`
		Audience string `json:"aud"`
		IssuedAt int64  `json:"iat"`
		Expiry   int64  `json:"exp"`
	}{i.url, subject, iamauth.ClusterAudience(clusterUID), issued.Unix(), expires.Unix()})
	if err != nil {
		return Token{}, err
	}
	encoding := base64.RawURLEncoding
	message := encoding.EncodeToString(header) + "." + encoding.EncodeToString(claims)
	signed, err := i.signer.Sign(ctx, &kms.SignInput{
		KeyId:            aws.String(i.keyARN),
		Message:          []byte(message),
		MessageType:      types.MessageTypeRaw,
		SigningAlgorithm: types.SigningAlgorithmSpecRsassaPkcs1V15Sha256,
	})
	if err != nil {
		return Token{}, fmt.Errorf("sign login token: %w", err)
	}
	if signed == nil || len(signed.Signature) == 0 {
		return Token{}, fmt.Errorf("KMS returned no login signature")
	}
	return Token{Token: message + "." + encoding.EncodeToString(signed.Signature), ExpirationTimestamp: expires}, nil
}
