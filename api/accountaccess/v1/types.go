/*
Copyright (c) 2026 Red Hat, Inc.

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

package v1

import "encoding/json"

// AWSAccountAccessState reports whether the installer role passed AWS validation.
// +kubebuilder:validation:Enum=Pending;Ready
type AWSAccountAccessState string

const (
	AWSAccountAccessPending AWSAccountAccessState = "Pending"
	AWSAccountAccessReady   AWSAccountAccessState = "Ready"
)

// InitializeAWSAccountAccessRequest contains the customer-selected setup values.
// +seaplane:openapi:additional-properties=false
type InitializeAWSAccountAccessRequest struct {
	// Prefix for the derived role name, ending in -HCP-ROSA-Installer-Role.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_+=,.@-]+$`
	Prefix string `json:"prefix"`
	// IAM path, starting and ending with /; printable ASCII without wildcards.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Path string `json:"path"`
}

// AWSAccountAccessResponse is shared by initialization and successful validation.
type AWSAccountAccessResponse struct {
	// +kubebuilder:validation:Format=uuid
	AssignmentID string `json:"assignmentId"`
	// ResourceVersion is an opaque concurrency token, replaced on each checked database update.
	// +kubebuilder:validation:Format=uuid
	ResourceVersion string                `json:"resourceVersion"`
	State           AWSAccountAccessState `json:"state"`
}

// InstallerRoleConfigResponse contains everything ROSA needs to display, create,
// and tag the installer role.
type InstallerRoleConfigResponse struct {
	Assignment AWSAccountAccessResponse `json:"assignment"`
	// +kubebuilder:validation:Pattern=`^[0-9]{12}$`
	AccountID        string `json:"accountId"`
	EnvironmentID    string `json:"environmentId"`
	RoleName         string `json:"roleName"`
	Path             string `json:"path"`
	InstallerRoleARN string `json:"installerRoleArn"`
	// ExternalID is the verified owning AWS account ID.
	ExternalID                string `json:"externalId"`
	JumpRoleARN               string `json:"jumpRoleArn"`
	InstallerManagedPolicyARN string `json:"installerManagedPolicyArn"`
	// TrustPolicy is the initial trust document or current environment's required trust to merge.
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	// +seaplane:openapi:additional-properties=true
	TrustPolicy json.RawMessage `json:"trustPolicy"`
	// RequiredTags contains shared managed/access markers, without exclusive environment ownership.
	RequiredTags map[string]string `json:"requiredTags"`
	// ConfigurationRevision is an opaque version of the approved deployment and IAM configuration.
	ConfigurationRevision string `json:"configurationRevision"`
}

// ValidateAWSAccountAccessRequest identifies the assignment and configuration
// ROSA used to create the role.
// +seaplane:openapi:additional-properties=false
type ValidateAWSAccountAccessRequest struct {
	// +kubebuilder:validation:Format=uuid
	AssignmentID string `json:"assignmentId"`
	// +kubebuilder:validation:Format=uuid
	ResourceVersion string `json:"resourceVersion"`
	// +kubebuilder:validation:MinLength=1
	ConfigurationRevision string `json:"configurationRevision"`
}

type ListVPCsResponse struct {
	Items []VPC `json:"items"`
}

type VPC struct {
	ID        string `json:"id"`
	CIDRBlock string `json:"cidrBlock"`
	IsDefault bool   `json:"isDefault"`
}
