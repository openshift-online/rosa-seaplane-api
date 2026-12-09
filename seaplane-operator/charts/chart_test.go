package charts

import (
	"os/exec"
	"strings"
	"testing"
)

func TestInstallerRoleValuesRequired(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is required for chart rendering tests")
	}

	values := []string{
		"installerRole.environmentId=test",
		"installerRole.jumpRoleArn=arn:aws:iam::123456789012:role/test-jump",
		"installerRole.accountAccess.tableArn=arn:aws:dynamodb:us-east-1:123456789012:table/test-access",
		"installerRole.accountAccess.tableRegion=us-east-1",
	}
	render := func(omit int) ([]byte, error) {
		args := []string{"template", "test", ".", "--set-string", "awsRegion=us-east-1", "--set-string", "baseDomain=example.com"}
		for i, value := range values {
			if i != omit {
				args = append(args, "--set-string", value)
			}
		}
		return exec.CommandContext(t.Context(), helm, args...).CombinedOutput()
	}

	if out, err := render(-1); err != nil {
		t.Fatalf("rendering with complete values: %v\n%s", err, out)
	}
	for i, value := range values {
		key, _, _ := strings.Cut(value, "=")
		t.Run(key, func(t *testing.T) {
			out, err := render(i)
			if err == nil || !strings.Contains(string(out), key+" is required") {
				t.Fatalf("expected missing-value error for %s, got %v\n%s", key, err, out)
			}
		})
	}
}
