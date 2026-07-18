// Package webhook contains the mutating admission webhook that injects the
// gang scheduling gate into member pods at CREATE.
package webhook

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	schedulingv1alpha1 "github.com/rbumg/gangway/api/v1alpha1"
)

// +kubebuilder:webhook:path=/mutate--v1-pod,mutating=true,failurePolicy=Ignore,sideEffects=None,groups="",resources=pods,verbs=create,versions=v1,name=gate-pods.scheduling.rbumg.dev,admissionReviewVersions=v1

// PodGater injects the gang scheduling gate into pods that declare gang
// membership via the scheduling.rbumg.dev/gang label. Gated pods are parked
// before the kube-scheduler ever considers them; the controller removes the
// gate once the whole gang can go.
//
// The webhook is deliberately stateless: it does not look the Gang up. A pod
// labeled for a gang that does not exist yet is still gated — creating the
// Gang before or after its pods both work. Pods created for an
// already-admitted gang are gated here too and released immediately by the
// controller (the straggler path), keeping admission logic in one place.
type PodGater struct{}

// Default implements admission.Defaulter for corev1.Pod.
func (g *PodGater) Default(ctx context.Context, pod *corev1.Pod) error {
	if pod.Labels[schedulingv1alpha1.PodGangLabel] == "" {
		return nil
	}
	// Scheduling gates are only valid on pods that have not been assigned a
	// node. A pod created with spec.nodeName set bypasses the scheduler
	// entirely, so gating it would be both invalid and pointless.
	if pod.Spec.NodeName != "" {
		return nil
	}
	for _, gate := range pod.Spec.SchedulingGates {
		if gate.Name == schedulingv1alpha1.PodSchedulingGate {
			return nil
		}
	}
	pod.Spec.SchedulingGates = append(pod.Spec.SchedulingGates, corev1.PodSchedulingGate{
		Name: schedulingv1alpha1.PodSchedulingGate,
	})
	logf.FromContext(ctx).V(1).Info("injected gang scheduling gate",
		"pod", pod.Name, "gang", pod.Labels[schedulingv1alpha1.PodGangLabel])
	return nil
}

// SetupWithManager registers the webhook with the manager's webhook server.
func (g *PodGater) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &corev1.Pod{}).
		WithDefaulter(g).
		Complete()
}
