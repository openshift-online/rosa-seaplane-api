package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const accountFeatureGatePath = "/api/v0/account_feature_gates/"

func accountFeatureGateSpec(body []byte) map[string]any {
	var object map[string]any
	Expect(json.Unmarshal(body, &object)).To(Succeed())
	spec, ok := object["spec"].(map[string]any)
	Expect(ok).To(BeTrue(), "AccountFeatureGate response must contain spec")
	return spec
}

func expectAccountFeatureSet(response *APIResponse, featureSet string) map[string]any {
	Expect(response.StatusCode).To(Equal(http.StatusOK), "code=%s", apiErrorCode(response.Body))
	spec := accountFeatureGateSpec(response.Body)
	Expect(spec["featureSet"]).To(Equal(featureSet))
	return spec
}

var _ = Describe("AccountFeatureGate API", Ordered, Label("accountfeaturegate"), func() {
	var (
		baseURL           string
		platformAccountID string
		customerAccountID string
		customerProfile   string
		platformClient    *APIClient
		customerClient    *APIClient
		adminAccountPath  string
	)

	BeforeAll(func() {
		baseURL = os.Getenv("E2E_BASE_URL")
		Expect(baseURL).NotTo(BeEmpty(), "E2E_BASE_URL must be set")

		customerProfile = os.Getenv("CUSTOMER_AWS_PROFILE")
		if customerProfile == "" {
			Skip("CUSTOMER_AWS_PROFILE is not set; AccountFeatureGate cross-account tests require a customer identity")
		}

		platformProfile := os.Getenv("RC_AWS_PROFILE")
		if platformProfile == "" {
			Skip("RC_AWS_PROFILE is not set; AccountFeatureGate admin tests require the platform identity")
		}

		platformAccountID = stsAccountID(platformProfile)
		customerAccountID = stsAccountID(customerProfile)
		if customerAccountID == platformAccountID {
			Skip("customer and platform AWS identities must be different")
		}

		platformClient = NewAPIClient(baseURL)
		platformClient.CallerARN = stsCallerARN(platformProfile)
		platformClient.AWSProfile = platformProfile
		customerClient = NewAPIClient(baseURL)
		customerClient.CallerARN = stsCallerARN(customerProfile)
		customerClient.AWSProfile = customerProfile
		adminAccountPath = accountFeatureGatePath + customerAccountID
	})

	It("verifies customer read access and exercises admin CRUD on unconfigured accounts", func() {
		// Parallel suites may depend on the customer's PrivateUpgradeChannels
		// grant. Only exercise destructive CRUD on an unconfigured account.
		existing, err := platformClient.Get(adminAccountPath, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		if existing.StatusCode == http.StatusOK {
			By("checking the existing feature gates without disturbing parallel suites")
			response, err := customerClient.Get("/api/v0/feature_gate", customerAccountID)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			Expect(accountFeatureGateSpec(response.Body)).To(Equal(accountFeatureGateSpec(existing.Body)))
			return
		}
		Expect(existing.StatusCode).To(Equal(http.StatusNotFound), "code=%s", apiErrorCode(existing.Body))

		createRequest := map[string]any{
			"metadata": map[string]any{"name": "features"},
			"spec": map[string]any{
				"featureSet":   "TechPreviewNoUpgrade",
				"featureGates": map[string]any{},
			},
		}
		response, err := platformClient.Post(adminAccountPath, createRequest, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusCreated), "code=%s", apiErrorCode(response.Body))
		created := true
		DeferCleanup(func() {
			if created {
				cleanup, err := platformClient.Delete(adminAccountPath, platformAccountID)
				Expect(err).NotTo(HaveOccurred())
				Expect(cleanup.StatusCode).To(BeElementOf(http.StatusNoContent, http.StatusNotFound))
			}
		})
		Expect(accountFeatureGateSpec(response.Body)["featureSet"]).To(Equal("TechPreviewNoUpgrade"))

		response, err = platformClient.Get(adminAccountPath, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		expectAccountFeatureSet(response, "TechPreviewNoUpgrade")

		response, err = customerClient.Get("/api/v0/feature_gate", customerAccountID)
		Expect(err).NotTo(HaveOccurred())
		expectAccountFeatureSet(response, "TechPreviewNoUpgrade")

		updateRequest := map[string]any{
			"metadata": map[string]any{"name": "features"},
			"spec": map[string]any{
				"featureSet":   "Default",
				"featureGates": map[string]any{"SeaplaneAutoScaling": true},
			},
		}
		response, err = platformClient.Put(adminAccountPath, updateRequest, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusOK), "code=%s", apiErrorCode(response.Body))
		spec := accountFeatureGateSpec(response.Body)
		Expect(spec["featureSet"]).To(Equal("Default"))
		Expect(spec["featureGates"]).To(Equal(map[string]any{"SeaplaneAutoScaling": true}))

		response, err = customerClient.Get("/api/v0/feature_gate", customerAccountID)
		Expect(err).NotTo(HaveOccurred())
		spec = expectAccountFeatureSet(response, "Default")
		Expect(spec["featureGates"]).To(Equal(map[string]any{"SeaplaneAutoScaling": true}))

		response, err = platformClient.Delete(adminAccountPath, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusNoContent))
		created = false

		response, err = platformClient.Get(adminAccountPath, platformAccountID)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusNotFound), "code=%s", apiErrorCode(response.Body))

		response, err = customerClient.Get("/api/v0/feature_gate", customerAccountID)
		Expect(err).NotTo(HaveOccurred())
		spec = expectAccountFeatureSet(response, "Default")
		Expect(spec["featureGates"]).To(BeNil())
	})

	It("denies customer access to platform-admin routes", func() {
		request := map[string]any{
			"metadata": map[string]any{"name": "features"},
			"spec":     map[string]any{"featureSet": "Default"},
		}
		response, err := customerClient.Post(adminAccountPath, request, customerAccountID)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusForbidden), "code=%s", apiErrorCode(response.Body))
	})
})
