package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
)

func newImageMirrorTestHandler(t *testing.T, phase seaplanev1alpha1.ClusterPhase, mirrors ...seaplanev1alpha1.ImageMirror) (*ClusterHandler, client.Client) {
	t.Helper()
	return newImageMirrorTestHandlerWithOptions(t, phase, mirrors)
}

func newImageMirrorTestHandlerWithOptions(t *testing.T, phase seaplanev1alpha1.ClusterPhase, mirrors []seaplanev1alpha1.ImageMirror, opts ...ClusterHandlerOption) (*ClusterHandler, client.Client) {
	t.Helper()
	scheme := newTestScheme()
	cr := testClusterCR("uuid-1", "cluster-1", testAccountID)
	cr.Status.Phase = phase
	cr.Spec.ImageMirrors = mirrors
	fc := newClusterTestClientBuilder(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger, opts...), fc
}

func imageMirrorRequest(method, clusterName, mirrorID, body string) *http.Request {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "/api/v0/clusters/"+clusterName+"/image_mirrors", reader)
	req = req.WithContext(testContext(testAccountID))
	vars := map[string]string{"id": clusterName}
	if mirrorID != "" {
		vars["mirrorID"] = mirrorID
	}
	return mux.SetURLVars(req, vars)
}

func storedImageMirrors(t *testing.T, c client.Client) []seaplanev1alpha1.ImageMirror {
	t.Helper()
	var cr seaplanev1alpha1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: "account-" + testAccountID, Name: "cluster-1"}, &cr); err != nil {
		t.Fatalf("get cluster: %v", err)
	}
	return cr.Spec.ImageMirrors
}

