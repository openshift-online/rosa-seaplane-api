package seaplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	typed "github.com/openshift-online/rosa-seaplane-api/clientset/generated/typed/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/clientset/pathbind"
	"github.com/openshift-online/rosa-seaplane-api/clientset/platform"
	hfrest "github.com/openshift-online/rosa-seaplane-api/clientset/rest"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func TestGeneratedInstallerRoleDiscoveryAndAssociationClients(t *testing.T) {
	const revision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const account = "123456789012"
	association := public.AWSAccountAssociation{
		TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "AWSAccountAssociation"},
		ObjectMeta: metav1.ObjectMeta{Name: "installer", UID: "11111111-1111-4111-8111-111111111111", ResourceVersion: "stored-version"},
		Spec:       public.AWSAccountAssociationSpec{Prefix: "Example", Path: "/custom/", ConfigurationRevision: revision},
		Status:     public.AWSAccountAssociationStatus{AccountID: account, EnvironmentID: "test", InstallerRoleARN: "arn:aws:iam::123456789012:role/custom/Example-HCP-ROSA-Installer-Role"},
	}
	discovery := public.RoleDiscovery{
		TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "RoleDiscovery"},
		ObjectMeta: metav1.ObjectMeta{Name: "operator-roles"},
		Spec: public.RoleDiscoverySpec{
			Version: "0.2.0",
			Roles: []public.RoleSpec{{
				Name:              "-HCP-ROSA-Installer-Role",
				Kind:              public.RoleKindInstaller,
				ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy"},
				InstallerRole: &public.InstallerRoleConfiguration{
					AccountID: account, EnvironmentID: "test", ExternalID: account,
					ConfigurationRevision:     revision,
					JumpRoleARN:               "arn:aws:iam::111111111111:role/jump",
					InstallerManagedPolicyARN: "arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy",
					TrustPolicy: runtime.RawExtension{
						Raw: []byte(`{"Version":"2012-10-17","Statement":[]}`),
					},
					RequiredTags: map[string]string{"seaplane-access": "true"},
				},
			}},
		},
	}
	var calls []string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.RawQuery != "" {
			t.Errorf("unexpected query: %s", r.URL.RawQuery)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") || r.Header.Get("X-Amz-Account-Id") != account {
			t.Error("request lacks signed AWS identity")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v0/seaplane_discovery/role_policy_mapping":
			_ = json.NewEncoder(w).Encode(public.RoleDiscoveryList{
				TypeMeta: metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "RoleDiscoveryList"},
				Items:    []public.RoleDiscovery{discovery},
			})
		case "POST /api/v0/cloud_discovery/aws-probe-role-association":
			var request public.AWSAccountAssociation
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if request.Kind != association.Kind || request.APIVersion != association.APIVersion || request.Name != "installer" || request.UID != "" || request.Spec != association.Spec || request.Status != (public.AWSAccountAssociationStatus{}) {
				t.Errorf("incorrect generated request: %+v", request)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(association)
		default:
			t.Errorf("unexpected generated route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer endpoint.Close()
	cfg := &hfrest.Config{Host: endpoint.URL, Region: "us-east-1", AccountID: account, CallerARN: "arn:aws:iam::123456789012:user/admin", AWSConfig: aws.Config{Region: "us-east-1", Credentials: staticCreds()}}
	client, err := NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	api := client.SeaplaneV1alpha1()
	got, err := api.RoleDiscoveries().List(t.Context(), platform.ListOptions{})
	if err != nil || len(got.Items) != 1 || got.Items[0].Name != discovery.Name ||
		len(got.Items[0].Spec.Roles) != 1 ||
		got.Items[0].Spec.Roles[0].InstallerRole == nil ||
		got.Items[0].Spec.Roles[0].InstallerRole.ConfigurationRevision != revision ||
		string(got.Items[0].Spec.Roles[0].InstallerRole.TrustPolicy.Raw) != string(discovery.Spec.Roles[0].InstallerRole.TrustPolicy.Raw) {
		t.Fatalf("role-policy mapping List: %+v %v", got, err)
	}
	request := &public.AWSAccountAssociation{ObjectMeta: metav1.ObjectMeta{Name: "installer"}, Spec: association.Spec}
	created, err := api.AWSAccountAssociations().Create(t.Context(), request, platform.CreateOptions{})
	if err != nil || created.UID != association.UID || created.ResourceVersion != association.ResourceVersion || created.Status != association.Status || created.Spec != association.Spec {
		t.Fatalf("association Create: %+v %v", created, err)
	}
	if len(calls) != 2 {
		t.Fatalf("unexpected requests: %v", calls)
	}
}

func TestInstallerRoleClientVerbs(t *testing.T) {
	for _, tc := range []struct {
		api   reflect.Type
		verbs []string
	}{
		{reflect.TypeFor[platform.AWSAccountAssociationInterface](), []string{"Create"}},
		{reflect.TypeFor[typed.AWSAccountAssociationInterface](), []string{"Create"}},
		{reflect.TypeFor[platform.RoleDiscoveryInterface](), []string{"List"}},
		{reflect.TypeFor[typed.RoleDiscoveryInterface](), []string{"List"}},
	} {
		if tc.api.NumMethod() != len(tc.verbs) {
			t.Errorf("%s has %d methods, want %v", tc.api, tc.api.NumMethod(), tc.verbs)
		}
		for _, verb := range tc.verbs {
			if _, ok := tc.api.MethodByName(verb); !ok {
				t.Errorf("%s is missing %s", tc.api, verb)
			}
		}
	}
}

func TestAssociationUsesCommonPathbind(t *testing.T) {
	input := struct {
		Name     string `hfsdk:"metadata.name"`
		Prefix   string `hfsdk:"spec.prefix"`
		Path     string `hfsdk:"spec.path"`
		Revision string `hfsdk:"spec.configurationRevision"`
	}{Name: "installer", Prefix: "Example", Path: "/custom/", Revision: strings.Repeat("a", 64)}
	var resource public.AWSAccountAssociation
	if err := pathbind.Expand(context.Background(), input, &resource); err != nil {
		t.Fatal(err)
	}
	if resource.Name != input.Name || resource.Spec.Prefix != input.Prefix || resource.Spec.Path != input.Path || resource.Spec.ConfigurationRevision != input.Revision {
		t.Fatalf("incorrect expanded resource: %+v", resource)
	}
	resource.UID = "11111111-1111-4111-8111-111111111111"
	resource.Status.InstallerRoleARN = "arn:aws:iam::123456789012:role/custom/Example-HCP-ROSA-Installer-Role"
	var output struct {
		UID     string `hfsdk:"metadata.uid"`
		RoleARN string `hfsdk:"status.installerRoleArn"`
	}
	if err := pathbind.Flatten(context.Background(), &resource, &output); err != nil {
		t.Fatal(err)
	}
	if output.UID != string(resource.UID) || output.RoleARN != resource.Status.InstallerRoleARN {
		t.Fatalf("incorrect flattened resource: %+v", output)
	}
}
