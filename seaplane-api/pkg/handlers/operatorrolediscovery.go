package handlers

import (
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"

	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	operatorRoleDiscoveryName    = "operator-roles"
	operatorRoleDiscoveryVersion = "0.1.0"
)

// OperatorRoleDiscoveryHandler serves the read-only, singleton discovery
// object that exposes the canonical V2 operator role-to-managed-policy mapping
// for rosa/tf/capa clients behind Cedar. It is synthesized from the embedded
// definition set — no database row, no write verbs. The kube-like envelope
// (TypeMeta + ObjectMeta + spec) keeps the response shape consistent with
// every other Seaplane API object.
type OperatorRoleDiscoveryHandler struct {
	logger     *slog.Logger
	authorizer authz.Resolver
}

func NewOperatorRoleDiscoveryHandler(authorizer authz.Resolver, logger *slog.Logger) *OperatorRoleDiscoveryHandler {
	return &OperatorRoleDiscoveryHandler{authorizer: authorizer, logger: logger}
}

// List handles GET /api/v0/seaplane_discovery/role_policy_mapping — the single
// Cedar-gated discovery endpoint for rosa/tf/capa (PR 1016 path; typed-client
// alias is operator_role_discovery). Returns a list containing the single
// discovery object so bridge-gen List decoding (which expects `items`) succeeds.
func (h *OperatorRoleDiscoveryHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DescribeOperatorRoleDiscovery, authz.Resource{
		Kind: authz.OperatorRoleDiscovery, ID: operatorRoleDiscoveryName, AccountID: accountID,
	}) {
		return
	}
	// Bridge client (transport/bridge.go adaptListQuery) rewrites
	// ?continue=N → ?offset=N for platform-client calls. Check ?offset
	// first (bridge-rewritten path), then ?continue (direct typed-client
	// fallback). Singleton has exactly one item — non-zero means past end.
	q := r.URL.Query()
	pastEnd := false
	if off := q.Get("offset"); off != "" && off != "0" {
		pastEnd = true
	} else if cont := q.Get("continue"); cont != "" && cont != "0" {
		pastEnd = true
	}
	if pastEnd {
		list := &public.OperatorRoleDiscoveryList{
			TypeMeta: metav1.TypeMeta{Kind: "OperatorRoleDiscoveryList", APIVersion: "seaplane.io/v1alpha1"},
			Items:    []public.OperatorRoleDiscovery{},
		}
		if err := api.Write(w, http.StatusOK, list); err != nil {
			h.logger.Error("failed to write operator role discovery list response", "error", err)
		}
		return
	}
	obj := buildOperatorRoleDiscovery()
	list := &public.OperatorRoleDiscoveryList{
		TypeMeta: metav1.TypeMeta{Kind: "OperatorRoleDiscoveryList", APIVersion: "seaplane.io/v1alpha1"},
		Items:    []public.OperatorRoleDiscovery{*obj},
	}
	if err := api.Write(w, http.StatusOK, list); err != nil {
		h.logger.Error("failed to write operator role discovery list response", "error", err)
	}
}

// Get handles GET /api/v0/seaplane_discovery/role_policy_mapping/{name} (only "operator-roles") — single Cedar-gated endpoint.
func (h *OperatorRoleDiscoveryHandler) Get(w http.ResponseWriter, r *http.Request) {
	if mux.Vars(r)["name"] != operatorRoleDiscoveryName {
		writeAPIError(w, ErrRouteNotFound, h.logger)
		return
	}
	h.get(w, r)
}

func (h *OperatorRoleDiscoveryHandler) get(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	// Discovery is a read-only singleton. Use its own Cedar action so it can be
	// granted broadly (any enrolled account) without implying cluster list access.
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DescribeOperatorRoleDiscovery, authz.Resource{
		Kind: authz.OperatorRoleDiscovery, ID: operatorRoleDiscoveryName, AccountID: accountID,
	}) {
		return
	}

	obj := buildOperatorRoleDiscovery()
	if err := api.Write(w, http.StatusOK, obj); err != nil {
		h.logger.Error("failed to write operator role discovery response", "error", err)
	}
}

func buildOperatorRoleDiscovery() *public.OperatorRoleDiscovery {
	return &public.OperatorRoleDiscovery{
		TypeMeta: metav1.TypeMeta{Kind: "OperatorRoleDiscovery", APIVersion: "seaplane.io/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{
			Name: operatorRoleDiscoveryName,
			// Cluster-scoped singleton — no namespace, no UID/resourceVersion;
			// must not be used for CAS updates.
		},
		Spec: public.OperatorRoleDiscoverySpec{
			Version: operatorRoleDiscoveryVersion,
			Roles:   embeddedOperatorRoles(),
		},
	}
}

// embeddedOperatorRoles is the canonical definition set seeded from
// pkg/seaplane/roles.go and the Platform API IAM CFN template. Policy
// references are AWS-managed ARNs; service accounts drive trust-policy
// construction (web-identity for operators, EC2 for the worker role).
func embeddedOperatorRoles() []public.OperatorRoleSpec {
	return []public.OperatorRoleSpec{
		{
			Name:              "ingress",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-ingress-operator:ingress-operator"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAIngressOperatorPolicy"},
			Description:       "Manages AWS ELBs/NLBs for OpenShift routes",
		},
		{
			Name:              "cloud-controller-manager",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:kube-system:kube-controller-manager"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAKubeControllerPolicy"},
			Description:       "Manages load balancers and node lifecycle",
		},
		{
			Name:              "ebs-csi",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-cluster-csi-drivers:aws-ebs-csi-driver-controller-sa"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAAmazonEBSCSIDriverOperatorPolicy"},
			Description:       "Creates and attaches EBS volumes",
		},
		{
			Name: "image-registry",
			Kind: public.OperatorRoleKindOperatorRole,
			ServiceAccounts: []string{
				"system:serviceaccount:openshift-image-registry:cluster-image-registry-operator",
				"system:serviceaccount:openshift-image-registry:registry",
			},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAImageRegistryOperatorPolicy"},
			Description:       "S3 access for the internal container image registry",
		},
		{
			Name:              "network-config",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-cloud-network-config-controller:cloud-credentials"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSACloudNetworkConfigOperatorPolicy"},
			Description:       "Manages ENIs and cloud networking configuration",
		},
		{
			Name:              "control-plane-operator",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:kube-system:control-plane-operator"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAControlPlaneOperatorPolicy"},
			Description:       "Control plane operator managing hosted cluster lifecycle",
		},
		{
			Name:              "node-pool-management",
			Kind:              public.OperatorRoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:kube-system:capa-controller-manager"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSANodePoolManagementPolicy"},
			Description:       "Manages worker node pools",
		},
		{
			Name: "ROSA-Worker-Role",
			ManagedPolicyArns: []string{
				"arn:aws:iam::aws:policy/service-role/ROSAWorkerInstancePolicy",
				"arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore",
			},
			Description: "IAM role for hosted cluster worker node EC2 instances",
			Kind:        public.OperatorRoleKindWorker,
		},
	}
}
