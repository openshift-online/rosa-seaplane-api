package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	accountv1 "github.com/openshift-online/rosa-seaplane-api/api/accountaccess/v1"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/awsaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/internal/authztest"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const pocAccount = "333333333333" // Not registered in the Cedar bundle or allowlist.

type accountAccessHTTPClient func(*http.Request) (*http.Response, error)

func (f accountAccessHTTPClient) Do(r *http.Request) (*http.Response, error) { return f(r) }

type customerAWSFake struct {
	listCalls int
	err       error
}

func (f *customerAWSFake) ListVPCs(ctx context.Context, r accountaccess.AWSAccountAccess, account string) ([]accountv1.VPC, error) {
	f.listCalls++
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("AWS discovery needs an operation deadline")
	}
	if r.AccountID != account {
		return nil, errors.New("wrong owner")
	}
	return []accountv1.VPC{{ID: "vpc-known", CIDRBlock: "10.0.0.0/16", IsDefault: true}}, f.err
}

func pocServer(t *testing.T, dynamo *dynamodb.Client, cfg config.InstallerRoleConfig, customer *customerAWSFake) (*Server, accountaccess.Store) {
	t.Helper()
	store, err := accountaccess.NewStore(dynamo, cfg)
	if err != nil {
		t.Fatal(err)
	}
	serviceConfig := config.NewConfig()
	serviceConfig.InstallerRole = &cfg
	serviceConfig.Regional.AWSRegion = "us-east-1"
	authorization, err := authz.NewService(authztest.Dynamo(t), authztest.Tables, serviceConfig.Regional.AWSRegion)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	db := seaplanedb.NewClientFrom(fake.NewClientBuilder().WithScheme(scheme).Build(), logger)
	srv, err := New(serviceConfig, db, authorization, logger, WithAccountAccess(&accountaccess.Backend{Config: cfg, Store: store}, customer))
	if err != nil {
		t.Fatal(err)
	}
	return srv, store
}

func pocConfig(t *testing.T) config.InstallerRoleConfig {
	t.Helper()
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return *cfg
}

func pocRequest(t *testing.T, srv *Server, method, path, account, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if account != "" {
		r.Header.Set(middleware.HeaderAccountID, account)
		r.Header.Set(middleware.HeaderCallerARN, "arn:aws:sts::"+account+":assumed-role/customer/session")
	}
	w := httptest.NewRecorder()
	srv.apiServer.Handler.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: want %d, got %d %s", method, path, want, w.Code, w.Body)
	}
	if want >= 400 {
		var status struct{ Kind, APIVersion, Message string }
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Kind != "Status" || status.APIVersion != "v1" {
			t.Fatalf("error is not a Kubernetes Status: %s", w.Body)
		}
	}
	return w
}