func TestImageMirrorHandlerLifecycle(t *testing.T) {
	handler, fc := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady)

	// Create
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"corp-registry","type":"digest","source":"registry.example.com/team","mirrors":["mirror.corp.com/team"]}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
	var created imageMirrorView
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if created.ID != "corp-registry" || created.Type != seaplanev1alpha1.ImageMirrorTypeDigest || created.CreationTimestamp == nil {
		t.Errorf("created = %#v", created)
	}
	if got := storedImageMirrors(t, fc); len(got) != 1 || got[0].Source != "registry.example.com/team" {
		t.Fatalf("stored mirrors = %#v", got)
	}

	// List
	w = httptest.NewRecorder()
	handler.ListImageMirrors(w, imageMirrorRequest(http.MethodGet, "cluster-1", "", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d; body=%s", w.Code, w.Body.String())
	}
	var list imageMirrorListView
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != "corp-registry" {
		t.Errorf("list = %#v", list)
	}

	// Patch mirrors (replace)
	w = httptest.NewRecorder()
	handler.UpdateImageMirror(w, imageMirrorRequest(http.MethodPatch, "cluster-1", "corp-registry",
		`{"mirrors":["new.corp.com/team","backup.corp.com/team"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("patch status = %d; body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	handler.GetImageMirror(w, imageMirrorRequest(http.MethodGet, "cluster-1", "corp-registry", ""))
	var got imageMirrorView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if len(got.Mirrors) != 2 || got.Mirrors[0] != "new.corp.com/team" || got.LastUpdateTimestamp == nil {
		t.Errorf("patched mirror = %#v", got)
	}

	// Delete
	w = httptest.NewRecorder()
	handler.DeleteImageMirror(w, imageMirrorRequest(http.MethodDelete, "cluster-1", "corp-registry", ""))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d; body=%s", w.Code, w.Body.String())
	}
	if got := storedImageMirrors(t, fc); len(got) != 0 {
		t.Fatalf("stored mirrors after delete = %#v", got)
	}
}

func TestImageMirrorHandlerCreateValidation(t *testing.T) {
	existing := seaplanev1alpha1.ImageMirror{
		ID:      "corp-registry",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady, existing)

	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "default type", body: `{"id":"other","source":"registry.example.com/other","mirrors":["mirror.corp.com/other"]}`, want: http.StatusCreated},
		{name: "duplicate id", body: `{"id":"corp-registry","source":"registry.example.com/new","mirrors":["mirror.corp.com/new"]}`, want: http.StatusConflict},
		{name: "duplicate source", body: `{"id":"new-id","source":"registry.example.com/team","mirrors":["mirror.corp.com/new"]}`, want: http.StatusConflict},
		{name: "protected source", body: `{"id":"protected","source":"quay.io/app-sre/image","mirrors":["mirror.corp.com/image"]}`, want: http.StatusUnprocessableEntity},
		{name: "uppercase source", body: `{"id":"upper","source":"registry.example.com/Team","mirrors":["mirror.corp.com/team"]}`, want: http.StatusUnprocessableEntity},
		{name: "missing mirrors", body: `{"id":"empty","source":"registry.example.com/empty"}`, want: http.StatusUnprocessableEntity},
		{name: "bad type", body: `{"id":"bad-type","type":"tag","source":"registry.example.com/tag","mirrors":["mirror.corp.com/tag"]}`, want: http.StatusUnprocessableEntity},
		{name: "unknown field", body: `{"id":"unknown","source":"registry.example.com/unknown","mirrors":["mirror.corp.com/unknown"],"extra":true}`, want: http.StatusBadRequest},
		{name: "wildcard mirror", body: `{"id":"wildmirror","source":"registry.example.com/team2","mirrors":["*.mirror.example.com"]}`, want: http.StatusUnprocessableEntity},
		{name: "mirror equals source", body: `{"id":"same","source":"registry.example.com/same","mirrors":["registry.example.com/same"]}`, want: http.StatusUnprocessableEntity},
		{name: "duplicate mirrors", body: `{"id":"dupes","source":"registry.example.com/dupes","mirrors":["mirror.corp.com/dupes","mirror.corp.com/dupes"]}`, want: http.StatusUnprocessableEntity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "", tt.body))
			if w.Code != tt.want {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tt.want, w.Body.String())
			}
		})
	}
}

func TestImageMirrorHandlerRejectsTooManyMirrors(t *testing.T) {
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady)
	mirrors := make([]string, 0, 256)
	for i := 0; i < 256; i++ {
		mirrors = append(mirrors, "mirror"+fmt.Sprint(i)+".example.com/team")
	}
	body := fmt.Sprintf(`{"id":"many","type":"digest","source":"registry.example.com/many","mirrors":%s}`, mustJSON(t, mirrors))
	for _, method := range []string{http.MethodPost, http.MethodPatch} {
		w := httptest.NewRecorder()
		if method == http.MethodPost {
			handler.CreateImageMirror(w, imageMirrorRequest(method, "cluster-1", "", body))
		} else {
			handler.UpdateImageMirror(w, imageMirrorRequest(method, "cluster-1", "many", fmt.Sprintf(`{"mirrors":%s}`, mustJSON(t, mirrors))))
		}
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s status = %d, want 422; body=%s", method, w.Code, w.Body.String())
		}
	}
}

func TestImageMirrorHandlerRejectsServiceSourceCollision(t *testing.T) {
	handler, _ := newImageMirrorTestHandlerWithOptions(t, seaplanev1alpha1.ClusterPhaseReady, nil,
		WithServiceImageContentSources([]hypershiftv1beta1.ImageContentSource{{Source: "quay.io/service/app", Mirrors: []string{"mirror.example.com/service"}}}))
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"collision","source":"quay.io/service/app","mirrors":["mirror.corp.com/service"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerEntryLimitIncludesServiceSources(t *testing.T) {
	service := WithServiceImageContentSources([]hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}})
	makeMirrors := func(count int) []seaplanev1alpha1.ImageMirror {
		out := make([]seaplanev1alpha1.ImageMirror, 0, count)
		for i := 0; i < count; i++ {
			out = append(out, seaplanev1alpha1.ImageMirror{
				ID:      fmt.Sprintf("id-%d", i),
				Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
				Source:  fmt.Sprintf("registry.example.com/team%d", i),
				Mirrors: []string{fmt.Sprintf("mirror.example.com/team%d", i)},
			})
		}
		return out
	}

	// 254 stored customer entries + 1 service-owned entry would exceed the
	// 255-entry render limit; the request must fail before writing.
	handler, _ := newImageMirrorTestHandlerWithOptions(t, seaplanev1alpha1.ClusterPhaseReady, makeMirrors(imagecontent.MaxEntries-1), service)
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"overflow","source":"registry.example.com/overflow","mirrors":["mirror.example.com/overflow"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", w.Code, w.Body.String())
	}

	// 253 stored customer entries + 1 service-owned entry fits the limit.
	handler, _ = newImageMirrorTestHandlerWithOptions(t, seaplanev1alpha1.ClusterPhaseReady, makeMirrors(imagecontent.MaxEntries-2), service)
	w = httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"fits","source":"registry.example.com/fits","mirrors":["mirror.example.com/fits"]}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerPatchRejectsDuplicateMirrors(t *testing.T) {
	existing := seaplanev1alpha1.ImageMirror{
		ID:      "corp-registry",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady, existing)
	w := httptest.NewRecorder()
	handler.UpdateImageMirror(w, imageMirrorRequest(http.MethodPatch, "cluster-1", "corp-registry",
		`{"mirrors":["mirror.corp.com/team","mirror.corp.com/team"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerRejectsEntryLimit(t *testing.T) {
	stored := make([]seaplanev1alpha1.ImageMirror, 0, imagecontent.MaxEntries)
	for i := 0; i < imagecontent.MaxEntries; i++ {
		stored = append(stored, seaplanev1alpha1.ImageMirror{
			ID:      fmt.Sprintf("id-%d", i),
			Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
			Source:  fmt.Sprintf("registry.example.com/team%d", i),
			Mirrors: []string{fmt.Sprintf("mirror.example.com/team%d", i)},
		})
	}
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady, stored...)
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"overflow","source":"registry.example.com/overflow","mirrors":["mirror.example.com/overflow"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerRejectsOversizedBody(t *testing.T) {
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady)
	body := strings.Repeat(" ", 1<<20) + `{"id":"big","source":"registry.example.com/big","mirrors":["mirror.example.com/big"]}`
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "", body))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerRejectsOversizedList(t *testing.T) {
	long := "m.example.com/" + strings.Repeat("a", 200)
	stored := make([]seaplanev1alpha1.ImageMirror, 0, 40)
	for i := 0; i < 40; i++ {
		mirror := seaplanev1alpha1.ImageMirror{
			ID:      fmt.Sprintf("id-%d", i),
			Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
			Source:  fmt.Sprintf("registry.example.com/team%d", i),
			Mirrors: make([]string, 0, 50),
		}
		for j := 0; j < 50; j++ {
			mirror.Mirrors = append(mirror.Mirrors, fmt.Sprintf("%s-%02d", long, j))
		}
		stored = append(stored, mirror)
	}
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady, stored...)

	// POST would push the serialized list over the admission budget.
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"extra","source":"registry.example.com/extra","mirrors":["mirror.example.com/extra"]}`))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "serialized image content sources") {
		t.Fatalf("create status = %d, want 422 serialized-size error; body=%s", w.Code, w.Body.String())
	}

	// PATCH evaluates the resulting list, which is still over budget.
	w = httptest.NewRecorder()
	handler.UpdateImageMirror(w, imageMirrorRequest(http.MethodPatch, "cluster-1", "id-0",
		`{"mirrors":["mirror.example.com/small"]}`))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "serialized image content sources") {
		t.Fatalf("patch status = %d, want 422 serialized-size error; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerRejectsWritesWhileDeleting(t *testing.T) {
	scheme := newTestScheme()
	cr := testClusterCR("uuid-1", "cluster-1", testAccountID)
	cr.Status.Phase = seaplanev1alpha1.ClusterPhaseReady
	now := metav1.Now()
	cr.DeletionTimestamp = &now
	cr.Finalizers = []string{"test"}
	cr.Spec.ImageMirrors = []seaplanev1alpha1.ImageMirror{{
		ID:      "corp-registry",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}}
	fc := newClusterTestClientBuilder(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)

	tests := []struct {
		method string
		id     string
		body   string
	}{
		{method: http.MethodPost, body: `{"id":"new","source":"registry.example.com/new","mirrors":["mirror.corp.com/new"]}`},
		{method: http.MethodPatch, id: "corp-registry", body: `{"mirrors":["mirror.corp.com/new"]}`},
		{method: http.MethodDelete, id: "corp-registry"},
	}
	for _, tt := range tests {
		w := httptest.NewRecorder()
		switch tt.method {
		case http.MethodPost:
			handler.CreateImageMirror(w, imageMirrorRequest(tt.method, "cluster-1", "", tt.body))
		case http.MethodPatch:
			handler.UpdateImageMirror(w, imageMirrorRequest(tt.method, "cluster-1", tt.id, tt.body))
		case http.MethodDelete:
			handler.DeleteImageMirror(w, imageMirrorRequest(tt.method, "cluster-1", tt.id, ""))
		}
		if w.Code != http.StatusConflict {
			t.Fatalf("%s status = %d, want 409 while deleting; body=%s", tt.method, w.Code, w.Body.String())
		}
	}
}

func TestImageMirrorHandlerRejectsPassthroughSourceCollision(t *testing.T) {
	// Inject a service-set passthrough entry on the stored cluster.
	cr := testClusterCR("uuid-1", "cluster-1", testAccountID)
	cr.Spec.HostedCluster.ImageContentSources = []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/passthrough/app",
		Mirrors: []string{"mirror.example.com/passthrough"},
	}}
	scheme := newTestScheme()
	cr.Status.Phase = seaplanev1alpha1.ClusterPhaseReady
	fc := newClusterTestClientBuilder(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"collision","source":"quay.io/passthrough/app","mirrors":["mirror.corp.com/app"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerCountsPassthroughEntriesInSizeBudget(t *testing.T) {
	cr := testClusterCR("uuid-1", "cluster-1", testAccountID)
	cr.Status.Phase = seaplanev1alpha1.ClusterPhaseReady
	cr.Spec.HostedCluster.ImageContentSources = []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/passthrough/app",
		Mirrors: []string{strings.Repeat("a", imagecontent.MaxSerializedBytes)},
	}}
	scheme := newTestScheme()
	fc := newClusterTestClientBuilder(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, lifecyclePermit), logger)
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"extra","source":"registry.example.com/extra","mirrors":["mirror.example.com/extra"]}`))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "serialized image content sources") {
		t.Fatalf("status = %d, want 422 serialized-size error; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerRequiresReadyCluster(t *testing.T) {
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseProvisioning)
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"corp-registry","source":"registry.example.com/team","mirrors":["mirror.corp.com/team"]}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", w.Code, w.Body.String())
	}
}

