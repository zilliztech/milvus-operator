package controllers

import (
	"testing"

	"github.com/stretchr/testify/require"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestReconcileV1HPA(t *testing.T) {
	env := newTestEnv(t)
	r := env.Reconciler
	mc := env.Inst
	mc.UID = "v1-hpa-owner"
	mc.Spec.Mode = v1beta1.MilvusModeCluster
	mc.Default()
	mc.Spec.Com.QueryNode.HPA = &v1beta1.HPASpec{MinReplicas: int32Ptr(2), MaxReplicas: 4}
	v1beta1.Labels().SetCurrentGroupID(&mc, QueryNode.Name, 2)
	v1 := autoscalingv1.SchemeGroupVersion
	require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
	r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithRESTMapper(newHPARESTMapper(v1)).Build()

	version, err := r.hpaAPIVersion(mc)
	require.NoError(t, err)
	require.Equal(t, v1, version)
	reconcile := func() error { return r.ReconcileHPAs(env.ctx, mc, version) }
	key := NamespacedName(mc.Namespace, QueryNode.GetHPAName(mc.Name))
	hpa := &autoscalingv1.HorizontalPodAutoscaler{}

	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))
	require.Equal(t, formatComponentDeployName(mc, QueryNode, 2), hpa.Spec.ScaleTargetRef.Name)
	require.Equal(t, int32(2), *hpa.Spec.MinReplicas)
	require.Equal(t, int32(4), hpa.Spec.MaxReplicas)
	require.Equal(t, int32(80), *hpa.Spec.TargetCPUUtilizationPercentage)

	hpa.Annotations = map[string]string{"keep": "user annotation", hpaMetricsAnnotation: "[]", hpaBehaviorAnnotation: "{}"}
	require.NoError(t, r.Update(env.ctx, hpa))
	mc.Spec.Com.QueryNode.HPA.Metrics = []v1beta1.Values{cpuHPAMetric("cpu", int32(65))}
	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))
	require.Equal(t, int32(65), *hpa.Spec.TargetCPUUtilizationPercentage)
	require.Equal(t, map[string]string{"keep": "user annotation"}, hpa.Annotations)
	revision := hpa.ResourceVersion
	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))
	require.Equal(t, revision, hpa.ResourceVersion)

	v1beta1.Labels().SetComponentRolling(&mc, QueryNode.Name, true)
	require.NoError(t, reconcile())
	require.True(t, kerrors.IsNotFound(r.Get(env.ctx, key, hpa)))
	v1beta1.Labels().SetComponentRolling(&mc, QueryNode.Name, false)
	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))

	advancedBehavior := v1beta1.Values{Data: map[string]interface{}{"scaleDown": map[string]interface{}{"stabilizationWindowSeconds": 30}}}
	mc.Spec.Com.QueryNode.HPA.Behavior = advancedBehavior
	_, err = r.hpaAPIVersion(mc)
	require.ErrorContains(t, err, "HPA behavior requires autoscaling/v2")
	v1beta1.Labels().SetComponentRolling(&mc, QueryNode.Name, true)
	version, err = r.hpaAPIVersion(mc)
	require.NoError(t, err)
	require.Equal(t, v1, version)
	require.NoError(t, reconcile())
	require.True(t, kerrors.IsNotFound(r.Get(env.ctx, key, hpa)))
	v1beta1.Labels().SetComponentRolling(&mc, QueryNode.Name, false)
	_, err = r.hpaAPIVersion(mc)
	require.ErrorContains(t, err, "HPA behavior requires autoscaling/v2")
	mc.Spec.Com.QueryNode.HPA.Behavior = v1beta1.Values{}
	require.NoError(t, reconcile())
	mc.Spec.Com.QueryNode.HPA.Behavior = advancedBehavior
	mc.Annotations = map[string]string{upgradeStoppingAnnotation: v1beta1.TrueStr}
	version, err = r.hpaAPIVersion(mc)
	require.NoError(t, err)
	require.Equal(t, v1, version)
	require.NoError(t, reconcile())
	require.True(t, kerrors.IsNotFound(r.Get(env.ctx, key, hpa)))
	delete(mc.Annotations, upgradeStoppingAnnotation)
	mc.Spec.Com.QueryNode.HPA.Behavior = v1beta1.Values{}
	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))

	hpa.OwnerReferences = nil
	require.NoError(t, r.Update(env.ctx, hpa))
	require.ErrorContains(t, reconcile(), "already exists and is not controlled by Milvus")
	mc.Spec.Com.QueryNode.HPA = nil
	require.NoError(t, reconcile())
	require.NoError(t, r.Get(env.ctx, key, hpa))
}

func TestHPAV1CPUTargetRejectsIncompatibleMetrics(t *testing.T) {
	cpu := cpuHPAMetric("cpu", int32(65))
	for _, test := range []struct {
		name    string
		metrics []v1beta1.Values
		want    string
	}{
		{name: "memory", metrics: []v1beta1.Values{cpuHPAMetric("memory", int32(65))}, want: "only a CPU resource utilization metric"},
		{name: "multiple metrics", metrics: []v1beta1.Values{cpu, cpu}, want: "multiple HPA metrics require autoscaling/v2"},
		{name: "invalid threshold", metrics: []v1beta1.Values{cpuHPAMetric("cpu", int32(0))}, want: "requires a positive CPU averageUtilization"},
		{name: "malformed threshold", metrics: []v1beta1.Values{cpuHPAMetric("cpu", "65%")}, want: "decode HPA metric"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := hpaV1CPUTarget(&v1beta1.HPASpec{MaxReplicas: 4, Metrics: test.metrics})
			require.ErrorContains(t, err, test.want)
		})
	}
}

func cpuHPAMetric(name string, target interface{}) v1beta1.Values {
	return v1beta1.Values{Data: map[string]interface{}{
		"type": "Resource",
		"resource": map[string]interface{}{
			"name": name,
			"target": map[string]interface{}{
				"type": "Utilization", "averageUtilization": target,
			},
		},
	}}
}
