package seaplanedb_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/test/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type storageTestNodePoolSpec struct {
	AccountID      string `json:"accountId,omitempty"`
	InternalPoolID string `json:"internalPoolId,omitempty"`
	Replicas       int64  `json:"replicas,omitempty"`
	RootVolumeSize int64  `json:"rootVolumeSize"`
	SecretNote     string `json:"secretNote,omitempty"`
}

type storageTestNodePoolStatus struct {
	Phase    string `json:"phase,omitempty"`
	Replicas int64  `json:"replicas,omitempty"`
}

type storageTestNodePool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              storageTestNodePoolSpec   `json:"spec,omitempty"`
	Status            storageTestNodePoolStatus `json:"status,omitempty"`
}

func (in *storageTestNodePool) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(storageTestNodePool)
	*out = *in
	in.DeepCopyInto(&out.ObjectMeta)
	return out
}

type storageTestHostedCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              map[string]any `json:"spec,omitempty"`
	Status            map[string]any `json:"status,omitempty"`
}

func (in *storageTestHostedCluster) DeepCopyObject() runtime.Object {
	if in == nil {
		return nil
	}
	out := new(storageTestHostedCluster)
	*out = *in
	in.DeepCopyInto(&out.ObjectMeta)
	return out
}

func newValidationTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	s.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "NodePool"},
		&storageTestNodePool{},
	)
	s.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: "hypershift.openshift.io", Version: "v1beta1", Kind: "HostedCluster"},
		&storageTestHostedCluster{},
	)
	return s
}

