package e2e_lifecycle_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	authv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

func signingKeySynced(ctx context.Context, path, placement, uid string) error {
	if placement == "" {
		return errors.New("cluster has no management cluster assignment")
	}
	raw, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return err
	}
	// Multi-cluster kubeconfigs select by placement. A dedicated MC kubeconfig
	// may use its default context name; the cluster UID uniquely identifies the target.
	contextName := placement
	if _, ok := raw.Contexts[placement]; !ok && len(raw.Contexts) == 1 {
		contextName = raw.CurrentContext
	}
	cfg, err := clientcmd.NewNonInteractiveClientConfig(*raw, contextName, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
	if err != nil {
		return err
	}
	cli, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	obj, err := cli.Resource(schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}).Namespace("cluster-"+uid).Get(ctx, "oidc-signing-key", metav1.GetOptions{})
	if err != nil {
		return err
	}
	status, _, err := unstructured.NestedMap(obj.Object, "status")
	if err != nil {
		return err
	}
	var observed struct {
		Conditions []metav1.Condition `json:"conditions"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(status, &observed); err != nil {
		return err
	}
	if !meta.IsStatusConditionTrue(observed.Conditions, "Ready") {
		return errors.New("oidc-signing-key ExternalSecret has not synchronized")
	}
	return nil
}

func verifyGuestServiceAccount(ctx context.Context, kube kubernetes.Interface, issuer string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	const audience = "seaplane-oidc-lifecycle"
	seconds := int64(600)
	// Stream the TokenRequest response so verbose client-go logging never dumps the token.
	body, err := kube.CoreV1().RESTClient().Post().Namespace("default").
		Resource("serviceaccounts").Name("default").SubResource("token").
		Body(&authv1.TokenRequest{Spec: authv1.TokenRequestSpec{
			Audiences: []string{audience}, ExpirationSeconds: &seconds,
		}}).Stream(ctx)
	if err != nil {
		return fmt.Errorf("request guest service account token: %w", err)
	}
	defer body.Close()
	var token authv1.TokenRequest
	if err := json.NewDecoder(body).Decode(&token); err != nil {
		return errors.New("could not decode guest TokenRequest response")
	}
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return fmt.Errorf("read customer issuer discovery: %w", err)
	}
	verified, err := provider.Verifier(&oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}}).Verify(ctx, token.Status.Token)
	if err != nil {
		return errors.New("guest token failed issuer, audience, lifetime or JWKS signature verification")
	}
	if verified.Subject != "system:serviceaccount:default:default" {
		return errors.New("guest token subject differs from the requested service account")
	}
	return nil
}