func registrationBody(t *testing.T, cfg config.InstallerRoleConfig, prefix, path string) string {
	t.Helper()
	body, err := json.Marshal(public.AWSAccountAssociation{
		TypeMeta:   metav1.TypeMeta{APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(), Kind: "AWSAccountAssociation"},
		ObjectMeta: metav1.ObjectMeta{Name: seaplanev1alpha1.AWSAccountAssociationName},
		Spec:       public.AWSAccountAssociationSpec{Prefix: prefix, Path: path, ConfigurationRevision: accountaccess.ConfigurationRevision(cfg)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

const installerConfigPath = "/api/v0/seaplane_config/installer_role_config"

func TestAccountAccessHTTPWorkflow(t *testing.T) {
	dynamo := accountAccessDynamo(t)
	customer := &customerAWSFake{}
	cfg := pocConfig(t)
	srv, store := pocServer(t, dynamo, cfg, customer)

	approved, initialConfigBody := verifyInstallerRoleConfigWorkflow(t, srv, store, cfg)
	record, body := registerAccountAccessWorkflow(t, srv, store, customer, cfg, approved, initialConfigBody)
	verifyAccountAccessEnvironmentWorkflow(t, srv, dynamo, customer, cfg, record)
	verifyRemovedAccountAccessEndpoints(t, srv, body)
}

func verifyInstallerRoleConfigWorkflow(
	t *testing.T,
	srv *Server,
	store accountaccess.Store,
	cfg config.InstallerRoleConfig,
) (public.InstallerRoleConfiguration, []byte) {
	t.Helper()

	// Configuration is available before any association exists and creates nothing.
	response := pocRequest(t, srv, "GET", installerConfigPath, pocAccount, "", 200)
	var approvedResource public.SeaplaneConfig
	if err := json.Unmarshal(response.Body.Bytes(), &approvedResource); err != nil {
		t.Fatal(err)
	}
	approved := approvedResource.Spec.InstallerRole
	if approvedResource.Kind != "SeaplaneConfig" || approvedResource.APIVersion != seaplanev1alpha1.SchemeGroupVersion.String() || approvedResource.Name != seaplanev1alpha1.InstallerRoleConfigName || approvedResource.ResourceVersion != approved.ConfigurationRevision || !approvedResource.CreationTimestamp.IsZero() {
		t.Fatalf("incorrect configuration resource metadata: %+v", approvedResource.ObjectMeta)
	}
	if approved.AccountID != pocAccount || approved.ExternalID != pocAccount || approved.EnvironmentID != cfg.EnvironmentID || approved.RequiredTags["seaplane-access"] != "true" || approved.ConfigurationRevision != accountaccess.ConfigurationRevision(cfg) || !strings.Contains(string(approved.TrustPolicy.Raw), cfg.JumpRoleARN) || !strings.Contains(string(approved.TrustPolicy.Raw), pocAccount) {
		t.Fatalf("wrong configuration: %+v", approved)
	}
	if _, err := store.GetAWSAccountAccess(t.Context(), pocAccount); !errors.Is(err, accountaccess.ErrSetupRequired) {
		t.Fatalf("GET allocated an association: %v", err)
	}
	pocRequest(t, srv, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 409)
	return approved, append([]byte(nil), response.Body.Bytes()...)
}

func registerAccountAccessWorkflow(
	t *testing.T,
	srv *Server,
	store accountaccess.Store,
	customer *customerAWSFake,
	cfg config.InstallerRoleConfig,
	approved public.InstallerRoleConfiguration,
	initialConfigBody []byte,
) (accountaccess.AWSAccountAccess, string) {
	t.Helper()

	// ROSA performs IAM setup before POST. Registration itself must not call AWS.
	body := registrationBody(t, cfg, "Example", "/custom/")
	first := pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, body, 201)
	var retry public.AWSAccountAssociation
	if err := json.Unmarshal([]byte(body), &retry); err != nil {
		t.Fatal(err)
	}
	retry.Namespace = "account-" + pocAccount
	retryBody, err := json.Marshal(retry)
	if err != nil {
		t.Fatal(err)
	}
	again := pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, string(retryBody), 200)
	if !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
		t.Fatal("retry changed the assignment")
	}
	for _, field := range []string{`"state"`, `"validatedConfigurationRevision"`} {
		if strings.Contains(first.Body.String(), field) {
			t.Fatalf("obsolete validation field: %s", first.Body)
		}
	}
	pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, registrationBody(t, cfg, "Different", "/"), 409)
	pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, registrationBody(t, cfg, "Example", "/different/"), 409)
	if customer.listCalls != 0 {
		t.Fatal("setup contacted customer AWS")
	}
	record, err := store.GetAWSAccountAccess(t.Context(), pocAccount)
	if err != nil || record.InstallerRoleARN != "arn:aws:iam::"+pocAccount+":role/custom/Example-HCP-ROSA-Installer-Role" || record.ConfigurationRevision != approved.ConfigurationRevision {
		t.Fatalf("wrong association: %+v %v", record, err)
	}
	var resource public.AWSAccountAssociation
	if err := json.Unmarshal(first.Body.Bytes(), &resource); err != nil {
		t.Fatal(err)
	}
	if resource.Kind != "AWSAccountAssociation" || resource.APIVersion != seaplanev1alpha1.SchemeGroupVersion.String() || resource.Name != "installer" || string(resource.UID) != record.AssignmentID || resource.ResourceVersion != record.ResourceVersion || resource.CreationTimestamp.IsZero() || resource.Status.AccountID != pocAccount || resource.Status.InstallerRoleARN != record.InstallerRoleARN || resource.Spec.Prefix != "Example" || resource.Spec.ConfigurationRevision != approved.ConfigurationRevision {
		t.Fatalf("incorrect association resource: %+v", resource)
	}
	for _, id := range []string{"installer", record.AssignmentID} {
		pocRequest(t, srv, "GET", "/api/v0/aws-account-access/"+id, pocAccount, "", 404)
	}
	pocRequest(t, srv, "GET", "/api/v0/seaplane_config/unknown", pocAccount, "", 404)
	canonical := pocRequest(t, srv, "GET", "/api/v0/seaplane_config/installer-role-config", pocAccount, "", 200)
	if !bytes.Equal(initialConfigBody, canonical.Body.Bytes()) {
		t.Fatal("canonical and compatibility config paths differ")
	}
	configResponse := pocRequest(t, srv, "GET", installerConfigPath, pocAccount, "", 200)
	if !bytes.Equal(initialConfigBody, configResponse.Body.Bytes()) {
		t.Fatal("configuration depends on the association")
	}
	vpcs := pocRequest(t, srv, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 200)
	if !strings.Contains(vpcs.Body.String(), "vpc-known") || customer.listCalls != 1 {
		t.Fatal("known VPC missing")
	}
	return record, body
}

