package featuregate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// ValidationOverride describes targeted mid-lifecycle adjustments applied on
// top of the kubebuilder/HyperShift CRD baseline for a single JSON field path.
type ValidationOverride struct {
	FieldPath      string
	Required       *bool
	Nullable       *bool
	ClearDefault   bool
	ClearMinimum   bool
	ClearMinLength bool
	MaxItems       *int64
	AnyOf          []apiextensionsv1.JSONSchemaProps
	Enum           []string
	// ReplaceCEL maps exact upstream CEL rule text to its replacement rule text.
	// An empty replacement deletes the matching rule. Matching by exact rule text
	// avoids positional-index fragility and fails CI if upstream changes the rule.
	ReplaceCEL map[string]string
	// AddCEL appends additional CEL validation rules to the target node.
	AddCEL []apiextensionsv1.ValidationRule
}

func ptr[T any](v T) *T { return &v }

// LifecycleValidationOverrides lists the targeted mid-lifecycle overrides per
// CRD Kind. Any field not listed here inherits its kubebuilder and upstream
// HyperShift OpenAPI and CEL validation rules unchanged.
var LifecycleValidationOverrides = map[string][]ValidationOverride{
	"Cluster": {
		{
			// [mid-lifecycle] Bound services for CEL static cost budget and allow null before render populates services.
			FieldPath: "spec.hostedCluster.services",
			Required:  ptr(false),
			Nullable:  ptr(true),
			MaxItems:  ptr(int64(20)),
		},
		{
			// [mid-lifecycle] Release image is resolved asynchronously after Cluster creation.
			FieldPath:      "spec.hostedCluster.release.image",
			Required:       ptr(false),
			ClearMinLength: true,
			ReplaceCEL: map[string]string{
				`self.matches('^(\\w+\\S+)$')`: `self == '' || self.matches('^(\\w+\\S+)$')`,
			},
		},
		{
			// [defaulting gap] Unset autoscaling.scaling serializes as "" until defaulted.
			FieldPath:    "spec.hostedCluster.autoscaling.scaling",
			ClearDefault: true,
			Enum:         []string{"", "ScaleUpOnly", "ScaleUpAndScaleDown"},
		},
		{
			// [defaulting gap] Allow scaleDown when scaling is still unset ("") before defaulting.
			FieldPath: "spec.hostedCluster.autoscaling",
			ReplaceCEL: map[string]string{
				"self.scaling == 'ScaleUpAndScaleDown' ? true : !has(self.scaleDown)": "!has(self.scaleDown) || !has(self.scaling) || self.scaling == '' || self.scaling == 'ScaleUpAndScaleDown'",
			},
		},
		{
			// [mid-lifecycle] Allow omitted etcd or backup-only managed etcd before render defaults Managed; freeze managementType once set.
			FieldPath: "spec.hostedCluster.etcd",
			Required:  ptr(false),
			ReplaceCEL: map[string]string{
				"self.managementType == 'Managed' ? has(self.managed) : !has(self.managed)":       "(has(self.managementType) && self.managementType == 'Managed') ? has(self.managed) : ((!has(self.managementType) || self.managementType == '') ? true : !has(self.managed))",
				"self.managementType == 'Unmanaged' ? has(self.unmanaged) : !has(self.unmanaged)": "(has(self.managementType) && self.managementType == 'Unmanaged') ? has(self.unmanaged) : !has(self.unmanaged)",
			},
			AddCEL: []apiextensionsv1.ValidationRule{{
				Rule:    "(!has(oldSelf.managementType) || oldSelf.managementType == '') ? true : (has(self.managementType) && self.managementType == oldSelf.managementType)",
				Message: "etcd managementType cannot be removed or changed once set",
			}},
		},
		{
			// [mid-lifecycle] Backup-only Cluster requests omit etcd storage until render applies PersistentVolume defaults.
			FieldPath: "spec.hostedCluster.etcd.managed.storage.type",
			Enum:      []string{"", "PersistentVolume"},
		},
		{
			// [defaulting gap] Allow unset managementType ("") before render defaults Managed; immutable once set.
			FieldPath: "spec.hostedCluster.etcd.managementType",
			Required:  ptr(false),
			Enum:      []string{"", "Managed", "Unmanaged"},
			ReplaceCEL: map[string]string{
				"self == oldSelf": "oldSelf == '' || self == oldSelf",
			},
		},
		{
			// [defaulting gap] Networking CIDRs are defaulted at render time when omitted on create.
			FieldPath: "spec.hostedCluster.networking",
			Required:  ptr(false),
			ReplaceCEL: map[string]string{
				"(!has(self.machineNetwork) && self.clusterNetwork.all(c, self.serviceNetwork.all(s, c.cidr != s.cidr)) || (has(self.machineNetwork) && (self.machineNetwork.all(m, self.clusterNetwork.all(c, m.cidr != c.cidr)) && self.machineNetwork.all(m, self.serviceNetwork.all(s, m.cidr != s.cidr)) && self.clusterNetwork.all(c, self.serviceNetwork.all(s, c.cidr != s.cidr)))))": "!has(self.clusterNetwork) || !has(self.serviceNetwork) || (!has(self.machineNetwork) && self.clusterNetwork.all(c, self.serviceNetwork.all(s, c.cidr != s.cidr)) || (has(self.machineNetwork) && (self.machineNetwork.all(m, self.clusterNetwork.all(c, m.cidr != c.cidr)) && self.machineNetwork.all(m, self.serviceNetwork.all(s, m.cidr != s.cidr)) && self.clusterNetwork.all(c, self.serviceNetwork.all(s, c.cidr != s.cidr)))))",
			},
		},
		{
			// [defaulting gap] Allow initial populate of clusterNetwork when empty; immutable once set.
			FieldPath: "spec.hostedCluster.networking.clusterNetwork",
			ReplaceCEL: map[string]string{
				"self == oldSelf": "size(oldSelf) == 0 || self == oldSelf",
			},
		},
		{
			// [defaulting gap] Allow initial populate of serviceNetwork when empty; immutable once set.
			FieldPath: "spec.hostedCluster.networking.serviceNetwork",
			ReplaceCEL: map[string]string{
				"self == oldSelf": "size(oldSelf) == 0 || self == oldSelf",
			},
		},
		{
			// [defaulting gap] Allow initial populate of machineNetwork when empty; immutable once set.
			FieldPath: "spec.hostedCluster.networking.machineNetwork",
			ReplaceCEL: map[string]string{
				"self == oldSelf": "size(oldSelf) == 0 || self == oldSelf",
			},
		},
		{
			// [defaulting gap] Allow initial populate of networkType when empty; immutable once set.
			FieldPath: "spec.hostedCluster.networking.networkType",
			ReplaceCEL: map[string]string{
				"self == oldSelf": "oldSelf == '' || self == oldSelf",
			},
		},
		{
			// [defaulting gap] Platform block is populated by the operator renderer when omitted on create.
			FieldPath: "spec.hostedCluster.platform",
			Required:  ptr(false),
		},
		{
			// [defaulting gap] Platform type is defaulted to AWS at render time when omitted on create.
			FieldPath: "spec.hostedCluster.platform.type",
			Required:  ptr(false),
		},
		{
			// [mid-lifecycle] PullSecret is service-set and wired by the operator at render time.
			FieldPath: "spec.hostedCluster.pullSecret",
			Required:  ptr(false),
		},
	},
	"NodePool": {
		{
			// [mid-lifecycle] Bound taints array so upstream taint regex CEL rules fit static cost budgets.
			FieldPath: "spec.nodePool.taints",
			MaxItems:  ptr(int64(50)),
		},
		{
			// [defaulting gap] Unset rootVolume.size serializes as 0 until render applies default volume size.
			FieldPath:    "spec.nodePool.platform.aws.rootVolume.size",
			ClearMinimum: true,
			AnyOf: []apiextensionsv1.JSONSchemaProps{
				{Enum: []apiextensionsv1.JSON{{Raw: []byte("0")}}},
				{Minimum: ptr(8.0)},
			},
		},
		{
			// [mid-lifecycle] Release image is resolved asynchronously after NodePool creation.
			FieldPath:      "spec.nodePool.release.image",
			Required:       ptr(false),
			ClearMinLength: true,
			ReplaceCEL: map[string]string{
				`self.matches('^(\\w+\\S+)$')`: `self == '' || self.matches('^(\\w+\\S+)$')`,
			},
		},
		{
			// [defaulting gap] Renderer defaults empty upgradeType to Replace (InPlace is valid only on create), so empty may transition only to Replace.
			FieldPath: "spec.nodePool.management",
			AddCEL: []apiextensionsv1.ValidationRule{{
				Rule:    "(!has(oldSelf.upgradeType) || oldSelf.upgradeType == '') ? (!has(self.upgradeType) || self.upgradeType == '' || self.upgradeType == 'Replace') : (has(self.upgradeType) && self.upgradeType == oldSelf.upgradeType)",
				Message: "upgradeType cannot be removed or changed once set (empty may transition only to Replace)",
			}},
		},
		{
			// [defaulting gap] Match parent upgradeType rule: allow "" on create and "" -> Replace only.
			FieldPath: "spec.nodePool.management.upgradeType",
			Required:  ptr(false),
			Enum:      []string{"", "Replace", "InPlace"},
			ReplaceCEL: map[string]string{
				"self == oldSelf": "oldSelf == '' ? (self == '' || self == 'Replace') : self == oldSelf",
			},
		},
		{
			// [defaulting gap] Allow rollingUpdate when replace.strategy is unset ("") before render defaults RollingUpdate.
			FieldPath:    "spec.nodePool.management.replace",
			ClearDefault: true,
			ReplaceCEL: map[string]string{
				"!has(self.rollingUpdate) || self.strategy == 'RollingUpdate'": "!has(self.rollingUpdate) || !has(self.strategy) || self.strategy == '' || self.strategy == 'RollingUpdate'",
			},
		},
		{
			// [defaulting gap] Unset replace.strategy serializes as "" before render defaults RollingUpdate.
			FieldPath: "spec.nodePool.management.replace.strategy",
			Enum:      []string{"", "RollingUpdate", "OnDelete"},
		},
		{
			// [defaulting gap] Allow maxSurge when upgradeType is unset ("") because render defaults it to Replace.
			FieldPath: "spec",
			ReplaceCEL: map[string]string{
				"!has(self.maxSurge) || !has(self.nodePool) || !has(self.nodePool.management) || self.nodePool.management.upgradeType == 'Replace'": "!has(self.maxSurge) || !has(self.nodePool) || !has(self.nodePool.management) || !has(self.nodePool.management.upgradeType) || self.nodePool.management.upgradeType == '' || self.nodePool.management.upgradeType == 'Replace'",
			},
		},
		{
			// [defaulting gap] Clear CRD default so unset HTTP tokens stays empty until render preserves HyperShift default.
			FieldPath:    "spec.ec2InstanceMetadataHttpTokens",
			ClearDefault: true,
		},
	},
}

