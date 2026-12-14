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

func loadBaseCRD(t *testing.T, filename string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("../../../../seaplane-operator/config/crd/bases", filename))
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
	return &crd
}

func validateWithCRD(t *testing.T, crd *apiextensionsv1.CustomResourceDefinition, obj, oldObj any) []string {
	t.Helper()
	internal := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crd, internal, nil); err != nil {
		t.Fatalf("convert CRD: %v", err)
	}
	var root *apiextensions.JSONSchemaProps
	if len(internal.Spec.Versions) > 0 && internal.Spec.Versions[0].Schema != nil {
		root = internal.Spec.Versions[0].Schema.OpenAPIV3Schema
	} else if internal.Spec.Validation != nil {
		root = internal.Spec.Validation.OpenAPIV3Schema
	}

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
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var u unstructured.Unstructured
		if err := u.UnmarshalJSON(raw); err != nil {
			t.Fatalf("unmarshal unstructured: %v", err)
		}
		return u.Object
	}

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

func TestValidationOverrides_ClusterAndNodePoolAcceptance(t *testing.T) {
	clusterCRD := loadBaseCRD(t, "seaplane.io_clusters.yaml")
	nodePoolCRD := loadBaseCRD(t, "seaplane.io_nodepools.yaml")

	t.Run("NodePool mid-lifecycle and inherited upstream rules", func(t *testing.T) {
		replicas := int32(2)
		baseNP := func() *seaplanev1alpha1.NodePool {
			return &seaplanev1alpha1.NodePool{
				TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "NodePool"},
				ObjectMeta: metav1.ObjectMeta{Name: "demo.workers", Namespace: "account-123"},
				Spec: seaplanev1alpha1.NodePoolSpec{
					NodePool: seaplanev1alpha1.NodePoolSpecPassthrough{
						ClusterName: "demo",
						Replicas:    &replicas,
						Release:     hypershiftv1beta1.Release{Image: ""},
						Platform: hypershiftv1beta1.NodePoolPlatform{
							Type: hypershiftv1beta1.AWSPlatform,
							AWS: &hypershiftv1beta1.AWSNodePoolPlatform{
								InstanceType: "m5.large",
								Subnet:       hypershiftv1beta1.AWSResourceReference{ID: strPtr("subnet-123")},
								RootVolume:   &hypershiftv1beta1.Volume{Size: 0},
							},
						},
					},
				},
			}
		}

		// size 0 and empty release image accepted
		if errs := validateWithCRD(t, nodePoolCRD, baseNP(), nil); len(errs) > 0 {
			t.Fatalf("expected valid mid-lifecycle NodePool, got %v", errs)
		}

		// size 8 accepted; size 7 and -1 rejected
		np8 := baseNP()
		np8.Spec.NodePool.Platform.AWS.RootVolume.Size = 8
		if errs := validateWithCRD(t, nodePoolCRD, np8, nil); len(errs) > 0 {
			t.Fatalf("expected size 8 allowed, got %v", errs)
		}
		for _, bad := range []int64{-1, 1, 7} {
			npBad := baseNP()
			npBad.Spec.NodePool.Platform.AWS.RootVolume.Size = bad
			if errs := validateWithCRD(t, nodePoolCRD, npBad, nil); len(errs) == 0 {
				t.Fatalf("expected size %d rejected", bad)
			}
		}

		// replacement strategy with rollingUpdate: "" and RollingUpdate accepted; OnDelete rejected
		surge := intstr.FromInt32(1)
		for _, strategy := range []hypershiftv1beta1.UpgradeStrategy{"", hypershiftv1beta1.UpgradeStrategyRollingUpdate} {
			np := baseNP()
			np.Spec.NodePool.Management.Replace = &hypershiftv1beta1.ReplaceUpgrade{
				Strategy:      strategy,
				RollingUpdate: &hypershiftv1beta1.RollingUpdate{MaxSurge: &surge},
			}
			if errs := validateWithCRD(t, nodePoolCRD, np, nil); len(errs) > 0 {
				t.Fatalf("expected strategy %q with rollingUpdate allowed, got %v", strategy, errs)
			}
		}
		npBadStrat := baseNP()
		npBadStrat.Spec.NodePool.Management.Replace = &hypershiftv1beta1.ReplaceUpgrade{
			Strategy:      hypershiftv1beta1.UpgradeStrategyOnDelete,
			RollingUpdate: &hypershiftv1beta1.RollingUpdate{MaxSurge: &surge},
		}
		if errs := validateWithCRD(t, nodePoolCRD, npBadStrat, nil); len(errs) == 0 {
			t.Fatalf("expected OnDelete with rollingUpdate rejected")
		}

		// upgradeType empty -> Replace allowed; empty -> InPlace rejected
		npReplace := baseNP()
		npReplace.Spec.NodePool.Management.UpgradeType = hypershiftv1beta1.UpgradeTypeReplace
		if errs := validateWithCRD(t, nodePoolCRD, npReplace, baseNP()); len(errs) > 0 {
			t.Fatalf("expected empty -> Replace allowed, got %v", errs)
		}
		npInPlace := baseNP()
		npInPlace.Spec.NodePool.Management.UpgradeType = hypershiftv1beta1.UpgradeTypeInPlace
		if errs := validateWithCRD(t, nodePoolCRD, npInPlace, baseNP()); len(errs) == 0 {
			t.Fatalf("expected empty -> InPlace rejected")
		}

		// Inherited upstream HyperShift CEL rule still enforced (invalid release image with whitespace)
		npBadImg := baseNP()
		npBadImg.Spec.NodePool.Release.Image = "bad image with spaces"
		if errs := validateWithCRD(t, nodePoolCRD, npBadImg, nil); len(errs) == 0 {
			t.Fatalf("expected upstream release.image CEL rule to reject whitespace")
		}
	})

	t.Run("Cluster mid-lifecycle and inherited upstream rules", func(t *testing.T) {
		baseCluster := func() *seaplanev1alpha1.Cluster {
			return &seaplanev1alpha1.Cluster{
				TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "Cluster"},
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "account-123"},
				Spec: seaplanev1alpha1.ClusterSpec{
					HostedCluster: seaplanev1alpha1.HostedClusterSpecPassthrough{
						Release:  hypershiftv1beta1.Release{Image: ""},
						Services: nil,
					},
				},
			}
		}

		if errs := validateWithCRD(t, clusterCRD, baseCluster(), nil); len(errs) > 0 {
			t.Fatalf("expected minimal mid-lifecycle Cluster allowed, got %v", errs)
		}

		delay := int32(60)
		cOmitted := baseCluster()
		cOmitted.Spec.HostedCluster.Autoscaling.ScaleDown = &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay}
		if errs := validateWithCRD(t, clusterCRD, cOmitted, nil); len(errs) > 0 {
			t.Fatalf("expected omitted scaling with scaleDown allowed, got %v", errs)
		}

		cBoth := baseCluster()
		cBoth.Spec.HostedCluster.Autoscaling.Scaling = hypershiftv1beta1.ScaleUpAndScaleDown
		cBoth.Spec.HostedCluster.Autoscaling.ScaleDown = &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay}
		if errs := validateWithCRD(t, clusterCRD, cBoth, nil); len(errs) > 0 {
			t.Fatalf("expected ScaleUpAndScaleDown with scaleDown allowed, got %v", errs)
		}

		cUpOnly := baseCluster()
		cUpOnly.Spec.HostedCluster.Autoscaling.Scaling = hypershiftv1beta1.ScaleUpOnly
		cUpOnly.Spec.HostedCluster.Autoscaling.ScaleDown = &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay}
		if errs := validateWithCRD(t, clusterCRD, cUpOnly, nil); len(errs) == 0 {
			t.Fatalf("expected ScaleUpOnly with scaleDown rejected")
		}

		// Inherited upstream HyperShift rule still rejects invalid release image with whitespace
		cBadImg := baseCluster()
		cBadImg.Spec.HostedCluster.Release.Image = "invalid image"
		if errs := validateWithCRD(t, clusterCRD, cBadImg, nil); len(errs) == 0 {
			t.Fatalf("expected upstream release.image CEL rule to reject whitespace")
		}

		// Omitted etcd.managementType (etcd: {}) passes without error.
		unstructuredEtcdEmpty := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			"spec": map[string]any{
				"hostedCluster": map[string]any{
					"release": map[string]any{"image": ""},
					"etcd":    map[string]any{},
				},
			},
		}
		if errs := validateWithCRD(t, clusterCRD, unstructuredEtcdEmpty, nil); len(errs) > 0 {
			t.Fatalf("expected etcd: {} without managementType allowed, got %v", errs)
		}
	})

	t.Run("NodePool upgradeType removal rejected at parent management scope", func(t *testing.T) {
		oldNP := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "NodePool",
			"metadata":   map[string]any{"name": "demo.workers", "namespace": "account-123"},
			"spec": map[string]any{
				"nodePool": map[string]any{
					"clusterName": "demo",
					"release":     map[string]any{"image": ""},
					"platform":    map[string]any{"type": "AWS"},
					"management":  map[string]any{"upgradeType": "Replace"},
				},
			},
		}
		removedUpgrade := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "NodePool",
			"metadata":   map[string]any{"name": "demo.workers", "namespace": "account-123"},
			"spec": map[string]any{
				"nodePool": map[string]any{
					"clusterName": "demo",
					"release":     map[string]any{"image": ""},
					"platform":    map[string]any{"type": "AWS"},
					"management":  map[string]any{},
				},
			},
		}
		if errs := validateWithCRD(t, nodePoolCRD, removedUpgrade, oldNP); len(errs) == 0 {
			t.Fatalf("expected removing upgradeType after Replace to be rejected")
		}
	})
}

