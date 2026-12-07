package accountaccess

import (
	"encoding/json"
	"regexp"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

var (
	ErrInvalidInput  = seaplanecommon.ErrInvalidInput
	ErrConflict      = seaplanecommon.ErrConflict
	ErrSetupRequired = seaplanecommon.ErrSetupRequired
	ErrNotFound      = seaplanecommon.ErrNotFound
	ErrCorruptRecord = seaplanecommon.ErrCorruptRecord
	accountPattern   = regexp.MustCompile(`^[0-9]{12}$`)
)

const InstallerRoleSuffix = seaplanecommon.InstallerRoleSuffix

// AWSAccountAccess is an environment/account association, not a Kubernetes resource.
type AWSAccountAccess struct {
	AssignmentID          string      `json:"assignmentId"`
	CreatedAt             metav1.Time `json:"createdAt,omitzero"`
	ResourceVersion       string      `json:"resourceVersion"`
	AccountID             string      `json:"accountId"`
	EnvironmentID         string      `json:"environmentId"`
	Prefix                string      `json:"prefix"`
	Path                  string      `json:"path"`
	InstallerRoleARN      string      `json:"installerRoleArn"`
	ConfigurationRevision string      `json:"configurationRevision"`
}

// DeriveRole validates the customer-selected name/path and binds the role to an
// independently verified owner. Neither role ARN nor ExternalId is customer input.
func DeriveRole(account, prefix, path string) (string, string, error) {
	return seaplanecommon.DeriveRole(account, prefix, path)
}

// Validate binds every read and AWS operation to the deployment and verified owner.
func (r AWSAccountAccess) Validate(environment, account string) error {
	return r.common().Validate(environment, account)
}

func ValidVersion(value string) bool {
	return seaplanecommon.ValidVersion(value)
}

func ValidConfigurationRevision(value string) bool {
	return seaplanecommon.ValidConfigurationRevision(value)
}

func (r AWSAccountAccess) common() seaplanecommon.Association {
	return seaplanecommon.Association{
		AssignmentID: r.AssignmentID, ResourceVersion: r.ResourceVersion,
		AccountID: r.AccountID, EnvironmentID: r.EnvironmentID, Prefix: r.Prefix,
		Path: r.Path, InstallerRoleARN: r.InstallerRoleARN,
		ConfigurationRevision: r.ConfigurationRevision,
	}
}

// Resource projects the DynamoDB record into the public Kubernetes-shaped resource.
func (r AWSAccountAccess) Resource() *public.AWSAccountAssociation {
	return &public.AWSAccountAssociation{
		TypeMeta:   metav1.TypeMeta{APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(), Kind: "AWSAccountAssociation"},
		ObjectMeta: metav1.ObjectMeta{Name: seaplanev1alpha1.AWSAccountAssociationName, Namespace: "account-" + r.AccountID, UID: types.UID(r.AssignmentID), ResourceVersion: r.ResourceVersion, CreationTimestamp: r.CreatedAt},
		Spec:       public.AWSAccountAssociationSpec{Prefix: r.Prefix, Path: r.Path, ConfigurationRevision: r.ConfigurationRevision},
		Status:     public.AWSAccountAssociationStatus{AccountID: r.AccountID, EnvironmentID: r.EnvironmentID, InstallerRoleARN: r.InstallerRoleARN},
	}
}

// RequiredTags identifies a shared managed role, without exclusive environment ownership.
func RequiredTags() map[string]string {
	return seaplanecommon.RequiredTags()
}

// ConfigurationRevision is stable across regions and YAML formatting. It includes
// the environment and table location as well as all approved IAM configuration.
func ConfigurationRevision(cfg config.InstallerRoleConfig) string {
	return seaplanecommon.ConfigurationRevision(cfg)
}

func RoleName(r AWSAccountAccess) string { return seaplanecommon.RoleName(r.common()) }

// TrustPolicy returns the complete initial trust, or the statement to merge into
// compatible existing trust. Existing statements for other environments survive.
func TrustPolicy(jump, account string) json.RawMessage {
	return seaplanecommon.TrustPolicy(jump, account)
}

func recordKey(environment, account string) string {
	return seaplanecommon.AssociationPartitionKey(environment, account)
}
