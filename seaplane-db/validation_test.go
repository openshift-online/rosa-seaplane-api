package seaplanedb_test

import (
	"context"
	"encoding/json"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5/pgxpool"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/validator"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/test/testinfra"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type testListItem struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

type testNodePoolSpec struct {
	ClusterName string         `json:"clusterName"`
	Size        int64          `json:"size,omitempty"`
	UpgradeType string         `json:"upgradeType,omitempty"`
	Items       []testListItem `json:"items,omitempty"`
}

type testNodePoolStatus struct {
	Phase string `json:"phase,omitempty"`
}

type testNodePool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              testNodePoolSpec   `json:"spec,omitempty"`
	Status            testNodePoolStatus `json:"status,omitempty"`
}

func (in *testNodePool) DeepCopyObject() runtime.Object {
	out := *in
	in.DeepCopyInto(&out.ObjectMeta)
	if in.Spec.Items != nil {
		out.Spec.Items = append([]testListItem(nil), in.Spec.Items...)
	}
	return &out
}

type testPlacement struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              map[string]string `json:"spec,omitempty"`
}

func (in *testPlacement) DeepCopyObject() runtime.Object {
	out := *in
	in.DeepCopyInto(&out.ObjectMeta)
	return &out
}

type testRenderedHC struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              map[string]string `json:"spec,omitempty"`
}

func (in *testRenderedHC) DeepCopyObject() runtime.Object {
	out := *in
	in.DeepCopyInto(&out.ObjectMeta)
	return &out
}

const testNodePoolCRDYAML = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: nodepools.seaplane.io
spec:
  group: seaplane.io
  names:
    kind: NodePool
    listKind: NodePoolList
    plural: nodepools
    singular: nodepool
  scope: Namespaced
  versions:
    - name: v1alpha1
      served: true
      storage: true
      subresources:
        status: {}
      schema:
        openAPIV3Schema:
          type: object
          properties:
            apiVersion:
              type: string
            kind:
              type: string
            metadata:
              type: object
            spec:
              type: object
              required:
                - clusterName
              properties:
                clusterName:
                  type: string
                  minLength: 1
                size:
                  type: integer
                  anyOf:
                    - enum: [0]
                    - minimum: 8
                upgradeType:
                  type: string
                  enum: ["", "Replace", "InPlace"]
                  x-kubernetes-validations:
                    - rule: "oldSelf == '' ? (self == '' || self == 'Replace') : self == oldSelf"
                      message: "upgradeType is immutable once set"
                items:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys:
                    - key
                  items:
                    type: object
                    required:
                      - key
                    properties:
                      key:
                        type: string
                      value:
                        type: string
            status:
              type: object
              properties:
                phase:
                  type: string
                  enum: ["", "Pending", "Ready", "Failed"]
