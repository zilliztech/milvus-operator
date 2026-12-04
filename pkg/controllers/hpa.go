package controllers

import (
	"context"
	"strconv"

	"github.com/pkg/errors"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// hpaAPIVersion selects a supported API before the workload reconcilers run.
func (r *MilvusReconciler) hpaAPIVersion(mc v1beta1.Milvus) (schema.GroupVersion, error) {
	mapper := r.RESTMapper()
	v2 := autoscalingv2.SchemeGroupVersion.WithKind("HorizontalPodAutoscaler")
	if _, err := mapper.RESTMapping(v2.GroupKind(), v2.Version); err == nil {
		return v2.GroupVersion(), nil
	} else if !meta.IsNoMatchError(err) {
		return schema.GroupVersion{}, errors.Wrap(err, "discover autoscaling/v2 HorizontalPodAutoscaler API")
	}

	v1 := autoscalingv1.SchemeGroupVersion
	_, err := mapper.RESTMapping(v2.GroupKind(), v1.Version)
	if err != nil && !meta.IsNoMatchError(err) {
		return schema.GroupVersion{}, errors.Wrap(err, "discover autoscaling/v1 HorizontalPodAutoscaler API")
	}
	// Upgrade stop only deletes an existing HPA. It does not need to render
	// the configured scaling policy using the fallback API.
	if err == nil && isUpgradeStopping(mc) {
		return v1, nil
	}
	for _, component := range GetComponentsBySpec(mc.Spec) {
		hpaSpec := component.GetHPASpec(mc.Spec)
		if hpaSpec == nil {
			continue
		}
		if err != nil {
			return schema.GroupVersion{}, errors.Wrapf(err, "component %s configures native HPA, which requires autoscaling/v2 or autoscaling/v1", component.Name)
		}
		// An in-progress rollout only suspends HPA for this component.
		if usesTwoDeployHPA(mc, component) && v1beta1.Labels().IsComponentRolling(mc, component.Name) {
			continue
		}
		if _, err := hpaV1CPUTarget(hpaSpec); err != nil {
			return schema.GroupVersion{}, errors.Wrapf(err, "component %s configures native HPA on a cluster serving only autoscaling/v1", component.Name)
		}
	}
	if err != nil {
		return schema.GroupVersion{}, nil
	}
	return v1, nil
}

// ReconcileHPAs reconciles all HPA resources for the Milvus instance
func (r *MilvusReconciler) ReconcileHPAs(ctx context.Context, mc v1beta1.Milvus, version schema.GroupVersion) error {
	for _, component := range GetComponentsBySpec(mc.Spec) {
		if err := r.reconcileComponentHPA(ctx, mc, component, version); err != nil {
			return errors.Wrapf(err, "reconcile HPA for component %s", component.Name)
		}
	}
	return nil
}

func (r *MilvusReconciler) reconcileComponentHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, version schema.GroupVersion) error {
	hpaSpec := component.GetHPASpec(mc.Spec)

	if hpaSpec == nil || isUpgradeStopping(mc) {
		return r.deleteHPAIfExists(ctx, mc, component, version)
	}

	// Validate minReplicas <= maxReplicas
	if hpaSpec.MinReplicas != nil && *hpaSpec.MinReplicas > hpaSpec.MaxReplicas {
		return errors.Errorf("invalid HPA spec for component %s: minReplicas (%d) must not exceed maxReplicas (%d)",
			component.Name, *hpaSpec.MinReplicas, hpaSpec.MaxReplicas)
	}

	// Special handling for QueryNode with 2-deployment mode or RollingModeV3
	if usesTwoDeployHPA(mc, component) {
		return r.reconcileTwoDeployHPA(ctx, mc, component, hpaSpec, version)
	}

	return r.reconcileStandardHPA(ctx, mc, component, hpaSpec, version)
}

func usesTwoDeployHPA(mc v1beta1.Milvus, component MilvusComponent) bool {
	return component == QueryNode || mc.Spec.Com.RollingMode == v1beta1.RollingModeV3
}

