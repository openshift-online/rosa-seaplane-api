package schema

import (
	"strings"
	"testing"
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
