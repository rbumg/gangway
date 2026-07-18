package webhook

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	schedulingv1alpha1 "github.com/rbumg/gangway/api/v1alpha1"
)

func pod(mutate ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: "worker-0", Namespace: "default"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "worker", Image: "trainer"}},
		},
	}
	for _, m := range mutate {
		m(p)
	}
	return p
}

func withGangLabel(name string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Labels = map[string]string{schedulingv1alpha1.PodGangLabel: name}
	}
}

func hasGangGate(p *corev1.Pod) bool {
	for _, g := range p.Spec.SchedulingGates {
		if g.Name == schedulingv1alpha1.PodSchedulingGate {
			return true
		}
	}
	return false
}

func TestDefaultInjectsGateForLabeledPod(t *testing.T) {
	p := pod(withGangLabel("train"))
	if err := (&PodGater{}).Default(context.Background(), p); err != nil {
		t.Fatalf("Default: %v", err)
	}
	if !hasGangGate(p) {
		t.Fatalf("expected gang gate on labeled pod, got %v", p.Spec.SchedulingGates)
	}
}

func TestDefaultIgnoresUnlabeledPod(t *testing.T) {
	p := pod()
	if err := (&PodGater{}).Default(context.Background(), p); err != nil {
		t.Fatalf("Default: %v", err)
	}
	if len(p.Spec.SchedulingGates) != 0 {
		t.Fatalf("expected no gates on unlabeled pod, got %v", p.Spec.SchedulingGates)
	}
}

func TestDefaultIsIdempotent(t *testing.T) {
	p := pod(withGangLabel("train"))
	g := &PodGater{}
	for i := 0; i < 2; i++ {
		if err := g.Default(context.Background(), p); err != nil {
			t.Fatalf("Default: %v", err)
		}
	}
	if len(p.Spec.SchedulingGates) != 1 {
		t.Fatalf("expected exactly one gate after two passes, got %v", p.Spec.SchedulingGates)
	}
}

func TestDefaultSkipsPreBoundPod(t *testing.T) {
	p := pod(withGangLabel("train"), func(p *corev1.Pod) { p.Spec.NodeName = "node-1" })
	if err := (&PodGater{}).Default(context.Background(), p); err != nil {
		t.Fatalf("Default: %v", err)
	}
	if len(p.Spec.SchedulingGates) != 0 {
		t.Fatalf("expected no gate on pre-bound pod, got %v", p.Spec.SchedulingGates)
	}
}

func TestDefaultPreservesForeignGates(t *testing.T) {
	p := pod(withGangLabel("train"), func(p *corev1.Pod) {
		p.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "example.com/other"}}
	})
	if err := (&PodGater{}).Default(context.Background(), p); err != nil {
		t.Fatalf("Default: %v", err)
	}
	if len(p.Spec.SchedulingGates) != 2 || !hasGangGate(p) {
		t.Fatalf("expected foreign gate plus gang gate, got %v", p.Spec.SchedulingGates)
	}
}

// admissionRequest wraps a pod into the AdmissionRequest the API server
// would send at CREATE.
func admissionRequest(t *testing.T, p *corev1.Pod) admission.Request {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal pod: %v", err)
	}
	return admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{
			UID:       "test-uid",
			Operation: admissionv1.Create,
			Kind:      metav1.GroupVersionKind{Version: "v1", Kind: "Pod"},
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
}

func TestHandlePatchesLabeledPod(t *testing.T) {
	wh := admission.WithDefaulter[*corev1.Pod](clientgoscheme.Scheme, &PodGater{})
	resp := wh.Handle(context.Background(), admissionRequest(t, pod(withGangLabel("train"))))
	if !resp.Allowed {
		t.Fatalf("expected allowed response, got %+v", resp.Result)
	}
	found := false
	for _, patch := range resp.Patches {
		if strings.HasPrefix(patch.Path, "/spec/schedulingGates") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a JSON patch on /spec/schedulingGates, got %v", resp.Patches)
	}
}

func TestHandleLeavesUnlabeledPodUnpatched(t *testing.T) {
	wh := admission.WithDefaulter[*corev1.Pod](clientgoscheme.Scheme, &PodGater{})
	resp := wh.Handle(context.Background(), admissionRequest(t, pod()))
	if !resp.Allowed {
		t.Fatalf("expected allowed response, got %+v", resp.Result)
	}
	if len(resp.Patches) != 0 {
		t.Fatalf("expected no patches for unlabeled pod, got %v", resp.Patches)
	}
}
