package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func singleQueryNodeFixture(t *testing.T) (*MilvusReconciler, v1beta1.Milvus, *appsv1.StatefulSet, *corev1.Pod) {
	t.Helper()
	ctx := context.Background()
	r, mc, _, sts := storageRemovalFixture(t, false)
	mc.Spec.Com.QueryNode.Replicas = int32Ptr(1)
	sts.Spec.Replicas = int32Ptr(1)
	sts.Generation = 2
	require.NoError(t, r.Update(ctx, sts))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: sts.Name + "-0", Namespace: sts.Namespace, UID: "original",
		Labels:          map[string]string{appsv1.StatefulSetRevisionLabel: "rev1"},
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(sts, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
	}, Spec: *sts.Spec.Template.Spec.DeepCopy()}
	require.NoError(t, r.Create(ctx, pod))
	mc.Spec.Com.QueryNode.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")}}
	return r, mc, sts, pod
}

func TestSingleQueryNodeRollout(t *testing.T) {
	for _, tc := range []struct {
		name, override string
		seconds        int64
	}{
		{"default", "", 60}, {"override", "120", 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, mc, sts, pod := singleQueryNodeFixture(t)
			if tc.override != "" {
				mc.Annotations = map[string]string{queryNodeRebuildGracePeriodAnnotation: tc.override}
			}
			ctx := context.Background()
			var deletes int
			r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					deletes++
					options := (&client.DeleteOptions{}).ApplyOptions(opts)
					require.Equal(t, pod.UID, obj.GetUID())
					require.Equal(t, &tc.seconds, options.GracePeriodSeconds)
					require.Equal(t, pod.UID, *options.Preconditions.UID)
					require.Equal(t, pod.ResourceVersion, *options.Preconditions.ResourceVersion)
					return c.Delete(ctx, obj, opts...)
				},
			})
			reconcile := func(want error) {
				t.Helper()
				err := r.ReconcileComponentStatefulSet(ctx, mc, QueryNode)
				require.ErrorIs(t, err, want)
				require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
			}
			reconcile(ErrRequeue)
			require.Equal(t, appsv1.OnDeleteStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
			require.Equal(t, int64Ptr(int64(oneMonthSeconds)), sts.Spec.Template.Spec.TerminationGracePeriodSeconds)
			idx := GetContainerIndex(sts.Spec.Template.Spec.Containers, QueryNode.Name)
			require.Equal(t, "4Gi", sts.Spec.Template.Spec.Containers[idx].Resources.Limits.Memory().String())
			sts.Status.UpdateRevision = "rev2"
			sts.Status.ObservedGeneration = sts.Generation - 1
			require.NoError(t, r.Status().Update(ctx, sts))
			reconcile(ErrRequeue)
			require.Zero(t, deletes)
			sts.Status.ObservedGeneration = sts.Generation
			require.NoError(t, r.Status().Update(ctx, sts))
			mc.Spec.Com.QueryNode.Paused = true
			reconcile(nil)
			require.Zero(t, deletes)
			require.Equal(t, appsv1.OnDeleteStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
			mc.Spec.Com.QueryNode.Paused = false
			reconcile(ErrRequeue)
			require.Equal(t, 1, deletes)
			replacement := pod.DeepCopy()
			replacement.UID = "new"
			replacement.ResourceVersion = ""
			replacement.Labels[appsv1.StatefulSetRevisionLabel] = "rev2"
			replacement.Spec = *sts.Spec.Template.Spec.DeepCopy()
			require.NoError(t, r.Create(ctx, replacement))
			reconcile(nil)
			reconcile(nil)
			require.Equal(t, 1, deletes)
			require.Equal(t, appsv1.RollingUpdateStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
			require.NotContains(t, sts.Annotations, queryNodeRolloutPodUID)
		})
	}
}

