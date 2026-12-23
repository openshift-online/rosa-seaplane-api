package schema

import (
	"strings"
	"testing"
)

func TestParseSchemaErrors(t *testing.T) {
	for _, tc := range []struct{ source, stage string }{
		{"entity {", "schema parsing"},
		{"entity User in [MissingGroup];", "schema resolution"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			model, validator, err := parseSchema([]byte(tc.source))
			if err == nil || !strings.Contains(err.Error(), tc.stage) || model != nil || validator != nil {
				t.Fatalf("expected %s error and no usable schema, got %v, %v, %v", tc.stage, model, validator, err)
			}
		})
	}
}
