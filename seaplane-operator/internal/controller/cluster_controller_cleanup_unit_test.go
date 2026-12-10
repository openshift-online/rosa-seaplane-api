package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestCleanupClaimedDNSReservations(t *testing.T) {
	t.Run("cluster without UID needs no cleanup", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		cluster.UID = ""
		reconciler := newClusterDNSUnitReconciler(t)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (false, nil)", pending, err)
		}
	})

	t.Run("no claimed reservation", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		reconciler := newClusterDNSUnitReconciler(t)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (false, nil)", pending, err)
		}
	})

	t.Run("listing failure is returned", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		reconciler := newClusterDNSUnitReconciler(t)
		wantErr := errors.New("reservation listing unavailable")
		reconciler.Client = &listFailureClient{Client: reconciler.Client, dnsReservationListErr: wantErr}
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if pending || !errors.Is(err, wantErr) {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want wrapped list error", pending, err)
		}
	})

	t.Run("deleting reservation remains pending", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		reservation := newDNSUnitTestReservation(cluster)
		deleting := metav1.NewTime(time.Now())
		reservation.DeletionTimestamp = &deleting
		reservation.Finalizers = []string{"hold-for-test"}
		reconciler := newClusterDNSUnitReconciler(t, reservation)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || !pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (true, nil)", pending, err)
		}
	})

	t.Run("retained reservation releases claim using account label", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		cluster.Spec.AccountID = ""
		reservation := newDNSUnitTestReservation(cluster)
		reservation.Spec.ClusterDeletionPolicy = seaplanev1alpha1.DNSReservationClusterDeletionPolicyRetain
		reconciler := newClusterDNSUnitReconciler(t, reservation)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (false, nil)", pending, err)
		}
		var updated seaplanev1alpha1.DNSReservation
		if err := reconciler.Get(context.Background(), client.ObjectKeyFromObject(reservation), &updated); err != nil {
			t.Fatal(err)
		}
		if updated.Labels[claimedByClusterUIDLabel] != "" {
			t.Fatalf("claim label = %q, want released", updated.Labels[claimedByClusterUIDLabel])
		}
	})

	t.Run("delete policy removes reservation and requeues", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		reservation := newDNSUnitTestReservation(cluster)
		reservation.Spec.ClusterDeletionPolicy = seaplanev1alpha1.DNSReservationClusterDeletionPolicyDelete
		reconciler := newClusterDNSUnitReconciler(t, reservation)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || !pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (true, nil)", pending, err)
		}
		var deleted seaplanev1alpha1.DNSReservation
		if err := reconciler.Get(context.Background(), client.ObjectKeyFromObject(reservation), &deleted); !apierrors.IsNotFound(err) {
			t.Fatalf("deleted reservation Get() error = %v, want NotFound", err)
		}
	})

	t.Run("legacy automatic reservation defaults to delete", func(t *testing.T) {
		cluster := newDNSUnitTestCluster()
		reservation := newDNSUnitTestAutomaticReservation(cluster, dnsUnitTestReservationUID)
		reservation.Name = legacyAutomaticDNSReservationName(cluster.Name, string(cluster.UID))
		reconciler := newClusterDNSUnitReconciler(t, reservation)
		pending, err := reconciler.cleanupClaimedDNSReservations(context.Background(), cluster)
		if err != nil || !pending {
			t.Fatalf("cleanupClaimedDNSReservations() = (%t, %v), want (true, nil)", pending, err)
		}
		var deleted seaplanev1alpha1.DNSReservation
		if err := reconciler.Get(context.Background(), client.ObjectKeyFromObject(reservation), &deleted); !apierrors.IsNotFound(err) {
			t.Fatalf("legacy reservation Get() error = %v, want NotFound", err)
		}
	})
}

func TestCleanupAndRemoveFinalizerWithNoOwnedResources(t *testing.T) {
	cluster := newDNSUnitTestCluster()
	cluster.Finalizers = []string{clusterFinalizer}
	reconciler := newClusterDNSUnitReconciler(t, cluster)

	result, err := reconciler.cleanupAndRemoveFinalizer(context.Background(), cluster)
	if err != nil {
		t.Fatalf("cleanupAndRemoveFinalizer(): %v", err)
	}
	if result != (reconcile.Result{}) {
		t.Fatalf("cleanup result = %+v, want no requeue", result)
	}
	var updated seaplanev1alpha1.Cluster
	if err := reconciler.Get(context.Background(), client.ObjectKeyFromObject(cluster), &updated); err != nil {
		t.Fatal(err)
	}
	for _, finalizer := range updated.Finalizers {
		if finalizer == clusterFinalizer {
			t.Fatal("Cluster finalizer was not removed")
		}
	}
}

