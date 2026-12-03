package v1beta1

import (
	"reflect"
	"strings"

	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

const preStopSleepSeconds = 30

func (r *Milvus) validatePodDisruptionBudgets() field.ErrorList {
	path := field.NewPath("spec", "components")
	var allErrs field.ErrorList
	components := reflect.ValueOf(r.Spec.Com)
	for i := 0; i < components.NumField(); i++ {
		component := components.Field(i)
		if component.Kind() != reflect.Pointer || component.IsNil() || component.Elem().Kind() != reflect.Struct {
			continue
		}
		comField := component.Elem().FieldByName("Component")
		if !comField.IsValid() {
			continue
		}
		pdbRaw := comField.Interface().(Component).PodDisruptionBudget
		if pdbRaw == nil {
			continue
		}
		name := strings.Split(components.Type().Field(i).Tag.Get("json"), ",")[0]
		pdbPath := path.Child(name, "podDisruptionBudget")
		pdb, err := ParsePodDisruptionBudget(pdbRaw)
		if err != nil {
			allErrs = append(allErrs, field.Invalid(pdbPath, pdbRaw, err.Error()))
			continue
		}
		allErrs = append(allErrs, validatePodDisruptionBudget(pdb, pdbPath)...)
	}
	return allErrs
}

func validatePodDisruptionBudget(pdb *PodDisruptionBudgetSpec, path *field.Path) field.ErrorList {
	if pdb == nil {
		return nil
	}
	var allErrs field.ErrorList
	if (pdb.MinAvailable == nil) == (pdb.MaxUnavailable == nil) {
		allErrs = append(allErrs, field.Invalid(path, pdb, "exactly one of minAvailable or maxUnavailable must be specified"))
	}
	for _, item := range []struct {
		name  string
		value *intstr.IntOrString
	}{{"minAvailable", pdb.MinAvailable}, {"maxUnavailable", pdb.MaxUnavailable}} {
		if item.value == nil {
			continue
		}
		v := item.value
		valid := v.Type == intstr.Int && v.IntVal >= 0 ||
			v.Type == intstr.String && len(validation.IsValidPercent(v.StrVal)) == 0
		n, err := intstr.GetScaledValueFromIntOrPercent(v, 100, false)
		if !valid || err != nil || n < 0 {
			allErrs = append(allErrs, field.Invalid(path.Child(item.name), v, "must be a nonnegative integer or percentage"))
		} else if v.Type == intstr.String && n > 100 {
			allErrs = append(allErrs, field.Invalid(path.Child(item.name), v, "must not exceed 100%"))
		}
	}
	if pdb.UnhealthyPodEvictionPolicy != nil {
		switch *pdb.UnhealthyPodEvictionPolicy {
		case policyv1.IfHealthyBudget, policyv1.AlwaysAllow:
		default:
			allErrs = append(allErrs, field.NotSupported(
				path.Child("unhealthyPodEvictionPolicy"),
				*pdb.UnhealthyPodEvictionPolicy,
				[]string{string(policyv1.IfHealthyBudget), string(policyv1.AlwaysAllow)},
			))
		}
	}
	return allErrs
}

func (r *Milvus) validateTerminationGracePeriodSeconds() field.ErrorList {
	path := field.NewPath("spec", "components")
	var allErrs field.ErrorList
	if r.Spec.Com.TerminationGracePeriodSeconds != nil && *r.Spec.Com.TerminationGracePeriodSeconds < 0 {
		allErrs = append(allErrs, field.Invalid(
			path.Child("terminationGracePeriodSeconds"),
			*r.Spec.Com.TerminationGracePeriodSeconds,
			"must be non-negative",
		))
	}
	components := reflect.ValueOf(r.Spec.Com)
	for i := 0; i < components.NumField(); i++ {
		component := components.Field(i)
		if component.Kind() != reflect.Pointer || component.IsNil() || component.Elem().Kind() != reflect.Struct {
			continue
		}
		spec := component.Elem().FieldByName("ComponentSpec")
		if !spec.IsValid() {
			continue
		}
		gracePeriod := spec.Interface().(ComponentSpec).TerminationGracePeriodSeconds
		if gracePeriod != nil && *gracePeriod < 0 {
			name := strings.Split(components.Type().Field(i).Tag.Get("json"), ",")[0]
			allErrs = append(allErrs, field.Invalid(
				path.Child(name, "terminationGracePeriodSeconds"),
				*gracePeriod,
				"must be non-negative",
			))
		}
	}

	// Proxy and Standalone inject a 30s preStop sleep hook when rolling update is enabled.
	// Ensure their effective terminationGracePeriodSeconds leaves time for SIGTERM handling.
	rollingEnabled := r.Spec.Com.EnableRollingUpdate == nil || *r.Spec.Com.EnableRollingUpdate
	if rollingEnabled {
		var compGrace *int64
		var compName string
		if r.Spec.Mode == MilvusModeCluster {
			compName = "proxy"
			if r.Spec.Com.Proxy != nil {
				compGrace = r.Spec.Com.Proxy.TerminationGracePeriodSeconds
			}
		} else {
			compName = "standalone"
			if r.Spec.Com.Standalone != nil {
				compGrace = r.Spec.Com.Standalone.TerminationGracePeriodSeconds
			}
		}
		effective := r.Spec.Com.TerminationGracePeriodSeconds
		errPath := path.Child("terminationGracePeriodSeconds")
		if compGrace != nil {
			effective = compGrace
			errPath = path.Child(compName, "terminationGracePeriodSeconds")
		}
		if effective != nil && *effective >= 0 && *effective <= preStopSleepSeconds {
			allErrs = append(allErrs, field.Invalid(
				errPath,
				*effective,
				"must be greater than 30 when rolling update is enabled, because proxy/standalone injects a 30s preStop hook",
			))
		}
	}

	return allErrs
}
