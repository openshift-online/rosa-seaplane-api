package integration

import (
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/handlers"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = It("installs and upgrades through the API pin while automatic upgrades are disabled", func(ctx SpecContext) {
	s := newUpgradeScenario(ctx)
	template := newTestCluster(s.cluster.Name)
	config := &api.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{Name: "features", Namespace: template.Namespace},
		Spec: api.AccountFeatureGateSpec{AccountID: template.Spec.AccountID, FeatureGates: map[string]bool{
			"ClusterUpgradeVersionPin": true,
			"DisableAutomaticUpgrades": true,
		}},
	}
	Expect(k8sClient.Create(ctx, config)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, config))).To(Succeed()) })

	s.publish("published", targetFleetVersion)
	handler := newWalkthroughHandler(ctx, template,
		`permit(principal, action in [Seaplane::Action::"CreateCluster", Seaplane::Action::"UpdateCluster", Seaplane::Action::"UpdateClusterVersion"], resource);`,
		handlers.WithUpgradeTestControls(true))
	s.finishInstall(postWalkthroughInstall(ctx, handler, template, s.stream.Name, initialFleetVersion, true), "")
	Expect(s.readCluster().Labels[api.PinVersionLabel]).To(Equal(initialFleetVersion))

	response := patchWalkthroughPin(ctx, handler, template, "")
	Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
	Expect(s.readCluster().Labels).NotTo(HaveKey(api.PinVersionLabel))
	s.reconcile()
	s.expectSlot("")
	s.expectCluster("No automatic upgrade without a pin", initialFleetVersion, initialFleetVersion, "", 0)

	response = patchWalkthroughPin(ctx, handler, template, targetFleetVersion)
	Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
	s.reconcile()
	s.expectSlot(targetFleetVersion)
	s.awaitDesire(targetFleetVersion)
	s.advance(s.mock.Behavior.UpgradeAfter)
	s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
	s.reconcile()
	s.advance(s.soak)
	s.reconcile()
	s.expectStable(targetFleetVersion)
}, SpecTimeout(2*time.Minute))
