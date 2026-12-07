package storagecrd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

const (
	storageMarkerPrefix = "+seaplane:storage:"
	schemaMarkerPrefix  = "+seaplane:storage:schema="
	celMarkerPrefix     = "+seaplane:storage:cel="
)

type rawMarker struct {
	file   string
	line   int
	schema *StorageSchemaSpec
	cel    *StorageCELSpec
}

type structInfo struct {
	name        string
	structType  *ast.StructType
	typeMarkers []rawMarker
	fieldMarks  map[string][]rawMarker // keyed by Go field name
	isRoot      bool
}

// ScanStorageMarkers scans Go source files in apiDir for +seaplane:storage:*
// markers and resolves them to JSON paths rooted at each discovered root CRD.
func ScanStorageMarkers(apiDir string) ([]RuleBinding, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(apiDir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", apiDir, err)
	}

	structs := make(map[string]*structInfo)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}

		fullPath := filepath.Join(apiDir, entry.Name())
		file, err := parser.ParseFile(fset, fullPath, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", fullPath, err)
		}

		isGen := isGeneratedFile(entry.Name(), file)
		if err := collectFileStructs(fset, fullPath, file, isGen, structs); err != nil {
			return nil, err
		}
	}

	return resolveBindings(structs)
}

func isGeneratedFile(fileName string, file *ast.File) bool {
	if strings.HasPrefix(fileName, "zz_generated.") {
		return true
	}
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "Code generated") && strings.Contains(c.Text, "DO NOT EDIT") {
				return true
			}
		}
	}
	return false
}

func collectFileStructs(
	fset *token.FileSet,
	filePath string,
	file *ast.File,
	isGen bool,
	structs map[string]*structInfo,
) error {
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.TYPE {
			continue
		}

		for _, spec := range genDecl.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}

			docGroups := []*ast.CommentGroup{genDecl.Doc, typeSpec.Doc}
			typeMarks, err := parseMarkerGroups(fset, filePath, isGen, docGroups...)
			if err != nil {
				return err
			}

			st, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				if len(typeMarks) > 0 {
					return fmt.Errorf("%s:%d: storage markers are only supported on struct types and fields, not %s",
						filePath, typeMarks[0].line, typeSpec.Name.Name)
				}
				continue
			}

			info := &structInfo{
				name:        typeSpec.Name.Name,
				structType:  st,
				typeMarkers: typeMarks,
				fieldMarks:  make(map[string][]rawMarker),
				isRoot:      hasKubeObjectMeta(st) && !strings.HasSuffix(typeSpec.Name.Name, "List"),
			}

			for _, field := range st.Fields.List {
				fMarks, err := parseMarkerGroups(fset, filePath, isGen, field.Doc, field.Comment)
				if err != nil {
					return err
				}
				if len(fMarks) == 0 {
					continue
				}
				if len(field.Names) == 0 {
					return fmt.Errorf("%s:%d: storage markers on anonymous embedded field in %s are not supported",
						filePath, fMarks[0].line, typeSpec.Name.Name)
				}
				for _, ident := range field.Names {
					info.fieldMarks[ident.Name] = append(info.fieldMarks[ident.Name], fMarks...)
				}
			}

			structs[info.name] = info
		}
	}
	return nil
}

func hasKubeObjectMeta(st *ast.StructType) bool {
	hasTypeMeta := false
	hasObjectMeta := false
	for _, f := range st.Fields.List {
		sel, ok := f.Type.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if sel.Sel.Name == "TypeMeta" {
			hasTypeMeta = true
		}
		if sel.Sel.Name == "ObjectMeta" {
			hasObjectMeta = true
		}
	}
	return hasTypeMeta && hasObjectMeta
}

func parseMarkerGroups(fset *token.FileSet, filePath string, isGen bool, groups ...*ast.CommentGroup) ([]rawMarker, error) {
	var out []rawMarker
	for _, g := range groups {
		if g == nil {
			continue
		}
		for _, c := range g.List {
			lineText := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
			if !strings.HasPrefix(lineText, storageMarkerPrefix) {
				continue
			}

			line := fset.Position(c.Pos()).Line
			if isGen {
				return nil, fmt.Errorf("%s:%d: storage markers must not be placed in generated file %s",
					filePath, line, filepath.Base(filePath))
			}

			m, err := parseSingleMarker(filePath, line, lineText)
			if err != nil {
				return nil, err
			}
			out = append(out, m)
		}
	}
	return out, nil
}

func parseSingleMarker(filePath string, line int, text string) (rawMarker, error) {
	switch {
	case strings.HasPrefix(text, schemaMarkerPrefix):
		payload := strings.TrimSpace(strings.TrimPrefix(text, schemaMarkerPrefix))
		var spec StorageSchemaSpec
		if err := decodeStrictJSON(payload, &spec); err != nil {
			return rawMarker{}, fmt.Errorf("%s:%d: invalid %s marker: %w", filePath, line, schemaMarkerPrefix, err)
		}
		return rawMarker{file: filePath, line: line, schema: &spec}, nil

	case strings.HasPrefix(text, celMarkerPrefix):
		payload := strings.TrimSpace(strings.TrimPrefix(text, celMarkerPrefix))
		var spec StorageCELSpec
		if err := decodeStrictJSON(payload, &spec); err != nil {
			return rawMarker{}, fmt.Errorf("%s:%d: invalid %s marker: %w", filePath, line, celMarkerPrefix, err)
		}
		if strings.TrimSpace(spec.Rule) == "" {
			return rawMarker{}, fmt.Errorf("%s:%d: storage CEL marker requires a non-empty rule", filePath, line)
		}
		return rawMarker{file: filePath, line: line, cel: &spec}, nil

	default:
		return rawMarker{}, fmt.Errorf("%s:%d: unknown storage marker %q (expected %s or %s)",
			filePath, line, text, schemaMarkerPrefix, celMarkerPrefix)
	}
}

