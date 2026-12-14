//go:build integration

package seaplanedb_test

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apiclient "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/test/testinfra"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestStorageValidation_FullPipelineE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("requires postgres")
	}
	if os.Getenv("PGCTL_DSN") == "" {
		if _, err := exec.LookPath("podman"); err != nil {
			t.Skip("requires PGCTL_DSN or podman")
		}
	}

	repoRoot, err := filepath.Abs("../../../..")
	require.NoError(t, err)
	crdDir := filepath.Join(repoRoot, "seaplane-operator", "config", "crd", "bases")
	apiDir := filepath.Join(repoRoot, "seaplane-api")

	// 1. Start live Postgres and run CD step: storage-schema-ctl sync against canonical CRDs.
	db := testinfra.StartPostgres(t)
	syncCmd := exec.Command("go", "run", "./cmd/storage-schema-ctl", "sync", "--dsn", db.ConnStr, "--crd-dir", crdDir)
	syncCmd.Dir = apiDir
	out, err := syncCmd.CombinedOutput()
	require.NoError(t, err, "storage-schema-ctl sync failed: %s", string(out))
	assert.Contains(t, string(out), "Activated seaplane.io/v1alpha1/NodePool")
	assert.Contains(t, string(out), "Activated seaplane.io/v1alpha1/Cluster")

	// 2. Running sync again with identical CRDs skips republishing (idempotent content hash).
	resyncCmd := exec.Command("go", "run", "./cmd/storage-schema-ctl", "sync", "--dsn", db.ConnStr, "--crd-dir", crdDir)
	resyncCmd.Dir = apiDir
	out, err = resyncCmd.CombinedOutput()
	require.NoError(t, err, "idempotent sync failed: %s", string(out))
	assert.Contains(t, string(out), "Unchanged seaplane.io/v1alpha1/NodePool")
	assert.NotContains(t, string(out), "Published ")

	// Verify status subcommand lists all active storage schemas.
	statusCmd := exec.Command("go", "run", "./cmd/storage-schema-ctl", "status", "--dsn", db.ConnStr)
	statusCmd.Dir = apiDir
	out, err = statusCmd.CombinedOutput()
	require.NoError(t, err, "storage-schema-ctl status failed: %s", string(out))
	for _, kind := range []string{"Cluster", "NodePool", "OidcConfig", "DNSReservation", "Placement", "ManagementCluster", "Index", "AccountFeatureGate"} {
		assert.Contains(t, string(out), "seaplane.io/v1alpha1/"+kind)
	}

	// 3. Start real Platform API client (FetchOnWrite) and Operator manager (WatchCached + live LISTEN).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	apiDB, err := apiclient.NewClient(ctx, db.ConnStr, slog.Default())
	require.NoError(t, err)
	defer apiDB.Close()

	scheme := runtime.NewScheme()
	require.NoError(t, seaplanev1alpha1.AddToScheme(scheme))
	require.NoError(t, hypershiftv1beta1.AddToScheme(scheme))

	opMgr, err := seaplanedb.NewManager(seaplanedb.Options{
		Scheme:     scheme,
		DSN:        db.ConnStr,
		Validation: &seaplanedb.ValidationConfig{Mode: seaplanedb.ValidationModeWatchCached},
	})
	require.NoError(t, err)

	mgrDone := make(chan error, 1)
	go func() { mgrDone <- opMgr.Start(ctx) }()
	require.True(t, opMgr.GetCache().WaitForCacheSync(ctx))
	opClient := opMgr.GetClient()

	acctCtx := context.WithValue(ctx, middleware.ContextKeyAccountID, "123456789012")
	ns := apiclient.AccountNamespace("123456789012")

	// 4. Enrolled account ConfigMap shortcut still works alongside fail-closed seaplane types.
	require.NoError(t, apiDB.EnrollAccount(ctx, "123456789012"))

	// 5. Real Cluster create/update through API (empty release image, null services, omitted scaling + scaleDown).
	delay := int32(60)
	cluster := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "demo",
			Labels:    map[string]string{seaplanev1alpha1.AccountIDLabel: "123456789012"},
		},
		Spec: seaplanev1alpha1.ClusterSpec{
			AccountID:         "123456789012",
			HostedClusterName: seaplanev1alpha1.HostedClusterNamePending,
			HostedCluster: seaplanev1alpha1.HostedClusterSpecPassthrough{
				Release: hypershiftv1beta1.Release{Image: ""},
				Autoscaling: hypershiftv1beta1.ClusterAutoscaling{
					ScaleDown: &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay},
				},
			},
		},
	}
	require.NoError(t, apiDB.CreateCluster(acctCtx, cluster))

	// Operator updates Cluster status cleanly.
	cluster.Status.Phase = seaplanev1alpha1.ClusterPhaseProvisioning
	require.NoError(t, opClient.Status().Update(ctx, cluster))

	// Invalid Cluster (ScaleUpOnly + scaleDown) is rejected by canonical CRD.
	badCluster := cluster.DeepCopy()
	badCluster.Spec.HostedCluster.Autoscaling.Scaling = hypershiftv1beta1.ScaleUpOnly
	err = apiDB.UpdateCluster(acctCtx, badCluster)
	require.Error(t, err)
	assert.True(t, apiclient.IsInvalid(err), "expected Invalid, got: %v", err)

	// 6. Real NodePool create (rootVolume.size=0, empty release image, maxSurge="25%") succeeds.
	replicas := int32(2)
	surge := intstr.FromString("25%")
	subnetID := "subnet-123"
	np := &seaplanev1alpha1.NodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "demo.workers",
			Labels: map[string]string{
				seaplanev1alpha1.AccountIDLabel:  "123456789012",
				seaplanev1alpha1.ClusterUIDLabel: string(cluster.UID),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(cluster, seaplanev1alpha1.GroupVersion.WithKind("Cluster")),
			},
		},
		Spec: seaplanev1alpha1.NodePoolSpec{
			AccountID: "123456789012",
			MaxSurge:  &surge,
			NodePool: seaplanev1alpha1.NodePoolSpecPassthrough{
				ClusterName: "demo",
				Replicas:    &replicas,
				Release:     hypershiftv1beta1.Release{Image: ""},
				Platform: hypershiftv1beta1.NodePoolPlatform{
					Type: hypershiftv1beta1.AWSPlatform,
					AWS: &hypershiftv1beta1.AWSNodePoolPlatform{
						InstanceType: "m5.large",
						Subnet:       hypershiftv1beta1.AWSResourceReference{ID: &subnetID},
						RootVolume:   &hypershiftv1beta1.Volume{Size: 0},
					},
				},
			},
		},
	}
	require.NoError(t, apiDB.CreateNodePool(acctCtx, np))

	// Operator writes rendered hypershift.openshift.io/v1beta1 HostedCluster (excluded by design).
	require.NoError(t, opClient.Create(ctx, &hypershiftv1beta1.HostedCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "demo"},
	}))

	// Invalid NodePool rootVolume.size=7 is rejected via canonical CRD.
	badNP := np.DeepCopy()
	badNP.Spec.NodePool.Platform.AWS.RootVolume.Size = 7
	err = apiDB.UpdateNodePool(acctCtx, badNP)
	require.Error(t, err)
	assert.True(t, apiclient.IsInvalid(err), "expected size=7 rejected, got: %v", err)

	// Operator status update succeeds.
	gotNP := &seaplanev1alpha1.NodePool{}
	require.NoError(t, opClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: "demo.workers"}, gotNP))
	gotNP.Status.Phase = seaplanev1alpha1.NodePoolPhaseReady
	require.NoError(t, opClient.Status().Update(ctx, gotNP))

	cancel()
	select {
	case mErr := <-mgrDone:
		require.NoError(t, mErr)
	case <-time.After(5 * time.Second):
		t.Fatal("operator manager did not shut down cleanly")
	}
}
