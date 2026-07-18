package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	schedulingv1alpha1 "github.com/rbumg/gangway/api/v1alpha1"
)

var baseTime = time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatalf("add client-go scheme: %v", err)
	}
	if err := schedulingv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("add scheduling scheme: %v", err)
	}
	return s
}

type harness struct {
	r   *GangReconciler
	cl  client.Client
	now time.Time
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	return newHarnessWithInterceptors(t, interceptor.Funcs{}, objs...)
}

func newHarnessWithInterceptors(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) *harness {
	t.Helper()
	cl := fake.NewClientBuilder().
		WithScheme(newScheme(t)).
		WithObjects(objs...).
		WithStatusSubresource(&schedulingv1alpha1.Gang{}).
		WithInterceptorFuncs(funcs).
		Build()
	h := &harness{cl: cl, now: baseTime}
	h.r = &GangReconciler{Client: cl, Scheme: newScheme(t), Now: func() time.Time { return h.now }}
	return h
}

func (h *harness) reconcile(t *testing.T, gangName string) ctrl.Result {
	t.Helper()
	res, err := h.r.Reconcile(context.Background(),
		ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "default", Name: gangName}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func (h *harness) gang(t *testing.T, name string) *schedulingv1alpha1.Gang {
	t.Helper()
	g := &schedulingv1alpha1.Gang{}
	if err := h.cl.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: name}, g); err != nil {
		t.Fatalf("get gang %s: %v", name, err)
	}
	return g
}

func (h *harness) pod(t *testing.T, name string) (*corev1.Pod, bool) {
	t.Helper()
	p := &corev1.Pod{}
	err := h.cl.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: name}, p)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("get pod %s: %v", name, err)
	}
	return p, true
}

func gang(name string, minMember int32, mutate ...func(*schedulingv1alpha1.Gang)) *schedulingv1alpha1.Gang {
	g := &schedulingv1alpha1.Gang{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         "default",
			CreationTimestamp: metav1.NewTime(baseTime.Add(-time.Minute)),
		},
		Spec: schedulingv1alpha1.GangSpec{MinMember: minMember},
	}
	for _, m := range mutate {
		m(g)
	}
	return g
}

func gatedPod(name, gangName string, mutate ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
			Labels:    map[string]string{schedulingv1alpha1.PodGangLabel: gangName},
		},
		Spec: corev1.PodSpec{
			SchedulingGates: []corev1.PodSchedulingGate{{Name: schedulingv1alpha1.PodSchedulingGate}},
			Containers:      []corev1.Container{{Name: "worker", Image: "trainer"}},
		},
	}
	for _, m := range mutate {
		m(p)
	}
	return p
}

func condition(t *testing.T, g *schedulingv1alpha1.Gang) *metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(g.Status.Conditions, schedulingv1alpha1.ConditionAdmitted)
	if c == nil {
		t.Fatalf("gang %s has no Admitted condition: %+v", g.Name, g.Status)
	}
	return c
}

func TestBelowQuorumKeepsPodsGated(t *testing.T) {
	h := newHarness(t, gang("train", 3), gatedPod("w0", "train"), gatedPod("w1", "train"))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangPending {
		t.Fatalf("expected Pending, got %s", g.Status.Phase)
	}
	if g.Status.GatedPods != 2 {
		t.Fatalf("expected 2 gated pods in status, got %d", g.Status.GatedPods)
	}
	if c := condition(t, g); c.Status != metav1.ConditionFalse || c.Reason != schedulingv1alpha1.ReasonWaitingForQuorum {
		t.Fatalf("expected Admitted=False/WaitingForQuorum, got %+v", c)
	}
	for _, name := range []string{"w0", "w1"} {
		p, _ := h.pod(t, name)
		if !hasGate(p) {
			t.Fatalf("pod %s lost its gate below quorum", name)
		}
	}
}

func TestQuorumReleasesAllGates(t *testing.T) {
	h := newHarness(t, gang("train", 3),
		gatedPod("w0", "train"), gatedPod("w1", "train"), gatedPod("w2", "train"))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangReady {
		t.Fatalf("expected Ready, got %s", g.Status.Phase)
	}
	if g.Status.AdmittedAt == nil {
		t.Fatal("expected admittedAt to be set")
	}
	if g.Status.GatedPods != 0 {
		t.Fatalf("expected 0 gated pods after admission, got %d", g.Status.GatedPods)
	}
	if c := condition(t, g); c.Status != metav1.ConditionTrue || c.Reason != schedulingv1alpha1.ReasonQuorumReached {
		t.Fatalf("expected Admitted=True/QuorumReached, got %+v", c)
	}
	for _, name := range []string{"w0", "w1", "w2"} {
		p, _ := h.pod(t, name)
		if hasGate(p) {
			t.Fatalf("pod %s still gated after admission", name)
		}
	}
}