// ApplyValidationOverridesDir applies LifecycleValidationOverrides to every
// CRD YAML file in crdDir in place and validates each resulting CRD against
// Kubernetes static OpenAPI + CEL validation.
func ApplyValidationOverridesDir(ctx context.Context, crdDir string) error {
	entries, err := os.ReadDir(crdDir)
	if err != nil {
		return fmt.Errorf("reading CRD dir %s: %w", crdDir, err)
	}

	var files []string
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".yaml") || strings.HasSuffix(e.Name(), ".yml")) {
			files = append(files, filepath.Join(crdDir, e.Name()))
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return fmt.Errorf("no CRD YAML files found in %s", crdDir)
	}

	for _, path := range files {
		if err := ApplyValidationOverridesFile(ctx, path); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
	}
	return nil
}

// ApplyValidationOverridesFile applies declared overrides for the CRD's Kind,
// compiles/validates the CRD with apiextensions-apiserver, and writes it back.
func ApplyValidationOverridesFile(ctx context.Context, crdPath string) error {
	raw, err := os.ReadFile(crdPath)
	if err != nil {
		return fmt.Errorf("reading CRD: %w", err)
	}

	if err := ensureSingleYAMLDocument(raw); err != nil {
		return err
	}

	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		return fmt.Errorf("unmarshaling CRD: %w", err)
	}
	if crd.APIVersion != "apiextensions.k8s.io/v1" || crd.Kind != "CustomResourceDefinition" {
		return fmt.Errorf("unexpected document GVK %s/%s: expected apiextensions.k8s.io/v1 CustomResourceDefinition",
			crd.APIVersion, crd.Kind)
	}

	overrides := LifecycleValidationOverrides[crd.Spec.Names.Kind]
	for vi := range crd.Spec.Versions {
		v := &crd.Spec.Versions[vi]
		if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			continue
		}
		for _, ov := range overrides {
			if err := applySingleOverride(v.Schema.OpenAPIV3Schema, ov); err != nil {
				return fmt.Errorf("version %s override %q: %w", v.Name, ov.FieldPath, err)
			}
		}
	}

	if err := ValidateCompiledCRD(ctx, &crd); err != nil {
		return fmt.Errorf("static CRD validation failed: %w", err)
	}

	if len(overrides) == 0 {
		return nil
	}

	out, err := yaml.Marshal(&crd)
	if err != nil {
		return fmt.Errorf("marshaling CRD: %w", err)
	}
	return writeFileAtomically(crdPath, out)
}

