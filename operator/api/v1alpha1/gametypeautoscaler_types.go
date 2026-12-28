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

type PolicyStrategy string
type SyncStrategy string

var validPolicyStrategies = map[PolicyStrategy]struct{}{
	Webhook: {},
	// Add new strategies here as needed
}
var validSyncStrategy = map[SyncStrategy]struct{}{
	FixedInterval: {},
	// Add new strategies here as needed
}

var (
	Webhook PolicyStrategy = "webhook"

	FixedInterval SyncStrategy = "fixedinterval"
)

//The following structs handle the policy of how to sync

type AutoscalePolicy struct {
	// +kubebuilder:validation:Enum=webhook
	Type                  PolicyStrategy        `json:"type"`
	WebhookAutoscalerSpec WebhookAutoscalerSpec `json:"webhook"`
}

type WebhookAutoscalerSpec struct {
	// +kubebuilder:validation:Optional
	Url  *string `json:"url,omitempty"`
	Path *string `json:"path"`
	// +kubebuilder:validation:Optional
	Service *Service `json:"service"`
	// How long to wait for the webhook's answer before keeping the current replica count
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=60
	TimeoutSeconds *int32 `json:"timeoutSeconds,omitempty"`
}

type Service struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Port      int    `json:"port"`
}

// Sync handles when to sync
type Sync struct {
	// +kubebuilder:validation:Enum=fixedinterval
	Type SyncStrategy     `json:"type"`
	Time *metav1.Duration `json:"interval"`
}

// GameTypeAutoscalerSpec defines the desired state of GameTypeAutoscaler.
type GameTypeAutoscalerSpec struct {
	GameTypeName    string          `json:"gameTypeName"`
	AutoscalePolicy AutoscalePolicy `json:"policy"`
	Sync            Sync            `json:"sync"`
}

// GameTypeAutoscalerStatus defines the observed state of GameTypeAutoscaler.
type GameTypeAutoscalerStatus struct {
	Conditions         []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
	LastScaleTime      *metav1.Time       `json:"lastScaleTime,omitempty"`
	CurrentReplicas    int32              `json:"currentReplicas"`
	DesiredReplicas    int32              `json:"desiredReplicas"`
	LastScaleReason    string             `json:"lastScaleReason,omitempty"`
	LastDecisionID     string             `json:"lastDecisionId,omitempty"`
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Current",type="integer",JSONPath=".status.currentReplicas"
// +kubebuilder:printcolumn:name="Desired",type="integer",JSONPath=".status.desiredReplicas"
// +kubebuilder:printcolumn:name="LastScaleTime",type="date",JSONPath=".status.lastScaleTime"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// GameTypeAutoscaler is the Schema for the gametypeautoscalers API.
type GameTypeAutoscaler struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of GameTypeAutoscaler
	// +required
	Spec GameTypeAutoscalerSpec `json:"spec"`

	// status defines the observed state of GameTypeAutoscaler
	// +optional
	Status GameTypeAutoscalerStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// GameTypeAutoscalerList contains a list of GameTypeAutoscaler
type GameTypeAutoscalerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []GameTypeAutoscaler `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &GameTypeAutoscaler{}, &GameTypeAutoscalerList{})
		return nil
	})
}