func TestNonMemberPodsUntouched(t *testing.T) {
	other := gatedPod("other0", "other-gang")
	h := newHarness(t, gang("train", 1), gatedPod("w0", "train"), other)
	h.reconcile(t, "train")

	p, _ := h.pod(t, "other0")
	if !hasGate(p) {
		t.Fatal("pod of a different gang lost its gate")
	}
}

func withEstimate(cpu, gpus string) func(*schedulingv1alpha1.Gang) {
	return func(g *schedulingv1alpha1.Gang) {
		g.Spec.ResourceEstimate = corev1.ResourceList{}
		if cpu != "" {
			g.Spec.ResourceEstimate[corev1.ResourceCPU] = resource.MustParse(cpu)
		}
		if gpus != "" {
			g.Spec.ResourceEstimate["nvidia.com/gpu"] = resource.MustParse(gpus)
		}
	}
}

func gpuNode(name string, gpus string) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse(gpus)},
		},
	}
}

func TestInsufficientCapacityBlocksAdmission(t *testing.T) {
	// Quorum is reached, but the cluster has 2 free GPUs and the gang wants 4.
	occupant := gatedPod("occupant", "unrelated", func(p *corev1.Pod) {
		p.Labels = nil
		p.Spec.SchedulingGates = nil
		p.Spec.NodeName = "n1"
		p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("2")}
		p.Status.Phase = corev1.PodRunning
	})
	h := newHarness(t, gang("train", 4, withEstimate("", "1")), gpuNode("n1", "4"), occupant,
		gatedPod("w0", "train"), gatedPod("w1", "train"), gatedPod("w2", "train"), gatedPod("w3", "train"))
	res := h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangPending {
		t.Fatalf("expected Pending, got %s", g.Status.Phase)
	}
	if c := condition(t, g); c.Reason != schedulingv1alpha1.ReasonInsufficientCapacity {
		t.Fatalf("expected InsufficientCapacity, got %+v", c)
	}
	if res.RequeueAfter != capacityRequeue {
		t.Fatalf("expected capacity requeue %v, got %v", capacityRequeue, res.RequeueAfter)
	}
	for _, name := range []string{"w0", "w1", "w2", "w3"} {
		p, _ := h.pod(t, name)
		if !hasGate(p) {
			t.Fatalf("pod %s was released despite insufficient capacity", name)
		}
	}
}

func TestCapacityFitsAdmits(t *testing.T) {
	h := newHarness(t, gang("train", 2, withEstimate("", "1")), gpuNode("n1", "4"),
		gatedPod("w0", "train"), gatedPod("w1", "train"))
	h.reconcile(t, "train")

	if g := h.gang(t, "train"); g.Status.Phase != schedulingv1alpha1.GangReady {
		t.Fatalf("expected Ready, got %s: %+v", g.Status.Phase, g.Status.Conditions)
	}
}

// failNodeList makes node listing fail so the capacity check cannot run.
var failNodeList = interceptor.Funcs{
	List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if _, ok := list.(*corev1.NodeList); ok {
			return errors.New("nodes are on strike")
		}
		return c.List(ctx, list, opts...)
	},
}

func TestUnansweredCapacityCheckAdmitsPermissively(t *testing.T) {
	h := newHarnessWithInterceptors(t, failNodeList,
		gang("train", 1, withEstimate("1", "")), gatedPod("w0", "train"))
	h.reconcile(t, "train")

	if g := h.gang(t, "train"); g.Status.Phase != schedulingv1alpha1.GangReady {
		t.Fatalf("expected permissive admission, got %s", g.Status.Phase)
	}
}

func TestUnansweredCapacityCheckBlocksInStrictMode(t *testing.T) {
	h := newHarnessWithInterceptors(t, failNodeList,
		gang("train", 1, withEstimate("1", "")), gatedPod("w0", "train"))
	h.r.StrictCapacity = true
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangPending {
		t.Fatalf("expected Pending in strict mode, got %s", g.Status.Phase)
	}
	if c := condition(t, g); c.Reason != schedulingv1alpha1.ReasonCapacityCheckFailed {
		t.Fatalf("expected CapacityCheckFailed, got %+v", c)
	}
}

func withTimeout(seconds int32, policy schedulingv1alpha1.TimeoutPolicy) func(*schedulingv1alpha1.Gang) {
	return func(g *schedulingv1alpha1.Gang) {
		g.Spec.TimeoutSeconds = seconds
		g.Spec.TimeoutPolicy = policy
	}
}

func TestRequeuesForPendingTimeout(t *testing.T) {
	// Created a minute ago with a 5-minute timeout: wake up in 4 minutes.
	h := newHarness(t, gang("train", 3, withTimeout(300, schedulingv1alpha1.TimeoutKeep)),
		gatedPod("w0", "train"))
	res := h.reconcile(t, "train")
	if want := 4 * time.Minute; res.RequeueAfter != want {
		t.Fatalf("expected requeue in %v, got %v", want, res.RequeueAfter)
	}
}