func ensureSingleYAMLDocument(raw []byte) error {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("decoding YAML document: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err != nil {
			return fmt.Errorf("decoding trailing YAML document: %w", err)
		}
		return fmt.Errorf("expected single YAML document, found multiple documents")
	}
	return nil
}

func writeFileAtomically(path string, data []byte) (retErr error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".crd-override-*.yaml")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpName := tmp.Name()
	closed := false
	renamed := false
	defer func() {
		if !closed {
			if cErr := tmp.Close(); cErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("closing temp file on cleanup: %w", cErr))
			}
		}
		if !renamed {
			if rErr := os.Remove(tmpName); rErr != nil && !os.IsNotExist(rErr) {
				retErr = errors.Join(retErr, fmt.Errorf("removing temp file on cleanup: %w", rErr))
			}
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("writing temp file: %w", err)
	}
	if err := tmp.Chmod(0644); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	closed = true
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("renaming temp file: %w", err)
	}
	renamed = true
	return nil
}

func applySingleOverride(root *apiextensionsv1.JSONSchemaProps, ov ValidationOverride) error {
	var segments []string
	if ov.FieldPath != "" {
		segments = strings.Split(ov.FieldPath, ".")
	}

	// Handle Required on the parent object's required slice.
	if ov.Required != nil {
		if len(segments) == 0 {
			return fmt.Errorf("cannot set required on root schema")
		}
		parentSegs := segments[:len(segments)-1]
		childName := segments[len(segments)-1]
		if err := mutateSchemaPath(root, parentSegs, ov.FieldPath, func(parent *apiextensionsv1.JSONSchemaProps) error {
			if parent.Properties == nil {
				return fmt.Errorf("parent of %q has no properties", ov.FieldPath)
			}
			if _, ok := parent.Properties[childName]; !ok {
				return fmt.Errorf("property %q not found on parent", childName)
			}
			parent.Required = setRequiredEntry(parent.Required, childName, *ov.Required)
			return nil
		}); err != nil {
			return err
		}
	}

	return mutateSchemaPath(root, segments, ov.FieldPath, func(node *apiextensionsv1.JSONSchemaProps) error {
		if ov.Nullable != nil {
			node.Nullable = *ov.Nullable
		}
		if ov.ClearDefault {
			node.Default = nil
		}
		if ov.ClearMinimum {
			node.Minimum = nil
			node.ExclusiveMinimum = false
		}
		if ov.ClearMinLength {
			node.MinLength = nil
		}
		if ov.MaxItems != nil {
			v := *ov.MaxItems
			node.MaxItems = &v
		}
		if len(ov.AnyOf) > 0 {
			node.AnyOf = ov.AnyOf
		}
		if len(ov.Enum) > 0 {
			enums := make([]apiextensionsv1.JSON, len(ov.Enum))
			for i, s := range ov.Enum {
				b, err := json.Marshal(s)
				if err != nil {
					return fmt.Errorf("marshaling enum %q: %w", s, err)
				}
				enums[i] = apiextensionsv1.JSON{Raw: b}
			}
			node.Enum = enums
		}
		if len(ov.ReplaceCEL) > 0 {
			matched := make(map[string]bool, len(ov.ReplaceCEL))
			kept := make([]apiextensionsv1.ValidationRule, 0, len(node.XValidations))
			for _, rule := range node.XValidations {
				if repl, ok := ov.ReplaceCEL[rule.Rule]; ok {
					matched[rule.Rule] = true
					if repl != "" {
						rule.Rule = repl
						kept = append(kept, rule)
					}
					continue
				}
				kept = append(kept, rule)
			}
			for want := range ov.ReplaceCEL {
				if !matched[want] {
					return fmt.Errorf("expected upstream CEL rule %q not found at %q", want, ov.FieldPath)
				}
			}
			node.XValidations = kept
		}
		if len(ov.AddCEL) > 0 {
			node.XValidations = append(node.XValidations, ov.AddCEL...)
		}
		return nil
	})
}