func testNodePoolCRDJSON(t *testing.T, minExplicitSize float64) []byte {
	t.Helper()
	crd := apiextensionsv1.CustomResourceDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: "nodepools.seaplane.io"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "seaplane.io",
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Kind:     "NodePool",
				ListKind: "NodePoolList",
				Plural:   "nodepools",
				Singular: "nodepool",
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
								"apiVersion": {Type: "string"},
								"kind":       {Type: "string"},
								"metadata":   {Type: "object"},
								"spec": {
									Type: "object",
									XValidations: []apiextensionsv1.ValidationRule{
										{
											Rule:    "!has(oldSelf.internalPoolId) || oldSelf.internalPoolId == '' || (has(self.internalPoolId) && self.internalPoolId == oldSelf.internalPoolId)",
											Message: "internalPoolId is immutable once set",
										},
									},
									Properties: map[string]apiextensionsv1.JSONSchemaProps{
										"accountId":      {Type: "string"},
										"internalPoolId": {Type: "string"},
										"replicas":       {Type: "integer", Format: "int64"},
										"rootVolumeSize": {
											Type:   "integer",
											Format: "int64",
											AnyOf: []apiextensionsv1.JSONSchemaProps{
												{Enum: []apiextensionsv1.JSON{{Raw: []byte("0")}}},
												{Minimum: &minExplicitSize},
											},
										},
										"secretNote": {
											Type:    "string",
											Pattern: "^[a-z0-9-]+$",
										},
									},
								},
								"status": {
									Type: "object",
									Properties: map[string]apiextensionsv1.JSONSchemaProps{
										"phase":    {Type: "string"},
										"replicas": {Type: "integer", Format: "int64"},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(crd)
	require.NoError(t, err)
	return raw
}

func TestStorageValidation_EndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("requires postgres")
	}

	db := testinfra.StartPostgres(t)
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, db.ConnStr)
	require.NoError(t, err)
	defer pool.Close()

	// Isolate external PGCTL_DSN runs by cleaning up test tables before and after.
	cleanupTestDB := func() {
		c, cErr := pool.Acquire(ctx)
		if cErr != nil {
			return
		}
		defer c.Release()
		_, _ = c.Exec(ctx, `DELETE FROM storage_schema_active WHERE gvk IN ('seaplane.io/v1alpha1/NodePool', 'seaplane.io/v1alpha1/Placement')`)
		_, _ = c.Exec(ctx, `DELETE FROM storage_schema_revisions WHERE gvk IN ('seaplane.io/v1alpha1/NodePool', 'seaplane.io/v1alpha1/Placement')`)
		_, _ = c.Exec(ctx, `DELETE FROM kubernetes_resources WHERE gvk IN ('seaplane.io/v1alpha1/NodePool', 'hypershift.openshift.io/v1beta1/HostedCluster') AND namespace IN ('account-123', 'clusters')`)
	}
	cleanupTestDB()
	t.Cleanup(cleanupTestDB)

	scheme := newValidationTestScheme(t)
	npGVK := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "NodePool"}

	apiClient, apiClose, err := seaplanedb.NewClient(seaplanedb.Options{
		Scheme:     scheme,
		DSN:        db.ConnStr,
		Validation: &seaplanedb.ValidationConfig{Mode: seaplanedb.ValidationModeFetchOnWrite},
	})
	require.NoError(t, err)
	defer apiClose()

	// 1. Missing active schema fails closed with InternalError (not Invalid).
	err = apiClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.workers",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", Replicas: 2, RootVolumeSize: 0},
	})
	require.Error(t, err)
	assert.True(t, apierrors.IsInternalError(err), "missing schema should fail closed with InternalError, got: %v", err)

	// 2. Excluded hypershift.openshift.io/v1beta1 HostedCluster passes without schema.
	require.NoError(t, apiClient.Create(ctx, &storageTestHostedCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "demo"},
		Spec:       map[string]any{"infraID": "abc"},
	}))

	// 3. Reject CRD/GVK mismatch and excluded-GVK activation, then publish and activate r1 (size 0 or >= 8).
	conn := db.Connect(t)
	wrongGVK := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "Placement"}
	_, err = seaplanedb.PublishStorageSchema(ctx, conn, wrongGVK, testNodePoolCRDJSON(t, 8))
	require.Error(t, err, "publishing NodePool CRD under Placement GVK must fail")

	excludedGVK := schema.GroupVersionKind{Group: "hypershift.openshift.io", Version: "v1beta1", Kind: "HostedCluster"}
	err = seaplanedb.ActivateStorageSchema(ctx, pool, excludedGVK, 1, seaplanedb.ActivateStorageSchemaOptions{})
	require.Error(t, err, "activating a schema for an excluded GVK must fail")

	r1, err := seaplanedb.PublishStorageSchema(ctx, conn, npGVK, testNodePoolCRDJSON(t, 8))
	require.NoError(t, err)
	require.NoError(t, seaplanedb.ActivateStorageSchema(ctx, pool, npGVK, r1, seaplanedb.ActivateStorageSchemaOptions{}))

	// Operator manager: WatchCached mode (without starting background watch so we
	// deterministically test stale cache against mid-flight activations).
	opMgr, err := seaplanedb.NewManager(seaplanedb.Options{
		Scheme:     scheme,
		DSN:        db.ConnStr,
		Validation: &seaplanedb.ValidationConfig{Mode: seaplanedb.ValidationModeWatchCached},
	})
	require.NoError(t, err)
	opClient := opMgr.GetClient()

	// 4. Create: invalid pattern fails without echoing rejected value; size 7 fails.
	err = apiClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.bad",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{
			AccountID:      "123",
			RootVolumeSize: 8,
			SecretNote:     "SUPER_SECRET_TOKEN_VALUE!",
		},
	})
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err), "expected Invalid error, got: %v", err)
	assert.NotContains(t, err.Error(), "SUPER_SECRET_TOKEN_VALUE", "error must not leak rejected value")

	err = apiClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.badsize",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", RootVolumeSize: 7},
	})
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err))

	// 5. Validation-disabled client (nil Validation) cannot bypass guard once a schema is active.
	unvalidatedClient, unvalClose, err := seaplanedb.NewClient(seaplanedb.Options{
		Scheme: scheme,
		DSN:    db.ConnStr,
	})
	require.NoError(t, err)
	defer unvalClose()
	err = unvalidatedClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{Namespace: "account-123", Name: "demo.bypass"},
		Spec:       storageTestNodePoolSpec{AccountID: "123", RootVolumeSize: 8},
	})
	require.Error(t, err, "writer omitting schema revision must be rejected once schema is active")

	// PublishStorageSchemaIfChanged skips inserting a duplicate revision when CRD JSON is identical.
	sameRev, changed, err := seaplanedb.PublishStorageSchemaIfChanged(ctx, conn, npGVK, testNodePoolCRDJSON(t, 8))
	require.NoError(t, err)
	assert.False(t, changed, "identical CRD must not publish a new revision")
	assert.Equal(t, r1, sameRev)

	// 6. Valid Create with size 0 stores 0 unchanged (no defaulting).
	good := &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.workers",
			Labels: map[string]string{
				"seaplane.io/account-id":  "123",
				"seaplane.io/cluster-uid": "uid-cluster-1",
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "seaplane.io/v1alpha1",
				Kind:       "Cluster",
				Name:       "demo",
				UID:        types.UID("uid-cluster-1"),
			}},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", Replicas: 2, RootVolumeSize: 0},
	}
	require.NoError(t, apiClient.Create(ctx, good))

	got := &storageTestNodePool{}
	require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "demo.workers"}, got))
	assert.Equal(t, int64(0), got.Spec.RootVolumeSize, "size 0 must stay 0 without defaulting")

	// Stale resourceVersion returns Conflict before running CEL against the newer row.
	staleSnap := got.DeepCopyObject().(*storageTestNodePool)

	// 7. Update spec: set internalPoolId once succeeds; DNS claim label stays mutable.
	got.Spec.InternalPoolID = "pool-a"
	got.Labels["seaplane.io/dns-claim"] = "claim-1"
	require.NoError(t, apiClient.Update(ctx, got))

	err = apiClient.Update(ctx, staleSnap)
	require.Error(t, err)
	assert.True(t, apierrors.IsConflict(err), "stale version must return 409 Conflict, not 422 Invalid; got: %v", err)

	// Status update via operator preserves spec and metadata.
	got.Status.Phase = "Ready"
	require.NoError(t, opClient.Status().Update(ctx, got))

	// Changing internalPoolId fails via CEL oldSelf.
	badChange := got.DeepCopyObject().(*storageTestNodePool)
	badChange.Spec.InternalPoolID = "pool-b"
	err = apiClient.Update(ctx, badChange)
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err))

	// 8. Activation compatibility gate (including writer RoundTrips + atomic batch rollback).
	pool8 := &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.size8",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", RootVolumeSize: 8},
	}
	require.NoError(t, apiClient.Create(ctx, pool8))

	r2Strict, err := seaplanedb.PublishStorageSchema(ctx, conn, npGVK, testNodePoolCRDJSON(t, 16))
	require.NoError(t, err)
	err = seaplanedb.ActivateStorageSchema(ctx, pool, npGVK, r2Strict, seaplanedb.ActivateStorageSchemaOptions{})
	require.Error(t, err, "activating stricter r2 must fail while size=8 row exists")

	// Atomic multi-GVK batch: if NodePool fails, a second valid GVK in the same batch must NOT activate.
	otherGVK := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "Placement"}
	otherCRD := strings.ReplaceAll(string(testNodePoolCRDJSON(t, 8)), `"NodePool"`, `"Placement"`)
	otherCRD = strings.ReplaceAll(otherCRD, `"nodepool"`, `"placement"`)
	otherCRD = strings.ReplaceAll(otherCRD, `"nodepools"`, `"placements"`)
	otherCRD = strings.ReplaceAll(otherCRD, `"NodePoolList"`, `"PlacementList"`)
	otherCRD = strings.ReplaceAll(otherCRD, `"nodepools.seaplane.io"`, `"placements.seaplane.io"`)
	otherRev, err := seaplanedb.PublishStorageSchema(ctx, conn, otherGVK, []byte(otherCRD))
	require.NoError(t, err)
	err = seaplanedb.ActivateStorageSchemaBatch(ctx, pool, []seaplanedb.StorageActivationTarget{
		{GVK: otherGVK, TargetRevision: otherRev},
		{GVK: npGVK, TargetRevision: r2Strict},
	})
	require.Error(t, err, "batch activation must fail atomically when any GVK is incompatible")
	_, err = seaplanedb.GetActiveStorageSchema(ctx, conn, otherGVK)
	require.Error(t, err, "Placement must NOT become active when NodePool failed in the same batch")

	active, err := seaplanedb.GetActiveStorageSchema(ctx, conn, npGVK)
	require.NoError(t, err)
	assert.Equal(t, r1, active.Revision, "r1 must remain active after failed activation")

	// RoundTrips check: even when raw stored rows pass, a writer round-trip that emits an invalid value blocks activation.
	r1Copy, err := seaplanedb.PublishStorageSchema(ctx, conn, npGVK, testNodePoolCRDJSON(t, 8))
	require.NoError(t, err)
	err = seaplanedb.ActivateStorageSchema(ctx, pool, npGVK, r1Copy, seaplanedb.ActivateStorageSchemaOptions{
		RoundTrips: []seaplanedb.WriterRoundTrip{
			func(stored []byte) ([]byte, error) {
				return []byte(strings.Replace(string(stored), `"rootVolumeSize":8`, `"rootVolumeSize":7`, 1)), nil
			},
		},
	})
	require.Error(t, err, "failing writer round-trip must block activation")

	// Migrate pool8 to size 16, then activate r2Strict.
	pool8.Spec.RootVolumeSize = 16
	require.NoError(t, apiClient.Update(ctx, pool8))
	require.NoError(t, seaplanedb.ActivateStorageSchema(ctx, pool, npGVK, r2Strict, seaplanedb.ActivateStorageSchemaOptions{}))

	// 9. Stale WatchCached operator caches r1 (min 8), tries to write size 10:
	// pgctl_write rejects stale r1 -> guard reloads r2Strict -> revalidates -> rejects size 10!
	err = opClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.size10",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", RootVolumeSize: 10},
	})
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err), "stale operator must revalidate against r2 and reject size 10, got: %v", err)

	// 10. Relaxation with stale WatchCached operator (missed watch notification):
	// Operator cache holds r2Strict (min 16). Activate r3Relaxed (min 4) without notifying operator.
	r3Relaxed, err := seaplanedb.PublishStorageSchema(ctx, conn, npGVK, testNodePoolCRDJSON(t, 4))
	require.NoError(t, err)
	require.NoError(t, seaplanedb.ActivateStorageSchema(ctx, pool, npGVK, r3Relaxed, seaplanedb.ActivateStorageSchemaOptions{}))

	// Cached r2Strict rejects size 6 -> guard checks active revision -> loads r3Relaxed -> succeeds!
	require.NoError(t, opClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.size6",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{AccountID: "123", RootVolumeSize: 6},
	}))

	// 11. Delete and finalizer cleanup on an invalid legacy row inserted via trusted admin SQL:
	_, err = conn.Exec(ctx, `
		INSERT INTO kubernetes_resources
			(gvk, namespace, name, txid_stamp, object_version, spec, status, metadata)
		VALUES ('seaplane.io/v1alpha1/NodePool', 'account-123', 'demo.legacy', pg_current_xact_id(), 1,
		        '{"accountId":"123","replicas":2,"rootVolumeSize":2}'::jsonb,
		        '{}'::jsonb,
		        '{"finalizers":["seaplane.io/cleanup"],"labels":{"seaplane.io/account-id":"123"}}'::jsonb)`,
	)
	require.NoError(t, err)

	legacy := &storageTestNodePool{}
	require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "demo.legacy"}, legacy))

	// Normal spec edit on invalid legacy row is rejected.
	legacyEdit := legacy.DeepCopyObject().(*storageTestNodePool)
	legacyEdit.Spec.Replicas = 3
	err = apiClient.Update(ctx, legacyEdit)
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err))

	// Mark-only Delete succeeds on invalid legacy row and ignores caller's modified spec.
	require.NoError(t, apiClient.Delete(ctx, legacyEdit))

	require.NoError(t, apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "demo.legacy"}, legacy))
	assert.NotNil(t, legacy.GetDeletionTimestamp())
	assert.Equal(t, int64(2), legacy.Spec.Replicas, "Delete must mark stored row, not caller copy")

	// Removing finalizer AND changing spec at the same time is REJECTED.
	badCleanup := legacy.DeepCopyObject().(*storageTestNodePool)
	badCleanup.Finalizers = nil
	badCleanup.Spec.Replicas = 5
	err = apiClient.Update(ctx, badCleanup)
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err))

	// Finalizer-only removal during deletion SUCCEEDS despite invalid rootVolumeSize=2.
	legacy.Finalizers = nil
	require.NoError(t, apiClient.Update(ctx, legacy))

	err = apiClient.Get(ctx, client.ObjectKey{Namespace: "account-123", Name: "demo.legacy"}, &storageTestNodePool{})
	assert.True(t, apierrors.IsNotFound(err))

	// 12. Oversized object (> 3 MiB) is rejected.
	err = apiClient.Create(ctx, &storageTestNodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-123",
			Name:      "demo.huge",
			Labels:    map[string]string{"seaplane.io/account-id": "123"},
		},
		Spec: storageTestNodePoolSpec{
			AccountID:      "123",
			RootVolumeSize: 8,
			SecretNote:     strings.Repeat("a", 3*1024*1024+100),
		},
	})
	require.Error(t, err)
	assert.True(t, apierrors.IsInvalid(err))
}
