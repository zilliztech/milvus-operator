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

// An entry identifies a CR-managed container. Its value is true when the CR
// explicitly disables escalation. Other names can belong to admission or to
// an old container retained by the renderer after its declaration was removed.
type escalationDeclarations map[string]bool

func explicitEscalationContainers(updater deploymentUpdater) escalationDeclarations {
	value, specified := updater.GetMergedComponentSpec().SecurityContext.Data["allowPrivilegeEscalation"].(bool)
	restricted := specified && !value
	names := escalationDeclarations{configContainerName: restricted, updater.GetComponent().Name: restricted}
	for _, containers := range [][]corev1.Container{updater.GetInitContainers(), updater.GetSideCars()} {
		for _, container := range containers {
			sc := container.SecurityContext
			if sc != nil && sc.AllowPrivilegeEscalation != nil {
				names[container.Name] = !*sc.AllowPrivilegeEscalation
			} else if _, exists := names[container.Name]; !exists {
				names[container.Name] = false
			}
		}
	}
	return names
}

func recordExplicitEscalation(obj metav1.Object, names escalationDeclarations) bool {
	annotations := obj.GetAnnotations()
	explicit := sets.New[string]()
	for name, restricted := range names {
		if restricted {
			explicit.Insert(name)
		}
	}
	value := strings.Join(sets.List(explicit), ",")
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

// A retained container without a current CR declaration is unmanaged.
func releasedEscalationNames(previous string, names escalationDeclarations) sets.Set[string] {
	if previous == "" {
		return nil
	}
	released := sets.New[string]()
	for _, name := range strings.Split(previous, ",") {
		if restricted, managed := names[name]; managed && !restricted {
			released.Insert(name)
		}
	}
	return released
}

func clearReleasedEscalation(template *corev1.PodTemplateSpec, released sets.Set[string]) bool {
	if len(released) == 0 {
		return false
	}
	changed := false
	for _, containers := range [][]corev1.Container{template.Spec.InitContainers, template.Spec.Containers} {
		for i := range containers {
			c := &containers[i]
			sc := c.SecurityContext
			if released.Has(c.Name) && sc != nil && sc.AllowPrivilegeEscalation != nil && !*sc.AllowPrivilegeEscalation {
				sc.AllowPrivilegeEscalation = nil
				changed = true
			}
		}
	}
	return changed
}

func updateWorkloadPodTemplate(updater deploymentUpdater, obj metav1.Object, template *corev1.PodTemplateSpec, labels map[string]string, force bool) {
	names := explicitEscalationContainers(updater)
	previous := template.DeepCopy()
	clearReleasedEscalation(template, releasedEscalationNames(obj.GetAnnotations()[explicitEscalationFalseAnnotation], names))
	renderPodTemplate(updater, template, previous, labels, force)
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
