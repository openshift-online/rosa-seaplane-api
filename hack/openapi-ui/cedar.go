package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz/schema"
)

// Neither handler has a signer. A draft stays on the loopback server until
// the developer confirms the separate policy create or update.
type cedarEditor struct {
	catalog   map[string]cedarAction
	validator *validate.Validator
}

type cedarAction struct {
	Resources []string `json:"resources,omitempty"`
	Parents   []string `json:"parents,omitempty"`
}

func newCedarEditor() cedarEditor {
	model, v, err := schema.Load()
	if err != nil {
		// The schema is a build-time asset, like the embedded HTML templates.
		panic(err)
	}
	catalog := make(map[string]cedarAction, len(model.Actions))
	for uid, action := range model.Actions {
		entry := cedarAction{}
		if action.AppliesTo != nil {
			for _, kind := range action.AppliesTo.Resources {
				entry.Resources = append(entry.Resources, strings.TrimPrefix(string(kind), "Seaplane::"))
			}
		}
		for parent := range action.Entity.Parents.All() {
			entry.Parents = append(entry.Parents, string(parent.ID))
		}
		slices.Sort(entry.Parents)
		catalog[string(uid.ID)] = entry
	}
	return cedarEditor{catalog: catalog, validator: v}
}

func (c cedarEditor) actions(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(c.catalog); err != nil {
		log.Printf("write Cedar action catalog: %v", err)
	}
}

func (c cedarEditor) validate(w http.ResponseWriter, r *http.Request) {
	content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, schema.MaxPolicyBytes))
	if err != nil {
		http.Error(w, "Could not read the statement. Maximum size is 64 KiB.", http.StatusRequestEntityTooLarge)
		return
	}
	if !utf8.Valid(content) {
		http.Error(w, "Expected UTF-8 Cedar text.", http.StatusBadRequest)
		return
	}
	if err := schema.Check(c.validator, string(content), "draft"); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