func verifyAccountAccessEnvironmentWorkflow(
	t *testing.T,
	srv *Server,
	dynamo *dynamodb.Client,
	customer *customerAWSFake,
	cfg config.InstallerRoleConfig,
	record accountaccess.AWSAccountAccess,
) {
	t.Helper()

	restarted, _ := pocServer(t, dynamo, cfg, customer)
	pocRequest(t, restarted, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 200)
	otherCfg := cfg
	otherCfg.EnvironmentID = "ephemeral-second"
	other, otherStore := pocServer(t, dynamo, otherCfg, customer)
	pocRequest(t, other, "GET", installerConfigPath, pocAccount, "", 200)
	pocRequest(t, other, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 409)
	pocRequest(t, other, "POST", "/api/v0/aws-account-access", pocAccount, registrationBody(t, otherCfg, "Example", "/custom/"), 201)
	otherRecord, err := otherStore.GetAWSAccountAccess(t.Context(), pocAccount)
	if err != nil || otherRecord.AssignmentID == record.AssignmentID || otherRecord.InstallerRoleARN != record.InstallerRoleARN {
		t.Fatal("cross-environment reuse failed")
	}
	pocRequest(t, srv, "GET", "/api/v0/cloud_discovery/vpcs", "444444444444", "", 409)
	// The PoC still grants no access to existing cluster routes.
	pocRequest(t, srv, "GET", "/api/v0/clusters", pocAccount, "", 403)
}

func verifyRemovedAccountAccessEndpoints(t *testing.T, srv *Server, body string) {
	t.Helper()
	// Removed endpoints must not accept requests or touch AWS.
	for _, route := range []struct{ method, path string }{{"PUT", "/api/v0/aws-account-access"}, {"GET", "/api/v0/installer-role-config"}} {
		req := httptest.NewRequest(route.method, route.path, strings.NewReader(body))
		req.Header.Set(middleware.HeaderAccountID, pocAccount)
		req.Header.Set(middleware.HeaderCallerARN, "arn:aws:iam::"+pocAccount+":user/customer")
		w := httptest.NewRecorder()
		srv.apiServer.Handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("removed route %s %s: %d", route.method, route.path, w.Code)
		}
	}
}

