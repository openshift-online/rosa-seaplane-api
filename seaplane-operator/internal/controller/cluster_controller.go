/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"sync"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/preflight"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/render"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

const (
	clusterFinalizer         = "seaplane.io/cluster"
	statusRefreshDelay       = 5 * time.Minute
	claimConfirmationTimeout = 10 * time.Minute
	taskKey                  = "seaplane-operator"

	// accountIDLabel records the AWS account that owns a resource.
	accountIDLabel = seaplanev1alpha1.AccountIDLabel
	// clusterUIDLabel records the database UID of the owning Cluster.
	clusterUIDLabel = seaplanev1alpha1.ClusterUIDLabel
	// claimedByClusterUIDLabel records the Cluster UID holding a claim.
	claimedByClusterUIDLabel = seaplanev1alpha1.ClaimedByClusterUIDLabel
	// ownerUIDLabel records the UID that owns an internal Index.
	ownerUIDLabel    = seaplanev1alpha1.OwnerUIDLabel
	metadataUIDField = "metadata.uid"
	// accountNSPrefix prefixes the per-account namespace name.
	accountNSPrefix = "account-"
)

// ClusterReconciler reconciles a Cluster object by creating DynamoDB desires
// that kube-applier-aws applies to the management cluster.
type ClusterReconciler struct {
	client.Client
	Scheme                     *runtime.Scheme
	Dynamo                     dynamo.DesireClient
	RegionalConfig             render.RegionalConfig
	StatusEvents               chan event.GenericEvent
	EventRouter                *EventRouter
	PreflightPolicy            preflight.Policy
	PreflightConfigFingerprint string
	PreflightAssociationStore  preflight.AssociationStore
	// DisablePreflight temporarily allows clusters to reconcile without the
	// installer-role configuration mounted in every operator deployment.
	// TODO(ROSAENG-65209): Remove once all deployments provide that config.
	DisablePreflight        bool
	MaxConcurrentReconciles int
}

// oidcSigningKeyExternal reports whether cluster's referenced OidcConfig is unmanaged
func (r *ClusterReconciler) oidcSigningKeyExternal(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (bool, error) {
	if cluster.Spec.OidcConfigID == "" {
		return false, nil
	}
	accountID := cluster.Labels[accountIDLabel]
	if accountID == "" {
		return false, nil
	}
	oc, err := r.getOidcConfigByUID(ctx, accountID, cluster.Spec.OidcConfigID)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("get oidcconfig %s: %w", cluster.Spec.OidcConfigID, err)
	}
	return oc.Spec.Type == seaplanev1alpha1.OidcConfigTypeUnmanaged, nil
}

// listByMetadataUID uses the pgruntime UID field index when available. Some
// Kubernetes-backed clients do not support metadata.uid field selectors, so
// fall back to a namespace list for those clients.
func (r *ClusterReconciler) listByMetadataUID(ctx context.Context, list client.ObjectList, namespace, uid string) error {
	err := r.List(ctx, list,
		client.InNamespace(namespace),
		client.MatchingFields{metadataUIDField: uid},
	)
	if err == nil || !apierrors.IsBadRequest(err) {
		return err
	}
	return r.List(ctx, list, client.InNamespace(namespace))
}

func (r *ClusterReconciler) getOidcConfigByUID(ctx context.Context, accountID, uid string) (*seaplanev1alpha1.OidcConfig, error) {
	var list seaplanev1alpha1.OidcConfigList
	if err := r.listByMetadataUID(ctx, &list, accountNamespace(accountID), uid); err != nil {
		return nil, err
	}
	for i := range list.Items {
		if string(list.Items[i].UID) == uid {
			return &list.Items[i], nil
		}
	}
	return nil, apierrors.NewNotFound(seaplanev1alpha1.GroupVersion.WithResource("oidcconfigs").GroupResource(), uid)
}

func (r *ClusterReconciler) getDNSReservationByUID(ctx context.Context, accountID, uid string) (*seaplanev1alpha1.DNSReservation, error) {
	var list seaplanev1alpha1.DNSReservationList
	if err := r.listByMetadataUID(ctx, &list, accountNamespace(accountID), uid); err != nil {
		return nil, err
	}
	for i := range list.Items {
		if string(list.Items[i].UID) == uid {
			return &list.Items[i], nil
		}
	}
	return nil, apierrors.NewNotFound(seaplanev1alpha1.GroupVersion.WithResource("dnsreservations").GroupResource(), uid)
}

// releaseOidcConfigClaim releases only a claim still held by this Cluster UID.
func (r *ClusterReconciler) releaseOidcConfigClaim(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	accountID := cluster.Labels[accountIDLabel]
	if accountID == "" {
		return nil
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		oc, err := r.getOidcConfigByUID(ctx, accountID, cluster.Spec.OidcConfigID)
		if err != nil {
			return client.IgnoreNotFound(err)
		}
		if oc.Labels[claimedByClusterUIDLabel] != string(cluster.UID) {
			return nil
		}
		delete(oc.Labels, claimedByClusterUIDLabel)
		return r.Update(ctx, oc)
	})
}

// confirmedDNSReservation returns the assigned domain only after every required
// claim is bound to this database-minted Cluster UID.
func (r *ClusterReconciler) confirmedDNSReservation(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (string, bool, error) {
	accountID := cluster.Spec.AccountID
	if accountID == "" {
		accountID = cluster.Labels[accountIDLabel]
	}
	if accountID == "" || cluster.Spec.DNSReservationID == "" || cluster.UID == "" {
		return "", false, nil
	}

	reservation, err := r.getDNSReservationByUID(ctx, accountID, cluster.Spec.DNSReservationID)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get DNSReservation by UID: %w", err)
	}
	if reservation == nil {
		return "", false, nil
	}
	if !reservation.DeletionTimestamp.IsZero() ||
		reservation.Labels[claimedByClusterUIDLabel] != string(cluster.UID) ||
		reservation.Status.Phase != seaplanev1alpha1.DNSReservationPhaseReady ||
		reservation.Status.BaseDomain == "" ||
		reservation.Status.InternalHostedClusterName == "" {
		return "", false, nil
	}

	if cluster.Spec.OidcConfigID != "" {
		oidcConfig, err := r.getOidcConfigByUID(ctx, accountID, cluster.Spec.OidcConfigID)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("get referenced OidcConfig: %w", err)
		}
		if oidcConfig.Labels[claimedByClusterUIDLabel] != string(cluster.UID) {
			return "", false, nil
		}
	}

	return reservation.Status.BaseDomain, true, nil
}

