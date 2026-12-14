package validator

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrSchemaNotFound indicates no active schema revision exists for a GVK.
	ErrSchemaNotFound = errors.New("active storage schema not found")
	// ErrSchemaIncompatible indicates a candidate schema revision failed
	// compatibility checks against stored rows or writer round trips.
	ErrSchemaIncompatible = errors.New("schema revision incompatible with stored data")
	// ErrBudgetExhausted indicates CEL validation ran out of its cost budget.
	ErrBudgetExhausted = errors.New("CEL evaluation budget exhausted")
)

// FieldViolation identifies one invalid field without exposing rejected values.
type FieldViolation struct {
	Field   string
	Message string
}

// ValidationError represents invalid object content (client/writer input error),
// distinct from infrastructure failures such as DB outages or missing schemas.
type ValidationError struct {
	GVK      string
	Revision int64
	Fields   []FieldViolation
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		if f.Field != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", f.Field, f.Message))
		} else {
			parts = append(parts, f.Message)
		}
	}
	return fmt.Sprintf("storage validation failed for %s (revision %d): %s",
		e.GVK, e.Revision, strings.Join(parts, "; "))
}

// InfrastructureError wraps non-input failures (missing schema, DB read error,
// uncompilable schema, or exhausted CEL budget) so callers fail closed without
// misclassifying them as invalid user input.
type InfrastructureError struct {
	GVK      string
	Revision int64
	Cause    error
}

func (e *InfrastructureError) Error() string {
	return fmt.Sprintf("storage validation infrastructure error for %s (revision %d): %v",
		e.GVK, e.Revision, e.Cause)
}

func (e *InfrastructureError) Unwrap() error {
	return e.Cause
}
