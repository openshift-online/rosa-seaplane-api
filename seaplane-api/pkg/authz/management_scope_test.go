package authz_test

import (
	"errors"
	"testing"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/internal/authztest"
)

func TestUnscopedAttachmentGrantScopes(t *testing.T) {
	const account = "111111111111"
	m := authztest.Management(t, account, "us-east-1")
	admin := authztest.Admin(account)
	delegate := admin
	delegate.CallerARN = "arn:aws:iam::" + account + ":user/test"
	policy, err := m.CreatePolicy(t.Context(), admin, "list-grant", authztest.AdminPolicy)
	if err != nil {
		t.Fatal(err)
	}
	grant := authz.AttachmentSpec{Policy: authz.PolicyRef{ID: policy.ID, Kind: policy.Kind}, PrincipalARN: delegate.CallerARN, Scope: authz.RegionalScope}
	if _, err := m.CreateAttachment(t.Context(), admin, grant); err != nil {
		t.Fatal(err)
	}

	// A regional grant permits a regional list, not the global half of an unscoped list.
	if _, err := m.ListAttachments(t.Context(), delegate, authz.RegionalScope); err != nil {
		t.Fatalf("regional list: %v", err)
	}
	_, err = m.ListAttachments(t.Context(), delegate, "")
	if denial, ok := errors.AsType[*authz.Denial](err); !ok || denial.Action != authz.ListAttachments {
		t.Errorf("unscoped list = %v, want denial of the global list", err)
	}

	// A global grant can cover both checks under the documented scope rule.
	grant.Scope = authz.GlobalScope
	if _, err := m.CreateAttachment(t.Context(), admin, grant); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ListAttachments(t.Context(), delegate, ""); err != nil {
		t.Fatalf("unscoped list with global grant: %v", err)
	}
}
