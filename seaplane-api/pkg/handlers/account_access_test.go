package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	accountv1 "github.com/openshift-online/rosa-seaplane-api/api/accountaccess/v1"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/awsaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const accountAccessTestAccount = "333333333333"

type accountAccessHandlerStore struct {
	registerRecord  accountaccess.AWSAccountAccess
	registerCreated bool
	registerErr     error
	getRecord       accountaccess.AWSAccountAccess
	getErr          error
	registerCalls   int
	getCalls        int
	deadlineSeen    bool
}

func (s *accountAccessHandlerStore) RegisterAWSAccountAccess(
	ctx context.Context,
	account, prefix, path, revision string,
) (accountaccess.AWSAccountAccess, bool, error) {
	s.registerCalls++
	_, s.deadlineSeen = ctx.Deadline()
	if s.registerErr != nil {
		return accountaccess.AWSAccountAccess{}, false, s.registerErr
	}
	return s.registerRecord, s.registerCreated, nil
}

func (s *accountAccessHandlerStore) GetAWSAccountAccess(
	ctx context.Context,
	account string,
) (accountaccess.AWSAccountAccess, error) {
	s.getCalls++
	_, s.deadlineSeen = ctx.Deadline()
	return s.getRecord, s.getErr
}

type accountAccessHandlerAWS struct {
	items        []accountv1.VPC
	err          error
	calls        int
	account      string
	record       accountaccess.AWSAccountAccess
	deadlineSeen bool
}

func (a *accountAccessHandlerAWS) ListVPCs(
	ctx context.Context,
	record accountaccess.AWSAccountAccess,
	account string,
) ([]accountv1.VPC, error) {
	a.calls++
	_, a.deadlineSeen = ctx.Deadline()
	a.record = record
	a.account = account
	return a.items, a.err
}

func accountAccessHandlerFixture(t *testing.T) (*AccountAccessHandler, config.InstallerRoleConfig, *accountAccessHandlerStore, *accountAccessHandlerAWS) {
	t.Helper()
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	store := &accountAccessHandlerStore{}
	customerAWS := &accountAccessHandlerAWS{}
	handler := NewAccountAccessHandler(
		*cfg,
		store,
		customerAWS,
		3*time.Second,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	return handler, *cfg, store, customerAWS
}

func accountAccessValidRecord(t *testing.T, cfg config.InstallerRoleConfig) accountaccess.AWSAccountAccess {
	t.Helper()
	_, roleARN, err := accountaccess.DeriveRole(accountAccessTestAccount, "Example", "/custom/")
	if err != nil {
		t.Fatal(err)
	}
	return accountaccess.AWSAccountAccess{
		AssignmentID:          "550e8400-e29b-41d4-a716-446655440000",
		ResourceVersion:       "550e8400-e29b-41d4-a716-446655440001",
		AccountID:             accountAccessTestAccount,
		EnvironmentID:         cfg.EnvironmentID,
		Prefix:                "Example",
		Path:                  "/custom/",
		InstallerRoleARN:      roleARN,
		ConfigurationRevision: accountaccess.ConfigurationRevision(cfg),
	}
}

func accountAccessRequest(method, path, body, account, caller string) *http.Request {
	ctx := context.WithValue(context.Background(), middleware.ContextKeyAccountID, account)
	ctx = context.WithValue(ctx, middleware.ContextKeyCallerARN, caller)
	return httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
}

func accountAccessIdentityRequest(method, path, body string) *http.Request {
	return accountAccessRequest(
		method,
		path,
		body,
		accountAccessTestAccount,
		"arn:aws:iam::"+accountAccessTestAccount+":user/test-user",
	)
}

func accountAccessRegistrationBody(
	t *testing.T,
	cfg config.InstallerRoleConfig,
	mutate func(*public.AWSAccountAssociation),
) string {
	t.Helper()
	resource := &public.AWSAccountAssociation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      seaplanev1alpha1.AWSAccountAssociationName,
			Namespace: "account-" + accountAccessTestAccount,
		},
		Spec: public.AWSAccountAssociationSpec{
			Prefix:                "Example",
			Path:                  "/custom/",
			ConfigurationRevision: accountaccess.ConfigurationRevision(cfg),
		},
	}
	if mutate != nil {
		mutate(resource)
	}
	data, err := json.Marshal(resource)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAccountAccessHandlerConfiguration(t *testing.T) {
	h, _, _, _ := accountAccessHandlerFixture(t)
	for _, name := range []string{"installer_role_config", seaplanev1alpha1.InstallerRoleConfigName} {
		t.Run(name, func(t *testing.T) {
			r := mux.SetURLVars(accountAccessIdentityRequest(http.MethodGet, "/config", ""), map[string]string{"name": name})
			w := httptest.NewRecorder()
			h.Configuration(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("Configuration() status = %d, want 200: %s", w.Code, w.Body)
			}
			var got public.SeaplaneConfig
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			role := got.Spec.InstallerRole
			if got.Name != seaplanev1alpha1.InstallerRoleConfigName ||
				got.Namespace != "account-"+accountAccessTestAccount ||
				role.AccountID != accountAccessTestAccount ||
				role.ExternalID != accountAccessTestAccount ||
				role.ConfigurationRevision == "" ||
				!strings.Contains(string(role.TrustPolicy.Raw), accountAccessTestAccount) ||
				role.RequiredTags["seaplane-access"] != "true" {
				t.Fatalf("unexpected installer-role configuration: %+v", got)
			}
		})
	}

	for _, tc := range []struct {
		name string
		req  *http.Request
		want int
	}{
		{
			name: "unknown configuration",
			req:  mux.SetURLVars(accountAccessIdentityRequest(http.MethodGet, "/config", ""), map[string]string{"name": "other"}),
			want: http.StatusNotFound,
		},
		{
			name: "query is rejected",
			req:  mux.SetURLVars(accountAccessIdentityRequest(http.MethodGet, "/config?accountId=other", ""), map[string]string{"name": seaplanev1alpha1.InstallerRoleConfigName}),
			want: http.StatusBadRequest,
		},
		{
			name: "body is rejected",
			req:  mux.SetURLVars(accountAccessIdentityRequest(http.MethodGet, "/config", `{}`), map[string]string{"name": seaplanev1alpha1.InstallerRoleConfigName}),
			want: http.StatusBadRequest,
		},
		{
			name: "invalid identity",
			req:  mux.SetURLVars(accountAccessRequest(http.MethodGet, "/config", "", accountAccessTestAccount, "arn:aws:iam::444444444444:user/other"), map[string]string{"name": seaplanev1alpha1.InstallerRoleConfigName}),
			want: http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.Configuration(w, tc.req)
			if w.Code != tc.want {
				t.Fatalf("Configuration() status = %d, want %d: %s", w.Code, tc.want, w.Body)
			}
		})
	}
}

