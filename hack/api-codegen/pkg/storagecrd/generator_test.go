package storagecrd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	apivalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiservercel "k8s.io/apiserver/pkg/apis/cel"
)

func v1alpha1Dir(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("../../../../api/v1alpha1")
	if err != nil {
		t.Fatalf("resolve api/v1alpha1: %v", err)
	}
	return abs
}

func validateObjectAgainstCRD(
	t *testing.T,
	crd *apiextensionsv1.CustomResourceDefinition,
	obj any,
	oldObj any,
) []string {
	t.Helper()

	internal := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crd, internal, nil); err != nil {
		t.Fatalf("convert CRD: %v", err)
	}
	root := versionSchema(internal, internal.Spec.Versions[0])
	if root == nil {
		t.Fatalf("no openAPIV3Schema found on converted CRD")
	}

	schemaValidator, _, err := apivalidation.NewSchemaValidator(root)
	if err != nil {
		t.Fatalf("NewSchemaValidator: %v", err)
	}

	s, err := structuralschema.NewStructural(root)
	if err != nil {
		t.Fatalf("NewStructural: %v", err)
	}
	celValidator := schemacel.NewValidator(s, true, apiservercel.PerCallLimit)

	toUnstructured := func(v any) any {
		if v == nil {
			return nil
		}
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal object: %v", err)
		}
		var u unstructured.Unstructured
		if err := u.UnmarshalJSON(raw); err != nil {
			t.Fatalf("unmarshal unstructured: %v", err)
		}
		return u.Object
	}

	cur := toUnstructured(obj)
	prev := toUnstructured(oldObj)

	var allErrs []string
	if res := schemaValidator.Validate(cur); !res.IsValid() {
		for _, e := range res.Errors {
			allErrs = append(allErrs, e.Error())
		}
	}
	if celValidator != nil {
		celErrs, remaining := celValidator.Validate(
			context.Background(),
			field.NewPath(""),
			s,
			cur,
			prev,
			apiservercel.RuntimeCELCostBudget,
		)
		if remaining < 0 {
			allErrs = append(allErrs, "CEL cost budget exhausted")
		}
		for _, e := range celErrs {
			allErrs = append(allErrs, e.Error())
		}
	}
	return allErrs
}

