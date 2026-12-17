package iamauth

import (
	"strings"
	"testing"
)

func TestSubject(t *testing.T) {
	const account = "111122223333"
	for _, tc := range []struct {
		name, arn, account, want string
	}{
		{name: "IAM user", arn: "arn:aws:iam::111122223333:user/alice", want: "arn:aws:iam::111122223333:user/alice"},
		// GetCallerIdentity reports a user's path, so it is stable and kept.
		{name: "IAM user with path", arn: "arn:aws:iam::111122223333:user/eng/ops/alice", want: "arn:aws:iam::111122223333:user/eng/ops/alice"},
		{name: "IAM role", arn: "arn:aws:iam::111122223333:role/Dev", want: "arn:aws:iam::111122223333:role/Dev"},
		// An assumed-role ARN carries no path, so role subjects are always pathless.
		{name: "IAM role with path", arn: "arn:aws:iam::111122223333:role/eng/Dev", want: "arn:aws:iam::111122223333:role/Dev"},
		{name: "assumed role", arn: "arn:aws:sts::111122223333:assumed-role/Dev/alice@example.com", want: "arn:aws:iam::111122223333:role/Dev"},
		{name: "assumed role with IAM-legal name characters", arn: "arn:aws:sts::111122223333:assumed-role/Dev+=,.@-_1/s", want: "arn:aws:iam::111122223333:role/Dev+=,.@-_1"},

		{name: "account root", arn: "arn:aws:iam::111122223333:root"},
		{name: "federated user", arn: "arn:aws:sts::111122223333:federated-user/bob"},
		{name: "assumed role without session", arn: "arn:aws:sts::111122223333:assumed-role/Dev/"},
		{name: "assumed role with extra segment", arn: "arn:aws:sts::111122223333:assumed-role/Dev/a/b"},
		{name: "another account", arn: "arn:aws:iam::444455556666:role/Dev"},
		{name: "malformed account", arn: "arn:aws:iam::1111:role/Dev", account: "1111"},
		{name: "another partition", arn: "arn:aws-cn:iam::111122223333:role/Dev"},
		{name: "regional IAM ARN", arn: "arn:aws:iam:us-east-1:111122223333:role/Dev"},
		{name: "empty", arn: ""},
		{name: "not an ARN", arn: "role/Dev"},
		// Subjects are rendered into the HostedCluster's CEL creator
		// expression, so quoting and escaping characters must never pass.
		{name: "quote in role name", arn: `arn:aws:iam::111122223333:role/Dev"`},
		{name: "backslash in user name", arn: `arn:aws:iam::111122223333:user/al\ice`},
		{name: "quote in user path", arn: `arn:aws:iam::111122223333:user/te"am/alice`},
		{name: "quote in assumed role", arn: `arn:aws:sts::111122223333:assumed-role/De"v/s`},
		{name: "role name too long", arn: "arn:aws:sts::111122223333:assumed-role/" + strings.Repeat("a", 65) + "/s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acct := tc.account
			if acct == "" {
				acct = account
			}
			got, err := Subject(tc.arn, acct)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("Subject(%q) = %q, want an error", tc.arn, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Subject(%q) = %q, %v; want %q", tc.arn, got, err, tc.want)
			}
			if strings.ContainsAny(got, `"\'`) {
				t.Fatalf("subject %q contains a character that is unsafe in a CEL string", got)
			}
		})
	}
}

func TestClusterAudience(t *testing.T) {
	if got := ClusterAudience("8f14e45f-ceea-467a-9575-4a5f2b1c3d4e"); got != "rosa:cluster:8f14e45f-ceea-467a-9575-4a5f2b1c3d4e" {
		t.Fatalf("ClusterAudience = %q", got)
	}
	if ClusterAudience("a") == ClusterAudience("b") {
		t.Fatal("distinct clusters must have distinct audiences")
	}
}