func TestAccountAccessHandlerRegisterValidation(t *testing.T) {
	h, cfg, store, _ := accountAccessHandlerFixture(t)
	valid := accountAccessRegistrationBody(t, cfg, nil)
	tests := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "malformed JSON", body: "{"},
		{name: "null resource", body: "null"},
		{name: "unknown field", body: strings.TrimSuffix(valid, "}") + `,"extra":true}`},
		{name: "trailing JSON", body: valid + `{}`},
		{name: "wrong name", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Name = "other" })},
		{name: "wrong namespace", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Namespace = "account-444444444444" })},
		{name: "customer metadata", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Labels = map[string]string{"untrusted": "value"} })},
		{name: "customer status", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Status.AccountID = accountAccessTestAccount })},
		{name: "wrong kind", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Kind = "Cluster" })},
		{name: "wrong api version", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.APIVersion = "other/v1" })},
		{name: "invalid prefix", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Spec.Prefix = "bad prefix" })},
		{name: "invalid path", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Spec.Path = "relative" })},
		{name: "invalid revision", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Spec.ConfigurationRevision = "not-a-revision" })},
		{name: "stale revision", body: accountAccessRegistrationBody(t, cfg, func(r *public.AWSAccountAssociation) { r.Spec.ConfigurationRevision = strings.Repeat("0", 64) })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.Register(w, accountAccessIdentityRequest(http.MethodPost, "/association", tc.body))
			if w.Code != http.StatusBadRequest && w.Code != http.StatusConflict {
				t.Fatalf("Register() status = %d, want 400 or 409: %s", w.Code, w.Body)
			}
		})
	}
	if store.registerCalls != 0 {
		t.Fatalf("invalid registration reached storage %d times", store.registerCalls)
	}
}

