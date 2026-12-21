package e2e_monitoring_test

import (
	"net/http"
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	awstest "github.com/openshift-online/rosa-seaplane-api/test/helpers/aws"
	"github.com/openshift-online/rosa-seaplane-api/test/helpers/thanos"
)

var (
	rhobsAPIURL string
	rhobsClient *awstest.APIClient
)

func TestE2EMonitoring(t *testing.T) {
	if os.Getenv("E2E_RHOBS_API_URL") == "" {
		t.Skip("E2E_RHOBS_API_URL not set — skipping monitoring tests")
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Seaplane Monitoring E2E Suite")
}

var _ = BeforeSuite(func() {
	rhobsAPIURL = os.Getenv("E2E_RHOBS_API_URL")
	rhobsClient = awstest.NewAPIClient(rhobsAPIURL)
	rcProfile := os.Getenv("RC_AWS_PROFILE")
	Expect(rcProfile).NotTo(BeEmpty(), "RC_AWS_PROFILE is required for monitoring tests")
	rhobsClient.AWSProfile = rcProfile

	By("Verifying Thanos query endpoint is reachable")
	Eventually(func() int {
		resp, err := rhobsClient.Get("/api/v1/query?query=up", "")
		if err != nil {
			GinkgoWriter.Printf("Thanos query probe error: %v\n", err)
			return 0
		}
		GinkgoWriter.Printf("Thanos query probe: %d\n", resp.StatusCode)
		return resp.StatusCode
	}, "5m", "15s").Should(Equal(http.StatusOK),
		"Thanos /api/v1/query endpoint should return 200")

	By("Verifying Thanos rules endpoint is reachable")
	Eventually(func() int {
		resp, err := rhobsClient.Get("/api/v1/rules", "")
		if err != nil {
			GinkgoWriter.Printf("Thanos rules probe error: %v\n", err)
			return 0
		}
		GinkgoWriter.Printf("Thanos rules probe: %d\n", resp.StatusCode)
		return resp.StatusCode
	}, "5m", "15s").Should(Equal(http.StatusOK),
		"Thanos /api/v1/rules endpoint should return 200")

	// Readiness gate for the parallel e2e runner (ROSAENG-77023): all suites
	// start at the same time, so the suite itself must wait for the MC
	// remote-write pipeline (Vector PodMonitor → MC Prometheus → sigv4-proxy
	// → RHOBS API GW → Thanos Receive) to deliver data before running tests.
	By("Waiting for MC remote-write pipeline to deliver metrics")
	Eventually(func() bool {
		resp := thanos.Query(rhobsClient,
			`count(vector_component_sent_events_total{cluster_type="management-cluster"}) > 0`)
		return resp.Status == "success" && len(resp.Data.Result) > 0
	}, "10m", "30s").Should(BeTrue(),
		"MC Vector metrics should appear in Thanos before running monitoring tests")
})
