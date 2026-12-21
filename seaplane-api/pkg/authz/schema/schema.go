// Package schema parses and validates Seaplane Cedar policies without storage or AWS access.
package schema

import (
	_ "embed"
	"fmt"

	cedar "github.com/cedar-policy/cedar-go"
	expast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/schema"
	"github.com/cedar-policy/cedar-go/x/exp/schema/resolved"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
)

//go:embed seaplane.cedarschema
var schemaContent []byte

// Load resolves the embedded Cedar schema and creates its strict validator.
func Load() (*resolved.Schema, *validate.Validator, error) {
	return parseSchema(schemaContent)
}

func parseSchema(content []byte) (*resolved.Schema, *validate.Validator, error) {
	var parsed schema.Schema
	if err := parsed.UnmarshalCedar(content); err != nil {
		return nil, nil, fmt.Errorf("schema parsing: %w", err)
	}
	model, err := parsed.Resolve()
	if err != nil {
		return nil, nil, fmt.Errorf("schema resolution: %w", err)
	}
	return model, validate.New(model, validate.WithStrict()), nil
}

// expPolicy returns a read-only policy AST view for the experimental schema validator.
func expPolicy(policy *cedar.Policy) *expast.Policy {
	return (*expast.Policy)(policy.AST())
}

// checkedPolicy parses exactly one Cedar statement and validates it against the schema.
func checkedPolicy(content, id string, v *validate.Validator) (*cedar.Policy, error) {
	policies, err := cedar.NewPolicyListFromBytes(id, []byte(content))
	if err != nil {
		return nil, err
	}
	if len(policies) != 1 {
		return nil, fmt.Errorf("policy record requires exactly one statement")
	}
	if err := v.Policy(id, expPolicy(policies[0])); err != nil {
		return nil, err
	}
	return policies[0], nil
}
