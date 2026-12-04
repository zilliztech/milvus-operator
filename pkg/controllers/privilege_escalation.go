package controllers

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// Keep provenance on the workload, outside the Pod template, so recording an
// existing explicit setting on upgrade cannot by itself roll healthy Pods.
const explicitEscalationFalseAnnotation = v1beta1.MilvusIO + "explicit-escalation-false"

func explicitEscalationContainers(updater deploymentUpdater) sets.Set[string] {
	names := sets.New[string]()
	if value, ok := updater.GetMergedComponentSpec().SecurityContext.Data["allowPrivilegeEscalation"].(bool); ok && !value {
		names.Insert(configContainerName, updater.GetComponent().Name)
	}
	for _, containers := range [][]corev1.Container{updater.GetInitContainers(), updater.GetSideCars()} {
		for _, container := range containers {
			sc := container.SecurityContext
			if sc == nil || sc.AllowPrivilegeEscalation == nil {
				continue
			}
			if *sc.AllowPrivilegeEscalation {
				names.Delete(container.Name)
			} else {
				names.Insert(container.Name)
			}
		}
	}
	return names
}

func recordExplicitEscalation(obj metav1.Object, names sets.Set[string]) bool {
	annotations := obj.GetAnnotations()
	value := strings.Join(sets.List(names), ",")
	if annotations[explicitEscalationFalseAnnotation] == value {
		return false
	}
	if value == "" {
		delete(annotations, explicitEscalationFalseAnnotation)
	} else {
		if annotations == nil {
			annotations = make(map[string]string)
		}
		annotations[explicitEscalationFalseAnnotation] = value
	}
	obj.SetAnnotations(annotations)
	return true
}

// Render from a copy with released CR values removed. A false with unknown
// provenance (including a pre-upgrade value) may have come from admission.
func escalationRenderInput(template *corev1.PodTemplateSpec, obj metav1.Object, names sets.Set[string]) *corev1.PodTemplateSpec {
	previous := obj.GetAnnotations()[explicitEscalationFalseAnnotation]
	if previous == "" {
		return template
	}
	released := sets.New(strings.Split(previous, ",")...).Difference(names)
	if released.Len() == 0 {
		return template
	}
	changed := false
	input := template.DeepCopy()
	for _, containers := range [][]corev1.Container{input.Spec.InitContainers, input.Spec.Containers} {
		for i := range containers {
			c := &containers[i]
			sc := c.SecurityContext
			if released.Has(c.Name) && sc != nil && sc.AllowPrivilegeEscalation != nil && !*sc.AllowPrivilegeEscalation {
				sc.AllowPrivilegeEscalation = nil
				changed = true
			}
		}
	}
	if !changed {
		return template
	}
	return input
}

func updateWorkloadPodTemplate(updater deploymentUpdater, obj metav1.Object, template *corev1.PodTemplateSpec, labels map[string]string, force bool) {
	names := explicitEscalationContainers(updater)
	input := escalationRenderInput(template, obj, names)
	updatePodTemplate(updater, input, labels, force || input != template)
	*template = *input
	recordExplicitEscalation(obj, names)
}

// User-defined containers are rebuilt from the CR. Carry over only a
// compatible, observed false when the new declaration leaves it unspecified.
func updateDeclaredContainer(containers []corev1.Container, desired corev1.Container) []corev1.Container {
	i := GetContainerIndex(containers, desired.Name)
	if i < 0 {
		return append(containers, desired)
	}
	old := containers[i].SecurityContext
	if old != nil && old.AllowPrivilegeEscalation != nil && !*old.AllowPrivilegeEscalation {
		sc := desired.SecurityContext
		if sc == nil {
			desired.SecurityContext = &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false)}
		} else if sc.AllowPrivilegeEscalation == nil && !requiresPrivilegeEscalation(sc) {
			desired.SecurityContext = sc.DeepCopy()
			desired.SecurityContext.AllowPrivilegeEscalation = boolPtr(false)
		}
	}
	containers[i] = desired
	return containers
}
