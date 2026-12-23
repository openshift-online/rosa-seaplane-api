package authz

import (
	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/x/exp/schema/resolved"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz/schema"
)

func loadSchema() (*resolved.Schema, *validate.Validator, error) {
	return schema.Load()
}

// entityUID creates an entity identifier in the Seaplane namespace.
func entityUID(kind, id string) cedar.EntityUID {
	return cedar.NewEntityUID(cedar.EntityType("Seaplane::"+kind), cedar.String(id))
}

// bindPolicy binds the template slot to the principal named in the attachment.
func (s *Store) bindPolicy(content, id string, principal principalARN) (*cedar.Policy, error) {
	kind := "Principal"
	if principal.kind == "role" {
		kind = "Role"
	}
	return schema.Bind(s.validator, content, id, entityUID(kind, principal.original))
}

// newFailure associates an internal cause and optional provenance with an authorization failure stage.
func newFailure(stage Stage, err error, provenance ...Provenance) *Failure {
	return &Failure{Stage: stage, Err: err, Provenance: provenance}
}