func TestGenerateNodePoolStorageCRD_ShapeOnlyAndAcceptanceCases(t *testing.T) {
	crds, err := Generate(context.Background(), Options{
		APIDir: v1alpha1Dir(t),
		Kinds:  []string{"NodePool"},
	})
	if err != nil {
		t.Fatalf("Generate(NodePool) failed: %v", err)
	}
	if len(crds) != 1 {
		t.Fatalf("expected 1 CRD, got %d", len(crds))
	}

	crd := &crds[0]
	root := crd.Spec.Versions[0].Schema.OpenAPIV3Schema

	// Verify kubebuilder defaults were stripped from both Seaplane and HyperShift fields.
	imdsProp := root.Properties["spec"].Properties["ec2InstanceMetadataHttpTokens"]
	if imdsProp.Default != nil {
		t.Fatalf("expected kubebuilder default stripped from ec2InstanceMetadataHttpTokens, got %s", string(imdsProp.Default.Raw))
	}
	replaceProp := root.Properties["spec"].Properties["nodePool"].Properties["management"].Properties["replace"]
	if replaceProp.Default != nil {
		t.Fatalf("expected upstream HyperShift default stripped from management.replace, got %s", string(replaceProp.Default.Raw))
	}
	sizeProp := root.Properties["spec"].Properties["nodePool"].Properties["platform"].Properties["aws"].Properties["rootVolume"].Properties["size"]
	if sizeProp.Type != "integer" || sizeProp.Format != "int64" {
		t.Fatalf("expected rootVolume.size to be integer/int64, got %s/%s", sizeProp.Type, sizeProp.Format)
	}
	if sizeProp.Minimum != nil {
		t.Fatalf("expected kubebuilder minimum stripped from rootVolume.size, got %v", *sizeProp.Minimum)
	}
	if len(sizeProp.AnyOf) != 2 {
		t.Fatalf("expected 2 anyOf alternatives on rootVolume.size, got %d", len(sizeProp.AnyOf))
	}

	// Verify maxSurge preserves int-or-string wire shape.
	maxSurgeProp := root.Properties["spec"].Properties["maxSurge"]
	if !maxSurgeProp.XIntOrString {
		t.Fatalf("expected spec.maxSurge to preserve x-kubernetes-int-or-string")
	}

	baseNodePool := func() *seaplanev1alpha1.NodePool {
		replicas := int32(2)
		return &seaplanev1alpha1.NodePool{
			TypeMeta: metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "NodePool"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "demo.workers",
				Namespace: "account-123",
			},
			Spec: seaplanev1alpha1.NodePoolSpec{
				NodePool: seaplanev1alpha1.NodePoolSpecPassthrough{
					Replicas: &replicas,
					Release:  hypershiftv1beta1.Release{Image: ""},
					Platform: hypershiftv1beta1.NodePoolPlatform{
						Type: hypershiftv1beta1.AWSPlatform,
						AWS: &hypershiftv1beta1.AWSNodePoolPlatform{
							RootVolume: &hypershiftv1beta1.Volume{Size: 0},
						},
					},
				},
			},
		}
	}

	t.Run("accepts size 0 and empty release image on create", func(t *testing.T) {
		if errs := validateObjectAgainstCRD(t, crd, baseNodePool(), nil); len(errs) > 0 {
			t.Fatalf("expected valid create, got errors: %v", errs)
		}
	})

	t.Run("accepts size 8 on create", func(t *testing.T) {
		np := baseNodePool()
		np.Spec.NodePool.Platform.AWS.RootVolume.Size = 8
		if errs := validateObjectAgainstCRD(t, crd, np, nil); len(errs) > 0 {
			t.Fatalf("expected size 8 valid, got errors: %v", errs)
		}
	})

	t.Run("rejects size 7 and negative size", func(t *testing.T) {
		for _, bad := range []int64{-1, 1, 7} {
			np := baseNodePool()
			np.Spec.NodePool.Platform.AWS.RootVolume.Size = bad
			if errs := validateObjectAgainstCRD(t, crd, np, nil); len(errs) == 0 {
				t.Fatalf("expected size %d to be rejected", bad)
			}
		}
	})

	t.Run("internalPoolId set-once transition", func(t *testing.T) {
		oldNP := baseNodePool()
		newNP := baseNodePool()
		newNP.Spec.InternalPoolID = "pool-a"
		if errs := validateObjectAgainstCRD(t, crd, newNP, oldNP); len(errs) > 0 {
			t.Fatalf("expected empty -> pool-a allowed, got %v", errs)
		}

		sameNP := baseNodePool()
		sameNP.Spec.InternalPoolID = "pool-a"
		if errs := validateObjectAgainstCRD(t, crd, sameNP, newNP); len(errs) > 0 {
			t.Fatalf("expected pool-a -> pool-a allowed, got %v", errs)
		}

		changedNP := baseNodePool()
		changedNP.Spec.InternalPoolID = "pool-b"
		if errs := validateObjectAgainstCRD(t, crd, changedNP, newNP); len(errs) == 0 {
			t.Fatalf("expected pool-a -> pool-b rejected")
		}

		clearedNP := baseNodePool()
		clearedNP.Spec.InternalPoolID = ""
		if errs := validateObjectAgainstCRD(t, crd, clearedNP, newNP); len(errs) == 0 {
			t.Fatalf("expected pool-a -> empty rejected")
		}
	})

	t.Run("upgradeType transitions", func(t *testing.T) {
		empty := baseNodePool()
		replace := baseNodePool()
		replace.Spec.NodePool.Management.UpgradeType = hypershiftv1beta1.UpgradeTypeReplace
		inPlace := baseNodePool()
		inPlace.Spec.NodePool.Management.UpgradeType = hypershiftv1beta1.UpgradeTypeInPlace

		if errs := validateObjectAgainstCRD(t, crd, empty, empty); len(errs) > 0 {
			t.Fatalf("expected empty -> empty allowed, got %v", errs)
		}
		if errs := validateObjectAgainstCRD(t, crd, replace, empty); len(errs) > 0 {
			t.Fatalf("expected empty -> Replace allowed, got %v", errs)
		}
		if errs := validateObjectAgainstCRD(t, crd, inPlace, empty); len(errs) == 0 {
			t.Fatalf("expected empty -> InPlace rejected")
		}
		if errs := validateObjectAgainstCRD(t, crd, inPlace, replace); len(errs) == 0 {
			t.Fatalf("expected Replace -> InPlace rejected")
		}
		if errs := validateObjectAgainstCRD(t, crd, inPlace, inPlace); len(errs) > 0 {
			t.Fatalf("expected InPlace -> InPlace allowed, got %v", errs)
		}

		badMode := baseNodePool()
		badMode.Spec.NodePool.Management.UpgradeType = "Unsupported"
		if errs := validateObjectAgainstCRD(t, crd, badMode, nil); len(errs) == 0 {
			t.Fatalf("expected unsupported upgradeType rejected")
		}
	})

	t.Run("replacement strategy with rollingUpdate", func(t *testing.T) {
		surge := intstr.FromInt32(1)
		for _, strategy := range []hypershiftv1beta1.UpgradeStrategy{"", hypershiftv1beta1.UpgradeStrategyRollingUpdate} {
			np := baseNodePool()
			np.Spec.NodePool.Management.Replace = &hypershiftv1beta1.ReplaceUpgrade{
				Strategy:      strategy,
				RollingUpdate: &hypershiftv1beta1.RollingUpdate{MaxSurge: &surge},
			}
			if errs := validateObjectAgainstCRD(t, crd, np, nil); len(errs) > 0 {
				t.Fatalf("expected strategy %q with rollingUpdate allowed, got %v", strategy, errs)
			}
		}

		bad := baseNodePool()
		bad.Spec.NodePool.Management.Replace = &hypershiftv1beta1.ReplaceUpgrade{
			Strategy:      hypershiftv1beta1.UpgradeStrategyOnDelete,
			RollingUpdate: &hypershiftv1beta1.RollingUpdate{MaxSurge: &surge},
		}
		if errs := validateObjectAgainstCRD(t, crd, bad, nil); len(errs) == 0 {
			t.Fatalf("expected OnDelete with rollingUpdate rejected")
		}
	})

	t.Run("maxSurge accepts int and percent, rejects both-zero budget", func(t *testing.T) {
		npInt := baseNodePool()
		vInt := intstr.FromInt32(2)
		npInt.Spec.MaxSurge = &vInt
		if errs := validateObjectAgainstCRD(t, crd, npInt, nil); len(errs) > 0 {
			t.Fatalf("expected maxSurge 2 allowed, got %v", errs)
		}

		npPct := baseNodePool()
		vPct := intstr.FromString("25%")
		npPct.Spec.MaxSurge = &vPct
		if errs := validateObjectAgainstCRD(t, crd, npPct, nil); len(errs) > 0 {
			t.Fatalf("expected maxSurge 25%% allowed, got %v", errs)
		}

		npZero := baseNodePool()
		vZero := intstr.FromInt32(0)
		npZero.Spec.MaxSurge = &vZero
		if errs := validateObjectAgainstCRD(t, crd, npZero, nil); len(errs) == 0 {
			t.Fatalf("expected maxSurge 0 with omitted maxUnavailable rejected")
		}
	})
}