// ensureAutomaticDNSReservation preserves the legacy Cluster-create flow when a
// client does not supply a pre-created DNSReservation. The UID-based name and
// Cluster UID claim make retries recover the same reservation.
func (r *ClusterReconciler) ensureAutomaticDNSReservation(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	accountID := cluster.Spec.AccountID
	if accountID == "" {
		accountID = cluster.Labels[accountIDLabel]
	}
	clusterUID := string(cluster.UID)
	if accountID == "" || clusterUID == "" {
		return fmt.Errorf("cluster %s/%s needs account ID and database UID for automatic DNS reservation", cluster.Namespace, cluster.Name)
	}

	key := types.NamespacedName{
		Namespace: accountNamespace(accountID),
		Name:      automaticDNSReservationName(clusterUID),
	}
	var reservation seaplanev1alpha1.DNSReservation
	if err := r.Get(ctx, key, &reservation); err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get automatic DNSReservation %s/%s: %w", key.Namespace, key.Name, err)
		}
		legacyKey := types.NamespacedName{
			Namespace: key.Namespace,
			Name:      legacyAutomaticDNSReservationName(cluster.Name, clusterUID),
		}
		if err := r.Get(ctx, legacyKey, &reservation); err == nil {
			key = legacyKey
		} else if !apierrors.IsNotFound(err) {
			return fmt.Errorf("get legacy automatic DNSReservation %s/%s: %w", legacyKey.Namespace, legacyKey.Name, err)
		} else {

			reservation = seaplanev1alpha1.DNSReservation{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: key.Namespace,
					Name:      key.Name,
					Labels: map[string]string{
						accountIDLabel:           accountID,
						claimedByClusterUIDLabel: clusterUID,
					},
				},
				Spec: seaplanev1alpha1.DNSReservationSpec{
					ClusterDeletionPolicy: seaplanev1alpha1.DNSReservationClusterDeletionPolicyDelete,
				},
			}
			if err := r.Create(ctx, &reservation); err != nil {
				if !apierrors.IsAlreadyExists(err) {
					return fmt.Errorf("create automatic DNSReservation %s/%s: %w", key.Namespace, key.Name, err)
				}
				if err := r.Get(ctx, key, &reservation); err != nil {
					return fmt.Errorf("recover automatic DNSReservation %s/%s after create collision: %w", key.Namespace, key.Name, err)
				}
			}
		}
	}
	if reservation.Labels[accountIDLabel] != accountID || reservation.Labels[claimedByClusterUIDLabel] != clusterUID {
		return fmt.Errorf("automatic DNSReservation %s/%s is not claimed by Cluster UID %s", key.Namespace, key.Name, clusterUID)
	}
	if reservation.UID == "" {
		return fmt.Errorf("automatic DNSReservation %s/%s has no database UID", key.Namespace, key.Name)
	}

	cluster.Spec.DNSReservationID = string(reservation.UID)
	if err := r.Update(ctx, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("set automatic DNSReservation UID on Cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return nil
}

func automaticDNSReservationName(clusterUID string) string {
	return fmt.Sprintf("auto-dns-%s", clusterUID)
}

func legacyAutomaticDNSReservationName(clusterName, clusterUID string) string {
	return fmt.Sprintf("%s-auto-dns-%s", clusterName, clusterUID)
}

func (r *ClusterReconciler) reconcileDNSReservation(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (string, bool, ctrl.Result, error) {
	if cluster.Spec.DNSReservationID == "" {
		if err := r.ensureAutomaticDNSReservation(ctx, cluster); err != nil {
			return "", false, ctrl.Result{}, fmt.Errorf("ensure automatic DNS reservation: %w", err)
		}
		return "", false, ctrl.Result{}, nil
	}

	baseDomain, claimsConfirmed, err := r.confirmedDNSReservation(ctx, cluster)
	if err != nil {
		return "", false, ctrl.Result{}, fmt.Errorf("verify Cluster claims: %w", err)
	}
	if !claimsConfirmed {
		if cluster.Status.Phase == "" && !cluster.CreationTimestamp.IsZero() &&
			time.Since(cluster.CreationTimestamp.Time) >= claimConfirmationTimeout {
			if err := r.deleteClusterWithUnconfirmedClaims(ctx, cluster); err != nil {
				return "", false, ctrl.Result{}, fmt.Errorf("delete Cluster with unconfirmed claims: %w", err)
			}
			return "", false, ctrl.Result{}, nil
		}
		logf.FromContext(ctx).Info("Waiting for DNS and OIDC claims to be confirmed", "cluster", cluster.Name)
		return "", false, ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	if cluster.Status.BaseDomain != baseDomain {
		if err := r.persistBaseDomain(ctx, cluster, baseDomain); err != nil {
			return "", false, ctrl.Result{}, fmt.Errorf("persist reservation base domain: %w", err)
		}
		return "", false, ctrl.Result{}, nil
	}
	return baseDomain, true, ctrl.Result{}, nil
}

func (r *ClusterReconciler) deleteClusterWithUnconfirmedClaims(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	key := client.ObjectKeyFromObject(cluster)
	var latest seaplanev1alpha1.Cluster
	found := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest = seaplanev1alpha1.Cluster{}
		if err := r.Get(ctx, key, &latest); err != nil {
			return err
		}
		found = true
		if !latest.DeletionTimestamp.IsZero() {
			return nil
		}

		latest.Status.ObservedGeneration = latest.Generation
		meta.SetStatusCondition(&latest.Status.Conditions, metav1.Condition{
			Type:               "Degraded",
			Status:             metav1.ConditionTrue,
			Reason:             "ClaimConfirmationTimedOut",
			Message:            fmt.Sprintf("DNS and OIDC claims were not confirmed within %s; deleting the Cluster", claimConfirmationTimeout),
			ObservedGeneration: latest.Generation,
			LastTransitionTime: metav1.Now(),
		})
		return r.Status().Update(ctx, &latest)
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record claim confirmation timeout: %w", err)
	}
	if !found || !latest.DeletionTimestamp.IsZero() {
		return nil
	}
	if err := r.Delete(ctx, &latest); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete Cluster after claim confirmation timeout: %w", err)
	}
	return nil
}

func (r *ClusterReconciler) ensureHostedClusterName(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (bool, error) {
	if cluster.Spec.HostedClusterName != "" && cluster.Spec.HostedClusterName != seaplanev1alpha1.HostedClusterNamePending {
		return false, nil
	}
	hostedClusterName := cluster.Name
	if cluster.Spec.DNSReservationID != "" {
		accountID := cluster.Spec.AccountID
		if accountID == "" {
			accountID = cluster.Labels[accountIDLabel]
		}
		if accountID == "" {
			return false, fmt.Errorf("resolve DNSReservation for Cluster %s/%s without an account ID", cluster.Namespace, cluster.Name)
		}
		reservation, err := r.getDNSReservationByUID(ctx, accountID, cluster.Spec.DNSReservationID)
		if err != nil {
			return false, fmt.Errorf("get DNSReservation %s for Cluster %s/%s: %w", cluster.Spec.DNSReservationID, cluster.Namespace, cluster.Name, err)
		}
		hostedClusterName = reservation.Status.InternalHostedClusterName
	}
	if hostedClusterName == "" {
		return false, fmt.Errorf("resolve HostedCluster name for Cluster %s/%s", cluster.Namespace, cluster.Name)
	}
	cluster.Spec.HostedClusterName = hostedClusterName
	if err := r.Update(ctx, cluster); err != nil {
		return false, fmt.Errorf("persist HostedCluster name for Cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return true, nil
}

func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var cluster seaplanev1alpha1.Cluster
	if err := r.Get(ctx, req.NamespacedName, &cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Handle deletion via standard Kubernetes DeletionTimestamp.
	if !cluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &cluster)
	}

	// Ensure finalizer.
	if !controllerutil.ContainsFinalizer(&cluster, clusterFinalizer) {
		controllerutil.AddFinalizer(&cluster, clusterFinalizer)
		if err := r.Update(ctx, &cluster); err != nil {
			if apierrors.IsNotFound(err) {
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
		// The finalizer update emits a watch event that re-enqueues this object.
		return ctrl.Result{}, nil
	}
	hostedClusterNameUpdated, err := r.ensureHostedClusterName(ctx, &cluster)
	if hostedClusterNameUpdated || err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcilePreflight(ctx, &cluster); err != nil {
		return ctrl.Result{}, err
	}

	baseDomain, dnsReady, dnsResult, err := r.reconcileDNSReservation(ctx, &cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !dnsReady {
		return dnsResult, nil
	}

	if expired, err := r.deleteIfExpired(ctx, &cluster); expired {
		return ctrl.Result{}, err
	}

	// Look up Placement — if none or not Bound, wait.
	placementName := fmt.Sprintf("%s.placement", cluster.Name)
	var placement seaplanev1alpha1.Placement
	if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: placementName}, &placement); err != nil {
		if apierrors.IsNotFound(err) {
			log.Info("Waiting for Placement", "cluster", cluster.Name)
			r.setPhase(ctx, &cluster, seaplanev1alpha1.ClusterPhaseWaitingForPlacement)
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get placement: %w", err)
	}
	if placement.Status.Phase != seaplanev1alpha1.PlacementPhaseBound {
		log.Info("Placement not yet Bound", "placement", placementName)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	admitted, err := r.admitInitialPreflight(ctx, &cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !admitted {
		return ctrl.Result{RequeueAfter: statusRefreshDelay}, nil
	}

	return r.reconcilePlacedCluster(ctx, req, &cluster, &placement, baseDomain)
}

func (r *ClusterReconciler) reconcilePreflight(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	if r.DisablePreflight {
		return nil
	}
	if err := r.ensurePreflightResource(ctx, cluster); err != nil {
		return fmt.Errorf("ensure preflight resource: %w", err)
	}
	if err := r.syncPreflightStatus(ctx, cluster); err != nil {
		return fmt.Errorf("sync preflight status: %w", err)
	}
	return nil
}

func (r *ClusterReconciler) admitInitialPreflight(
	ctx context.Context,
	cluster *seaplanev1alpha1.Cluster,
) (bool, error) {
	if r.DisablePreflight {
		return true, nil
	}
	if requiresInitialPreflightGate(cluster) {
		preflightPassed, err := r.blockingPreflightChecksPassed(ctx, cluster)
		if err != nil {
			return false, fmt.Errorf("check blocking preflight results: %w", err)
		}
		if !preflightPassed {
			logf.FromContext(ctx).Info("Waiting for blocking preflight checks", "cluster", cluster.Name)
			return false, nil
		}
	}
	if cluster.Status.Preflight == nil || !cluster.Status.Preflight.InitialAdmissionGranted {
		if err := r.markInitialPreflightAdmissionGranted(ctx, cluster); err != nil {
			return false, fmt.Errorf("record initial preflight admission: %w", err)
		}
	}
	return true, nil
}

func (r *ClusterReconciler) reconcilePlacedCluster(ctx context.Context, req ctrl.Request, cluster *seaplanev1alpha1.Cluster, placement *seaplanev1alpha1.Placement, baseDomain string) (ctrl.Result, error) {
	mc := placement.Spec.ManagementCluster
	specsPrefix := dynamo.SpecsPrefix(mc)
	statusPrefix := dynamo.StatusPrefix(mc)

	// Render resources and build common structures used by both paths.
	oidcSigningKeyExternal, err := r.oidcSigningKeyExternal(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("resolve oidc signing key mode: %w", err)
	}
	resources, err := render.ClusterResources(cluster, oidcSigningKeyExternal, baseDomain, r.RegionalConfig.ControlPlaneOperatorImage, r.RegionalConfig.ECRMirror, placement.Spec.HCPSlot, r.RegionalConfig.ServiceImageContentSources, r.RegionalConfig.ProtectedRepositoryPrefixes)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("render cluster resources: %w", err)
	}
	if err := render.ApplyAWSIAMLogin(resources, cluster, r.RegionalConfig.AWSIAMLoginIssuerURL); err != nil {
		return ctrl.Result{}, fmt.Errorf("render AWS IAM login: %w", err)
	}
	for _, resource := range resources {
		if resource.Resource == "hostedclusters" {
			hostedCluster, ok := resource.Object.(*hypershiftv1beta1.HostedCluster)
			if !ok {
				return ctrl.Result{}, fmt.Errorf("rendered HostedCluster has unexpected type %T", resource.Object)
			}
			if err := r.upsertRenderedHostedCluster(ctx, cluster, hostedCluster); err != nil {
				return ctrl.Result{}, err
			}
			break
		}
	}

	clusterID := string(cluster.UID)
	hcName := render.HostedClusterName(cluster)
	hcNs := render.ManagementNamespace(clusterID)
	readDocID := dynamo.NewDocumentID(taskKey+"-read", "hypershift.openshift.io", "v1beta1", "hostedclusters", hcNs, hcName)

	// Upsert ApplyDesires in parallel — no-op when content matches.
	type upsertResult struct {
		entry DesireStatusEntry
		err   error
	}
	upsertResults := make([]upsertResult, len(resources))
	var upsertWg sync.WaitGroup
	for i, m := range resources {
		upsertWg.Add(1)
		go func(idx int, m render.Resource) {
			defer upsertWg.Done()
			docID := dynamo.NewDocumentID(taskKey, m.Group, m.Version, m.Resource, m.Namespace, m.Name)
			content, marshalErr := json.Marshal(m.Object)
			if marshalErr != nil {
				upsertResults[idx] = upsertResult{err: fmt.Errorf("marshal resource %s: %w", m.Name, marshalErr)}
				return
			}
			desire := &dynamo.ApplyDesire{
				DynamoDBMetadata: dynamo.DynamoDBMetadata{DocumentID: docID},
				Spec: dynamo.ApplyDesireSpec{
					Type:              dynamo.ApplyDesireTypeServerSideApply,
					ManagementCluster: mc,
					ClusterID:         clusterID,
					TargetItem: dynamo.ResourceReference{
						Group:     m.Group,
						Version:   m.Version,
						Resource:  m.Resource,
						Namespace: m.Namespace,
						Name:      m.Name,
					},
					ServerSideApply: &dynamo.ServerSideApplyConfig{
						KubeContent: &runtime.RawExtension{Raw: content},
					},
				},
			}
			res, upsertErr := r.Dynamo.UpsertApplyDesire(ctx, specsPrefix, desire)
			if upsertErr != nil {
				upsertResults[idx] = upsertResult{err: fmt.Errorf("upsert apply desire %s: %w", m.Name, upsertErr)}
				return
			}
			upsertResults[idx] = upsertResult{entry: DesireStatusEntry{DocID: docID, Resource: m.Resource, Name: m.Name, DesireUpdateTime: res.UpdateTime}}
			if r.EventRouter != nil {
				r.EventRouter.Register(docID, EventTarget{Channel: r.StatusEvents, Key: req.NamespacedName})
			}
		}(i, m)
	}

	// Upsert ReadDesire concurrently with ApplyDesires.
	var readErr error
	upsertWg.Go(func() {
		readDesire := &dynamo.ReadDesire{
			DynamoDBMetadata: dynamo.DynamoDBMetadata{DocumentID: readDocID},
			Spec: dynamo.ReadDesireSpec{
				ManagementCluster: mc,
				ClusterID:         clusterID,
				TargetItem: dynamo.ResourceReference{
					Group:     "hypershift.openshift.io",
					Version:   "v1beta1",
					Resource:  "hostedclusters",
					Namespace: hcNs,
					Name:      hcName,
				},
			},
		}
		if _, err := r.Dynamo.UpsertReadDesire(ctx, specsPrefix, readDesire); err != nil {
			readErr = fmt.Errorf("upsert read desire: %w", err)
			return
		}
		if r.EventRouter != nil {
			r.EventRouter.Register(readDocID, EventTarget{Channel: r.StatusEvents, Key: req.NamespacedName})
		}
	})
	upsertWg.Wait()

	if readErr != nil {
		return ctrl.Result{}, readErr
	}
	var applyEntries []DesireStatusEntry
	for _, ur := range upsertResults {
		if ur.err != nil {
			return ctrl.Result{}, ur.err
		}
		applyEntries = append(applyEntries, ur.entry)
	}

	// Read status feedback from DynamoDB and update Cluster status.
	// Phase transitions (Provisioning, Ready) are handled inside updateStatusFromDynamo
	// to avoid clobbering Ready with a stale in-memory phase check.
	r.updateStatusFromDynamo(ctx, cluster, statusPrefix, readDocID, applyEntries)

	requeueAfter := statusRefreshDelay
	if cluster.Spec.ExpirationTimestamp != nil && !cluster.Spec.ExpirationTimestamp.IsZero() {
		if remaining := time.Until(cluster.Spec.ExpirationTimestamp.Time); remaining > 0 && remaining < requeueAfter {
			requeueAfter = remaining
		}
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *ClusterReconciler) reconcileDelete(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	if !controllerutil.ContainsFinalizer(cluster, clusterFinalizer) {
		return ctrl.Result{}, nil
	}
	preflightPending, err := r.deletePreflightResourcesByClusterUID(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("delete Cluster PreflightResources: %w", err)
	}
	if preflightPending {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	log.Info("Cluster deleting", "cluster", cluster.Name)
	r.setPhase(ctx, cluster, seaplanev1alpha1.ClusterPhaseDeleting)

	// Resolve the management cluster. If none is set, no resources were ever
	// placed, so skip straight to Placement/finalizer cleanup.
	mc := ""
	if cluster.Status.PlacementRef != nil {
		mc = cluster.Status.PlacementRef.ManagementCluster
	} else {
		placementName := fmt.Sprintf("%s.placement", cluster.Name)
		var placement seaplanev1alpha1.Placement
		if err := r.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: placementName}, &placement); err == nil {
			mc = placement.Spec.ManagementCluster
		}
	}
	if mc == "" {
		if err := r.deleteRenderedHostedCluster(ctx, cluster.Namespace, cluster.Name); err != nil {
			return ctrl.Result{}, err
		}
		return r.cleanupAndRemoveFinalizer(ctx, cluster)
	}

	// Delete NodePool CRs so HyperShift tears down worker nodes.
	var nodePools seaplanev1alpha1.NodePoolList
	if err := r.List(ctx, &nodePools,
		client.MatchingLabels{clusterUIDLabel: string(cluster.UID)},
	); err != nil {
		return ctrl.Result{}, fmt.Errorf("list nodepools: %w", err)
	}
	pendingNodePools := 0
	for i := range nodePools.Items {
		np := &nodePools.Items[i]
		if np.DeletionTimestamp.IsZero() {
			log.Info("Deleting NodePool", "nodePool", np.Name)
			if err := r.Delete(ctx, np); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("delete nodepool %s: %w", np.Name, err)
			}
		}
		pendingNodePools++
	}

	specsPrefix := dynamo.SpecsPrefix(mc)
	statusPrefix := dynamo.StatusPrefix(mc)
	clusterID := string(cluster.UID)
	ns := render.ManagementNamespace(clusterID)
	hcName := render.HostedClusterName(cluster)

	baseDomain := cluster.Status.BaseDomain

	// Render the cluster resources — must match the original resource set so
	// every ApplyDesire (including the OIDC signing key ExternalSecret, if
	// any) gets flipped to Delete below instead of left dangling.
	oidcSigningKeyExternal, err := r.oidcSigningKeyExternal(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("resolve oidc signing key mode: %w", err)
	}
	// Delete desires carry only each resource's identity, so the HCP slot doesn't matter.
	// Image content sources and platform mirror configuration are ignored so a customer
	// mirror that now collides with regional configuration cannot block HostedCluster cleanup.
	deleteCluster := cluster.DeepCopy()
	deleteCluster.Spec.ImageMirrors = nil
	deleteCluster.Spec.HostedCluster.ImageContentSources = nil
	// A zero-egress marker must not block cleanup when platform mirrors are
	// not (or no longer) configured.
	if properties := deleteCluster.Spec.Properties; properties != nil {
		properties = maps.Clone(properties)
		delete(properties, "zero_egress")
		deleteCluster.Spec.Properties = properties
	}
	resources, err := render.ClusterResources(deleteCluster, oidcSigningKeyExternal, baseDomain, r.RegionalConfig.ControlPlaneOperatorImage, render.ECRMirrorConfig{}, 0, nil)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("render cluster resources: %w", err)
	}

	// Switch all 7 ApplyDesires to Type=Delete in-place, using the same
	// taskKey and documentID as the original SSA desires. kube-applier
	// sees a MODIFY stream event per resource and deletes each one from
	// the MC instead of re-applying it.
	type upsertResult struct {
		entry DesireStatusEntry
		err   error
	}
	upsertResults := make([]upsertResult, len(resources))
	var wg sync.WaitGroup
	for i, m := range resources {
		wg.Add(1)
		go func(idx int, m render.Resource) {
			defer wg.Done()
			docID := dynamo.NewDocumentID(taskKey, m.Group, m.Version, m.Resource, m.Namespace, m.Name)
			desire := &dynamo.ApplyDesire{
				DynamoDBMetadata: dynamo.DynamoDBMetadata{DocumentID: docID},
				Spec: dynamo.ApplyDesireSpec{
					Type:              dynamo.ApplyDesireTypeDelete,
					ManagementCluster: mc,
					ClusterID:         clusterID,
					TargetItem: dynamo.ResourceReference{
						Group:     m.Group,
						Version:   m.Version,
						Resource:  m.Resource,
						Namespace: m.Namespace,
						Name:      m.Name,
					},
				},
			}
			res, upsertErr := r.Dynamo.UpsertApplyDesire(ctx, specsPrefix, desire)
			upsertResults[idx] = upsertResult{
				entry: DesireStatusEntry{
					DocID:            docID,
					Resource:         m.Resource,
					Name:             m.Name,
					DesireUpdateTime: res.UpdateTime,
				},
				err: upsertErr,
			}
		}(i, m)
	}
	wg.Wait()

	var deleteEntries []DesireStatusEntry
	for _, ur := range upsertResults {
		if ur.err != nil {
			return ctrl.Result{}, fmt.Errorf("upsert delete desire for %s: %w", ur.entry.Name, ur.err)
		}
		deleteEntries = append(deleteEntries, ur.entry)
	}

	// Wait for all 7 resources to be confirmed deleted by kube-applier.
	syncedCond := CheckApplyDesireStatuses(ctx, r.Dynamo, statusPrefix, deleteEntries, cluster.Generation)
	r.setSyncedCondition(ctx, cluster, syncedCond)
	if syncedCond.Status != metav1.ConditionTrue {
		log.Info("Waiting for cluster resources to be deleted on management cluster")
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// Wait for NodePool CRs to be fully removed.
	if pendingNodePools > 0 {
		log.Info("Waiting for NodePools to be deleted", "count", pendingNodePools)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// All MC resources deleted — clean up desire specs from DynamoDB.
	var desireCleanupErr error
	readDocID := dynamo.NewDocumentID(taskKey+"-read", "hypershift.openshift.io", "v1beta1", "hostedclusters", ns, hcName)
	if err := r.Dynamo.DeleteDesireSpec(ctx, specsPrefix, "-readdesires", readDocID); err != nil {
		log.Error(err, "failed to clean up ReadDesire spec", "hostedcluster", hcName)
		desireCleanupErr = fmt.Errorf("delete ReadDesire spec for HostedCluster %s: %w", hcName, err)
	}
	for _, m := range resources {
		docID := dynamo.NewDocumentID(taskKey, m.Group, m.Version, m.Resource, m.Namespace, m.Name)
		if err := r.Dynamo.DeleteDesireSpec(ctx, specsPrefix, "-applydesires", docID); err != nil {
			log.Error(err, "failed to clean up ApplyDesire spec", "resource", m.Name)
			if desireCleanupErr == nil {
				desireCleanupErr = fmt.Errorf("delete ApplyDesire spec for %s: %w", m.Name, err)
			}
		}
	}
	if desireCleanupErr != nil {
		return ctrl.Result{}, desireCleanupErr
	}

	if err := r.deleteRenderedHostedCluster(ctx, cluster.Namespace, cluster.Name); err != nil {
		return ctrl.Result{}, err
	}

	return r.cleanupAndRemoveFinalizer(ctx, cluster)
}

func (r *ClusterReconciler) ensurePreflightResource(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	accountID, err := clusterAccountID(cluster)
	if err != nil {
		return err
	}
	if cluster.UID == "" {
		return fmt.Errorf("cluster UID is required before creating its preflight resource")
	}
	scheme := r.Scheme
	if scheme == nil {
		scheme = r.Client.Scheme()
	}
	if scheme == nil {
		return fmt.Errorf("scheme is required to set the preflight owner reference")
	}
	policy := r.PreflightPolicy
	if len(policy.Checks) == 0 {
		policy = preflight.DefaultPolicy()
	}
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("validate preflight policy: %w", err)
	}
	associationSnapshot := preflight.ResolveAssociationSnapshot(ctx, r.PreflightAssociationStore, accountID)
	resource := &preflight.PreflightResource{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cluster.Namespace,
			Name:      cluster.Name,
			Labels:    map[string]string{clusterUIDLabel: string(cluster.UID)},
		},
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, resource, func() error {
		resource.Spec = preflight.PreflightResourceSpec{
			Target: preflight.TargetReference{
				APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(),
				Kind:       "Cluster",
				Namespace:  cluster.Namespace,
				Name:       cluster.Name,
				UID:        cluster.UID,
			},
			TargetGeneration:         cluster.Generation,
			AccountID:                accountID,
			Association:              associationSnapshot,
			ConfigurationFingerprint: r.PreflightConfigFingerprint,
			Policy:                   policy,
		}
		if resource.Labels == nil {
			resource.Labels = map[string]string{}
		}
		resource.Labels[clusterUIDLabel] = string(cluster.UID)
		return controllerutil.SetControllerReference(cluster, resource, scheme)
	})
	return err
}

func (r *ClusterReconciler) blockingPreflightChecksPassed(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (bool, error) {
	key := types.NamespacedName{
		Namespace: cluster.Namespace,
		Name:      cluster.Name,
	}
	var resource preflight.PreflightResource
	if err := r.Get(ctx, key, &resource); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}

	target := preflight.TargetReference{
		APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(),
		Kind:       "Cluster",
		Namespace:  cluster.Namespace,
		Name:       cluster.Name,
		UID:        cluster.UID,
	}
	if resource.Spec.Target != target || resource.Spec.TargetGeneration != cluster.Generation {
		return false, nil
	}

	policy := resource.Spec.Policy
	if len(policy.Checks) == 0 {
		policy = preflight.DefaultPolicy()
	}
	if err := policy.Validate(); err != nil {
		return false, fmt.Errorf("validate preflight policy: %w", err)
	}
	if policy.HasBlockingChecks() &&
		!preflightStatusIsCurrent(&resource, cluster.Generation) {
		return false, nil
	}
	return policy.BlockingChecksPassed(resource.Status.Checks), nil
}

func clusterHasSubmittedApplyDesires(cluster *seaplanev1alpha1.Cluster) bool {
	switch cluster.Status.Phase {
	case seaplanev1alpha1.ClusterPhaseProvisioning, seaplanev1alpha1.ClusterPhaseReady:
		return true
	default:
		return meta.FindStatusCondition(cluster.Status.Conditions, "Synced") != nil
	}
}

func requiresInitialPreflightGate(cluster *seaplanev1alpha1.Cluster) bool {
	if cluster.Status.Preflight != nil && cluster.Status.Preflight.InitialAdmissionGranted {
		return false
	}
	return !clusterHasSubmittedApplyDesires(cluster)
}

func (r *ClusterReconciler) markInitialPreflightAdmissionGranted(
	ctx context.Context,
	cluster *seaplanev1alpha1.Cluster,
) error {
	if cluster.Status.Preflight == nil {
		return fmt.Errorf("cluster preflight status is required before recording admission")
	}
	if cluster.Status.Preflight.InitialAdmissionGranted {
		return nil
	}
	cluster.Status.Preflight.InitialAdmissionGranted = true
	// Do not retry this status write from a fresh read: a conflict means the
	// snapshot used for the gate may be stale, so the whole reconcile must retry.
	return r.Status().Update(ctx, cluster)
}

// syncPreflightStatus projects the operator-owned preflight result into the
// customer-visible Cluster status. The internal PreflightResource remains the
// source of truth for admission; stale results are represented as Pending.
func (r *ClusterReconciler) syncPreflightStatus(ctx context.Context, cluster *seaplanev1alpha1.Cluster) error {
	key := types.NamespacedName{
		Namespace: cluster.Namespace,
		Name:      cluster.Name,
	}
	var resource preflight.PreflightResource
	err := r.Get(ctx, key, &resource)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	var current *preflight.PreflightResource
	if err == nil {
		current = &resource
	}

	desired := clusterPreflightStatus(current, cluster)
	if reflect.DeepEqual(cluster.Status.Preflight, desired) {
		return nil
	}
	cluster.Status.Preflight = desired
	// Update the reconcile snapshot so subsequent writes use the version returned
	// by the status update. On conflict, retry the whole reconcile with fresh inputs.
	return r.Status().Update(ctx, cluster)
}

func clusterPreflightStatus(
	resource *preflight.PreflightResource,
	cluster *seaplanev1alpha1.Cluster,
) *seaplanev1alpha1.PreflightStatus {
	result := &seaplanev1alpha1.PreflightStatus{}
	var previousCondition *metav1.Condition
	if cluster.Status.Preflight != nil {
		previousCondition = &cluster.Status.Preflight.Condition
		result.InitialAdmissionGranted = cluster.Status.Preflight.InitialAdmissionGranted
	}
	if resource == nil {
		result.Condition = aggregatePreflightCondition(nil, cluster.Generation, previousCondition)
		return result
	}
	target := preflight.TargetReference{
		APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(),
		Kind:       "Cluster",
		Namespace:  cluster.Namespace,
		Name:       cluster.Name,
		UID:        cluster.UID,
	}
	if resource.Spec.Target != target ||
		resource.Spec.TargetGeneration != cluster.Generation ||
		!preflightStatusIsCurrent(resource, cluster.Generation) {
		result.Checks = pendingPublicPreflightChecks(resource.Spec.Policy)
		result.Condition = aggregatePreflightCondition(result.Checks, cluster.Generation, previousCondition)
		return result
	}

	result.Checks = make([]seaplanev1alpha1.PreflightCheckStatus, 0, len(resource.Status.Checks))
	for _, check := range resource.Status.Checks {
		result.Checks = append(result.Checks, seaplanev1alpha1.PreflightCheckStatus{
			Name:    check.Name,
			Result:  check.Status,
			Reason:  check.Reason,
			Message: check.Message,
		})
	}
	result.Condition = aggregatePreflightCondition(result.Checks, cluster.Generation, previousCondition)
	return result
}

func pendingPublicPreflightChecks(policy preflight.Policy) []seaplanev1alpha1.PreflightCheckStatus {
	if len(policy.Checks) == 0 {
		policy = preflight.DefaultPolicy()
	}
	checks := make([]seaplanev1alpha1.PreflightCheckStatus, 0, len(policy.Checks))
	for _, configured := range policy.Checks {
		checks = append(checks, seaplanev1alpha1.PreflightCheckStatus{
			Name:    configured.Name,
			Result:  metav1.ConditionUnknown,
			Reason:  "PreflightPending",
			Message: "The check has not completed for the current inputs",
		})
	}
	return checks
}

func aggregatePreflightCondition(
	checks []seaplanev1alpha1.PreflightCheckStatus,
	generation int64,
	previous *metav1.Condition,
) metav1.Condition {
	status := metav1.ConditionUnknown
	reason := "ChecksPending"
	message := "One or more preflight checks are pending, running, or retrying"
	allPassed := len(checks) > 0
	for _, check := range checks {
		switch check.Result {
		case metav1.ConditionFalse:
			status = metav1.ConditionFalse
			reason = "ChecksFailed"
			message = "One or more preflight checks failed"
			allPassed = false
		case metav1.ConditionTrue:
		default:
			allPassed = false
		}
		if status == metav1.ConditionFalse {
			break
		}
	}
	if status != metav1.ConditionFalse && allPassed {
		status = metav1.ConditionTrue
		reason = "ChecksPassed"
		message = "All applicable preflight checks passed"
	}

	transitionTime := metav1.Now()
	if previous != nil && previous.Status == status && !previous.LastTransitionTime.IsZero() {
		transitionTime = previous.LastTransitionTime
	}
	return metav1.Condition{
		Type:               "Preflight",
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
		LastTransitionTime: transitionTime,
	}
}

func preflightStatusIsCurrent(resource *preflight.PreflightResource, targetGeneration int64) bool {
	status := resource.Status
	fingerprint, err := inputFingerprint(resource.Spec, resource.Spec.ConfigurationFingerprint)
	if err != nil {
		return false
	}
	return status.InputFingerprint == fingerprint &&
		status.InputFingerprint != "" &&
		status.ObservedGeneration == resource.Generation &&
		status.ObservedTargetGeneration == targetGeneration &&
		status.ObservedConfigurationFingerprint == resource.Spec.ConfigurationFingerprint
}

func clusterAccountID(cluster *seaplanev1alpha1.Cluster) (string, error) {
	specAccount := cluster.Spec.AccountID
	labelAccount := cluster.Labels[accountIDLabel]
	if specAccount != "" && labelAccount != "" && specAccount != labelAccount {
		return "", fmt.Errorf("cluster spec accountId does not match the account-id label")
	}
	accountID := specAccount
	if accountID == "" {
		accountID = labelAccount
	}
	if len(accountID) != 12 {
		return "", fmt.Errorf("cluster must have a 12-digit accountId")
	}
	for _, digit := range accountID {
		if digit < '0' || digit > '9' {
			return "", fmt.Errorf("cluster must have a 12-digit accountId")
		}
	}
	if cluster.Namespace != accountNSPrefix+accountID {
		return "", fmt.Errorf("cluster namespace does not match its accountId")
	}
	return accountID, nil
}

func (r *ClusterReconciler) deletePreflightResourcesByClusterUID(
	ctx context.Context,
	cluster *seaplanev1alpha1.Cluster,
) (bool, error) {
	if cluster.UID == "" {
		return false, nil
	}
	var resources preflight.PreflightResourceList
	if err := r.List(ctx, &resources,
		client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterUIDLabel: string(cluster.UID)},
	); err != nil {
		return false, fmt.Errorf("list PreflightResources for Cluster UID %s: %w", cluster.UID, err)
	}
	if len(resources.Items) == 0 {
		return false, nil
	}
	for i := range resources.Items {
		resource := &resources.Items[i]
		if resource.DeletionTimestamp.IsZero() {
			if err := r.Delete(ctx, resource); err != nil && !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("delete PreflightResource %s: %w", resource.Name, err)
			}
		}
	}
	return true, nil
}

func (r *ClusterReconciler) cleanupClaimedDNSReservations(
	ctx context.Context,
	cluster *seaplanev1alpha1.Cluster,
) (bool, error) {
	if cluster.UID == "" {
		return false, nil
	}
	accountID := cluster.Spec.AccountID
	if accountID == "" {
		accountID = cluster.Labels[accountIDLabel]
	}
	var reservations seaplanev1alpha1.DNSReservationList
	if err := r.List(ctx, &reservations,
		client.InNamespace(accountNamespace(accountID)),
		client.MatchingLabels{claimedByClusterUIDLabel: string(cluster.UID)},
	); err != nil {
		return false, fmt.Errorf("find claimed DNSReservations for Cluster UID %s: %w", cluster.UID, err)
	}
	for i := range reservations.Items {
		reservation := &reservations.Items[i]
		if !reservation.DeletionTimestamp.IsZero() {
			return true, nil
		}

		deletionPolicy := reservation.Spec.ClusterDeletionPolicy
		if deletionPolicy == "" && reservation.Name == legacyAutomaticDNSReservationName(cluster.Name, string(cluster.UID)) {
			// Older automatic reservations predate ClusterDeletionPolicy.
			deletionPolicy = seaplanev1alpha1.DNSReservationClusterDeletionPolicyDelete
		}
		if deletionPolicy != seaplanev1alpha1.DNSReservationClusterDeletionPolicyDelete {
			if err := r.releaseDNSReservationClaim(ctx, reservation, string(cluster.UID)); err != nil {
				return false, fmt.Errorf("release DNSReservation claim: %w", err)
			}
			continue
		}

		if err := r.Delete(ctx, reservation); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete claimed DNSReservation: %w", err)
		}
		return true, nil
	}
	return false, nil
}

