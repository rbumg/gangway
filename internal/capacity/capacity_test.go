package capacity

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const gpu = corev1.ResourceName("nvidia.com/gpu")

func node(name string, alloc corev1.ResourceList, mutate ...func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status:     corev1.NodeStatus{Allocatable: alloc},
	}
	for _, m := range mutate {
		m(n)
	}
	return n
}

func runningPod(name, nodeName string, req corev1.ResourceList) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.PodSpec{
			NodeName: nodeName,
			Containers: []corev1.Container{{
				Name:      "c",
				Resources: corev1.ResourceRequirements{Requests: req},
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(objs...).Build()
}

func rl(cpu, gpus string) corev1.ResourceList {
	out := corev1.ResourceList{}
	if cpu != "" {
		out[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	if gpus != "" {
		out[gpu] = resource.MustParse(gpus)
	}
	return out
}

func TestFitsWithFreeCapacity(t *testing.T) {
	c := newClient(t, node("n1", rl("16", "8")), node("n2", rl("16", "8")))
	res, err := Check(context.Background(), c, rl("2", "1"), 16)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.Fits {
		t.Fatalf("expected fit, got %q", res.Message)
	}
}

func TestRejectsWhenRequestsConsumeCapacity(t *testing.T) {
	c := newClient(t,
		node("n1", rl("16", "8")),
		node("n2", rl("16", "8")),
		// 8 of the 16 GPUs are already held by a running workload.
		runningPod("other-a", "n1", rl("4", "4")),
		runningPod("other-b", "n2", rl("4", "4")),
	)
	res, err := Check(context.Background(), c, rl("1", "1"), 16)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if res.Fits {
		t.Fatal("expected rejection: only 8 of 16 needed GPUs are free")
	}
	if !strings.Contains(res.Message, string(gpu)) {
		t.Fatalf("expected message to name the GPU resource, got %q", res.Message)
	}
}

func TestIgnoresUnschedulableAndTaintedNodes(t *testing.T) {
	c := newClient(t,
		node("cordoned", rl("16", "8"), func(n *corev1.Node) { n.Spec.Unschedulable = true }),
		node("tainted", rl("16", "8"), func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "gpu-maintenance", Effect: corev1.TaintEffectNoSchedule}}
		}),
		node("usable", rl("16", "8")),
	)
	res, err := Check(context.Background(), c, rl("", "1"), 9)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if res.Fits {
		t.Fatal("expected rejection: only the usable node's 8 GPUs count")
	}
}

func TestIgnoresTerminalAndUnscheduledPods(t *testing.T) {
	done := runningPod("done", "n1", rl("", "8"))
	done.Status.Phase = corev1.PodSucceeded
	waiting := runningPod("waiting", "", rl("", "8")) // not scheduled: holds nothing
	c := newClient(t, node("n1", rl("16", "8")), done, waiting)
	res, err := Check(context.Background(), c, rl("", "1"), 8)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.Fits {
		t.Fatalf("expected fit: terminal and unscheduled pods hold no capacity, got %q", res.Message)
	}
}
