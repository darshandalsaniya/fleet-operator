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

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

type RollbackPolicy string

const (
	RollbackPolicyAuto   RollbackPolicy = "Auto"
	RollbackPolicyManual RollbackPolicy = "Manual"
)

type Wave struct {
	Name string `json:"name"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	Percent int32 `json:"percent"`
}

type HealthGate struct {
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	MaxErrorPercent int32 `json:"maxErrorPercent"`
}

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// FleetUpgradeSpec defines the desired state of FleetUpgrade
type FleetUpgradeSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file
	// The following markers will use OpenAPI v3 schema to validate the value
	// More info: https://book.kubebuilder.io/reference/markers/crd-validation.html

	// +kubebuilder:validation:MinLength=1
	TargetVersion string `json:"targetVersion"`

	Selector metav1.LabelSelector `json:"selector"`

	// +kubebuilder:validation:MinItems=1
	Waves []Wave `json:"waves"`

	// +optional
	BakeTime *metav1.Duration `json:"bakeTime"`

	HealthGate HealthGate `json:"healthGate"`

	// +kubebuilder:validation:Enum=Auto;Manual
	// +kubebuilder:default=Auto
	// +optional
	RollbackPolicy RollbackPolicy `json:"rollbackPolicy,omitempty"`

	// Paused stops the upgrade before the next wave or health gate check when
	// set to true. Has no effect once the upgrade is rolling back or finished.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

type Phase string

const (
	PhasePending     Phase = "Pending"
	PhaseProgressing Phase = "Progressing"
	PhasePaused      Phase = "Paused"
	PhaseSucceeded   Phase = "Succeeded"
	PhaseRollingBack Phase = "RollingBack"
	PhaseFailed      Phase = "Failed"
)

// FleetUpgradeStatus defines the observed state of FleetUpgrade.
type FleetUpgradeStatus struct {
	// INSERT ADDITIONAL STATUS FIELD - define observed state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// For Kubernetes API conventions, see:
	// https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md#typical-status-properties

	// +kubebuilder:validation:Enum=Pending;Progressing;Paused;Succeeded;RollingBack;Failed
	// +optional
	Phase Phase `json:"phase,omitempty"`

	// +optional
	CurrentWave int32 `json:"currentWave,omitempty"`

	// WaveAppliedAt is when the current wave's workloads were all moved to the
	// target version. The bake time counts from here, and it is cleared when the
	// next wave starts.
	// +optional
	WaveAppliedAt *metav1.Time `json:"waveAppliedAt,omitempty"`

	// PreviousImages stores each workload's original first-container image,
	// keyed by "<Kind>/<name>", recorded before its first patch so automatic
	// rollback survives operator restarts.
	// +optional
	PreviousImages map[string]string `json:"previousImages,omitempty"`

	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the FleetUpgrade resource.
	// Each condition has a unique type and reflects the status of a specific aspect of the resource.
	//
	// Standard condition types include:
	// - "Available": the resource is fully functional
	// - "Progressing": the resource is being created or updated
	// - "Degraded": the resource failed to reach or maintain its desired state
	//
	// The status of each condition is one of True, False, or Unknown.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`

// FleetUpgrade is the Schema for the fleetupgrades API
type FleetUpgrade struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of FleetUpgrade
	// +required
	Spec FleetUpgradeSpec `json:"spec"`

	// status defines the observed state of FleetUpgrade
	// +optional
	Status FleetUpgradeStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// FleetUpgradeList contains a list of FleetUpgrade
type FleetUpgradeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []FleetUpgrade `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &FleetUpgrade{}, &FleetUpgradeList{})
		return nil
	})
}
