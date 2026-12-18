package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Set holds an immutable startup-compiled map of CRD validators keyed by GVK
// plus caller-supplied excluded GVKs.
type Set struct {
	validators map[schema.GroupVersionKind]*CompiledValidator
	excluded   map[schema.GroupVersionKind]bool
	logger     logr.Logger
}

// LoadFS compiles every CRD YAML file in fsys into an immutable validator Set.
func LoadFS(ctx context.Context, fsys fs.FS, excluded []schema.GroupVersionKind, logger logr.Logger) (*Set, error) {
	if logger.GetSink() == nil {
		logger = logr.Discard()
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read validation CRDs dir: %w", err)
	}

	var names []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no CRD YAML files found in validation CRDs filesystem")
	}
	sort.Strings(names)

	compiled := make(map[schema.GroupVersionKind]*CompiledValidator, len(names))
	for _, name := range names {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read CRD %s: %w", name, err)
		}
		perVer, err := CompileCRD(ctx, raw)
		if err != nil {
			return nil, fmt.Errorf("compile CRD %s: %w", name, err)
		}
		for gvk, cv := range perVer {
			if _, exists := compiled[gvk]; exists {
				return nil, fmt.Errorf("duplicate CRD validator for GVK %s in %s", formatGVK(gvk), name)
			}
			compiled[gvk] = cv
		}
	}

	excludedMap := make(map[schema.GroupVersionKind]bool, len(excluded))
	for _, gvk := range excluded {
		excludedMap[gvk] = true
	}

	return &Set{validators: compiled, excluded: excludedMap, logger: logger}, nil
}

// VerifyScheme checks that every Seaplane client.Object type registered in
// scheme (group seaplane.io or *.seaplane.io) either has a compiled CRD
// validator or is explicitly listed in excluded GVKs.
func (s *Set) VerifyScheme(scheme *runtime.Scheme) error {
	if scheme == nil {
		return nil
	}
	clientObjType := reflect.TypeOf((*client.Object)(nil)).Elem()
	var missing []string
	for gvk, goType := range scheme.AllKnownTypes() {
		if gvk.Group != "seaplane.io" && !strings.HasSuffix(gvk.Group, ".seaplane.io") {
			continue
		}
		if !reflect.PointerTo(goType).Implements(clientObjType) {
			continue
		}
		if _, ok := s.validators[gvk]; ok || s.excluded[gvk] {
			continue
		}
		missing = append(missing, formatGVK(gvk))
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("registered scheme GVKs have no validation CRD and are not excluded: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Validate checks candidateJSON (and optional oldJSON on updates) for gvk.
// Excluded GVKs pass immediately; unknown non-excluded GVKs fail closed.
func (s *Set) Validate(ctx context.Context, gvk schema.GroupVersionKind, candidateJSON, oldJSON []byte) error {
	if s.excluded[gvk] {
		return nil
	}
	cv, ok := s.validators[gvk]
	if !ok {
		return fmt.Errorf("storage validation schema not found for %s", formatGVK(gvk))
	}
	if err := cv.Validate(ctx, candidateJSON, oldJSON); err != nil {
		s.logger.Info("storage validation rejected write", "gvk", cv.gvkStr, "reason", err.Error())
		var valErr *ValidationError
		if errors.As(err, &valErr) && len(valErr.rawErrors) > 0 {
			s.logger.V(1).Info("storage validation raw errors", "gvk", cv.gvkStr, "errors", valErr.rawErrors)
		}
		return err
	}
	return nil
}

// AssembleObjectJSON builds the complete Kubernetes object JSON (apiVersion,
// kind, metadata, spec, status) from seaplane-db columns for whole-object validation.
func AssembleObjectJSON(
	gvk schema.GroupVersionKind,
	namespace, name, uid string,
	objectVersion int64,
	spec, status, metadata json.RawMessage,
	deletionTS *time.Time,
	createdAt *time.Time,
) ([]byte, error) {
	meta := make(map[string]any)
	if len(metadata) > 0 && string(metadata) != "null" {
		if err := json.Unmarshal(metadata, &meta); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}
	meta["name"] = name
	if namespace != "" {
		meta["namespace"] = namespace
	}
	if uid != "" {
		meta["uid"] = uid
	}
	if objectVersion > 0 {
		meta["resourceVersion"] = strconv.FormatInt(objectVersion, 10)
	}
	if deletionTS != nil {
		meta["deletionTimestamp"] = deletionTS.UTC().Format(time.RFC3339)
	}
	if createdAt != nil && !createdAt.IsZero() {
		meta["creationTimestamp"] = createdAt.UTC().Format(time.RFC3339)
	}

	obj := map[string]any{
		"apiVersion": gvk.GroupVersion().String(),
		"kind":       gvk.Kind,
		"metadata":   meta,
	}
	if len(spec) > 0 && string(spec) != "null" {
		obj["spec"] = spec
	}
	if len(status) > 0 && string(status) != "null" {
		obj["status"] = status
	}
	return json.Marshal(obj)
}

// IsFinalizerOnlyRemoval reports whether an update on a deleting row only
// removes one or more existing finalizers while leaving spec and all other
// metadata unchanged. Updates never modify deletionTimestamp.
func IsFinalizerOnlyRemoval(
	deletionTS *time.Time,
	oldSpec, newSpec, oldMeta, newMeta json.RawMessage,
) bool {
	if deletionTS == nil {
		return false
	}
	oldSpecVal, ok := decodeExactJSON(oldSpec)
	if !ok {
		return false
	}
	newSpecVal, ok := decodeExactJSON(newSpec)
	if !ok || !reflect.DeepEqual(oldSpecVal, newSpecVal) {
		return false
	}

	prevVal, ok := decodeExactJSON(oldMeta)
	if !ok {
		return false
	}
	curVal, ok := decodeExactJSON(newMeta)
	if !ok {
		return false
	}
	prevMap, ok1 := prevVal.(map[string]any)
	curMap, ok2 := curVal.(map[string]any)
	if !ok1 || !ok2 {
		return false
	}

	prevFin, ok := stringSlice(prevMap["finalizers"])
	if !ok {
		return false
	}
	curFin, ok := stringSlice(curMap["finalizers"])
	if !ok || len(curFin) >= len(prevFin) {
		return false
	}

	prevSet := make(map[string]int, len(prevFin))
	for _, f := range prevFin {
		prevSet[f]++
	}
	for _, f := range curFin {
		if prevSet[f] == 0 {
			return false
		}
		prevSet[f]--
	}

	// Compare all remaining metadata fields (labels, annotations, ownerReferences, etc.).
	delete(prevMap, "finalizers")
	delete(curMap, "finalizers")
	return reflect.DeepEqual(prevMap, curMap)
}

func decodeExactJSON(raw json.RawMessage) (any, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

func stringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func formatGVK(gvk schema.GroupVersionKind) string {
	return gvk.Group + "/" + gvk.Version + "/" + gvk.Kind
}