func TestAccountAccessHandlerRegisterCreatedAndRetry(t *testing.T) {
	h, cfg, store, _ := accountAccessHandlerFixture(t)
	store.registerRecord = accountAccessValidRecord(t, cfg)
	store.registerCreated = true
	body := accountAccessRegistrationBody(t, cfg, nil)

	for _, tc := range []struct {
		name string
		want int
	}{
		{name: "created", want: http.StatusCreated},
		{name: "idempotent retry", want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.Register(w, accountAccessIdentityRequest(http.MethodPost, "/association", body))
			if w.Code != tc.want {
				t.Fatalf("Register() status = %d, want %d: %s", w.Code, tc.want, w.Body)
			}
			var got public.AWSAccountAssociation
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Name != seaplanev1alpha1.AWSAccountAssociationName ||
				got.Spec.Prefix != "Example" || got.Status.AccountID != accountAccessTestAccount {
				t.Fatalf("unexpected association response: %+v", got)
			}
		})
		store.registerCreated = false
	}
	if store.registerCalls != 2 || !store.deadlineSeen {
		t.Fatalf("registration calls=%d deadline=%t, want two calls with request timeout", store.registerCalls, store.deadlineSeen)
	}
}

func TestAccountAccessHandlerRegisterRejectsInvalidIdentityAndCorruptRecord(t *testing.T) {
	h, cfg, store, _ := accountAccessHandlerFixture(t)
	body := accountAccessRegistrationBody(t, cfg, nil)

	w := httptest.NewRecorder()
	h.Register(w, accountAccessRequest(http.MethodPost, "/association", body, accountAccessTestAccount, "arn:aws:iam::444444444444:user/other"))
	if w.Code != http.StatusForbidden || store.registerCalls != 0 {
		t.Fatalf("invalid identity status=%d storage calls=%d, want 403 and no storage", w.Code, store.registerCalls)
	}

	store.registerRecord = accountAccessValidRecord(t, cfg)
	store.registerRecord.EnvironmentID = "another-environment"
	store.registerCreated = true
	w = httptest.NewRecorder()
	h.Register(w, accountAccessIdentityRequest(http.MethodPost, "/association", body))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("corrupt registration status = %d, want 500: %s", w.Code, w.Body)
	}
}