`

func TestStorageValidation_EmbeddedCRDs(t *testing.T) {
	db := testinfra.StartPostgres(t)
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, db.ConnStr)
	require.NoError(t, err)
	// Register pool.Close first so LIFO t.Cleanup runs DELETE before closing the pool.
	t.Cleanup(pool.Close)

	cleanup := func() {
		c, cErr := pool.Acquire(ctx)
		if cErr != nil {
			t.Errorf("acquire connection for test DB cleanup: %v", cErr)
			return
		}
		defer c.Release()
		if _, execErr := c.Exec(ctx, `DELETE FROM kubernetes_resources WHERE namespace IN ('account-123', 'clusters')`); execErr != nil {
			t.Errorf("delete test DB rows during cleanup: %v", execErr)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	nodePoolGVK := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "NodePool"}
	unknownGVK := schema.GroupVersionKind{Group: "other.example.io", Version: "v1alpha1", Kind: "Widget"}
	preflightGVK := schema.GroupVersionKind{Group: "operator.seaplane.io", Version: "v1alpha1", Kind: "PreflightResource"}
	renderedGVK := schema.GroupVersionKind{Group: "hypershift.openshift.io", Version: "v1beta1", Kind: "HostedCluster"}
	configMapGVK := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "ConfigMap"}

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	scheme.AddKnownTypeWithName(nodePoolGVK, &testNodePool{})
	scheme.AddKnownTypeWithName(unknownGVK, &testPlacement{})
	scheme.AddKnownTypeWithName(renderedGVK, &testRenderedHC{})

	crdsFS := fstest.MapFS{
		"seaplane.io_nodepools.yaml": &fstest.MapFile{Data: []byte(testNodePoolCRDYAML)},
	}

	// 0. Startup scheme check fails fast if a *.seaplane.io type has no CRD and is not excluded.
	schemeWithPreflight := runtime.NewScheme()
	schemeWithPreflight.AddKnownTypeWithName(nodePoolGVK, &testNodePool{})
	schemeWithPreflight.AddKnownTypeWithName(preflightGVK, &testPlacement{})
	_, _, err = seaplanedb.NewClient(seaplanedb.Options{
		Scheme:         schemeWithPreflight,
		DSN:            db.ConnStr,
		ValidationCRDs: crdsFS,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "operator.seaplane.io/v1alpha1/PreflightResource")

	excluded := []schema.GroupVersionKind{renderedGVK, configMapGVK}

	apiClient, apiClose, err := seaplanedb.NewClient(seaplanedb.Options{
		Scheme:                 scheme,
		DSN:                    db.ConnStr,
		Logger:                 logr.Discard(),
		ValidationCRDs:         crdsFS,
		ValidationExcludedGVKs: excluded,
	})
	require.NoError(t, err)
	defer apiClose()

	opMgr, err := seaplanedb.NewManager(seaplanedb.Options{
		Scheme:                 scheme,
		DSN:                    db.ConnStr,
		Logger:                 logr.Discard(),
		ValidationCRDs:         crdsFS,
		ValidationExcludedGVKs: excluded,
	})
	require.NoError(t, err)
	opClient := opMgr.GetClient()

	// 1. Unknown non-excluded GVK fails closed with 500 InternalError.
	unknown := &testPlacement{
		ObjectMeta: metav1.ObjectMeta{Namespace: "account-123", Name: "p1"},
		Spec:       map[string]string{"k": "v"},
	}
	unknown.SetGroupVersionKind(unknownGVK)
	err = apiClient.Create(ctx, unknown)
	require.True(t, apierrors.IsInternalError(err), "expected 500 InternalError for missing schema, got %v", err)

	// 2. Excluded GVKs bypass validation without needing a CRD.
	hc := &testRenderedHC{
		ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "rendered-1"},
		Spec:       map[string]string{"anything": "allowed"},
	}
	hc.SetGroupVersionKind(renderedGVK)
	require.NoError(t, opClient.Create(ctx, hc))

	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "account-123", Name: "allowlist"}}
	require.NoError(t, apiClient.Create(ctx, cm))

	// 3. Invalid OpenAPI input is rejected with sanitized 422 Invalid (no value echo).
	badCreate := &testNodePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: "account-123", Name: "np-bad"},
		Spec:       testNodePoolSpec{ClusterName: "demo", Size: 4, UpgradeType: "SECRET_BAD_ENUM_VALUE"},
	}
	badCreate.SetGroupVersionKind(nodePoolGVK)
	err = apiClient.Create(ctx, badCreate)
	require.True(t, apierrors.IsInvalid(err), "expected 422 Invalid, got %v", err)
	require.NotContains(t, err.Error(), "SECRET_BAD_ENUM_VALUE")

	// 4. Duplicate list-map keys are rejected with 422 Invalid.
	dupItems := &testNodePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: "account-123", Name: "np-dup"},
		Spec: testNodePoolSpec{
			ClusterName: "demo",
			Items:       []testListItem{{Key: "a", Value: "1"}, {Key: "a", Value: "2"}},
		},
	}
	dupItems.SetGroupVersionKind(nodePoolGVK)
	err = apiClient.Create(ctx, dupItems)
	require.True(t, apierrors.IsInvalid(err), "expected 422 Invalid for duplicate list-map keys, got %v", err)

	// 5. Valid create via API + valid status update via operator succeed.
	valid := &testNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  "account-123",
			Name:       "np-1",
			Finalizers: []string{"seaplane.io/cleanup"},
		},
		Spec: testNodePoolSpec{ClusterName: "demo", Size: 0},
	}
	valid.SetGroupVersionKind(nodePoolGVK)
	require.NoError(t, apiClient.Create(ctx, valid))

	fetched := &testNodePool{}
	fetched.SetGroupVersionKind(nodePoolGVK)
	require.NoError(t, opClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "np-1"}, fetched))

	// Invalid status enum rejected by operator client too.
	badStatus := fetched.DeepCopyObject().(*testNodePool)
	badStatus.Status.Phase = "Exploded"
	err = opClient.Status().Update(ctx, badStatus)
	require.True(t, apierrors.IsInvalid(err), "expected 422 Invalid on bad status, got %v", err)

	// Valid status update succeeds.
	goodStatus := fetched.DeepCopyObject().(*testNodePool)
	goodStatus.Status.Phase = "Ready"
	require.NoError(t, opClient.Status().Update(ctx, goodStatus))

	// 6. CEL oldSelf transition: "" -> "Replace" allowed, "Replace" -> "InPlace" rejected.
	require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "np-1"}, fetched))
	fetched.Spec.UpgradeType = "Replace"
	require.NoError(t, apiClient.Update(ctx, fetched))

	stale := fetched.DeepCopyObject().(*testNodePool)
	stale.SetResourceVersion("1")
	stale.Spec.UpgradeType = "InPlace"
	err = apiClient.Update(ctx, stale)
	require.True(t, apierrors.IsConflict(err), "409 Conflict must precede 422 Invalid, got %v", err)

	badTransition := fetched.DeepCopyObject().(*testNodePool)
	badTransition.Spec.UpgradeType = "InPlace"
	err = apiClient.Update(ctx, badTransition)
	require.True(t, apierrors.IsInvalid(err), "expected 422 Invalid on immutable upgradeType change, got %v", err)

	// 7. Deletion safety: corrupt a stored row directly via SQL, then verify
	// mark-only Delete and finalizer-only cleanup still succeed while mutating
	// spec/labels during cleanup is rejected.
	conn := db.Connect(t)
	_, err = conn.Exec(ctx, `
		UPDATE kubernetes_resources
		   SET spec = '{"clusterName":"demo","size":4}'::jsonb
		 WHERE gvk = 'seaplane.io/v1alpha1/NodePool' AND namespace = 'account-123' AND name = 'np-1'`)
	require.NoError(t, err)

	fetched = &testNodePool{}
	fetched.SetGroupVersionKind(nodePoolGVK)
	require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "np-1"}, fetched))
	// Calling Delete with ResourceVersion and mutated spec must preserve the stored payload.
	fetched.Spec.ClusterName = "tampered-during-delete"
	require.NoError(t, apiClient.Delete(ctx, fetched))

	fetched = &testNodePool{}
	fetched.SetGroupVersionKind(nodePoolGVK)
	require.NoError(t, opClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "np-1"}, fetched))
	require.Equal(t, "demo", fetched.Spec.ClusterName, "Delete must stay mark-only and preserve stored spec")
	mutatingCleanup := fetched.DeepCopyObject().(*testNodePool)
	mutatingCleanup.SetFinalizers(nil)
	mutatingCleanup.SetLabels(map[string]string{"sneaky": "change"})
	err = opClient.Update(ctx, mutatingCleanup)
	require.True(t, apierrors.IsInvalid(err), "cleanup mutating labels must not bypass validation, got %v", err)

	fetched.SetFinalizers(nil)
	require.NoError(t, opClient.Update(ctx, fetched))
}

func TestIsFinalizerOnlyRemoval_ExactInt64(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	specA := json.RawMessage(`{"big":9007199254740993}`)
	specB := json.RawMessage(`{"big":9007199254740992}`)
	oldMeta := json.RawMessage(`{"finalizers":["a","b"],"labels":{"k":"v"}}`)
	newMeta := json.RawMessage(`{"finalizers":["a"],"labels":{"k":"v"}}`)

	require.True(t, validator.IsFinalizerOnlyRemoval(&now, specA, specA, oldMeta, newMeta))
	require.False(t, validator.IsFinalizerOnlyRemoval(&now, specA, specB, oldMeta, newMeta),
		"must detect int64 difference beyond float64 precision")
}