func TestCleanupAndRemoveFinalizerWaitsForOwnedResources(t *testing.T) {
	tests := []struct {
		name    string
		objects func(*seaplanev1alpha1.Cluster) []client.Object
		check   func(*testing.T, *ClusterReconciler, *seaplanev1alpha1.Cluster)
	}{
		{
			name: "NodePool",
			objects: func(cluster *seaplanev1alpha1.Cluster) []client.Object {
				return []client.Object{&seaplanev1alpha1.NodePool{
					ObjectMeta: metav1.ObjectMeta{
						Name: "owned-pool", Namespace: cluster.Namespace,
						Labels: map[string]string{clusterUIDLabel: string(cluster.UID)},
					},
				}}
			},
			check: func(t *testing.T, reconciler *ClusterReconciler, cluster *seaplanev1alpha1.Cluster) {
				t.Helper()
				var pool seaplanev1alpha1.NodePool
				if err := reconciler.Get(context.Background(), client.ObjectKey{
					Namespace: cluster.Namespace, Name: "owned-pool",
				}, &pool); !apierrors.IsNotFound(err) {
					t.Fatalf("owned NodePool Get() error = %v, want NotFound", err)
				}
			},
		},
		{
			name: "Placement",
			objects: func(cluster *seaplanev1alpha1.Cluster) []client.Object {
				return []client.Object{&seaplanev1alpha1.Placement{
					ObjectMeta: metav1.ObjectMeta{
						Name: "owned-placement", Namespace: cluster.Namespace,
						Labels: map[string]string{clusterUIDLabel: string(cluster.UID)},
					},
				}}
			},
			check: func(t *testing.T, reconciler *ClusterReconciler, cluster *seaplanev1alpha1.Cluster) {
				t.Helper()
				var placement seaplanev1alpha1.Placement
				if err := reconciler.Get(context.Background(), client.ObjectKey{
					Namespace: cluster.Namespace, Name: "owned-placement",
				}, &placement); !apierrors.IsNotFound(err) {
					t.Fatalf("owned Placement Get() error = %v, want NotFound", err)
				}
			},
		},
		{
			name: "deleting DNSReservation",
			objects: func(cluster *seaplanev1alpha1.Cluster) []client.Object {
				reservation := newDNSUnitTestReservation(cluster)
				reservation.Spec.ClusterDeletionPolicy = seaplanev1alpha1.DNSReservationClusterDeletionPolicyDelete
				return []client.Object{reservation}
			},
			check: func(t *testing.T, _ *ClusterReconciler, _ *seaplanev1alpha1.Cluster) {
				t.Helper()
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cluster := newDNSUnitTestCluster()
			cluster.Finalizers = []string{clusterFinalizer}
			reconciler := newClusterDNSUnitReconciler(t, append([]client.Object{cluster}, tc.objects(cluster)...)...)

			result, err := reconciler.cleanupAndRemoveFinalizer(context.Background(), cluster)
			if err != nil {
				t.Fatalf("cleanupAndRemoveFinalizer(): %v", err)
			}
			if result.RequeueAfter != 5*time.Second {
				t.Fatalf("RequeueAfter = %s, want 5s", result.RequeueAfter)
			}
			tc.check(t, reconciler, cluster)
		})
	}
}

func TestCleanupAndRemoveFinalizerReleasesOIDCClaim(t *testing.T) {
	cluster := newDNSUnitTestCluster()
	cluster.Finalizers = []string{clusterFinalizer}
	cluster.Spec.OidcConfigID = dnsUnitTestOIDCConfigUID
	oidc := newDNSUnitTestOIDCConfig(cluster, string(cluster.UID))
	reconciler := newClusterDNSUnitReconciler(t, cluster, oidc)

	result, err := reconciler.cleanupAndRemoveFinalizer(context.Background(), cluster)
	if err != nil {
		t.Fatalf("cleanupAndRemoveFinalizer(): %v", err)
	}
	if result != (reconcile.Result{}) {
		t.Fatalf("cleanup result = %+v, want no requeue", result)
	}
	var updated seaplanev1alpha1.OidcConfig
	if err := reconciler.Get(context.Background(), client.ObjectKeyFromObject(oidc), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Labels[claimedByClusterUIDLabel] != "" {
		t.Fatalf("OIDC claim = %q, want released", updated.Labels[claimedByClusterUIDLabel])
	}
}
