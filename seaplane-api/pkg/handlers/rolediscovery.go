package handlers

import (
	"log/slog"
	"net/http"

	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	roleDiscoveryName    = "operator-roles"
	roleDiscoveryVersion = "0.2.0"
)

// RoleDiscoveryHandler serves the read-only role mapping and the
// authenticated account's installer-role setup through Cedar.
type RoleDiscoveryHandler struct {
	logger        *slog.Logger
	authorizer    authz.Resolver
	installerRole *config.InstallerRoleConfig
}

func NewRoleDiscoveryHandler(
	authorizer authz.Resolver,
	installerRole *config.InstallerRoleConfig,
	logger *slog.Logger,
) *RoleDiscoveryHandler {
	return &RoleDiscoveryHandler{
		authorizer:    authorizer,
		installerRole: installerRole,
		logger:        logger,
	}
}

// List handles GET /api/v0/seaplane_discovery/role_policy_mapping — the single
// Cedar-gated discovery endpoint for rosa/tf/capa (PR 1016 path; typed-client
// alias is role_discovery). Returns a list containing the single
// discovery object so bridge-gen List decoding (which expects `items`) succeeds.
func (h *RoleDiscoveryHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	accountID := middleware.GetAccountID(ctx)
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DescribeRoleDiscovery, authz.Resource{
		Kind: authz.RoleDiscovery, ID: roleDiscoveryName, AccountID: accountID,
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
		list := &public.RoleDiscoveryList{
			TypeMeta: metav1.TypeMeta{Kind: "RoleDiscoveryList", APIVersion: "seaplane.io/v1alpha1"},
			Items:    []public.RoleDiscovery{},
		}
		if err := api.Write(w, http.StatusOK, list); err != nil {
			h.logger.Error("failed to write role discovery list response", "error", err)
		}
		return
	}
	obj := buildRoleDiscovery(h.installerRole, accountID)
	list := &public.RoleDiscoveryList{
		TypeMeta: metav1.TypeMeta{Kind: "RoleDiscoveryList", APIVersion: "seaplane.io/v1alpha1"},
		Items:    []public.RoleDiscovery{*obj},
	}
	if err := api.Write(w, http.StatusOK, list); err != nil {
		h.logger.Error("failed to write role discovery list response", "error", err)
	}
}

func buildRoleDiscovery(
	installerRole *config.InstallerRoleConfig,
	accountID string,
) *public.RoleDiscovery {
	roles := embeddedRoles()
	if installerRole != nil {
		roles = append(roles, public.RoleSpec{
			Name:              accountaccess.InstallerRoleSuffix,
			Kind:              public.RoleKindInstaller,
			ManagedPolicyArns: []string{installerRole.InstallerManagedPolicyARN},
			Description:       "Installer role used to enable account access for ROSA",
			InstallerRole:     roleSetupForAccount(*installerRole, accountID),
		})
	}
	return &public.RoleDiscovery{
		TypeMeta: metav1.TypeMeta{Kind: "RoleDiscovery", APIVersion: "seaplane.io/v1alpha1"},
		ObjectMeta: metav1.ObjectMeta{
			Name: roleDiscoveryName,
			// Cluster-scoped singleton — no namespace, no UID/resourceVersion;
			// must not be used for CAS updates.
		},
		Spec: public.RoleDiscoverySpec{
			Version: roleDiscoveryVersion,
			Roles:   roles,
		},
	}
}

// embeddedRoles is the canonical operator and worker role definition set seeded from
// pkg/seaplane/roles.go and the Platform API IAM CFN template. Policy
// references are AWS-managed ARNs; service accounts drive trust-policy
// construction (web-identity for operators, EC2 for the worker role).
func embeddedRoles() []public.RoleSpec {
	return []public.RoleSpec{
		{
			Name:              "ingress",
			Kind:              public.RoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-ingress-operator:ingress-operator"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAIngressOperatorPolicy"},
			Description:       "Manages AWS ELBs/NLBs for OpenShift routes",
		},
		{
			Name:              "cloud-controller-manager",
			Kind:              public.RoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:kube-system:kube-controller-manager"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAKubeControllerPolicy"},
			Description:       "Manages load balancers and node lifecycle",
		},
		{
			Name:              "ebs-csi",
			Kind:              public.RoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-cluster-csi-drivers:aws-ebs-csi-driver-controller-sa"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAAmazonEBSCSIDriverOperatorPolicy"},
			Description:       "Creates and attaches EBS volumes",
		},
		{
			Name: "image-registry",
			Kind: public.RoleKindOperatorRole,
			ServiceAccounts: []string{
				"system:serviceaccount:openshift-image-registry:cluster-image-registry-operator",
				"system:serviceaccount:openshift-image-registry:registry",
			},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAImageRegistryOperatorPolicy"},
			Description:       "S3 access for the internal container image registry",
		},
		{
			Name:              "network-config",
			Kind:              public.RoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:openshift-cloud-network-config-controller:cloud-credentials"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSACloudNetworkConfigOperatorPolicy"},
			Description:       "Manages ENIs and cloud networking configuration",
		},
		{
			Name:              "control-plane-operator",
			Kind:              public.RoleKindOperatorRole,
			ServiceAccounts:   []string{"system:serviceaccount:kube-system:control-plane-operator"},
			ManagedPolicyArns: []string{"arn:aws:iam::aws:policy/service-role/ROSAControlPlaneOperatorPolicy"},
			Description:       "Control plane operator managing hosted cluster lifecycle",
		},
		{
			Name:              "node-pool-management",
			Kind:              public.RoleKindOperatorRole,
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
			Kind:        public.RoleKindWorker,
		},
	}
}

func roleSetupForAccount(cfg config.InstallerRoleConfig, accountID string) *public.InstallerRoleConfiguration {
	setup := installerRoleConfigurationForAccount(cfg, accountID)
	return &setup
}