func TestAccountAccessHandlerListVPCs(t *testing.T) {
	h, cfg, store, customerAWS := accountAccessHandlerFixture(t)
	store.getRecord = accountAccessValidRecord(t, cfg)

	w := httptest.NewRecorder()
	h.ListVPCs(w, accountAccessIdentityRequest(http.MethodGet, "/vpcs", ""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("empty VPC response status=%d body=%s", w.Code, w.Body)
	}
	if !store.deadlineSeen || !customerAWS.deadlineSeen || customerAWS.account != accountAccessTestAccount {
		t.Fatalf("request context/identity not passed through: store deadline=%t AWS deadline=%t account=%s",
			store.deadlineSeen, customerAWS.deadlineSeen, customerAWS.account)
	}

	customerAWS.items = []accountv1.VPC{{ID: "vpc-123", CIDRBlock: "10.0.0.0/16"}}
	w = httptest.NewRecorder()
	h.ListVPCs(w, accountAccessIdentityRequest(http.MethodGet, "/vpcs", ""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "vpc-123") {
		t.Fatalf("VPC response status=%d body=%s", w.Code, w.Body)
	}
}

func TestAccountAccessHandlerListVPCsRejectsInvalidRequest(t *testing.T) {
	h, _, store, customerAWS := accountAccessHandlerFixture(t)
	for _, tc := range []struct {
		name string
		req  *http.Request
	}{
		{
			name: "invalid caller identity",
			req:  accountAccessRequest(http.MethodGet, "/vpcs", "", accountAccessTestAccount, "arn:aws:iam::444444444444:user/other"),
		},
		{
			name: "query string",
			req:  accountAccessIdentityRequest(http.MethodGet, "/vpcs?region=us-east-1", ""),
		},
		{
			name: "request body",
			req:  accountAccessIdentityRequest(http.MethodGet, "/vpcs", `{}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ListVPCs(w, tc.req)
			if w.Code != http.StatusForbidden && w.Code != http.StatusBadRequest {
				t.Fatalf("ListVPCs() status = %d, want 400 or 403: %s", w.Code, w.Body)
			}
		})
	}
	if store.getCalls != 0 || customerAWS.calls != 0 {
		t.Fatalf("invalid requests reached store/AWS: gets=%d calls=%d", store.getCalls, customerAWS.calls)
	}
}

func TestAccountAccessHandlerListVPCsFailureStages(t *testing.T) {
	for _, tc := range []struct {
		name        string
		getRecord   func(config.InstallerRoleConfig) accountaccess.AWSAccountAccess
		getErr      error
		awsErr      error
		wantStatus  int
		wantCode    string
		wantLeakage string
	}{
		{name: "association not registered", getErr: accountaccess.ErrSetupRequired, wantStatus: http.StatusConflict, wantCode: "ACCOUNT-SETUP-REQUIRED"},
		{name: "storage unavailable", getErr: errors.New("secret storage detail"), wantStatus: http.StatusServiceUnavailable, wantCode: "ACCOUNT-ACCESS-STORAGE", wantLeakage: "secret storage detail"},
		{
			name: "corrupt association",
			getRecord: func(cfg config.InstallerRoleConfig) accountaccess.AWSAccountAccess {
				record := accountAccessValidRecord(t, cfg)
				record.AccountID = "444444444444"
				return record
			},
			wantStatus: http.StatusInternalServerError, wantCode: "ACCOUNT-ACCESS-RECORD",
		},
		{name: "assume role failure", awsErr: errors.Join(awsaccess.ErrAssumeRole, errors.New("secret AWS detail")), wantStatus: http.StatusBadGateway, wantCode: "ACCOUNT-ACCESS-ASSUME", wantLeakage: "secret AWS detail"},
		{name: "discovery failure", awsErr: errors.Join(awsaccess.ErrDiscovery, errors.New("secret AWS detail")), wantStatus: http.StatusBadGateway, wantCode: "ACCOUNT-ACCESS-EC2", wantLeakage: "secret AWS detail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, cfg, store, customerAWS := accountAccessHandlerFixture(t)
			store.getRecord = accountAccessValidRecord(t, cfg)
			if tc.getRecord != nil {
				store.getRecord = tc.getRecord(cfg)
			}
			store.getErr = tc.getErr
			customerAWS.err = tc.awsErr

			w := httptest.NewRecorder()
			h.ListVPCs(w, accountAccessIdentityRequest(http.MethodGet, "/vpcs", ""))
			if w.Code != tc.wantStatus || !strings.Contains(w.Body.String(), tc.wantCode) {
				t.Fatalf("ListVPCs() status=%d body=%s, want %d and %s", w.Code, w.Body, tc.wantStatus, tc.wantCode)
			}
			if tc.wantLeakage != "" && strings.Contains(w.Body.String(), tc.wantLeakage) {
				t.Fatalf("response exposed internal error detail: %s", w.Body)
			}
		})
	}
}

func TestAccountAccessHandlerFailureMapping(t *testing.T) {
	tests := []struct {
		name, code string
		err        error
		status     int
	}{
		{"invalid input", "ACCOUNT-ACCESS-INPUT", accountaccess.ErrInvalidInput, http.StatusBadRequest},
		{"conflict", "ACCOUNT-ACCESS-CONFLICT", accountaccess.ErrConflict, http.StatusConflict},
		{"setup required", "ACCOUNT-SETUP-REQUIRED", accountaccess.ErrSetupRequired, http.StatusConflict},
		{"not found", "ACCOUNT-ACCESS-NOT-FOUND", accountaccess.ErrNotFound, http.StatusNotFound},
		{"corrupt record", "ACCOUNT-ACCESS-RECORD", accountaccess.ErrCorruptRecord, http.StatusInternalServerError},
		{"assume role", "ACCOUNT-ACCESS-ASSUME", awsaccess.ErrAssumeRole, http.StatusBadGateway},
		{"VPC discovery", "ACCOUNT-ACCESS-EC2", awsaccess.ErrDiscovery, http.StatusBadGateway},
		{"storage fallback", "ACCOUNT-ACCESS-STORAGE", errors.New("secret"), http.StatusServiceUnavailable},
	}
	h, _, _, _ := accountAccessHandlerFixture(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.fail(w, accountAccessIdentityRequest(http.MethodGet, "/test", ""), tc.err)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
				t.Fatalf("failure mapping status=%d body=%s, want %d and %s", w.Code, w.Body, tc.status, tc.code)
			}
		})
	}
}

type accountAccessFailingResponseWriter struct {
	header http.Header
	status int
}

func (w *accountAccessFailingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *accountAccessFailingResponseWriter) WriteHeader(status int) {
	w.status = status
}

func (*accountAccessFailingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("connection closed")
}

func TestAccountAccessHandlerRespondLogsWriteFailure(t *testing.T) {
	h, _, _, _ := accountAccessHandlerFixture(t)
	w := &accountAccessFailingResponseWriter{}
	h.respond(w, accountAccessIdentityRequest(http.MethodGet, "/test", ""), http.StatusOK, make(chan int))
	if w.status != http.StatusInternalServerError {
		t.Fatalf("marshal failure response status=%d, want 500", w.status)
	}

	w = &accountAccessFailingResponseWriter{}
	h.respond(w, accountAccessIdentityRequest(http.MethodGet, "/test", ""), http.StatusOK, map[string]string{"ok": "true"})
	if w.status != http.StatusOK {
		t.Fatalf("write failure response status=%d, want 200", w.status)
	}
}
