package featuregate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	apivalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiservercel "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

func compileBaseCRD(t *testing.T, filename string) func(obj, oldObj any) []string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("../../../../api/crds", filename))
	if err != nil {
		t.Fatalf("resolve %s: %v", filename, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	internal := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&crd, internal, nil); err != nil {
		t.Fatalf("convert CRD: %v", err)
	}
	root := versionOpenAPISchema(internal, internal.Spec.Versions[0])
	schemaVal, _, err := apivalidation.NewSchemaValidator(root)
	if err != nil {
		t.Fatalf("NewSchemaValidator: %v", err)
	}
	s, err := structuralschema.NewStructural(root)
	if err != nil {
		t.Fatalf("NewStructural: %v", err)
	}
	celVal := schemacel.NewValidator(s, true, apiservercel.PerCallLimit)

	toObj := func(v any) any {
		if v == nil {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var u unstructured.Unstructured
		if err := u.UnmarshalJSON(b); err != nil {
			t.Fatalf("unmarshal unstructured: %v", err)
		}
		return u.Object
	}

	return func(obj, oldObj any) []string {
		cur, prev := toObj(obj), toObj(oldObj)
		var errs []string
		if res := schemaVal.Validate(cur); !res.IsValid() {
			for _, e := range res.Errors {
				errs = append(errs, e.Error())
			}
		}
		if celVal != nil {
			celErrs, remaining := celVal.Validate(context.Background(), field.NewPath(""), s, cur, prev, apiservercel.RuntimeCELCostBudget)
			if remaining < 0 {
				errs = append(errs, "CEL cost budget exhausted")
			}
			for _, e := range celErrs {
				errs = append(errs, e.Error())
			}
		}
		return errs
	}
}

func TestValidationOverrides_ClusterAndNodePool(t *testing.T) {
	validateCluster := compileBaseCRD(t, "seaplane.io_clusters.yaml")
	validateNodePool := compileBaseCRD(t, "seaplane.io_nodepools.yaml")

	t.Run("NodePool", func(t *testing.T) {
		baseNP := func() *seaplanev1alpha1.NodePool {
			return &seaplanev1alpha1.NodePool{
				TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "NodePool"},
				ObjectMeta: metav1.ObjectMeta{Name: "demo.workers", Namespace: "account-123"},
				Spec: seaplanev1alpha1.NodePoolSpec{
					NodePool: seaplanev1alpha1.NodePoolSpecPassthrough{
						ClusterName: "demo",
						Replicas:    ptr(int32(2)),
						Platform: hypershiftv1beta1.NodePoolPlatform{
							Type: hypershiftv1beta1.AWSPlatform,
							AWS: &hypershiftv1beta1.AWSNodePoolPlatform{
								InstanceType: "m5.large",
								Subnet:       hypershiftv1beta1.AWSResourceReference{ID: ptr("subnet-123")},
								RootVolume:   &hypershiftv1beta1.Volume{Size: 0},
							},
						},
					},
				},
			}
		}

		if errs := validateNodePool(baseNP(), nil); len(errs) > 0 {
			t.Fatalf("expected valid mid-lifecycle NodePool, got %v", errs)
		}

		npBadSize := baseNP()
		npBadSize.Spec.NodePool.Platform.AWS.RootVolume.Size = 7
		if errs := validateNodePool(npBadSize, nil); len(errs) == 0 {
			t.Fatalf("expected size 7 rejected")
		}

		surge := intstr.FromInt32(1)
		npBadStrat := baseNP()
		npBadStrat.Spec.NodePool.Management.Replace = &hypershiftv1beta1.ReplaceUpgrade{
			Strategy:      hypershiftv1beta1.UpgradeStrategyOnDelete,
			RollingUpdate: &hypershiftv1beta1.RollingUpdate{MaxSurge: &surge},
		}
		if errs := validateNodePool(npBadStrat, nil); len(errs) == 0 {
			t.Fatalf("expected OnDelete with rollingUpdate rejected")
		}

		npReplace := baseNP()
		npReplace.Spec.NodePool.Management.UpgradeType = hypershiftv1beta1.UpgradeTypeReplace
		if errs := validateNodePool(npReplace, baseNP()); len(errs) > 0 {
			t.Fatalf("expected empty -> Replace allowed, got %v", errs)
		}
		if errs := validateNodePool(baseNP(), npReplace); len(errs) == 0 {
			t.Fatalf("expected removing upgradeType after Replace rejected")
		}

		npBadImg := baseNP()
		npBadImg.Spec.NodePool.Release.Image = "bad image"
		if errs := validateNodePool(npBadImg, nil); len(errs) == 0 {
			t.Fatalf("expected upstream release.image CEL rule to reject whitespace")
		}
	})

	t.Run("Cluster", func(t *testing.T) {
		baseCluster := func() *seaplanev1alpha1.Cluster {
			return &seaplanev1alpha1.Cluster{
				TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "Cluster"},
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "account-123"},
			}
		}
		if errs := validateCluster(baseCluster(), nil); len(errs) > 0 {
			t.Fatalf("expected minimal mid-lifecycle Cluster allowed, got %v", errs)
		}

		cUpOnly := baseCluster()
		cUpOnly.Spec.HostedCluster.Autoscaling.Scaling = hypershiftv1beta1.ScaleUpOnly
		cUpOnly.Spec.HostedCluster.Autoscaling.ScaleDown = &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: ptr(int32(60))}
		if errs := validateCluster(cUpOnly, nil); len(errs) == 0 {
			t.Fatalf("expected ScaleUpOnly with scaleDown rejected")
		}

		cBadImg := baseCluster()
		cBadImg.Spec.HostedCluster.Release.Image = "invalid image"
		if errs := validateCluster(cBadImg, nil); len(errs) == 0 {
			t.Fatalf("expected upstream release.image CEL rule to reject whitespace")
		}

		etcdEmpty := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			"spec":       map[string]any{"hostedCluster": map[string]any{"release": map[string]any{"image": ""}, "etcd": map[string]any{}}},
		}
		if errs := validateCluster(etcdEmpty, nil); len(errs) > 0 {
			t.Fatalf("expected etcd: {} without managementType allowed, got %v", errs)
		}

		// Backup-only managed etcd with unset managementType and storage.type="" is accepted.
		etcdBackupOnly := baseCluster()
		etcdBackupOnly.Spec.HostedCluster.Etcd.Managed = &hypershiftv1beta1.ManagedEtcdSpec{}
		if errs := validateCluster(etcdBackupOnly, nil); len(errs) > 0 {
			t.Fatalf("expected backup-only managed etcd allowed, got %v", errs)
		}

		// Clearing a previously set etcd.managementType via etcd: {} is rejected.
		etcdManaged := baseCluster()
		etcdManaged.Spec.HostedCluster.Etcd.ManagementType = hypershiftv1beta1.Managed
		etcdManaged.Spec.HostedCluster.Etcd.Managed = &hypershiftv1beta1.ManagedEtcdSpec{
			Storage: hypershiftv1beta1.ManagedEtcdStorageSpec{Type: hypershiftv1beta1.PersistentVolumeEtcdStorage},
		}
		if errs := validateCluster(etcdEmpty, etcdManaged); len(errs) == 0 {
			t.Fatalf("expected clearing etcd.managementType via etcd: {} to be rejected")
		}
	})
}

