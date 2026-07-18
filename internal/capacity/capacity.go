// Package capacity implements the advisory pre-admission capacity check: an
// approximation of whether a gang's estimated footprint currently fits into
// the cluster's free allocatable resources.
//
// The check is deliberately coarse. It compares sums, not placements: it
// does not bin-pack members onto nodes, it ignores affinity, taints the
// members might not tolerate, topology spread, and fragmentation, and it
// races with every other actor placing pods. It exists to avoid the worst
// outcome — releasing a whole gang into a cluster that obviously cannot hold
// it, where the members then occupy resources as Pending-but-scheduled
// workloads is impossible and other gangs are starved. Callers must treat a
// "fits" answer as advisory, never as a reservation.
package capacity

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Result is the verdict of a capacity check.
type Result struct {
	// Fits is true when the estimated demand fits into free capacity.
	Fits bool
	// Message explains a negative verdict, naming the first resource that
	// does not fit.
	Message string
}

// Check reports whether count pods of the given per-pod estimate fit into
// the cluster's free allocatable capacity: for every resource named in the
// estimate, sum(allocatable over schedulable nodes) minus sum(requests of
// scheduled, non-terminal pods) must be at least estimate x count.
func Check(ctx context.Context, c client.Reader, estimate corev1.ResourceList, count int32) (Result, error) {
	var nodes corev1.NodeList
	if err := c.List(ctx, &nodes); err != nil {
		return Result{}, fmt.Errorf("listing nodes: %w", err)
	}

	countable := map[string]bool{}
	free := map[corev1.ResourceName]int64{}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if !schedulable(node) {
			continue
		}
		countable[node.Name] = true
		for name := range estimate {
			if alloc, ok := node.Status.Allocatable[name]; ok {
				free[name] += alloc.MilliValue()
			}
		}
	}

	var pods corev1.PodList
	if err := c.List(ctx, &pods); err != nil {
		return Result{}, fmt.Errorf("listing pods: %w", err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !countable[pod.Spec.NodeName] || terminal(pod) {
			continue
		}
		for name, req := range podRequests(pod, estimate) {
			free[name] -= req
		}
	}

	for name, perPod := range estimate {
		need := perPod.MilliValue() * int64(count)
		if free[name] < need {
			return Result{
				Fits: false,
				Message: fmt.Sprintf("insufficient %s: gang needs %s x %d, cluster has %s free",
					name, perPod.String(), count, milliString(free[name])),
			}, nil
		}
	}
	return Result{Fits: true}, nil
}

// schedulable reports whether the node should count toward capacity: not
// cordoned and not repelling pods via NoSchedule/NoExecute taints. Members
// are assumed to tolerate nothing — one more way the check approximates.
func schedulable(node *corev1.Node) bool {
	if node.Spec.Unschedulable {
		return false
	}
	for _, t := range node.Spec.Taints {
		if t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute {
			return false
		}
	}
	return true
}

// terminal reports whether the pod no longer holds its requests.
func terminal(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// podRequests sums the pod's container requests for the resources named in
// the estimate, in milli-units. Init containers and in-place resizes are
// ignored; the kube-scheduler's accounting is finer, and this deliberately
// is not.
func podRequests(pod *corev1.Pod, estimate corev1.ResourceList) map[corev1.ResourceName]int64 {
	out := map[corev1.ResourceName]int64{}
	for _, c := range pod.Spec.Containers {
		for name := range estimate {
			if req, ok := c.Resources.Requests[name]; ok {
				out[name] += req.MilliValue()
			}
		}
	}
	return out
}

// milliString renders a milli-unit quantity human-readably, e.g. 500 -> "0.5".
func milliString(milli int64) string {
	if milli%1000 == 0 {
		return fmt.Sprintf("%d", milli/1000)
	}
	return fmt.Sprintf("%.3f", float64(milli)/1000)
}