func (r *ClusterReconciler) cleanupAndRemoveFinalizer(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (ctrl.Result, error) {
	clusterOwned := client.MatchingLabels{clusterUIDLabel: string(cluster.UID)}

	var nodePools seaplanev1alpha1.NodePoolList
	if err := r.List(ctx, &nodePools, clusterOwned); err != nil {
		return ctrl.Result{}, fmt.Errorf("list owned NodePools for cleanup: %w", err)
	}
	if len(nodePools.Items) > 0 {
		for i := range nodePools.Items {
			nodePool := &nodePools.Items[i]
			if nodePool.DeletionTimestamp.IsZero() {
				if err := r.Delete(ctx, nodePool); err != nil && !apierrors.IsNotFound(err) {
					return ctrl.Result{}, fmt.Errorf("delete owned NodePool %s: %w", nodePool.Name, err)
				}
			}
		}
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	preflightPending, err := r.deletePreflightResourcesByClusterUID(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if preflightPending {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	var placements seaplanev1alpha1.PlacementList
	if err := r.List(ctx, &placements, clusterOwned); err != nil {
		return ctrl.Result{}, fmt.Errorf("list owned Placements for cleanup: %w", err)
	}
	if len(placements.Items) > 0 {
		for i := range placements.Items {
			if err := r.Delete(ctx, &placements.Items[i]); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("delete owned Placement %s: %w", placements.Items[i].Name, err)
			}
		}
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// Release the 1:1 binding claim this cluster took on its referenced OidcConfig, freeing it for reuse; retries on conflict since a missed release permanently orphans the config.
	if cluster.Spec.OidcConfigID != "" {
		if err := r.releaseOidcConfigClaim(ctx, cluster); err != nil {
			return ctrl.Result{}, fmt.Errorf("release oidc config claim: %w", err)
		}
	}

	dnsCleanupPending, err := r.cleanupClaimedDNSReservations(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if dnsCleanupPending {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.Cluster
		if err := r.Get(ctx, client.ObjectKeyFromObject(cluster), &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !controllerutil.ContainsFinalizer(&latest, clusterFinalizer) {
			return nil
		}
		controllerutil.RemoveFinalizer(&latest, clusterFinalizer)
		return r.Update(ctx, &latest)
	}); err != nil {
		return ctrl.Result{}, fmt.Errorf("remove finalizer: %w", err)
	}

	return ctrl.Result{}, nil
}

func (r *ClusterReconciler) releaseDNSReservationClaim(ctx context.Context, reservation *seaplanev1alpha1.DNSReservation, clusterUID string) error {
	if reservation == nil || clusterUID == "" {
		return nil
	}

	key := client.ObjectKeyFromObject(reservation)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.DNSReservation
		if err := r.Get(ctx, key, &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if latest.UID != reservation.UID || latest.Labels[claimedByClusterUIDLabel] != clusterUID {
			return nil
		}
		delete(latest.Labels, claimedByClusterUIDLabel)
		return r.Update(ctx, &latest)
	})
}

func (r *ClusterReconciler) updateStatusFromDynamo(ctx context.Context, cluster *seaplanev1alpha1.Cluster, statusPrefix, readDocID string, applyEntries []DesireStatusEntry) {
	log := logf.FromContext(ctx)

	// Read HC status and check apply desire statuses in parallel.
	var readStatus *dynamo.ReadDesireStatus
	var readErr error
	var syncedCond metav1.Condition
	var appliedHostedGeneration int64
	var wg sync.WaitGroup

	wg.Go(func() {
		readStatus, readErr = r.Dynamo.GetReadDesireStatus(ctx, statusPrefix, readDocID)
	})

	if len(applyEntries) > 0 {
		wg.Go(func() {
			syncedCond, appliedHostedGeneration = checkApplyDesireStatuses(ctx, r.Dynamo, statusPrefix, applyEntries, cluster.Generation)
		})
	}
	wg.Wait()

	if readErr != nil {
		log.V(1).Info("ReadDesire status not yet available", "error", readErr)
	}

	var hc *hypershiftv1beta1.HostedCluster
	if readStatus != nil && readStatus.KubeContent != nil {
		var observed hypershiftv1beta1.HostedCluster
		if err := json.Unmarshal(readStatus.KubeContent.Raw, &observed); err != nil {
			log.Error(err, "Failed to unmarshal HostedCluster status")
		} else {
			hc = &observed
		}
	}

	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.Cluster
		if err := r.Get(ctx, client.ObjectKeyFromObject(cluster), &latest); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if latest.UID != cluster.UID {
			return nil
		}

		if len(applyEntries) > 0 {
			meta.SetStatusCondition(&latest.Status.Conditions, syncedCond)
		}

		if hc != nil {
			applied := appliedHostedGeneration != 0 && hc.Generation == appliedHostedGeneration && latest.Generation == cluster.Generation
			mergeHostedClusterFeedback(&latest, hc, applied)
		}

		if meta.IsStatusConditionTrue(latest.Status.Conditions, "Available") &&
			!meta.IsStatusConditionTrue(latest.Status.Conditions, "Degraded") {
			latest.Status.Phase = seaplanev1alpha1.ClusterPhaseReady
		} else if latest.Status.Phase == "" || latest.Status.Phase == seaplanev1alpha1.ClusterPhaseWaitingForPlacement {
			latest.Status.Phase = seaplanev1alpha1.ClusterPhaseProvisioning
		}
		latest.Status.ObservedGeneration = latest.Generation
		return r.Status().Update(ctx, &latest)
	}); err != nil {
		log.Error(err, "Failed to update cluster status from DynamoDB feedback")
	}
}

func mergeHostedClusterFeedback(cluster *seaplanev1alpha1.Cluster, hc *hypershiftv1beta1.HostedCluster, applied bool) {
	status := &cluster.Status
	if !shouldObserveHostedCluster(status, hc) {
		// A legacy observation has no UID. Two UIDs created in the same
		// second cannot be ordered either. Retain the generation for
		// rejecting delayed reports, but don't soak on uncertain health.
		last := status.HostedClusterObservation
		ambiguous := last == nil || (last.UID != string(hc.UID) && last.CreatedAt.Equal(&hc.CreationTimestamp))
		if release := status.CompletedRelease; ambiguous && release != nil {
			release.Healthy = false
			release.HealthySince = nil
		}
		return
	}
	mergeHostedClusterChecks(status, hc)
	status.HostedClusterObservation = &seaplanev1alpha1.HostedClusterObservation{
		UID: string(hc.UID), CreatedAt: hc.CreationTimestamp, Generation: hc.Generation,
	}
	for _, cond := range hc.Status.Conditions {
		if cond.Type == "Available" || cond.Type == "Degraded" {
			meta.SetStatusCondition(&status.Conditions, cond)
		}
	}
	if hc.Status.ControlPlaneEndpoint.Host != "" {
		status.ControlPlaneEndpoint = hc.Status.ControlPlaneEndpoint
	}
	// Older HyperShift versions only report the guest version. Preserve
	// it for display on legacy clusters, never as upgrade completion.
	if cluster.Spec.Channel == "" && len(hc.Status.ControlPlaneVersion.History) == 0 &&
		hc.Status.Version != nil && len(hc.Status.Version.History) > 0 {
		status.Version = hc.Status.Version.History[0].Version
	}
	observeClusterRelease(status, hc)
	if release := status.CompletedRelease; applied && release != nil {
		release.AppliedClusterGeneration = cluster.Generation
	}
}

// These checks describe the HostedCluster inputs, independently of readiness.
func mergeHostedClusterChecks(status *seaplanev1alpha1.ClusterStatus, hc *hypershiftv1beta1.HostedCluster) {
	last := status.HostedClusterObservation
	sameCluster := last != nil && last.UID == string(hc.UID)
	for _, check := range []string{
		string(hypershiftv1beta1.ValidHostedClusterConfiguration),
		string(hypershiftv1beta1.SupportedHostedCluster),
	} {
		reported := meta.FindStatusCondition(hc.Status.Conditions, check)
		current := meta.FindStatusCondition(status.Conditions, check)
		// A snapshot taken before HyperShift validated the new spec can arrive
		// after the result for that same generation. Keep the current result.
		if reported == nil || reported.ObservedGeneration < hc.Generation {
			if current != nil && (!sameCluster || current.ObservedGeneration < hc.Generation) {
				meta.RemoveStatusCondition(&status.Conditions, check)
			}
			continue
		}
		if current != nil && !sameCluster {
			// A replacement must not inherit its predecessor's transition time.
			meta.RemoveStatusCondition(&status.Conditions, check)
		}
		condition := *reported
		condition.Message = hostedClusterCheckMessage(hc, condition)
		meta.SetStatusCondition(&status.Conditions, condition)
	}
}

// HyperShift validation errors can include internal Secret and ConfigMap lookup details.
func hostedClusterCheckMessage(hc *hypershiftv1beta1.HostedCluster, condition metav1.Condition) string {
	if condition.Status == metav1.ConditionUnknown {
		return "The check has no result yet."
	}
	if condition.Type == string(hypershiftv1beta1.SupportedHostedCluster) {
		if condition.Status == metav1.ConditionTrue {
			return "The hosting environment supports this cluster configuration."
		}
		return "The hosting environment does not support this cluster configuration."
	}
	if condition.Status == metav1.ConditionTrue {
		return "Configuration passes validation."
	}
	if hc.Spec.Platform.Type == hypershiftv1beta1.AWSPlatform && hc.Spec.Platform.AWS == nil {
		return "AWS configuration is required at spec.hostedCluster.platform.aws."
	}
	return "Cluster configuration failed validation. Check the Available condition for details."
}

// A delayed read of an older HostedCluster generation must not replace current
// health, especially when a pin returns to an old image.
func shouldObserveHostedCluster(status *seaplanev1alpha1.ClusterStatus, hc *hypershiftv1beta1.HostedCluster) bool {
	if hc == nil {
		return false
	}
	if last := status.HostedClusterObservation; last != nil {
		if last.UID != "" && last.UID != string(hc.UID) {
			// A recreated HostedCluster starts at generation one. A delayed
			// document from its predecessor must not switch us back.
			return hc.UID != "" && hc.CreationTimestamp.After(last.CreatedAt.Time)
		}
		return hc.Generation >= last.Generation
	}
	// Bootstrap from status written before we tracked partial rollouts.
	var generation int64
	if available := meta.FindStatusCondition(status.Conditions, "Available"); available != nil {
		generation = available.ObservedGeneration
	}
	if release := status.CompletedRelease; release != nil {
		generation = max(generation, release.ObservedGeneration)
	}
	return hc.Generation >= generation
}

func observeClusterRelease(status *seaplanev1alpha1.ClusterStatus, hc *hypershiftv1beta1.HostedCluster) {
	status.CompletedRelease = nil
	history := hc.Status.ControlPlaneVersion.History
	if len(history) == 0 {
		return
	}
	for _, entry := range history {
		if entry.State == configv1.CompletedUpdate && entry.Version != "" {
			status.Version = entry.Version
			break
		}
	}
	// HyperShift copies controlPlaneVersion.observedGeneration from the
	// HostedControlPlane. Only the HostedCluster conditions use hc.Generation.
	head := history[0]
	if head.State != configv1.CompletedUpdate || head.Version == "" || head.Image == "" || head.CompletionTime.IsZero() ||
		(hc.Spec.Release.Image != "" && hc.Spec.Release.Image != head.Image) {
		return
	}
	available := meta.FindStatusCondition(hc.Status.Conditions, "Available")
	degraded := meta.FindStatusCondition(hc.Status.Conditions, "Degraded")
	release := &seaplanev1alpha1.CompletedRelease{
		ChannelRelease:     seaplanev1alpha1.ChannelRelease{Version: head.Version, Image: head.Image},
		ObservedGeneration: hc.Generation,
		CompletedAt:        &head.CompletionTime,
	}
	if available != nil && available.ObservedGeneration == hc.Generation && available.Status == metav1.ConditionTrue &&
		(degraded == nil || degraded.ObservedGeneration == hc.Generation && degraded.Status == metav1.ConditionFalse) {
		release.Healthy = true
		healthySince := head.CompletionTime
		if available.LastTransitionTime.After(healthySince.Time) {
			healthySince = available.LastTransitionTime
		}
		if degraded != nil && degraded.LastTransitionTime.After(healthySince.Time) {
			healthySince = degraded.LastTransitionTime
		}
		release.HealthySince = &healthySince
	}
	status.CompletedRelease = release
}

func (r *ClusterReconciler) setSyncedCondition(ctx context.Context, cluster *seaplanev1alpha1.Cluster, cond metav1.Condition) {
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.Cluster
		if err := r.Get(ctx, client.ObjectKeyFromObject(cluster), &latest); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		meta.SetStatusCondition(&latest.Status.Conditions, cond)
		return r.Status().Update(ctx, &latest)
	}); err != nil {
		logf.FromContext(ctx).Error(err, "Failed to update Synced condition")
	}
}

