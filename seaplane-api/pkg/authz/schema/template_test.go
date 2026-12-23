package schema

import (
	"strings"
	"testing"

	cedar "github.com/cedar-policy/cedar-go"
)

func TestCheckPolicySize(t *testing.T) {
	_, validator, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const statement = `permit(principal == ?principal, action, resource);`
	content := statement + strings.Repeat(" ", 64*1024-len(statement))
	if err := Check(validator, content, "at-limit"); err != nil {
		t.Fatalf("valid 64 KiB template rejected: %v", err)
	}
	if err := Check(validator, content+" ", "over-limit"); err == nil {
		t.Fatal("accepted a template larger than 64 KiB")
	}
}

func TestCheckRejectsInvalidStatements(t *testing.T) {
	_, v, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, content, want string }{
		{"no statement", "// comment only", "exactly one statement"},
		{"multiple statements", `permit(principal, action, resource); forbid(principal, action, resource);`, "exactly one statement"},
		{"syntax", `permit(principal, action, resource`, ""},
		{"annotation", `@note(42) permit(principal, action, resource);`, "invalid policy annotation"},
		{"unterminated header", `permit(principal == Seaplane::Principal::"alice`, "template header"},
		{"wrong slot", `permit(principal in ?resource, action, resource);`, "template requires"},
		{"unknown action", `permit(principal, action == Seaplane::Action::"Missing", resource);`, ""},
		{"invalid template resource", `permit(principal == ?principal, action == Seaplane::Action::"ListClusters", resource is Seaplane::Cluster);`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(v, tc.content, tc.name)
			if err == nil {
				t.Fatalf("accepted invalid statement %q", tc.content)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q in error, got %v", tc.want, err)
			}
		})
	}
}

func TestBindPrincipalScope(t *testing.T) {
	_, v, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	role := cedar.NewEntityUID("Seaplane::Role", "developer")
	caller := cedar.NewEntityUID("Seaplane::Principal", "alice")
	entities := cedar.EntityMap{
		role:   {UID: role},
		caller: {UID: caller, Parents: cedar.NewEntityUIDSet(role)},
	}
	request := cedar.Request{
		Principal: caller,
		Action:    cedar.NewEntityUID("Seaplane::Action", "DescribeCluster"),
		Resource:  cedar.NewEntityUID("Seaplane::Cluster", "demo"),
	}
	for _, tc := range []struct {
		name, content string
		target        cedar.EntityUID
		want          cedar.Decision
	}{
		{"membership", `// ignore ?principal in comments
		@note("?principal")
		permit(principal in ?principal, action, resource);`, role, cedar.Allow},
		{"unrelated role", `permit(principal in ?principal, action, resource);`, cedar.NewEntityUID("Seaplane::Role", "other"), cedar.Deny},
		{"role equality", `permit(principal == ?principal, action, resource);`, role, cedar.Deny},
		{"caller equality", `permit(principal == ?principal, action, resource);`, caller, cedar.Allow},
		{"fixed principal", `permit(principal == Seaplane::Principal::"bob", action, resource);`, caller, cedar.Deny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := Bind(v, tc.content, tc.name, tc.target)
			if err != nil {
				t.Fatal(err)
			}
			set := cedar.NewPolicySet()
			set.Add("test", policy)
			if got, diag := cedar.Authorize(set, entities, request); got != tc.want || len(diag.Errors) != 0 {
				t.Fatalf("expected %v, got %v, diagnostics: %+v", tc.want, got, diag)
			}
		})
	}
	if policy, err := Bind(v, `permit(principal == ?principal, action, resource);`, "bad-target", request.Resource); err == nil || policy != nil {
		t.Fatal("accepted a cluster as a principal")
	}
}
