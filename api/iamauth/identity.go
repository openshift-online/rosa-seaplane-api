// Package iamauth defines the identity and audience shared by token issuance and cluster rendering.
package iamauth

import (
	"fmt"
	"regexp"
	"strings"
)

// IAM's allowed characters for user and role names. Anything outside this set,
// such as quotes or backslashes, is rejected; that matters because the creator's
// subject is written into a CEL expression in the HostedCluster.
var (
	accountID = regexp.MustCompile(`^[0-9]{12}$`)
	// roleName is a bare role name, as it appears in an assumed-role ARN.
	roleName = regexp.MustCompile(`^[A-Za-z0-9_+=,.@-]{1,64}$`)
	// userName is an optional IAM path followed by a name, e.g. "eng/ops/alice".
	userName = regexp.MustCompile(`^(?:[A-Za-z0-9_+=,.@-]+/)*[A-Za-z0-9_+=,.@-]{1,64}$`)
)

// Subject returns the Kubernetes token subject for an AWS caller: the identity a
// token is issued to, which the cluster sees as the user "aws:<subject>".
//
// It applies the same mapping EKS does (aws-iam-authenticator's arn.Canonicalize
// followed by arn.StripPath):
//
//	arn:aws:iam::<acct>:user/<path>/<name>             -> unchanged
//	arn:aws:iam::<acct>:role/<path>/<name>             -> arn:aws:iam::<acct>:role/<name>
//	arn:aws:sts::<acct>:assumed-role/<name>/<session>  -> arn:aws:iam::<acct>:role/<name>
//
// Everyone who assumes a role shares its subject, so RBAC binds the role, not a
// session. A session ARN carries no IAM path, so role subjects are always
// pathless; role names are unique within an account, so this is unambiguous.
// User ARNs keep their path, because an IAM user's caller ARN always carries it.
//
// Root, federated users, and identities in another account or partition have no
// subject and return an error.
func Subject(callerARN, account string) (string, error) {
	// arn:<partition>:<service>:<region>:<account>:<resource>. IAM and STS
	// identity ARNs are global, so the region is empty; the account must be the
	// cluster's own, since cross-account login is not supported.
	parts := strings.SplitN(callerARN, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[1] != "aws" ||
		parts[3] != "" || parts[4] != account || !accountID.MatchString(account) {
		return "", fmt.Errorf("caller must be an IAM identity in the cluster account")
	}

	resource := strings.Split(parts[5], "/")
	switch parts[2] {
	case "sts":
		// A role session: assumed-role/<role>/<session>. Drop the session and
		// return the role it belongs to.
		if len(resource) == 3 && resource[0] == "assumed-role" && roleName.MatchString(resource[1]) && resource[2] != "" {
			return "arn:aws:iam::" + account + ":role/" + resource[1], nil
		}
	case "iam":
		// An IAM user calling directly: user/<path>/<name>. Kept as is, path included.
		if len(resource) > 1 && resource[0] == "user" && userName.MatchString(strings.TrimPrefix(parts[5], "user/")) {
			return callerARN, nil
		}
		// A role ARN: role/<path>/<name>. Reduced to role/<name> so it matches
		// the subject its sessions get.
		if len(resource) > 1 && resource[0] == "role" && userName.MatchString(strings.TrimPrefix(parts[5], "role/")) {
			return "arn:aws:iam::" + account + ":role/" + resource[len(resource)-1], nil
		}
	}
	// Root (iam::<acct>:root), federated users (sts::<acct>:federated-user/...)
	// and malformed names end here.
	return "", fmt.Errorf("caller must be an IAM user or role")
}

// ClusterAudience binds a token to a single immutable cluster UID.
func ClusterAudience(uid string) string {
	return "rosa:cluster:" + uid
}
