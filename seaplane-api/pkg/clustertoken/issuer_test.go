package clustertoken

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/kms/types"
)

type signerFunc func(context.Context, *kms.SignInput, ...func(*kms.Options)) (*kms.SignOutput, error)

func (f signerFunc) Sign(ctx context.Context, in *kms.SignInput, opts ...func(*kms.Options)) (*kms.SignOutput, error) {
	return f(ctx, in, opts...)
}

func TestIssue(t *testing.T) {
	const (
		issuerURL = "https://example.cloudfront.net"
		keyID     = "4610b27e-cf07-4a18-b1a1-7e8f52e95701"
		keyARN    = "arn:aws:kms:us-east-1:123456789012:key/" + keyID
		subject   = "arn:aws:iam::123456789012:role/developer"
	)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := NewIssuer(issuerURL, keyARN, "us-east-1", signerFunc(func(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
		if *in.KeyId != keyARN || in.MessageType != types.MessageTypeRaw || in.SigningAlgorithm != types.SigningAlgorithmSpecEcdsaSha256 {
			t.Fatalf("unexpected KMS signing parameters")
		}
		digest := sha256.Sum256(in.Message)
		signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
		return &kms.SignOutput{Signature: signature}, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, err := issuer.Issue(t.Context(), subject, "cluster-uid")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token.Token, ".")
	if len(parts) != 3 {
		t.Fatal("expected a compact JWS")
	}
	decode := func(part string) []byte {
		t.Helper()
		data, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	check := func(part string, expected map[string]any) {
		t.Helper()
		var fields map[string]any
		if err := json.Unmarshal(decode(part), &fields); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(fields, expected) {
			t.Errorf("got fields %v, want %v", fields, expected)
		}
	}
	check(parts[0], map[string]any{"alg": "ES256", "kid": keyID})
	check(parts[1], map[string]any{"iss": issuerURL, "sub": subject, "aud": "rosa:cluster:cluster-uid",
		"iat": float64(token.ExpirationTimestamp.Add(-tokenLifetime).Unix()), "exp": float64(token.ExpirationTimestamp.Unix())})
	if token.ExpirationTimestamp.Before(now.Add(14*time.Minute)) || token.ExpirationTimestamp.After(time.Now().Add(15*time.Minute)) {
		t.Error("expiry is outside the expected window")
	}
	sig := decode(parts[2])
	if len(sig) != 64 {
		t.Fatalf("raw signature length = %d, want 64", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("JWS signature did not verify")
	}
}