func decodeStrictJSON(raw string, dst any) error {
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("unexpected trailing JSON content")
	}
	return nil
}

// resolveBindings walks every root CRD's reachable local struct graph so each
// marker binds to its full JSON path on the owning root CRD Kind(s).
func resolveBindings(structs map[string]*structInfo) ([]RuleBinding, error) {
	var roots []string
	for name, info := range structs {
		if info.isRoot {
			roots = append(roots, name)
		}
	}
	sort.Strings(roots)

	reached := make(map[string]bool)
	var bindings []RuleBinding

	for _, rootKind := range roots {
		visited := make(map[string]bool)
		walkStruct(rootKind, rootKind, "", structs, visited, reached, &bindings)
	}

	// Reject markers placed on unreachable local structs so rules are never silently dropped.
	var unreachable []string
	for name, info := range structs {
		if reached[name] {
			continue
		}
		if len(info.typeMarkers) > 0 || len(info.fieldMarks) > 0 {
			unreachable = append(unreachable, name)
		}
	}
	if len(unreachable) > 0 {
		sort.Strings(unreachable)
		return nil, fmt.Errorf("storage markers found on structs not reachable from any root CRD: %s",
			strings.Join(unreachable, ", "))
	}

	return bindings, nil
}

func walkStruct(
	rootKind string,
	structName string,
	basePath string,
	structs map[string]*structInfo,
	visited map[string]bool,
	reached map[string]bool,
	bindings *[]RuleBinding,
) {
	visitKey := structName + "@" + basePath
	if visited[visitKey] {
		return
	}
	visited[visitKey] = true

	info, ok := structs[structName]
	if !ok {
		return
	}
	reached[structName] = true

	for _, m := range info.typeMarkers {
		*bindings = append(*bindings, makeBinding(rootKind, basePath, m))
	}

	for _, field := range info.structType.Fields.List {
		jsonName, inline, skip := parseJSONTag(field)
		if skip {
			continue
		}

		fieldPath := basePath
		if !inline {
			fieldPath = joinJSONPath(basePath, jsonName)
		}

		for _, ident := range field.Names {
			for _, m := range info.fieldMarks[ident.Name] {
				*bindings = append(*bindings, makeBinding(rootKind, fieldPath, m))
			}
		}

		childTypeName, isSlice, isMap := unwrapLocalTypeName(field.Type)
		if childTypeName == "" {
			continue
		}
		nextPath := fieldPath
		if isSlice {
			nextPath = fieldPath + "[]"
		} else if isMap {
			nextPath = fieldPath + ".*"
		}
		walkStruct(rootKind, childTypeName, nextPath, structs, visited, reached, bindings)
	}
}

func makeBinding(rootKind, basePath string, m rawMarker) RuleBinding {
	b := RuleBinding{
		OwnerKind:  rootKind,
		SourceFile: m.file,
		SourceLine: m.line,
	}
	if m.schema != nil {
		b.Path = joinJSONPath(basePath, m.schema.Path)
		b.Schema = m.schema
	}
	if m.cel != nil {
		b.Path = joinJSONPath(basePath, m.cel.Path)
		b.CEL = &apiextensionsv1.ValidationRule{
			Rule:              m.cel.Rule,
			Message:           m.cel.Message,
			MessageExpression: m.cel.MessageExpression,
			FieldPath:         m.cel.FieldPath,
			OptionalOldSelf:   m.cel.OptionalOldSelf,
		}
	}
	return b
}

func parseJSONTag(field *ast.Field) (name string, inline bool, skip bool) {
	if field.Tag == nil {
		if len(field.Names) == 0 {
			return "", true, false
		}
		return field.Names[0].Name, false, false
	}

	rawTag := strings.Trim(field.Tag.Value, "`")
	jsonTag := reflect.StructTag(rawTag).Get("json")
	if jsonTag == "-" {
		return "", false, true
	}

	parts := strings.Split(jsonTag, ",")
	for _, opt := range parts[1:] {
		if opt == "inline" {
			return "", true, false
		}
	}
	if parts[0] != "" {
		return parts[0], false, false
	}
	if len(field.Names) == 0 {
		return "", true, false
	}
	return field.Names[0].Name, false, false
}

func unwrapLocalTypeName(expr ast.Expr) (name string, isSlice bool, isMap bool) {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name, false, false
	case *ast.StarExpr:
		return unwrapLocalTypeName(t.X)
	case *ast.ArrayType:
		n, _, _ := unwrapLocalTypeName(t.Elt)
		return n, true, false
	case *ast.MapType:
		n, _, _ := unwrapLocalTypeName(t.Value)
		return n, false, true
	default:
		// SelectorExpr (external package like hypershiftv1beta1.*) is not a local struct.
		return "", false, false
	}
}

func joinJSONPath(base, rel string) string {
	base = strings.Trim(base, ".")
	rel = strings.Trim(rel, ".")
	if base == "" {
		return rel
	}
	if rel == "" {
		return base
	}
	return base + "." + rel
}