func TestAccountAccessHTTPRejectsOverridesAndInvalidIdentity(t *testing.T) {
	dynamo := accountAccessDynamo(t)
	var storageCalls atomic.Int32
	transport := dynamo.Options().HTTPClient
	dynamo = dynamodb.New(dynamo.Options(), func(o *dynamodb.Options) {
		o.HTTPClient = accountAccessHTTPClient(func(r *http.Request) (*http.Response, error) {
			storageCalls.Add(1)
			return transport.Do(r)
		})
	})
	customer := &customerAWSFake{}
	cfg := pocConfig(t)
	srv, _ := pocServer(t, dynamo, cfg, customer)
	valid := registrationBody(t, cfg, "Example", "/")
	for _, path := range []string{"/api/v0/aws-account-access", installerConfigPath, "/api/v0/cloud_discovery/vpcs"} {
		method, body := "GET", ""
		if strings.HasSuffix(path, "aws-account-access") {
			method, body = "POST", valid
		}
		for _, identity := range [][2]string{{"", ""}, {pocAccount, ""}, {"123", "arn:aws:iam::123:user/test"}, {pocAccount, "arn:aws:iam::444444444444:user/test"}, {pocAccount, "arn:aws:iam::333333333333:root"}} {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set(middleware.HeaderAccountID, identity[0])
			r.Header.Set(middleware.HeaderCallerARN, identity[1])
			w := httptest.NewRecorder()
			srv.apiServer.Handler.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatalf("invalid identity admitted: %v %d %s", identity, w.Code, w.Body)
			}
		}
	}
	for _, body := range []string{`null`, `{}`, `[]`, `{"prefix":"Example","path":"/"}`, valid + ` {}`, strings.Replace(valid, "Example", "Bad Prefix", 1), strings.Replace(valid, accountaccess.ConfigurationRevision(cfg), "invalid", 1)} {
		pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, body, 400)
	}
	for _, extra := range []string{`"accountId":"444444444444"`, `"environmentId":"other"`, `"installerRoleArn":"other"`, `"externalId":"other"`, `"state":"Ready"`} {
		pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, strings.TrimSuffix(valid, "}")+","+extra+"}", 400)
	}
	for _, mutate := range []func(*public.AWSAccountAssociation){
		func(r *public.AWSAccountAssociation) { r.Name = "" },
		func(r *public.AWSAccountAssociation) { r.Name = "another" },
		func(r *public.AWSAccountAssociation) { r.Namespace = "account-444444444444" },
		func(r *public.AWSAccountAssociation) { r.UID = "client-owned" },
		func(r *public.AWSAccountAssociation) { r.ResourceVersion = "client-version" },
		func(r *public.AWSAccountAssociation) { r.CreationTimestamp = metav1.Now() },
		func(r *public.AWSAccountAssociation) {
			r.Labels = map[string]string{"seaplane.io/account-id": "444444444444"}
		},
		func(r *public.AWSAccountAssociation) { r.Status.AccountID = "444444444444" },
		func(r *public.AWSAccountAssociation) {
			r.Status.InstallerRoleARN = "arn:aws:iam::444444444444:role/other"
		},
		func(r *public.AWSAccountAssociation) { r.Kind = "Cluster" },
		func(r *public.AWSAccountAssociation) { r.APIVersion = "another/v1" },
	} {
		var request public.AWSAccountAssociation
		if err := json.Unmarshal([]byte(valid), &request); err != nil {
			t.Fatal(err)
		}
		mutate(&request)
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, string(body), 400)
	}
	stale := strings.Replace(valid, accountaccess.ConfigurationRevision(cfg), strings.Repeat("0", 64), 1)
	pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, stale, 409)
	for _, path := range []string{installerConfigPath + "?accountId=444444444444", "/api/v0/cloud_discovery/vpcs?region=us-west-2"} {
		pocRequest(t, srv, "GET", path, pocAccount, "", 400)
	}
	pocRequest(t, srv, "GET", installerConfigPath, pocAccount, `{}`, 400)
	pocRequest(t, srv, "GET", installerConfigPath, pocAccount, "", 200)
	if storageCalls.Load() != 0 || customer.listCalls != 0 {
		t.Fatal("invalid requests or configuration GET reached storage/AWS")
	}
}

