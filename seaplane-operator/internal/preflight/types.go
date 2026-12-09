package preflight

import (
	"github.com/google/uuid"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

var (
	SchemeGroupVersion = schema.GroupVersion{Group: "operator.seaplane.io", Version: "v1alpha1"}
	SchemeBuilder      = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme        = SchemeBuilder.AddToScheme
)

var currentRunID = uuid.NewString()

// CurrentRunID identifies this operator process for both preflight and admission.
func CurrentRunID() string { return currentRunID }

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemeGroupVersion, &PreflightResource{}, &PreflightResourceList{})
	metav1.AddToGroupVersion(scheme, SchemeGroupVersion)
	return nil
}

// Phase summarizes internal execution state for a PreflightResource.
type Phase string

const (
	PhasePending   Phase = "Pending"
	PhaseRunning   Phase = "Running"
	PhaseSucceeded Phase = "Succeeded"
	PhaseFailed    Phase = "Failed"
	PhaseRetrying  Phase = "Retrying"
)

const (
	CheckInstallerRoleAssociation = "InstallerRoleAssociation"
	CheckAssumeInstallerRole      = "AssumeInstallerRole"
)

// TargetReference identifies the exact Cluster generation this preflight serves.
type TargetReference struct {
	APIVersion string    `json:"apiVersion"`
	Kind       string    `json:"kind"`
	Namespace  string    `json:"namespace"`
	Name       string    `json:"name"`
	UID        types.UID `json:"uid"`
}

// AssociationSnapshot is the account-access input resolved by the target owner.
// The preflight worker consumes this snapshot and does not reread DynamoDB.
type AssociationSnapshot struct {
	ReadStatus  metav1.ConditionStatus     `json:"readStatus"`
	ReadReason  string                     `json:"readReason,omitempty"`
	ReadMessage string                     `json:"readMessage,omitempty"`
	Association seaplanecommon.Association `json:"association,omitempty"`
}

// PreflightResourceSpec is operator-owned desired input for validating its Cluster target.
type PreflightResourceSpec struct {
	Target                   TargetReference     `json:"target"`
	TargetGeneration         int64               `json:"targetGeneration"`
	AccountID                string              `json:"accountId"`
	Association              AssociationSnapshot `json:"association"`
	ConfigurationFingerprint string              `json:"configurationFingerprint,omitempty"`
	Policy                   Policy              `json:"policy"`
}

// CheckStatus is the internal result for a preflight check, including the
// timestamp used by the level-triggered scheduler.
type CheckStatus struct {
	Name             string                 `json:"name"`
	Status           metav1.ConditionStatus `json:"status"`
	Reason           string                 `json:"reason"`
	Message          string                 `json:"message,omitempty"`
	LastCheckTime    metav1.Time            `json:"lastCheckTime"`
	InputFingerprint string                 `json:"inputFingerprint,omitempty"`
}

type PreflightResourceStatus struct {
	Phase                            Phase         `json:"phase,omitempty"`
	Checks                           []CheckStatus `json:"checks,omitempty"`
	LastRunTime                      *metav1.Time  `json:"lastRunTime,omitempty"`
	InputFingerprint                 string        `json:"inputFingerprint,omitempty"`
	RunID                            string        `json:"runId,omitempty"`
	AttemptID                        string        `json:"attemptId,omitempty"`
	ObservedGeneration               int64         `json:"observedGeneration,omitempty"`
	ObservedTargetGeneration         int64         `json:"observedTargetGeneration,omitempty"`
	ObservedConfigurationFingerprint string        `json:"observedConfigurationFingerprint,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status

// PreflightResource is internal operator state; it is not part of customer REST
// routes, public OpenAPI, or generated client SDKs.
type PreflightResource struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              PreflightResourceSpec   `json:"spec"`
	Status            PreflightResourceStatus `json:"status,omitzero"`
}

func (in *PreflightResource) DeepCopyInto(out *PreflightResource) {
	*out = *in
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	if in.Spec.Policy.Checks != nil {
		out.Spec.Policy.Checks = append([]CheckPolicy(nil), in.Spec.Policy.Checks...)
	}
	if in.Status.Checks != nil {
		out.Status.Checks = append([]CheckStatus(nil), in.Status.Checks...)
		for i := range in.Status.Checks {
			in.Status.Checks[i].LastCheckTime.DeepCopyInto(&out.Status.Checks[i].LastCheckTime)
		}
	}
	if in.Status.LastRunTime != nil {
		out.Status.LastRunTime = in.Status.LastRunTime.DeepCopy()
	}
}

func (in *PreflightResource) DeepCopy() *PreflightResource {
	if in == nil {
		return nil
	}
	out := new(PreflightResource)
	in.DeepCopyInto(out)
	return out
}

func (in *PreflightResource) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}

// +kubebuilder:object:root=true

type PreflightResourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PreflightResource `json:"items"`
}

func (in *PreflightResourceList) DeepCopyInto(out *PreflightResourceList) {
	*out = *in
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]PreflightResource, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

func (in *PreflightResourceList) DeepCopy() *PreflightResourceList {
	if in == nil {
		return nil
	}
	out := new(PreflightResourceList)
	in.DeepCopyInto(out)
	return out
}

func (in *PreflightResourceList) DeepCopyObject() runtime.Object {
	return in.DeepCopy()
}
