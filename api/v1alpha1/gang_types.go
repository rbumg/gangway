package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Names shared between the webhook, the controller, and workload manifests.
const (
	// PodGangLabel marks a pod as a member of the Gang named by the label
	// value, in the pod's namespace. The mutating webhook keys on it.
	PodGangLabel = "scheduling.rbumg.dev/gang"

	// PodSchedulingGate is the scheduling gate the webhook injects into
	// member pods at CREATE and the controller removes at admission. While
	// present, the kube-scheduler will not consider the pod for binding.
	PodSchedulingGate = "scheduling.rbumg.dev/gang"
)

// GangPhase describes where a Gang is in its lifecycle.
type GangPhase string

const (
	// GangPending indicates the gang has not yet been admitted: fewer than
	// minMember pods are gated, or the capacity pre-check is failing.
	GangPending GangPhase = "Pending"
	// GangReady indicates the gang reached quorum and every member pod had
	// its scheduling gate removed. Pods created later for a Ready gang are
	// released immediately.
	GangReady GangPhase = "Ready"
	// GangReleased indicates the gang timed out with timeoutPolicy Release:
	// gang semantics were abandoned and member pods were handed to the
	// scheduler individually. Terminal.
	GangReleased GangPhase = "Released"
	// GangTimedOut indicates the gang did not reach quorum within
	// timeoutSeconds and timeoutPolicy Keep or Delete was applied. Terminal.
	GangTimedOut GangPhase = "TimedOut"
)

// TimeoutPolicy selects what happens to member pods when a gang stays
// Pending past timeoutSeconds.
type TimeoutPolicy string

const (
	// TimeoutKeep leaves member pods gated. Nothing consumes resources, and
	// an operator (or the owning workload controller, by recreating the
	// Gang) decides what happens next.
	TimeoutKeep TimeoutPolicy = "Keep"
	// TimeoutDelete deletes the member pods. The owning workload controller
	// (Job, StatefulSet) will recreate them; recreated pods are gated again
	// but the gang stays TimedOut, so this effectively parks the workload.
	TimeoutDelete TimeoutPolicy = "Delete"
	// TimeoutRelease strips the scheduling gates and lets the scheduler
	// place members individually, abandoning the all-or-nothing guarantee.
	TimeoutRelease TimeoutPolicy = "Release"
)

// Condition types and reasons surfaced in status.conditions.
const (
	// ConditionAdmitted tracks whether the gang has been admitted.
	ConditionAdmitted = "Admitted"

	ReasonWaitingForQuorum     = "WaitingForQuorum"
	ReasonInsufficientCapacity = "InsufficientCapacity"
	ReasonCapacityCheckFailed  = "CapacityCheckFailed"
	ReasonQuorumReached        = "QuorumReached"
	ReasonTimedOut             = "TimedOut"
	ReasonReleased             = "Released"
)

// GangSpec defines the desired state of a Gang.
type GangSpec struct {
	// MinMember is the number of gated member pods required before any of
	// them is released to the scheduler. Admission is all-or-nothing: below
	// this count every member stays gated; at or above it, every member's
	// gate is removed in one reconcile pass.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	MinMember int32 `json:"minMember"`

	// TimeoutSeconds bounds how long the gang may stay Pending. When it
	// elapses without quorum, TimeoutPolicy is applied and the gang moves to
	// a terminal phase. Zero or unset means wait forever.
	//
	// +optional
	// +kubebuilder:validation:Minimum=0
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`

	// TimeoutPolicy selects what happens to member pods on timeout: Keep
	// them gated, Delete them, or Release them to the scheduler
	// individually. Defaults to Keep.
	//
	// +optional
	// +kubebuilder:default=Keep
	// +kubebuilder:validation:Enum=Keep;Delete;Release
	TimeoutPolicy TimeoutPolicy `json:"timeoutPolicy,omitempty"`

	// ResourceEstimate is the expected resource request of one member pod,
	// for example {cpu: "4", memory: "16Gi", nvidia.com/gpu: "1"}. When set,
	// admission additionally requires that estimate x minMember fits into
	// the cluster's currently free allocatable capacity. The check is
	// advisory: it races with other schedulers and errs permissive unless
	// the manager runs with --strict-capacity. Unset disables the check.
	//
	// +optional
	ResourceEstimate corev1.ResourceList `json:"resourceEstimate,omitempty"`
}

// GangStatus defines the observed state of a Gang.
type GangStatus struct {
	// Phase is a high-level summary: Pending, Ready, Released, TimedOut.
	//
	// +optional
	Phase GangPhase `json:"phase,omitempty"`

	// GatedPods is the number of member pods currently holding the gang
	// scheduling gate.
	//
	// +optional
	GatedPods int32 `json:"gatedPods,omitempty"`

	// AdmittedAt is when the gang reached quorum and gate removal began.
	//
	// +optional
	AdmittedAt *metav1.Time `json:"admittedAt,omitempty"`

	// Conditions describe the admission state in more detail.
	//
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="MinMember",type=integer,JSONPath=`.spec.minMember`
// +kubebuilder:printcolumn:name="Gated",type=integer,JSONPath=`.status.gatedPods`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Gang declares all-or-nothing admission for a group of pods. Pods opt in
// with the scheduling.rbumg.dev/gang label; the webhook gates them at
// CREATE and the controller releases all of them only once minMember are
// waiting and the advisory capacity check passes.
type Gang struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GangSpec   `json:"spec,omitempty"`
	Status GangStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GangList contains a list of Gang.
type GangList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Gang `json:"items"`
}

func init() {
	Register(&Gang{}, &GangList{})
}
