package seaplanecommon

import (
	"errors"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

var ErrInvalidOIDCSecret = errors.New("secretArn must be a full Secrets Manager secret ARN in the owning AWS account")
var secretResourcePattern = regexp.MustCompile(`^secret:[a-zA-Z0-9/_+=.@-]{1,512}-[a-zA-Z0-9]{6}$`)

// OIDCSecretRegion validates the source before using installer-role credentials.
func OIDCSecretRegion(value, owner string) (string, error) {
	a, err := arn.Parse(value)
	if err != nil || a.Partition != "aws" || a.Service != "secretsmanager" || !regionPattern.MatchString(a.Region) ||
		!accountPattern.MatchString(owner) || a.AccountID != owner || !secretResourcePattern.MatchString(a.Resource) {
		return "", ErrInvalidOIDCSecret
	}
	return a.Region, nil
}