func TestGenerate_RejectsInvalidMarkerConfigurations(t *testing.T) {
	writeTempPkg := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		goMod := "module example.com/testapi\n\ngo 1.24\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	t.Run("rejects storage markers in generated file", func(t *testing.T) {
		dir := writeTempPkg(t, map[string]string{
			"zz_generated.passthrough.go": `package testapi
// +seaplane:storage:schema={"minimum":1}
type Foo struct { Size int64 ` + "`json:\"size\"`" + ` }
`,
		})
		_, err := ScanStorageMarkers(dir)
		if err == nil || !strings.Contains(err.Error(), "generated file") {
			t.Fatalf("expected generated-file error, got %v", err)
		}
	})

	t.Run("rejects unknown JSON path", func(t *testing.T) {
		root := &apiextensionsv1.JSONSchemaProps{
			Type: "object",
			Properties: map[string]apiextensionsv1.JSONSchemaProps{
				"spec": {Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{}},
			},
		}
		minVal := 1.0
		err := applyBindings(root, []RuleBinding{
			{
				OwnerKind:  "Widget",
				Path:       "spec.doesNotExist",
				SourceFile: "widget_types.go",
				SourceLine: 10,
				Schema:     &StorageSchemaSpec{Minimum: &minVal},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "unknown schema path") {
			t.Fatalf("expected unknown schema path error, got %v", err)
		}
	})

	t.Run("rejects conflicting schema declarations on same path", func(t *testing.T) {
		root := &apiextensionsv1.JSONSchemaProps{
			Type: "object",
			Properties: map[string]apiextensionsv1.JSONSchemaProps{
				"spec": {
					Type: "object",
					Properties: map[string]apiextensionsv1.JSONSchemaProps{
						"size": {Type: "integer"},
					},
				},
			},
		}
		v1, v2 := 1.0, 8.0
		err := applyBindings(root, []RuleBinding{
			{OwnerKind: "Widget", Path: "spec.size", SourceFile: "a.go", SourceLine: 1, Schema: &StorageSchemaSpec{Minimum: &v1}},
			{OwnerKind: "Widget", Path: "spec.size", SourceFile: "a.go", SourceLine: 2, Schema: &StorageSchemaSpec{Minimum: &v2}},
		})
		if err == nil || !strings.Contains(err.Error(), "conflicting minimum") {
			t.Fatalf("expected conflicting minimum error, got %v", err)
		}
	})

	t.Run("rejects invalid nested CEL and messageExpression", func(t *testing.T) {
		crd := &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "widgets.test.io"},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: "test.io",
				Names: apiextensionsv1.CustomResourceDefinitionNames{
					Kind:     "Widget",
					ListKind: "WidgetList",
					Plural:   "widgets",
					Singular: "widget",
				},
				Scope: apiextensionsv1.NamespaceScoped,
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
					{
						Name:    "v1alpha1",
						Served:  true,
						Storage: true,
						Schema: &apiextensionsv1.CustomResourceValidation{
							OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
								Type: "object",
								Properties: map[string]apiextensionsv1.JSONSchemaProps{
									"spec": {
										Type: "object",
										Properties: map[string]apiextensionsv1.JSONSchemaProps{
											"size": {Type: "integer"},
										},
										XValidations: []apiextensionsv1.ValidationRule{
											{
												Rule:              "self.size >= 0",
												MessageExpression: "self.nonExistentField",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		}
		if err := ValidateCompiledCRD(context.Background(), crd); err == nil {
			t.Fatalf("expected invalid CEL messageExpression to fail validation")
		}
	})
}
