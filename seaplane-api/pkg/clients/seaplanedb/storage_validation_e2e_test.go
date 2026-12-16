//go:build integration

package seaplanedb_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/openshift-online/rosa-seaplane-api/api/crds"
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

	db := testinfra.StartPostgres(t)
	ctx := context.Background()

	apiDB, err := apiclient.NewClient(ctx, db.ConnStr, slog.Default())
	require.NoError(t, err)
	defer apiDB.Close()

	scheme := runtime.NewScheme()
	require.NoError(t, seaplanev1alpha1.AddToScheme(scheme))

	opMgr, err := seaplanedb.NewManager(seaplanedb.Options{
		Scheme:         scheme,
		DSN:            db.ConnStr,
		ValidationCRDs: crds.FS,
	})
	require.NoError(t, err)
	opClient := opMgr.GetClient()

	accountID := fmt.Sprintf("%012d", time.Now().UnixNano()%1_000_000_000_000)
	acctCtx := context.WithValue(ctx, middleware.ContextKeyAccountID, accountID)
	ns := apiclient.AccountNamespace(accountID)

	// Valid mid-lifecycle Cluster create through API + status update through operator.
	delay := int32(60)
	cluster := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "demo",
			Labels:    map[string]string{seaplanev1alpha1.AccountIDLabel: accountID},
		},
		Spec: seaplanev1alpha1.ClusterSpec{
			AccountID:         accountID,
			HostedClusterName: seaplanev1alpha1.HostedClusterNamePending,
			HostedCluster: seaplanev1alpha1.HostedClusterSpecPassthrough{
				Autoscaling: hypershiftv1beta1.ClusterAutoscaling{
					ScaleDown: &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay},
				},
			},
		},
	}
	require.NoError(t, apiDB.CreateCluster(acctCtx, cluster))
	cluster.Status.Phase = seaplanev1alpha1.ClusterPhaseProvisioning
	require.NoError(t, opClient.Status().Update(ctx, cluster))

	// Invalid Cluster (ScaleUpOnly + scaleDown) rejected by embedded CRD.
	badCluster := cluster.DeepCopy()
	badCluster.Spec.HostedCluster.Autoscaling.Scaling = hypershiftv1beta1.ScaleUpOnly
	err = apiDB.UpdateCluster(acctCtx, badCluster)
	require.Error(t, err)
	assert.True(t, apiclient.IsInvalid(err), "expected Invalid, got: %v", err)

	// Valid NodePool create + invalid rootVolume.size=7 rejection via embedded CRD.
	replicas := int32(2)
	surge := intstr.FromString("25%")
	subnetID := "subnet-123"
	np := &seaplanev1alpha1.NodePool{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      "demo.workers",
			Labels: map[string]string{
				seaplanev1alpha1.AccountIDLabel:  accountID,
				seaplanev1alpha1.ClusterUIDLabel: string(cluster.UID),
			},
			OwnerReferences: []metav1.OwnerReference{
				*metav1.NewControllerRef(cluster, seaplanev1alpha1.GroupVersion.WithKind("Cluster")),
			},
		},
		Spec: seaplanev1alpha1.NodePoolSpec{
			AccountID: accountID,
			MaxSurge:  &surge,
			NodePool: seaplanev1alpha1.NodePoolSpecPassthrough{
				ClusterName: "demo",
				Replicas:    &replicas,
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

	badNP := np.DeepCopy()
	badNP.Spec.NodePool.Platform.AWS.RootVolume.Size = 7
	err = apiDB.UpdateNodePool(acctCtx, badNP)
	require.Error(t, err)
	assert.True(t, apiclient.IsInvalid(err), "expected size=7 rejected, got: %v", err)
}
