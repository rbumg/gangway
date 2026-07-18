// Package controller contains the reconciler that admits gangs
// all-or-nothing by removing scheduling gates at quorum.
package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	schedulingv1alpha1 "github.com/rbumg/gangway/api/v1alpha1"
	"github.com/rbumg/gangway/internal/capacity"
)

// GangReconciler admits Gangs: it watches member pods and removes their
// scheduling gates in one pass once minMember of them are waiting and the
// advisory capacity check passes.
type GangReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// StrictCapacity makes a failing (erroring) capacity check block
	// admission instead of admitting anyway. Insufficient capacity blocks in
	// both modes; this flag only decides what an unanswerable check means.
	StrictCapacity bool

	// Now returns the current time; tests replace it. Nil means time.Now.
	Now func() time.Time
}

// now returns the reconciler's notion of the current time.
func (r *GangReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// capacityRequeue is how long to wait before re-running a capacity check
// that blocked admission. Nothing watches node capacity, so this polls.
const capacityRequeue = 15 * time.Second

// +kubebuilder:rbac:groups=scheduling.rbumg.dev,resources=gangs,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=scheduling.rbumg.dev,resources=gangs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch

// Reconcile drives one Gang toward admission.
func (r *GangReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	gang := &schedulingv1alpha1.Gang{}
	if err := r.Get(ctx, req.NamespacedName, gang); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	members, err := r.memberPods(ctx, gang)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("listing member pods: %w", err)
	}
	gated := gatedPods(members)

	switch gang.Status.Phase {
	case schedulingv1alpha1.GangReady, schedulingv1alpha1.GangReleased, schedulingv1alpha1.GangTimedOut:
		return ctrl.Result{}, nil
	}

	if int32(len(gated)) >= gang.Spec.MinMember {
		if res, ok := r.checkCapacity(ctx, gang); !ok {
			result, err := r.stayPending(ctx, gang, len(gated), res.reason, res.message)
			if err == nil {
				result.RequeueAfter = capacityRequeue
			}
			return result, err
		}
		return r.admit(ctx, gang, gated)
	}

	remaining, expired := r.timeoutState(gang)
	if expired {
		return r.timeOut(ctx, gang, gated)
	}
	result, err := r.stayPending(ctx, gang, len(gated), schedulingv1alpha1.ReasonWaitingForQuorum,
		fmt.Sprintf("gang has %d of %d required gated members", len(gated), gang.Spec.MinMember))
	if err == nil && remaining > 0 {
		result.RequeueAfter = remaining
	}
	return result, err
}

// timeoutState reports how long until this gang's timeout, and whether it
// has already expired. A gang without timeoutSeconds never expires. The
// deadline anchors on the Gang's creation, not on its first member pod:
// predictable, and immune to pods flapping.
func (r *GangReconciler) timeoutState(gang *schedulingv1alpha1.Gang) (time.Duration, bool) {
	if gang.Spec.TimeoutSeconds <= 0 {
		return 0, false
	}
	deadline := gang.CreationTimestamp.Add(time.Duration(gang.Spec.TimeoutSeconds) * time.Second)
	remaining := deadline.Sub(r.now())
	return remaining, remaining <= 0
}