func mutateSchemaPath(
	node *apiextensionsv1.JSONSchemaProps,
	segments []string,
	fullPath string,
	fn func(*apiextensionsv1.JSONSchemaProps) error,
) error {
	if len(segments) == 0 {
		return fn(node)
	}
	seg := segments[0]
	if node.Properties == nil {
		return fmt.Errorf("unknown schema path %q: segment %q has no parent properties", fullPath, seg)
	}
	prop, ok := node.Properties[seg]
	if !ok {
		return fmt.Errorf("unknown schema path %q: property %q not found", fullPath, seg)
	}
	if err := mutateSchemaPath(&prop, segments[1:], fullPath, fn); err != nil {
		return err
	}
	node.Properties[seg] = prop
	return nil
}

func setRequiredEntry(list []string, name string, required bool) []string {
	out := slices.DeleteFunc(slices.Clone(list), func(item string) bool { return item == name })
	if required {
		out = append(out, name)
		sort.Strings(out)
	}
	return out
}

// ValidateCompiledCRD runs Kubernetes static CRD validation (including
// structural schema, nested CEL compilation, and static CEL cost budgets).
func ValidateCompiledCRD(ctx context.Context, crd *apiextensionsv1.CustomResourceDefinition) error {
	internal := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crd, internal, nil); err != nil {
		return fmt.Errorf("converting CRD: %w", err)
	}
	if len(internal.Status.StoredVersions) == 0 {
		for _, ver := range internal.Spec.Versions {
			if ver.Storage {
				internal.Status.StoredVersions = append(internal.Status.StoredVersions, ver.Name)
			}
		}
	}
	if errs := crdvalidation.ValidateCustomResourceDefinition(ctx, internal); len(errs) > 0 {
		return fmt.Errorf("%s", errs.ToAggregate().Error())
	}
	for _, ver := range internal.Spec.Versions {
		root := versionOpenAPISchema(internal, ver)
		if root == nil {
			continue
		}
		if _, err := structuralschema.NewStructural(root); err != nil {
			return fmt.Errorf("version %s structural schema: %w", ver.Name, err)
		}
	}
	return nil
}

func versionOpenAPISchema(crd *apiextensions.CustomResourceDefinition, ver apiextensions.CustomResourceDefinitionVersion) *apiextensions.JSONSchemaProps {
	if ver.Schema != nil && ver.Schema.OpenAPIV3Schema != nil {
		return ver.Schema.OpenAPIV3Schema
	}
	if crd.Spec.Validation != nil {
		return crd.Spec.Validation.OpenAPIV3Schema
	}
	return nil
}
