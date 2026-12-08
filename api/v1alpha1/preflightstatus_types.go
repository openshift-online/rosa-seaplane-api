/*
Copyright 2026.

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

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// PreflightPhase summarizes a preflight run.
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed;Retrying
type PreflightPhase string

const (
	PreflightPhasePending   PreflightPhase = "Pending"
	PreflightPhaseRunning   PreflightPhase = "Running"
	PreflightPhaseSucceeded PreflightPhase = "Succeeded"
	PreflightPhaseFailed    PreflightPhase = "Failed"
	PreflightPhaseRetrying  PreflightPhase = "Retrying"
)

// PreflightCheckStatus is the latest result for one preflight check.
type PreflightCheckStatus struct {
	// Name identifies the preflight check.
	Name string `json:"name"`

	// Status is True when the check passed, False when it failed, or Unknown
	// when the check could not be completed.
	// +kubebuilder:validation:Enum=True;False;Unknown
	Status metav1.ConditionStatus `json:"status"`

	// Reason is a machine-readable explanation of the result.
	Reason string `json:"reason"`

	// Message is a sanitized human-readable explanation of the result.
	// +optional
	Message string `json:"message,omitempty"`

	// LastCheckTime is when this check was last evaluated.
	LastCheckTime metav1.Time `json:"lastCheckTime"`
}

// PreflightStatus contains the customer-visible summary of the latest preflight
// run. It is shared by Cluster.status and the operator's internal
// PreflightResource status.
type PreflightStatus struct {
	// Phase summarizes the latest preflight run.
	// +optional
	Phase PreflightPhase `json:"phase,omitempty"`

	// Checks contains the latest result for each configured preflight check.
	// +optional
	Checks []PreflightCheckStatus `json:"checks,omitempty"`

	// LastRunTime is when the operator last completed a preflight run.
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`
}