// reconcileStandardHPA handles HPA for components with single deployment mode
func (r *MilvusReconciler) reconcileStandardHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, version schema.GroupVersion) error {
	deploymentName := component.GetDeploymentName(mc.Name)
	return r.createOrUpdateHPA(ctx, mc, component, hpaSpec, deploymentName, version)
}

// reconcileTwoDeployHPA handles HPA for components with 2-deployment mode
// During rolling updates, we DELETE the HPA to avoid scaling conflicts
// When not rolling, we CREATE/UPDATE HPA targeting the current deployment
func (r *MilvusReconciler) reconcileTwoDeployHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, version schema.GroupVersion) error {
	isRolling := v1beta1.Labels().IsComponentRolling(mc, component.Name)
	if isRolling {
		// Delete HPA during rolling update to avoid scaling conflicts
		return r.deleteHPAIfExists(ctx, mc, component, version)
	}

	// Get the current deployment name based on group ID
	currentGroupIdStr := v1beta1.Labels().GetCurrentGroupId(&mc, component.Name)
	groupId := 0
	if currentGroupIdStr != "" {
		if parsed, err := strconv.Atoi(currentGroupIdStr); err == nil {
			groupId = parsed
		}
	}
	deploymentName := formatComponentDeployName(mc, component, groupId)

	return r.createOrUpdateHPA(ctx, mc, component, hpaSpec, deploymentName, version)
}

// deleteHPAIfExists deletes the HPA if it exists and is controlled by this Milvus instance.
// External HPAs (e.g. user-managed HPAs in legacy replicas=-1 mode) are left untouched.
func (r *MilvusReconciler) deleteHPAIfExists(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, version schema.GroupVersion) error {
	hpaName := component.GetHPAName(mc.Name)
	var hpa client.Object = &autoscalingv2.HorizontalPodAutoscaler{}
	if version == autoscalingv1.SchemeGroupVersion {
		hpa = &autoscalingv1.HorizontalPodAutoscaler{}
	}

	err := r.Get(ctx, NamespacedName(mc.Namespace, hpaName), hpa)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return errors.Wrap(err, "get HPA")
	}

	// Only delete HPAs that are controlled by this Milvus instance
	if !metav1.IsControlledBy(hpa, &mc) {
		ctrl.LoggerFrom(ctx).Info("HPA exists but is not controlled by this Milvus instance, skipping deletion", "name", hpaName)
		return nil
	}

	ctrl.LoggerFrom(ctx).Info("Deleting HPA", "name", hpaName)
	uid, resourceVersion := hpa.GetUID(), hpa.GetResourceVersion()
	if err := r.Delete(ctx, hpa, client.Preconditions{UID: &uid, ResourceVersion: &resourceVersion}); err != nil && !kerrors.IsNotFound(err) {
		return errors.Wrap(err, "delete HPA")
	}
	return nil
}

// createOrUpdateHPA creates or updates the HPA for the component
func (r *MilvusReconciler) createOrUpdateHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, deploymentName string, version schema.GroupVersion) error {
	if version == autoscalingv1.SchemeGroupVersion {
		cpuTarget, err := hpaV1CPUTarget(hpaSpec)
		if err != nil {
			return err
		}
		desired, err := r.newHPA(mc, component, hpaSpec, deploymentName)
		if err != nil {
			return errors.Wrap(err, "build HPA")
		}
		return r.createOrUpdateV1HPA(ctx, mc, desired, cpuTarget)
	}

	hpaName := component.GetHPAName(mc.Name)
	logger := ctrl.LoggerFrom(ctx)
	desiredHPA, err := r.buildHPA(ctx, mc, component, hpaSpec, deploymentName)
	if err != nil {
		return errors.Wrap(err, "build HPA")
	}

	// Check if HPA already exists
	existing := &autoscalingv2.HorizontalPodAutoscaler{}
	err = r.Get(ctx, NamespacedName(mc.Namespace, hpaName), existing)
	if err != nil {
		if kerrors.IsNotFound(err) {
			// Create new HPA
			logger.Info("Creating HPA", "name", hpaName, "targetDeployment", deploymentName)
			return r.Create(ctx, desiredHPA)
		}
		return errors.Wrap(err, "get HPA")
	}

	// Update existing HPA if needed
	if r.hpaSpecNeedsUpdate(existing, desiredHPA) {
		existing.Spec = desiredHPA.Spec
		logger.Info("Updating HPA", "name", hpaName, "targetDeployment", deploymentName)
		return r.Update(ctx, existing)
	}

	return nil
}