func TestAccountAccessConfigurationChangesDoNotGateDiscovery(t *testing.T) {
	cfg := pocConfig(t)
	dynamo := accountAccessDynamo(t)
	customer := &customerAWSFake{}
	srv, store := pocServer(t, dynamo, cfg, customer)
	body := registrationBody(t, cfg, "Example", "/")
	pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, body, 201)
	original, err := store.GetAWSAccountAccess(t.Context(), pocAccount)
	if err != nil {
		t.Fatal(err)
	}
	cfg.JumpRoleARN = "arn:aws:iam::123456789012:role/changed-jump"
	changed, _ := pocServer(t, dynamo, cfg, customer)
	pocRequest(t, changed, "POST", "/api/v0/aws-account-access", pocAccount, body, 409)
	// Configuration revision protects registration; it is not an access status.
	pocRequest(t, changed, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 200)
	pocRequest(t, changed, "POST", "/api/v0/aws-account-access", pocAccount, registrationBody(t, cfg, "Example", "/"), 200)
	updated, err := store.GetAWSAccountAccess(t.Context(), pocAccount)
	if err != nil || updated.AssignmentID != original.AssignmentID || updated.ResourceVersion == original.ResourceVersion || updated.ConfigurationRevision != accountaccess.ConfigurationRevision(cfg) {
		t.Fatalf("configuration refresh replaced binding: %+v %v", updated, err)
	}
}

func TestAccountAccessHTTPFailuresDoNotChangeAssociation(t *testing.T) {
	for _, scenario := range []string{"EC2 error", "assume error", "storage error"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := pocConfig(t)
			dynamo := accountAccessDynamo(t)
			var storageUnavailable atomic.Bool
			transport := dynamo.Options().HTTPClient
			dynamo = dynamodb.New(dynamo.Options(), func(o *dynamodb.Options) {
				o.RetryMaxAttempts = 1
				o.HTTPClient = accountAccessHTTPClient(func(r *http.Request) (*http.Response, error) {
					if storageUnavailable.Load() {
						return nil, errors.New("SECRET_TOKEN")
					}
					return transport.Do(r)
				})
			})
			customer := &customerAWSFake{}
			srv, store := pocServer(t, dynamo, cfg, customer)
			body := registrationBody(t, cfg, "Example", "/")
			pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, body, 201)
			original, err := store.GetAWSAccountAccess(t.Context(), pocAccount)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "storage error" {
				storageUnavailable.Store(true)
				pocRequest(t, srv, "GET", installerConfigPath, pocAccount, "", 200)
				result := pocRequest(t, srv, "POST", "/api/v0/aws-account-access", pocAccount, body, 503)
				if strings.Contains(result.Body.String(), "SECRET_TOKEN") {
					t.Fatal("storage details leaked")
				}
			} else {
				customer.err = errors.Join(awsaccess.ErrDiscovery, errors.New("SECRET_TOKEN"))
				code := "ACCOUNT-ACCESS-EC2"
				if scenario == "assume error" {
					customer.err = errors.Join(awsaccess.ErrAssumeRole, errors.New("SECRET_TOKEN"))
					code = "ACCOUNT-ACCESS-ASSUME"
				}
				result := pocRequest(t, srv, "GET", "/api/v0/cloud_discovery/vpcs", pocAccount, "", 502)
				if !strings.Contains(result.Body.String(), code) || strings.Contains(result.Body.String(), "SECRET_TOKEN") {
					t.Fatal("AWS error stage missing or details leaked")
				}
			}
			storageUnavailable.Store(false)
			current, err := store.GetAWSAccountAccess(t.Context(), pocAccount)
			if err != nil || current != original {
				t.Fatalf("failure mutated association: %+v %v", current, err)
			}
		})
	}
}
