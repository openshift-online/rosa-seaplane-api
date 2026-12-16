package integration

import (
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	configv1 "github.com/openshift/api/config/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = It("runs the single-cluster Y+1 upgrade walkthrough", func(ctx SpecContext) {
	const destination = "stable-4.21"
	const target = "4.21.7"
	const acknowledgement = "review-4.21-upgrade"
	s := newUpgradeScenario(ctx)
	s.fixture.GitOps.DiscoveryChannels = append(s.fixture.GitOps.DiscoveryChannels, destination)
	s.fixture.GitOps.Rules = append(s.fixture.GitOps.Rules, controller.ReleaseChannelRule{
		Match: `stable-4\.21`, ChannelSpec: api.ChannelSpec{RequiredAcknowledgements: []string{acknowledgement}},
	})
	s.fixture.GitOps.PlatformRiskPattern = "^WalkthroughPlatformRisk$"
	image := s.fixture.CIEvidence[target].Image
	Expect(image).NotTo(BeEmpty())
	s.images[target] = image
	s.sim.VersionsByImage[image] = target

	By("Publishing both channels and installing on stable-4.20")
	s.publish("y-upgrade", initialFleetVersion)
	s.expectChannel(api.ChannelKey(destination), target)
	s.install("")
	s.reconcile()
	s.expectCluster("New minor available", initialFleetVersion, initialFleetVersion, "", 0)

	By("Rejecting the request from a caller who lacks UpdateClusterVersion")
	cluster := s.readCluster()
	generalUpdates := newWalkthroughHandler(ctx, &cluster,
		`permit(principal, action == Seaplane::Action::"UpdateCluster", resource);`)
	response := patchWalkthroughChannel(ctx, generalUpdates, &cluster, destination, acknowledgement)
	Expect(response.Code).To(Equal(http.StatusForbidden), response.Body.String())
	Expect(s.readCluster().Spec.Channel).To(Equal(s.stream.Name))
	s.log("PATCH without UpdateClusterVersion returned HTTP %d.", response.Code)

	By("Rejecting the Y+1 request until the customer provides the required acknowledgement")
	handler := newWalkthroughHandler(ctx, &cluster,
		`permit(principal, action in [Seaplane::Action::"UpdateCluster", Seaplane::Action::"UpdateClusterVersion"], resource);`)
	response = patchWalkthroughChannel(ctx, handler, &cluster, destination)
	Expect(response.Code).To(Equal(http.StatusUnprocessableEntity), response.Body.String())
	Expect(response.Body.String()).To(ContainSubstring(acknowledgement))
	Expect(s.readCluster().Spec.Channel).To(Equal(s.stream.Name))
	s.log("PATCH to %s without the acknowledgement returned HTTP %d.", destination, response.Code)

	By("Rejecting the destination when Cincinnati reports a platform risk")
	s.publish("y-upgrade-excluded", initialFleetVersion)
	excluded := s.expectChannel(api.ChannelKey(destination), "")
	Expect(excluded.ExcludedVersions).To(ConsistOf(target))
	response = patchWalkthroughChannel(ctx, handler, &cluster, destination, acknowledgement)
	Expect(response.Code).To(Equal(http.StatusUnprocessableEntity), response.Body.String())
	Expect(response.Body.String()).To(ContainSubstring("no eligible default release"))
	Expect(s.readCluster().Spec.Channel).To(Equal(s.stream.Name))
	s.log("PATCH to an excluded destination returned HTTP %d.", response.Code)
	s.publish("y-upgrade", initialFleetVersion)
	s.expectChannel(api.ChannelKey(destination), target)

	By("Rejecting the move while a node pool would be three minors behind")
	pool := newTestNodePool(&cluster)
	pool.Spec.NodePool.Release.Image = s.images[initialFleetVersion]
	Expect(k8sClient.Create(ctx, pool)).To(Succeed())
	setWorkerVersion := func(pool *api.NodePool, version string) {
		poolKey := client.ObjectKeyFromObject(pool)
		Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var latest api.NodePool
			if err := k8sClient.Get(ctx, poolKey, &latest); err != nil {
				return err
			}
			latest.Status.Version = version
			return k8sClient.Status().Update(ctx, &latest)
		})).To(Succeed())
	}
	setWorkerVersion(pool, "4.18.11")
	response = patchWalkthroughChannel(ctx, handler, &cluster, destination, acknowledgement)
	Expect(response.Code).To(Equal(http.StatusUnprocessableEntity), response.Body.String())
	Expect(response.Body.String()).To(ContainSubstring("N-3 version skew"))
	Expect(s.readCluster().Spec.Channel).To(Equal(s.stream.Name))
	s.log("PATCH with workers on 4.18.11 returned HTTP %d.", response.Code)

	By("Updating the worker version and accepting the channel change")
	setWorkerVersion(pool, initialFleetVersion)
	response = patchWalkthroughChannel(ctx, handler, &cluster, destination, acknowledgement)
	Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
	Expect(s.readCluster().Spec.Channel).To(Equal(destination))
	s.expectCluster("API accepted the new channel", initialFleetVersion, initialFleetVersion, "", 0)

	By("Waiting for a node pool added after acceptance to report a compatible version")
	latePool := newTestNodePool(&cluster)
	latePool.Name = cluster.Name + ".late-pool"
	latePool.Spec.NodePool.Release.Image = s.images[initialFleetVersion]
	Expect(k8sClient.Create(ctx, latePool)).To(Succeed())
	s.reconcile()
	s.expectCluster("Late pool has no reported version", initialFleetVersion, initialFleetVersion, "", 0)
	s.expectSlot("")
	setWorkerVersion(latePool, "4.18.11")
	s.reconcile()
	s.expectCluster("Late pool would be three minors behind", initialFleetVersion, initialFleetVersion, "", 0)
	s.expectSlot("")

	By("Scheduling the newer minor when all pools report compatible versions")
	setWorkerVersion(latePool, initialFleetVersion)
	s.reconcile()
	s.expectCluster("Targeted", target, initialFleetVersion, target, 1)
	s.expectSlot(target)

	By("Following the desired image through DynamoDB while the cluster is still on 4.20")
	s.awaitDesire(target)
	s.awaitStatus(initialFleetVersion, hostedProgressing, s.mock.Hosted.Generation)
	hosted := readSimulatedHostedCluster(ctx, mc, s.mock.ReadID)
	Expect(hosted.Status.ControlPlaneVersion.History[0].State).To(Equal(configv1.PartialUpdate))
	Expect(hosted.Status.ControlPlaneVersion.History[0].Version).To(Equal(target))
	s.log("DynamoDB delivered %s. Control plane history=%s.", hosted.Spec.Release.Image, hosted.Status.ControlPlaneVersion.History[0].State)

	By("Observing healthy completion, then a full soak on 4.21")
	s.advance(s.mock.Behavior.UpgradeAfter)
	s.awaitStatus(target, hostedCompleted, s.mock.Hosted.Generation)
	s.reconcile()
	s.expectCluster("Completed and healthy", target, target, target, 2)
	s.expectSlot(target)
	s.advance(s.soak)
	s.reconcile()
	s.expectStable(target)
	Expect(s.readCluster().Spec.Channel).To(Equal(destination))
	s.expectSlot("")
}, SpecTimeout(2*time.Minute))