func TestApplyValidationOverridesDir_RejectsNonCRDAndValidatesCopy(t *testing.T) {
	dir := t.TempDir()
	badFile := filepath.Join(dir, "wrong.yaml")
	if err := os.WriteFile(badFile, []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: bad\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "unexpected document GVK") {
		t.Fatalf("expected GVK rejection error, got %v", err)
	}

	// Copy a real CRD into a temp dir and verify ApplyValidationOverridesDir succeeds.
	validDir := t.TempDir()
	src, err := filepath.Abs("../../../../seaplane-operator/config/crd/bases/seaplane.io_oidcconfigs.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "seaplane.io_oidcconfigs.yaml"), data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := ApplyValidationOverridesDir(context.Background(), validDir); err != nil {
		t.Fatalf("expected valid CRD dir to succeed, got %v", err)
	}
}

func TestApplySingleOverride_RejectsUnknownPathAndUnmatchedCEL(t *testing.T) {
	root := &apiextensionsv1.JSONSchemaProps{
		Type: "object",
		Properties: map[string]apiextensionsv1.JSONSchemaProps{
			"spec": {Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{}},
		},
	}

	err := applySingleOverride(root, ValidationOverride{
		FieldPath: "spec.doesNotExist",
		Nullable:  boolPtr(true),
	})
	if err == nil || !strings.Contains(err.Error(), "unknown schema path") {
		t.Fatalf("expected unknown schema path error, got %v", err)
	}

	err = applySingleOverride(root, ValidationOverride{
		FieldPath:  "spec",
		ReplaceCEL: map[string]string{"nonexistent == rule": "true"},
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected unmatched CEL error, got %v", err)
	}
}

func strPtr(s string) *string { return &s }
