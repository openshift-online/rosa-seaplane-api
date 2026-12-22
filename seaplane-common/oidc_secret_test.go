package seaplanecommon

import (
	"errors"
	"strings"
	"testing"
)

func TestOIDCSecretRegion(t *testing.T) {
	const owner = "123456789012"
	const source = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:oidc/team-1.aB_+@=-AbCd12"
	if region, err := OIDCSecretRegion(source, owner); err != nil || region != "eu-west-1" {
		t.Fatalf("region=%q err=%v", region, err)
	}
	for _, tc := range []struct{ value, account string }{
		{source, ""}, {source, "000000000000"}, {strings.Replace(source, "aws:", "aws-cn:", 1), owner},
		{strings.Replace(source, "secretsmanager", "iam", 1), owner}, {strings.Replace(source, "eu-west-1", "", 1), owner},
		{strings.Replace(source, "secret:", "other:", 1), owner}, {strings.TrimSuffix(source, "-AbCd12"), owner},
		{strings.Replace(source, "team-1", "team*", 1), owner}, {source + ":AWSCURRENT", owner},
	} {
		if _, err := OIDCSecretRegion(tc.value, tc.account); !errors.Is(err, ErrInvalidOIDCSecret) {
			t.Errorf("accepted invalid source %q for %q", tc.value, tc.account)
		}
	}
}
