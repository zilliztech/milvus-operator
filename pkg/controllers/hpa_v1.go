package controllers

import (
	"context"

	"github.com/pkg/errors"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// Kubernetes exposes non-CPU metrics and behavior through these annotations when
// converting an existing HPA to autoscaling/v1.
const (
	hpaMetricsAnnotation  = "autoscaling.alpha.kubernetes.io/metrics"
	hpaBehaviorAnnotation = "autoscaling.alpha.kubernetes.io/behavior"
)

func hpaV1CPUTarget(spec *v1beta1.HPASpec) (int32, error) {
	if spec.MaxReplicas < 1 || (spec.MinReplicas != nil && (*spec.MinReplicas < 1 || *spec.MinReplicas > spec.MaxReplicas)) {
		return 0, errors.New("HPA requires 1 <= minReplicas <= maxReplicas")
	}
	if len(spec.Behavior.Data) > 0 {
		return 0, errors.New("HPA behavior requires autoscaling/v2")
	}
	if len(spec.Metrics) == 0 {
		return 80, nil // Kubernetes defaults to 80% CPU utilization.
	}
	if len(spec.Metrics) != 1 {
		return 0, errors.New("multiple HPA metrics require autoscaling/v2")
	}

	var metric autoscalingv2.MetricSpec
	if err := spec.Metrics[0].AsObject(&metric); err != nil {
		return 0, errors.Wrap(err, "decode HPA metric")
	}
	if metric.Type != autoscalingv2.ResourceMetricSourceType || metric.Resource == nil || metric.Resource.Name != corev1.ResourceCPU {
		return 0, errors.New("autoscaling/v1 supports only a CPU resource utilization metric")
	}
	target := metric.Resource.Target
	if target.Type != autoscalingv2.UtilizationMetricType || target.AverageUtilization == nil || *target.AverageUtilization <= 0 || target.Value != nil || target.AverageValue != nil {
		return 0, errors.New("autoscaling/v1 requires a positive CPU averageUtilization target")
	}
	return *target.AverageUtilization, nil
}

func (r *MilvusReconciler) createOrUpdateV1HPA(ctx context.Context, mc v1beta1.Milvus, desired *autoscalingv2.HorizontalPodAutoscaler, cpuTarget int32) error {
	hpa := &autoscalingv1.HorizontalPodAutoscaler{
		ObjectMeta: desired.ObjectMeta,
		Spec: autoscalingv1.HorizontalPodAutoscalerSpec{
			ScaleTargetRef:                 autoscalingv1.CrossVersionObjectReference(desired.Spec.ScaleTargetRef),
			MinReplicas:                    desired.Spec.MinReplicas,
			MaxReplicas:                    desired.Spec.MaxReplicas,
			TargetCPUUtilizationPercentage: &cpuTarget,
		},
	}

	existing := &autoscalingv1.HorizontalPodAutoscaler{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(hpa), existing); err != nil {
		if kerrors.IsNotFound(err) {
			return r.Create(ctx, hpa)
		}
		return errors.Wrap(err, "get HPA")
	}
	if !metav1.IsControlledBy(existing, &mc) {
		return errors.Errorf("HPA %s/%s already exists and is not controlled by Milvus %s", existing.Namespace, existing.Name, mc.Name)
	}

	// Replacing the policy with a CPU-only spec also removes any previously
	// preserved metric and behavior specs. Keep user and status annotations.
	_, hasMetrics := existing.Annotations[hpaMetricsAnnotation]
	_, hasBehavior := existing.Annotations[hpaBehaviorAnnotation]
	if !hasMetrics && !hasBehavior && IsEqual(existing.Spec, hpa.Spec) {
		return nil
	}
	delete(existing.Annotations, hpaMetricsAnnotation)
	delete(existing.Annotations, hpaBehaviorAnnotation)
	existing.Spec = hpa.Spec
	return r.Update(ctx, existing)
}