// newHPA builds the common metadata, target, and replica limits for both APIs.
func (r *MilvusReconciler) newHPA(mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, deploymentName string) (*autoscalingv2.HorizontalPodAutoscaler, error) {
	minReplicas := int32(1)
	if hpaSpec.MinReplicas != nil {
		minReplicas = *hpaSpec.MinReplicas
	}

	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      component.GetHPAName(mc.Name),
			Namespace: mc.Namespace,
			Labels:    NewComponentAppLabels(mc.Name, component.Name),
		},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       deploymentName,
			},
			MinReplicas: &minReplicas,
			MaxReplicas: hpaSpec.MaxReplicas,
		},
	}

	// Set owner reference
	if err := ctrl.SetControllerReference(&mc, hpa, r.Scheme); err != nil {
		return nil, errors.Wrap(err, "set controller reference for HPA")
	}

	return hpa, nil
}

// buildHPA constructs the HPA resource from the spec
func (r *MilvusReconciler) buildHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, deploymentName string) (*autoscalingv2.HorizontalPodAutoscaler, error) {
	hpa, err := r.newHPA(mc, component, hpaSpec, deploymentName)
	if err != nil {
		return nil, err
	}

	// Convert metrics from Values to autoscaling metrics
	if len(hpaSpec.Metrics) > 0 {
		hpa.Spec.Metrics = r.convertMetrics(ctx, hpaSpec.Metrics)
	}

	// Convert behavior from Values to autoscaling behavior
	if hpaSpec.Behavior.Data != nil {
		hpa.Spec.Behavior = r.convertBehavior(hpaSpec.Behavior)
	}

	return hpa, nil
}

// convertMetrics converts []v1beta1.Values to []autoscalingv2.MetricSpec
func (r *MilvusReconciler) convertMetrics(ctx context.Context, metrics []v1beta1.Values) []autoscalingv2.MetricSpec {
	logger := ctrl.LoggerFrom(ctx)
	result := make([]autoscalingv2.MetricSpec, 0, len(metrics))
	for i, m := range metrics {
		var metric autoscalingv2.MetricSpec
		if err := m.AsObject(&metric); err != nil {
			logger.Error(err, "failed to convert HPA metric, skipping", "metricIndex", i)
			continue
		}
		result = append(result, metric)
	}
	return result
}

// convertBehavior converts v1beta1.Values to *autoscalingv2.HorizontalPodAutoscalerBehavior
func (r *MilvusReconciler) convertBehavior(behavior v1beta1.Values) *autoscalingv2.HorizontalPodAutoscalerBehavior {
	var result autoscalingv2.HorizontalPodAutoscalerBehavior
	if err := behavior.AsObject(&result); err == nil {
		return &result
	}
	return nil
}

// hpaSpecNeedsUpdate checks if the HPA spec needs to be updated
func (r *MilvusReconciler) hpaSpecNeedsUpdate(existing, desired *autoscalingv2.HorizontalPodAutoscaler) bool {
	// Check scale target ref
	if existing.Spec.ScaleTargetRef.Name != desired.Spec.ScaleTargetRef.Name {
		return true
	}

	// Check min/max replicas
	if (existing.Spec.MinReplicas == nil) != (desired.Spec.MinReplicas == nil) {
		return true
	}
	if existing.Spec.MinReplicas != nil && desired.Spec.MinReplicas != nil &&
		*existing.Spec.MinReplicas != *desired.Spec.MinReplicas {
		return true
	}
	if existing.Spec.MaxReplicas != desired.Spec.MaxReplicas {
		return true
	}

	// Use deep equality check for metrics and behavior
	if !IsEqual(existing.Spec.Metrics, desired.Spec.Metrics) {
		return true
	}
	if !IsEqual(existing.Spec.Behavior, desired.Spec.Behavior) {
		return true
	}

	return false
}