func (r *ClusterReconciler) deleteIfExpired(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (bool, error) {
	if cluster.Spec.ExpirationTimestamp == nil || cluster.Spec.ExpirationTimestamp.IsZero() ||
		!time.Now().After(cluster.Spec.ExpirationTimestamp.Time) {
		return false, nil
	}
	logf.FromContext(ctx).Info("Cluster expired, triggering deletion", "expirationTimestamp", cluster.Spec.ExpirationTimestamp.Time)
	if err := r.Delete(ctx, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return true, fmt.Errorf("delete expired cluster: %w", err)
	}
	return true, nil
}

func (r *ClusterReconciler) setPhase(ctx context.Context, cluster *seaplanev1alpha1.Cluster, phase seaplanev1alpha1.ClusterPhase) {
	if cluster.Status.Phase == phase {
		return
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.Cluster
		if err := r.Get(ctx, client.ObjectKeyFromObject(cluster), &latest); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		if latest.Status.Phase == phase {
			return nil
		}
		latest.Status.Phase = phase
		latest.Status.ObservedGeneration = latest.Generation
		return r.Status().Update(ctx, &latest)
	}); err != nil {
		logf.FromContext(ctx).Error(err, "Failed to update cluster phase", "phase", phase)
	}
}

// defaultDNSShard is the single DNS zone shard used today. When multi-shard
// routing is needed, this will be replaced by dynamic shard selection.
const defaultDNSShard = "0"