func TestImageMirrorHandlerPatchRejectsImmutableFields(t *testing.T) {
	existing := seaplanev1alpha1.ImageMirror{
		ID:      "corp-registry",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
		CreationTimestamp: func() *metav1.Time {
			now := metav1.Now()
			return &now
		}(),
	}
	handler, _ := newImageMirrorTestHandler(t, seaplanev1alpha1.ClusterPhaseReady, existing)
	for _, body := range []string{
		`{"mirrors":["registry.example.com/team"]}`,
		`{"id":"renamed","mirrors":["mirror.corp.com/team"]}`,
		`{"source":"registry.example.com/other","mirrors":["mirror.corp.com/team"]}`,
		`{"type":"tag","mirrors":["mirror.corp.com/team"]}`,
	} {
		w := httptest.NewRecorder()
		handler.UpdateImageMirror(w, imageMirrorRequest(http.MethodPatch, "cluster-1", "corp-registry", body))
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("body %s: status = %d, want 422; body=%s", body, w.Code, w.Body.String())
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestImageMirrorHandlerCustomProtectedRepositoryPrefixes(t *testing.T) {
	handler, _ := newImageMirrorTestHandlerWithOptions(t, seaplanev1alpha1.ClusterPhaseReady, nil,
		WithProtectedRepositoryPrefixes([]string{"mirror.corp.com/protected"}))

	// A source matching the custom protected namespace is rejected.
	w := httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"custom-protected","source":"mirror.corp.com/protected/image","mirrors":["mirror.corp.com/other"]}`))
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("custom protected source status = %d, want 422; body=%s", w.Code, w.Body.String())
	}

	// The override replaces the built-in list, so a built-in protected
	// namespace is allowed when a custom list is configured.
	w = httptest.NewRecorder()
	handler.CreateImageMirror(w, imageMirrorRequest(http.MethodPost, "cluster-1", "",
		`{"id":"default-open","source":"registry.redhat.io/openshift4/ose-cli","mirrors":["mirror.corp.com/ose-cli"]}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("built-in source with custom list status = %d, want 201; body=%s", w.Code, w.Body.String())
	}
}
