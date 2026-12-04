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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// ReconcileHPAs reconciles all HPA resources for the Milvus instance
func (r *MilvusReconciler) ReconcileHPAs(ctx context.Context, mc v1beta1.Milvus) error {
	for _, component := range GetComponentsBySpec(mc.Spec) {
		if err := r.reconcileComponentHPA(ctx, mc, component); err != nil {
			return errors.Wrapf(err, "reconcile HPA for component %s", component.Name)
		}
	}
	return nil
}

func (r *MilvusReconciler) reconcileComponentHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent) error {
	if componentUsesStatefulSet(mc, component) && hasStorageMigrationLock(mc) {
		// Restore the declarative HPA after the persisted migration lock clears.
		return r.deleteHPAIfExists(ctx, mc, component)
	}
	hpaSpec := component.GetHPASpec(mc.Spec)

	if hpaSpec == nil {
		// 未配置 HPA 时，只需要清理可能残留的托管对象。旧集群可能没有
		// autoscaling/v2，此时继续协调组件；权限或网络错误仍需返回。
		err := r.deleteHPAIfExists(ctx, mc, component)
		if meta.IsNoMatchError(err) {
			return nil
		}
		return err
	}
	if isUpgradeStopping(mc) {
		return r.deleteHPAIfExists(ctx, mc, component)
	}

	// Validate minReplicas <= maxReplicas
	if hpaSpec.MinReplicas != nil && *hpaSpec.MinReplicas > hpaSpec.MaxReplicas {
		return errors.Errorf("invalid HPA spec for component %s: minReplicas (%d) must not exceed maxReplicas (%d)",
			component.Name, *hpaSpec.MinReplicas, hpaSpec.MaxReplicas)
	}

	// StatefulSet mode takes precedence over QueryNode's two-deployment mode.
	if componentUsesStatefulSet(mc, component) {
		return r.reconcileStandardHPA(ctx, mc, component, hpaSpec)
	}

	// Special handling for QueryNode with 2-deployment mode or RollingModeV3
	if component == QueryNode || mc.Spec.Com.RollingMode == v1beta1.RollingModeV3 {
		return r.reconcileTwoDeployHPA(ctx, mc, component, hpaSpec)
	}

	return r.reconcileStandardHPA(ctx, mc, component, hpaSpec)
}

// reconcileStandardHPA handles HPA for components with single deployment mode
func (r *MilvusReconciler) reconcileStandardHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec) error {
	deploymentName := component.GetDeploymentName(mc.Name)
	return r.createOrUpdateHPA(ctx, mc, component, hpaSpec, deploymentName)
}

// reconcileTwoDeployHPA handles HPA for components with 2-deployment mode
// During rolling updates, we DELETE the HPA to avoid scaling conflicts
// When not rolling, we CREATE/UPDATE HPA targeting the current deployment
func (r *MilvusReconciler) reconcileTwoDeployHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec) error {
	isRolling := v1beta1.Labels().IsComponentRolling(mc, component.Name)
	if isRolling {
		// Delete HPA during rolling update to avoid scaling conflicts
		return r.deleteHPAIfExists(ctx, mc, component)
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

	return r.createOrUpdateHPA(ctx, mc, component, hpaSpec, deploymentName)
}

// deleteHPAIfExists deletes the HPA if it exists and is controlled by this Milvus instance.
// External HPAs (e.g. user-managed HPAs in legacy replicas=-1 mode) are left untouched.
func (r *MilvusReconciler) deleteHPAIfExists(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent) error {
	hpaName := component.GetHPAName(mc.Name)
	var hpa client.Object = &autoscalingv2.HorizontalPodAutoscaler{}

	err := r.Get(ctx, NamespacedName(mc.Namespace, hpaName), hpa)
	if meta.IsNoMatchError(err) {
		// Cleanup only needs metadata. Older clusters expose HPA through v1 but
		// not v2; lack of v2 must not break instances without a managed HPA.
		hpa = &autoscalingv1.HorizontalPodAutoscaler{}
		err = r.Get(ctx, NamespacedName(mc.Namespace, hpaName), hpa)
	}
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
	if err := r.Delete(ctx, hpa); err != nil {
		return errors.Wrap(err, "delete HPA")
	}
	return nil
}

// createOrUpdateHPA creates or updates the HPA for the component
func (r *MilvusReconciler) createOrUpdateHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, deploymentName string) error {
	hpaName := component.GetHPAName(mc.Name)
	logger := ctrl.LoggerFrom(ctx)

	// Build the desired HPA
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

	// A matching name does not authorize taking over an external autoscaler or
	// one left by an earlier Milvus with the same name. Match the deletion guard.
	if !metav1.IsControlledBy(existing, &mc) {
		return errors.Errorf("HPA %s/%s is not controlled by this Milvus", existing.Namespace, existing.Name)
	}

	// Update existing HPA if needed
	if r.hpaSpecNeedsUpdate(existing, desiredHPA) {
		existing.Spec = desiredHPA.Spec
		logger.Info("Updating HPA", "name", hpaName, "targetDeployment", deploymentName)
		return r.Update(ctx, existing)
	}

	return nil
}

// buildHPA constructs the HPA resource from the spec
func (r *MilvusReconciler) buildHPA(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, hpaSpec *v1beta1.HPASpec, deploymentName string) (*autoscalingv2.HorizontalPodAutoscaler, error) {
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
	if componentUsesStatefulSet(mc, component) {
		hpa.Spec.ScaleTargetRef.Kind = "StatefulSet"
	}

	// Set owner reference
	if err := ctrl.SetControllerReference(&mc, hpa, r.Scheme); err != nil {
		return nil, errors.Wrap(err, "set controller reference for HPA")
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
	if existing.Spec.ScaleTargetRef != desired.Spec.ScaleTargetRef {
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