func TestTimeoutKeepLeavesPodsGated(t *testing.T) {
	h := newHarness(t, gang("train", 3, withTimeout(30, schedulingv1alpha1.TimeoutKeep)),
		gatedPod("w0", "train"))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangTimedOut {
		t.Fatalf("expected TimedOut, got %s", g.Status.Phase)
	}
	if c := condition(t, g); c.Reason != schedulingv1alpha1.ReasonTimedOut {
		t.Fatalf("expected TimedOut reason, got %+v", c)
	}
	if p, _ := h.pod(t, "w0"); !hasGate(p) {
		t.Fatal("expected pod to stay gated under Keep policy")
	}
}

func TestTimeoutDeleteRemovesPods(t *testing.T) {
	h := newHarness(t, gang("train", 3, withTimeout(30, schedulingv1alpha1.TimeoutDelete)),
		gatedPod("w0", "train"), gatedPod("w1", "train"))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangTimedOut {
		t.Fatalf("expected TimedOut, got %s", g.Status.Phase)
	}
	for _, name := range []string{"w0", "w1"} {
		if _, found := h.pod(t, name); found {
			t.Fatalf("expected pod %s to be deleted under Delete policy", name)
		}
	}
}

func TestTimeoutReleaseStripsGates(t *testing.T) {
	h := newHarness(t, gang("train", 3, withTimeout(30, schedulingv1alpha1.TimeoutRelease)),
		gatedPod("w0", "train"))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	if g.Status.Phase != schedulingv1alpha1.GangReleased {
		t.Fatalf("expected Released, got %s", g.Status.Phase)
	}
	if c := condition(t, g); c.Reason != schedulingv1alpha1.ReasonReleased {
		t.Fatalf("expected Released reason, got %+v", c)
	}
	if p, _ := h.pod(t, "w0"); hasGate(p) {
		t.Fatal("expected gate stripped under Release policy")
	}
}

func TestQuorumWinsOverSimultaneousTimeout(t *testing.T) {
	h := newHarness(t, gang("train", 1, withTimeout(30, schedulingv1alpha1.TimeoutDelete)),
		gatedPod("w0", "train"))
	h.reconcile(t, "train")

	if g := h.gang(t, "train"); g.Status.Phase != schedulingv1alpha1.GangReady {
		t.Fatalf("expected quorum admission to win over timeout, got %s", g.Status.Phase)
	}
}

func TestStragglerReleasedAfterReady(t *testing.T) {
	admitted := gang("train", 3, func(g *schedulingv1alpha1.Gang) {
		g.Status.Phase = schedulingv1alpha1.GangReady
	})
	// A member restarted after admission: the webhook gated it again.
	h := newHarness(t, admitted, gatedPod("w2-restarted", "train"))
	h.reconcile(t, "train")

	if p, _ := h.pod(t, "w2-restarted"); hasGate(p) {
		t.Fatal("expected straggler of a Ready gang to be released immediately")
	}
	if g := h.gang(t, "train"); g.Status.Phase != schedulingv1alpha1.GangReady || g.Status.GatedPods != 0 {
		t.Fatalf("expected Ready with 0 gated pods, got %s/%d", g.Status.Phase, g.Status.GatedPods)
	}
}

func TestTimedOutGangLeavesNewPodsGated(t *testing.T) {
	timedOut := gang("train", 3, func(g *schedulingv1alpha1.Gang) {
		g.Status.Phase = schedulingv1alpha1.GangTimedOut
	})
	h := newHarness(t, timedOut, gatedPod("w0-recreated", "train"))
	h.reconcile(t, "train")

	if p, _ := h.pod(t, "w0-recreated"); !hasGate(p) {
		t.Fatal("expected pods of a TimedOut gang to stay gated")
	}
}

func TestFinalizerReleasesGatesOnDelete(t *testing.T) {
	doomed := gang("train", 3, func(g *schedulingv1alpha1.Gang) {
		g.Finalizers = []string{Finalizer}
		now := metav1.NewTime(baseTime)
		g.DeletionTimestamp = &now
	})
	h := newHarness(t, doomed, gatedPod("w0", "train"))
	h.reconcile(t, "train")

	if p, _ := h.pod(t, "w0"); hasGate(p) {
		t.Fatal("expected gate stripped when the gang is deleted")
	}
	g := &schedulingv1alpha1.Gang{}
	err := h.cl.Get(context.Background(), types.NamespacedName{Namespace: "default", Name: "train"}, g)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected gang to be gone after finalizer removal, got %v", err)
	}
}

func TestFinalizerAddedOnFirstReconcile(t *testing.T) {
	h := newHarness(t, gang("train", 3))
	h.reconcile(t, "train")

	g := h.gang(t, "train")
	found := false
	for _, f := range g.Finalizers {
		if f == Finalizer {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected finalizer on gang, got %v", g.Finalizers)
	}
}
