package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// IsExcludedGVK reports whether gvk is exempt from storage schema validation.
// Saved rendered hypershift.openshift.io/v1beta1 HostedCluster and NodePool
// records are excluded by design.
func IsExcludedGVK(gvk schema.GroupVersionKind) bool {
	if gvk.Group == "hypershift.openshift.io" && gvk.Version == "v1beta1" {
		return gvk.Kind == "HostedCluster" || gvk.Kind == "NodePool"
	}
	// shortcut: temporary account allowlist stores empty core/v1 ConfigMaps in seaplane-db; remove once migrated to DynamoDB.
	return gvk.Group == "" && gvk.Version == "v1" && gvk.Kind == "ConfigMap"
}

// Set holds an immutable startup-compiled map of CRD validators keyed by GVK.
type Set struct {
	validators map[schema.GroupVersionKind]*CompiledValidator
	logger     logr.Logger
}

// LoadFS compiles every CRD YAML file in fsys into an immutable validator Set.
func LoadFS(ctx context.Context, fsys fs.FS, logger logr.Logger) (*Set, error) {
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
	return &Set{validators: compiled, logger: logger}, nil
}

// Validate checks candidateJSON (and optional oldJSON on updates) for gvk.
// Excluded GVKs pass immediately; unknown non-excluded GVKs fail closed.
func (s *Set) Validate(ctx context.Context, gvk schema.GroupVersionKind, candidateJSON, oldJSON []byte) error {
	if IsExcludedGVK(gvk) {
		return nil
	}
	cv, ok := s.validators[gvk]
	if !ok {
		return fmt.Errorf("storage validation schema not found for %s", formatGVK(gvk))
	}
	if err := cv.Validate(ctx, candidateJSON, oldJSON); err != nil {
		s.logger.Info("storage validation rejected write", "gvk", cv.gvkStr, "reason", err.Error())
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
// removes one or more existing finalizers while leaving spec, deletionTimestamp,
// and all other metadata unchanged.
func IsFinalizerOnlyRemoval(
	oldDeletionTS, newDeletionTS *time.Time,
	oldSpec, newSpec, oldMeta, newMeta json.RawMessage,
) bool {
	if oldDeletionTS == nil || newDeletionTS == nil || !oldDeletionTS.Equal(*newDeletionTS) {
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