// timeOut applies the gang's timeout policy and moves it to a terminal
// phase: TimedOut for Keep and Delete, Released for Release.
func (r *GangReconciler) timeOut(ctx context.Context, gang *schedulingv1alpha1.Gang, gated []corev1.Pod) (ctrl.Result, error) {
	base := fmt.Sprintf("gang did not reach quorum of %d within %ds", gang.Spec.MinMember, gang.Spec.TimeoutSeconds)
	phase := schedulingv1alpha1.GangTimedOut
	reason := schedulingv1alpha1.ReasonTimedOut
	gatedAfter := len(gated)
	var message string

	switch gang.Spec.TimeoutPolicy {
	case schedulingv1alpha1.TimeoutDelete:
		for i := range gated {
			if err := r.Delete(ctx, &gated[i]); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, fmt.Errorf("deleting member pod %s: %w", gated[i].Name, err)
			}
		}
		gatedAfter = 0
		message = fmt.Sprintf("%s; %d gated member pods deleted", base, len(gated))
	case schedulingv1alpha1.TimeoutRelease:
		if _, err := r.releaseMembers(ctx, gated); err != nil {
			return ctrl.Result{}, fmt.Errorf("releasing members on timeout: %w", err)
		}
		phase = schedulingv1alpha1.GangReleased
		reason = schedulingv1alpha1.ReasonReleased
		gatedAfter = 0
		message = fmt.Sprintf("%s; gates removed, members handed to the scheduler individually", base)
	default: // TimeoutKeep
		message = fmt.Sprintf("%s; %d member pods remain gated", base, len(gated))
	}

	log.FromContext(ctx).Info("gang timed out", "policy", gang.Spec.TimeoutPolicy, "phase", phase)
	return ctrl.Result{}, r.patchStatus(ctx, gang, func(st *schedulingv1alpha1.GangStatus) {
		st.Phase = phase
		st.GatedPods = int32(gatedAfter)
		meta.SetStatusCondition(&st.Conditions, metav1.Condition{
			Type:               schedulingv1alpha1.ConditionAdmitted,
			Status:             metav1.ConditionFalse,
			Reason:             reason,
			Message:            message,
			ObservedGeneration: gang.Generation,
		})
	})
}

// admit releases every gated member and marks the gang Ready. Gate removal
// is the point of no return: it happens for all members in this single
// reconcile pass, never for a subset by design.
func (r *GangReconciler) admit(ctx context.Context, gang *schedulingv1alpha1.Gang, gated []corev1.Pod) (ctrl.Result, error) {
	released, err := r.releaseMembers(ctx, gated)
	if err != nil {
		// Partial release: some members are already free. Requeue and keep
		// stripping until the gang converges on fully released.
		return ctrl.Result{}, fmt.Errorf("released %d of %d members: %w", released, len(gated), err)
	}
	log.FromContext(ctx).Info("gang admitted", "members", len(gated), "minMember", gang.Spec.MinMember)

	now := metav1.Now()
	return ctrl.Result{}, r.patchStatus(ctx, gang, func(st *schedulingv1alpha1.GangStatus) {
		st.Phase = schedulingv1alpha1.GangReady
		st.GatedPods = 0
		if st.AdmittedAt == nil {
			st.AdmittedAt = &now
		}
		meta.SetStatusCondition(&st.Conditions, metav1.Condition{
			Type:               schedulingv1alpha1.ConditionAdmitted,
			Status:             metav1.ConditionTrue,
			Reason:             schedulingv1alpha1.ReasonQuorumReached,
			Message:            fmt.Sprintf("%d gated members reached quorum of %d; all gates removed", len(gated), gang.Spec.MinMember),
			ObservedGeneration: gang.Generation,
		})
	})
}

// capacityVerdict is a non-fitting capacity answer, shaped for a condition.
type capacityVerdict struct {
	reason  string
	message string
}

// checkCapacity runs the advisory capacity check for a gang at quorum. It
// returns ok=true when admission may proceed: the estimate fits, no
// estimate is declared, or the check errored while running permissive (the
// default). With StrictCapacity an erroring check blocks admission.
func (r *GangReconciler) checkCapacity(ctx context.Context, gang *schedulingv1alpha1.Gang) (capacityVerdict, bool) {
	if len(gang.Spec.ResourceEstimate) == 0 {
		return capacityVerdict{}, true
	}
	res, err := capacity.Check(ctx, r.Client, gang.Spec.ResourceEstimate, gang.Spec.MinMember)
	if err != nil {
		if r.StrictCapacity {
			return capacityVerdict{
				reason:  schedulingv1alpha1.ReasonCapacityCheckFailed,
				message: fmt.Sprintf("strict capacity mode and the check could not run: %v", err),
			}, false
		}
		log.FromContext(ctx).Error(err, "capacity check failed; admitting permissively")
		return capacityVerdict{}, true
	}
	if !res.Fits {
		return capacityVerdict{
			reason:  schedulingv1alpha1.ReasonInsufficientCapacity,
			message: res.Message,
		}, false
	}
	return capacityVerdict{}, true
}

