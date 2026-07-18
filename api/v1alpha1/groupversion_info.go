// Package v1alpha1 contains API Schema definitions for the scheduling
// v1alpha1 API group.
//
// +kubebuilder:object:generate=true
// +groupName=scheduling.rbumg.dev
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion is the group/version used to register these objects.
var GroupVersion = schema.GroupVersion{Group: "scheduling.rbumg.dev", Version: "v1alpha1"}

// SchemeBuilder collects the functions that add this group-version's types to a
// runtime.Scheme.
var SchemeBuilder = &runtime.SchemeBuilder{}

// AddToScheme adds the types in this group-version to the given scheme.
var AddToScheme = SchemeBuilder.AddToScheme

// Register adds the given objects to the SchemeBuilder, associating them with
// GroupVersion.
func Register(objects ...runtime.Object) {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, objects...)
		metav1.AddToGroupVersion(s, GroupVersion)
		return nil
	})
}
