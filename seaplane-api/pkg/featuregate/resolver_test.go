package featuregate

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	registryfeaturegate "github.com/openshift-online/rosa-seaplane-api/featuregate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func resolverTestClient(t *testing.T, objects ...*seaplanev1alpha1.AccountFeatureGate) *seaplanedb.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	return seaplanedb.NewClientFrom(fake.NewClientBuilder().WithScheme(scheme).WithObjects(toRuntimeObjects(objects)...).Build(), slog.Default())
}

func toRuntimeObjects(objects []*seaplanev1alpha1.AccountFeatureGate) []client.Object {
	result := make([]client.Object, len(objects))
	for i, object := range objects {
		result[i] = object
	}
	return result
}

func TestResolverDefaultsWhenAccountConfigurationOrNamespaceIsMissing(t *testing.T) {
	resolver := NewResolver(resolverTestClient(t))
	gates, err := resolver.Resolve(context.Background(), "123456789012")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if gates.FeatureSet != registryfeaturegate.Default {
		t.Fatalf("feature set = %q, want Default", gates.FeatureSet)
	}
	if gates.IsGateEnabled("SeaplaneAutoScaling") {
		t.Fatal("TechPreview gate unexpectedly enabled by Default")
	}
}

func TestResolverPropagatesStorageError(t *testing.T) {
	expectedErr := errors.New("storage unavailable")
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return expectedErr
		},
	}).Build()
	resolver := NewResolver(seaplanedb.NewClientFrom(fakeClient, slog.Default()))

	if _, err := resolver.Resolve(context.Background(), "123456789012"); !errors.Is(err, expectedErr) {
		t.Fatalf("resolve error = %v, want %v", err, expectedErr)
	}
}

func TestResolverAppliesAccountOverrides(t *testing.T) {
	accountID := "123456789012"
	resolver := NewResolver(resolverTestClient(t, &seaplanev1alpha1.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      accountFeatureGateName,
			Namespace: "account-" + accountID,
		},
		Spec: seaplanev1alpha1.AccountFeatureGateSpec{
			FeatureSet: seaplanev1alpha1.AccountFeatureSetTechPreviewNoUpgrade,
			FeatureGates: map[string]bool{
				"SeaplaneAutoScaling": true,
				"SeaplaneEtcdConfig":  false,
				"UnknownGate":         true,
			},
		},
	}))
	gates, err := resolver.Resolve(context.Background(), accountID)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !gates.IsGateEnabled("SeaplaneAutoScaling") {
		t.Fatal("explicit true override was not applied")
	}
	if gates.IsGateEnabled("SeaplaneEtcdConfig") {
		t.Fatal("explicit false override was not applied")
	}
	if gates.IsGateEnabled("UnknownGate") {
		t.Fatal("unknown gate must fail closed")
	}
}

func TestResolverUsesConfiguredFeatureSetBaseline(t *testing.T) {
	accountID := "123456789012"
	resolver := NewResolver(resolverTestClient(t, &seaplanev1alpha1.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{Name: accountFeatureGateName, Namespace: "account-" + accountID},
		Spec: seaplanev1alpha1.AccountFeatureGateSpec{
			FeatureSet: seaplanev1alpha1.AccountFeatureSetTechPreviewNoUpgrade,
		},
	}))
	gates, err := resolver.Resolve(context.Background(), accountID)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !gates.IsGateEnabled("SeaplaneAutoScaling") {
		t.Fatal("TechPreview gate should be enabled by TechPreviewNoUpgrade")
	}
}