// stayPending records why the gang is not admitted yet.
func (r *GangReconciler) stayPending(ctx context.Context, gang *schedulingv1alpha1.Gang, gated int, reason, message string) (ctrl.Result, error) {
	return ctrl.Result{}, r.patchStatus(ctx, gang, func(st *schedulingv1alpha1.GangStatus) {
		st.Phase = schedulingv1alpha1.GangPending
		st.GatedPods = int32(gated)
		meta.SetStatusCondition(&st.Conditions, metav1.Condition{
			Type:               schedulingv1alpha1.ConditionAdmitted,
			Status:             metav1.ConditionFalse,
			Reason:             reason,
			Message:            message,
			ObservedGeneration: gang.Generation,
		})
	})
}

// memberPods lists the pods labeled as members of this gang, in its
// namespace.
func (r *GangReconciler) memberPods(ctx context.Context, gang *schedulingv1alpha1.Gang) ([]corev1.Pod, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods,
		client.InNamespace(gang.Namespace),
		client.MatchingLabels{schedulingv1alpha1.PodGangLabel: gang.Name},
	); err != nil {
		return nil, err
	}
	return pods.Items, nil
}

// releaseMembers strips the gang scheduling gate from every given pod that
// still carries it. It keeps going on individual failures so one conflicting
// update does not hold back the rest of the gang, and reports how many pods
// were actually released.
func (r *GangReconciler) releaseMembers(ctx context.Context, pods []corev1.Pod) (int, error) {
	released := 0
	var errs []error
	for i := range pods {
		pod := &pods[i]
		if !removeGate(pod) {
			continue
		}
		if err := r.Update(ctx, pod); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("pod %s: %w", pod.Name, err))
			continue
		}
		released++
	}
	return released, errors.Join(errs...)
}

// patchStatus applies mutate to the gang's status and writes it back only
// when something changed.
func (r *GangReconciler) patchStatus(ctx context.Context, gang *schedulingv1alpha1.Gang, mutate func(*schedulingv1alpha1.GangStatus)) error {
	before := gang.Status.DeepCopy()
	mutate(&gang.Status)
	if statusEqual(before, &gang.Status) {
		return nil
	}
	return r.Status().Update(ctx, gang)
}

// statusEqual compares two statuses ignoring condition transition times for
// otherwise-identical conditions (SetStatusCondition already preserves them).
func statusEqual(a, b *schedulingv1alpha1.GangStatus) bool {
	if a.Phase != b.Phase || a.GatedPods != b.GatedPods || !a.AdmittedAt.Equal(b.AdmittedAt) || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for i := range a.Conditions {
		ac, bc := a.Conditions[i], b.Conditions[i]
		if ac.Type != bc.Type || ac.Status != bc.Status || ac.Reason != bc.Reason ||
			ac.Message != bc.Message || ac.ObservedGeneration != bc.ObservedGeneration {
			return false
		}
	}
	return true
}

// gatedPods filters pods down to those still carrying the gang gate.
func gatedPods(pods []corev1.Pod) []corev1.Pod {
	var out []corev1.Pod
	for _, p := range pods {
		if hasGate(&p) {
			out = append(out, p)
		}
	}
	return out
}

// hasGate reports whether the pod carries the gang scheduling gate.
func hasGate(pod *corev1.Pod) bool {
	for _, g := range pod.Spec.SchedulingGates {
		if g.Name == schedulingv1alpha1.PodSchedulingGate {
			return true
		}
	}
	return false
}

// removeGate strips the gang scheduling gate from the pod in memory,
// reporting whether it was present.
func removeGate(pod *corev1.Pod) bool {
	gates := pod.Spec.SchedulingGates
	for i, g := range gates {
		if g.Name == schedulingv1alpha1.PodSchedulingGate {
			pod.Spec.SchedulingGates = append(gates[:i:i], gates[i+1:]...)
			return true
		}
	}
	return false
}

// mapPodToGang enqueues the gang a pod belongs to, if any.
func (r *GangReconciler) mapPodToGang(_ context.Context, obj client.Object) []reconcile.Request {
	name := obj.GetLabels()[schedulingv1alpha1.PodGangLabel]
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: name}}}
}

// SetupWithManager wires the reconciler to Gang and member-pod events.
func (r *GangReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&schedulingv1alpha1.Gang{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.mapPodToGang)).
		Named("gang").
		Complete(r)
}