func TestSingleQueryNodeRolloutKeepsNativeStrategy(t *testing.T) {
	for _, name := range []string{
		"no change", "two replicas", "scale up", "scale down", "group", "manual", "HPA",
		"explicit grace", "global grace", "shorter live grace", "foreign pod", "missing pod",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, mc, old, pod := singleQueryNodeFixture(t)
			component := QueryNode
			cur := old.DeepCopy()
			cur.Spec.Template.Spec.Containers[0].Image = "new"
			switch name {
			case "no change":
				cur = old.DeepCopy()
			case "two replicas":
				old.Spec.Replicas, cur.Spec.Replicas = int32Ptr(2), int32Ptr(2)
			case "scale up":
				cur.Spec.Replicas = int32Ptr(2)
			case "scale down":
				old.Spec.Replicas = int32Ptr(2)
			case "group":
				component.DeploymentGroup = &v1beta1.DeploymentGroup{Name: "az-a", Replicas: int32Ptr(1)}
			case "manual":
				mc.Spec.Com.EnableManualMode = true
			case "HPA":
				mc.Spec.Com.QueryNode.HPA = &v1beta1.HPASpec{}
			case "explicit grace":
				mc.Spec.Com.QueryNode.TerminationGracePeriodSeconds = int64Ptr(300)
			case "global grace":
				mc.Spec.Com.TerminationGracePeriodSeconds = int64Ptr(300)
			case "shorter live grace":
				pod.Spec.TerminationGracePeriodSeconds = int64Ptr(10)
				require.NoError(t, r.Update(ctx, pod))
			case "foreign pod":
				pod.OwnerReferences[0].UID = "other"
				require.NoError(t, r.Update(ctx, pod))
			case "missing pod":
				require.NoError(t, r.Delete(ctx, pod))
			}
			require.NoError(t, r.reconcileSingleQueryNodeRollout(ctx, mc, component, old, cur))
			require.Equal(t, appsv1.RollingUpdateStatefulSetStrategyType, cur.Spec.UpdateStrategy.Type)
			require.NotContains(t, cur.Annotations, queryNodeRolloutPodUID)
		})
	}
}

func TestSingleQueryNodeRolloutCancellation(t *testing.T) {
	for _, name := range []string{"rollback", "pod already replaced"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, mc, sts, pod := singleQueryNodeFixture(t)
			require.ErrorIs(t, r.ReconcileComponentStatefulSet(ctx, mc, QueryNode), ErrRequeue)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
			if name == "rollback" {
				idx := GetContainerIndex(pod.Spec.Containers, QueryNode.Name)
				mc.Spec.Com.QueryNode.Resources = pod.Spec.Containers[idx].Resources.DeepCopy()
				require.ErrorIs(t, r.ReconcileComponentStatefulSet(ctx, mc, QueryNode), ErrRequeue)
				require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
				require.Equal(t, appsv1.OnDeleteStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
			}
			sts.Status.ObservedGeneration = sts.Generation
			sts.Status.UpdateRevision = "rev1"
			if name == "pod already replaced" {
				require.NoError(t, r.Delete(ctx, pod))
				pod.UID = "replacement"
				pod.ResourceVersion = ""
				require.NoError(t, r.Create(ctx, pod))
				sts.Status.UpdateRevision = "rev2"
			}
			require.NoError(t, r.Status().Update(ctx, sts))
			require.NoError(t, r.ReconcileComponentStatefulSet(ctx, mc, QueryNode))
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
			require.Equal(t, appsv1.RollingUpdateStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
			require.NotContains(t, sts.Annotations, queryNodeRolloutPodUID)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(pod), pod))
			require.Nil(t, pod.DeletionTimestamp)
		})
	}
}

func TestSingleQueryNodeRolloutRejectsInvalidGraceBeforeUpdate(t *testing.T) {
	ctx := context.Background()
	r, mc, sts, pod := singleQueryNodeFixture(t)
	mc.Annotations = map[string]string{queryNodeRebuildGracePeriodAnnotation: "0"}
	err := r.ReconcileComponentStatefulSet(ctx, mc, QueryNode)
	require.ErrorContains(t, err, queryNodeRebuildGracePeriodAnnotation)
	require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
	require.Equal(t, appsv1.RollingUpdateStatefulSetStrategyType, sts.Spec.UpdateStrategy.Type)
	require.Equal(t, pod.Spec.Containers, sts.Spec.Template.Spec.Containers)
	require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(pod), pod))
	require.Nil(t, pod.DeletionTimestamp)
}
