package schema

import (
	"fmt"
	"slices"
	"strings"
	"text/scanner"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
)

// MaxPolicyBytes is the storage limit for one Cedar statement.
const MaxPolicyBytes = 64 * 1024

// Check validates a draft exactly as a policy create or update would, before attachment.
func Check(v *validate.Validator, content, id string) error {
	_, err := Bind(v, content, id, cedar.NewEntityUID("Seaplane::Principal", "template-validation"))
	return err
}

// Bind validates a Cedar policy and binds any ?principal template slot to the supplied principal.
func Bind(v *validate.Validator, content, id string, target cedar.EntityUID) (*cedar.Policy, error) {
	if len(content) > MaxPolicyBytes {
		return nil, fmt.Errorf("policy exceeds %d bytes", MaxPolicyBytes)
	}
	start, end, operator, err := templateScope(content)
	if err != nil {
		return nil, err
	}
	if operator == "" {
		return checkedPolicy(content, id, v)
	}
	policy, err := checkedPolicy(content[:start]+"principal"+content[end:], id, v)
	if err != nil {
		return nil, err
	}
	ast := policy.AST()
	if operator == "in" {
		ast.PrincipalIn(target)
	} else {
		ast.PrincipalEq(target)
	}
	bound := cedar.NewPolicyFromAST(ast)
	if err := v.Policy(id, expPolicy(bound)); err != nil {
		return nil, err
	}
	return bound, nil
}

// templateScope locates a principal == ?principal or principal in ?principal header.
// It skips annotations and comments and rejects other principal template forms.
func templateScope(content string) (int, int, string, error) {
	var scan scanner.Scanner
	scan.Init(strings.NewReader(content))
	scan.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	var scanErr error
	scan.Error = func(_ *scanner.Scanner, message string) { scanErr = fmt.Errorf("template header: %s", message) }
	token := scan.Scan()
	for token == '@' {
		if scan.Scan() != scanner.Ident || scan.Scan() != '(' || scan.Scan() != scanner.String || scan.Scan() != ')' {
			return 0, 0, "", fmt.Errorf("invalid policy annotation")
		}
		token = scan.Scan()
	}
	if token != scanner.Ident || (scan.TokenText() != "permit" && scan.TokenText() != "forbid") || scan.Scan() != '(' {
		return 0, 0, "", nil
	}
	token = scan.Scan()
	start := scan.Offset
	header := []string{}
	for token != ',' && token != scanner.EOF && len(header) < 10 {
		header = append(header, scan.TokenText())
		token = scan.Scan()
	}
	if scanErr != nil {
		return 0, 0, "", scanErr
	}
	if !slices.Contains(header, "?") {
		return 0, 0, "", nil
	}
	if token == ',' && slices.Equal(header, []string{"principal", "in", "?", "principal"}) {
		return start, scan.Offset, "in", nil
	}
	if token == ',' && slices.Equal(header, []string{"principal", "=", "=", "?", "principal"}) {
		return start, scan.Offset, "==", nil
	}
	return 0, 0, "", fmt.Errorf("template requires principal == ?principal or principal in ?principal")
}