func accountNamespace(accountID string) string {
	return accountNSPrefix + accountID
}

func dnsShardNamespace(shard string) string {
	return "dns-shard-" + shard + "-reservations"
}

func (r *ClusterReconciler) persistBaseDomain(ctx context.Context, cluster *seaplanev1alpha1.Cluster, baseDomain string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var latest seaplanev1alpha1.Cluster
		if err := r.Get(ctx, client.ObjectKeyFromObject(cluster), &latest); err != nil {
			return err
		}
		latest.Status.BaseDomain = baseDomain
		return r.Status().Update(ctx, &latest)
	})
}
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: r.MaxConcurrentReconciles}).
		For(&seaplanev1alpha1.Cluster{}).
		Owns(&seaplanev1alpha1.Placement{}).
		Owns(&preflight.PreflightResource{}, builder.WithPredicates(predicate.Funcs{
			CreateFunc:  func(event.CreateEvent) bool { return true },
			DeleteFunc:  func(event.DeleteEvent) bool { return true },
			GenericFunc: func(event.GenericEvent) bool { return true },
			UpdateFunc: func(e event.UpdateEvent) bool {
				oldResource, oldOK := e.ObjectOld.(*preflight.PreflightResource)
				newResource, newOK := e.ObjectNew.(*preflight.PreflightResource)
				if !oldOK || !newOK {
					return true
				}
				return !preflightCheckResultsEqual(oldResource.Status.Checks, newResource.Status.Checks)
			},
		})).
		Named("cluster")

	if r.StatusEvents != nil {
		b = b.WatchesRawSource(source.Channel(
			r.StatusEvents,
			handler.EnqueueRequestsFromMapFunc(
				func(_ context.Context, obj client.Object) []reconcile.Request {
					return []reconcile.Request{{
						NamespacedName: types.NamespacedName{
							Namespace: obj.GetNamespace(),
							Name:      obj.GetName(),
						},
					}}
				},
			),
		))
	}

	return b.Complete(r)
}

func preflightCheckResultsEqual(a, b []preflight.CheckStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name ||
			a[i].Status != b[i].Status ||
			a[i].Reason != b[i].Reason ||
			a[i].Message != b[i].Message {
			return false
		}
	}
	return true
}