func TestApplyValidationOverridesDir_AndErrors(t *testing.T) {
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "wrong.yaml"), []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: bad\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), badDir); err == nil || !strings.Contains(err.Error(), "unexpected document GVK") {
		t.Fatalf("expected GVK rejection error, got %v", err)
	}

	validDir := t.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "api", "crds", "seaplane.io_oidcconfigs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "seaplane.io_oidcconfigs.yaml"), data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), validDir); err != nil {
		t.Fatalf("expected valid CRD dir to succeed, got %v", err)
	}

	multiDocDir := t.TempDir()
	multiDoc := append(append([]byte{}, data...), []byte("\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: extra\n")...)
	if err := os.WriteFile(filepath.Join(multiDocDir, "multi.yaml"), multiDoc, 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), multiDocDir); err == nil || !strings.Contains(err.Error(), "multiple documents") {
		t.Fatalf("expected multi-document YAML rejection, got %v", err)
	}

	root := &apiextensionsv1.JSONSchemaProps{
		Type:       "object",
		Properties: map[string]apiextensionsv1.JSONSchemaProps{"spec": {Type: "object"}},
	}
	if err := applySingleOverride(root, ValidationOverride{FieldPath: "spec.missing", Nullable: ptr(true)}); err == nil || !strings.Contains(err.Error(), "unknown schema path") {
		t.Fatalf("expected unknown schema path error, got %v", err)
	}
	if err := applySingleOverride(root, ValidationOverride{FieldPath: "spec", ReplaceCEL: map[string]string{"missing": "true"}}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected unmatched CEL error, got %v", err)
	}

	// Exercise the full override + atomic rewrite pipeline across every override field.
	const testKind = "TestOverrideWidget"
	LifecycleValidationOverrides[testKind] = []ValidationOverride{
		{
			FieldPath:      "spec.name",
			Required:       ptr(false),
			Nullable:       ptr(true),
			ClearDefault:   true,
			ClearMinLength: true,
			Enum:           []string{"", "a", "b"},
		},
		{
			FieldPath:    "spec.count",
			Required:     ptr(true),
			ClearMinimum: true,
			AnyOf: []apiextensionsv1.JSONSchemaProps{
				{Enum: []apiextensionsv1.JSON{{Raw: []byte("0")}}},
				{Minimum: ptr(8.0)},
			},
		},
		{
			FieldPath: "spec.items",
			MaxItems:  ptr(int64(10)),
			ReplaceCEL: map[string]string{
				"size(self) > 0": "size(self) >= 0",
				"true":           "",
			},
			AddCEL: []apiextensionsv1.ValidationRule{{Rule: "size(self) <= 10", Message: "max 10"}},
		},
	}
	defer delete(LifecycleValidationOverrides, testKind)

	widgetYAML := `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: testoverridewidgets.seaplane.io
spec:
  group: seaplane.io
  names:
    kind: TestOverrideWidget
    listKind: TestOverrideWidgetList
    plural: testoverridewidgets
    singular: testoverridewidget
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              required: [name]
              properties:
                name:
                  type: string
                  default: "a"
                  minLength: 1
                count:
                  type: integer
                  minimum: 8
                items:
                  type: array
                  items:
                    type: string
                  x-kubernetes-validations:
                    - rule: "size(self) > 0"
                    - rule: "true"
`
	ovDir := t.TempDir()
	ovPath := filepath.Join(ovDir, "widget.yaml")
	if err := os.WriteFile(ovPath, []byte(widgetYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), ovDir); err != nil {
		t.Fatalf("ApplyValidationOverridesDir on widget CRD failed: %v", err)
	}
}
