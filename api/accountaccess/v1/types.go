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

// RegisterAWSAccountAccessRequest registers the role after client-side AWS setup succeeds.
// +seaplane:openapi:additional-properties=false
type RegisterAWSAccountAccessRequest struct {
	// Prefix for the derived role name, ending in -HCP-ROSA-Installer-Role.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=40
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_+=,.@-]+$`
	Prefix string `json:"prefix"`
	// IAM path, starting and ending with /; printable ASCII without wildcards.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Path string `json:"path"`
	// ConfigurationRevision is copied from the configuration used to set up the role.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	ConfigurationRevision string `json:"configurationRevision"`
}

// AWSAccountAccessResponse identifies the registered assignment and setup configuration.
type AWSAccountAccessResponse struct {
	// +kubebuilder:validation:Format=uuid
	AssignmentID string `json:"assignmentId"`
	// ResourceVersion is an opaque concurrency token, replaced on each checked database update.
	// +kubebuilder:validation:Format=uuid
	ResourceVersion string `json:"resourceVersion"`
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	ConfigurationRevision string `json:"configurationRevision"`
}

// InstallerRoleConfigResponse contains everything ROSA needs to display, create,
// and tag the installer role.
type InstallerRoleConfigResponse struct {
	// +kubebuilder:validation:Pattern=`^[0-9]{12}$`
	AccountID     string `json:"accountId"`
	EnvironmentID string `json:"environmentId"`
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
	// ConfigurationRevision must be supplied when registering the role after AWS setup.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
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
