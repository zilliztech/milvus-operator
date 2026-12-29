package controllers

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

const queryNodeRolloutPodUID = "milvus.io/querynode-rollout-pod-uid"

// The only QueryNode cannot hand off sealed segments to its own replacement.
// Persist OnDelete with the new template so the StatefulSet controller cannot
// issue the first DELETE with the old Pod's month-long grace. Pin the old UID
// on the workload so a restart or a stale revision cannot target its successor.
func (r *MilvusReconciler) reconcileSingleQueryNodeRollout(ctx context.Context, mc v1beta1.Milvus,
	component MilvusComponent, old, cur *appsv1.StatefulSet,
) error {
	if !component.Is(QueryNode) {
		return nil
	}
	target := old.Annotations[queryNodeRolloutPodUID]
	if statefulSetCleanupPaused(mc, component) {
		if target != "" {
			cur.Spec.UpdateStrategy = old.Spec.UpdateStrategy
		}
		return nil
	}
	// The normal renderer already selected RollingUpdate. Restore it unless
	// this is a new template change or a replacement we still need to drive.
	delete(cur.Annotations, queryNodeRolloutPodUID)
	changed := !IsEqual(old.Spec.Template, cur.Spec.Template)
	if !changed && target == "" {
		return nil
	}
	if component.DeploymentGroup != nil || mc.Spec.Com.EnableManualMode ||
		getStatefulSetReplicas(old) != 1 || getStatefulSetReplicas(cur) != 1 ||
		old.UID == "" || !metav1.IsControlledBy(old, &mc) || old.DeletionTimestamp != nil ||
		mc.DeletionTimestamp != nil || (old.Spec.Ordinals != nil && old.Spec.Ordinals.Start != 0) {
		return nil
	}
	updater := newMilvusDeploymentUpdater(mc, r.Scheme, component)
	if updater.IsHPAEnabled() || updater.GetMergedComponentSpec().TerminationGracePeriodSeconds != nil {
		return nil
	}

	pod := &corev1.Pod{}
	if err := r.Get(ctx, NamespacedName(old.Namespace, old.Name+"-0"), pod); err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if !metav1.IsControlledBy(pod, old) || pod.UID == "" || pod.DeletionTimestamp != nil ||
		pod.Annotations[v1beta1.TerminationGracePeriodManagedAnnotation] == v1beta1.TrueStr ||
		pod.Spec.TerminationGracePeriodSeconds == nil || *pod.Spec.TerminationGracePeriodSeconds != int64(oneMonthSeconds) {
		return nil
	}
	if !changed && (target != string(pod.UID) || old.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType) {
		return nil
	}
	grace, err := queryNodeRebuildGracePeriod(mc, component)
	if err != nil {
		return err
	}
	if changed {
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations[queryNodeRolloutPodUID] = string(pod.UID)
		cur.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
		return nil
	}

	// A rollback can make the original Pod current again.
	if old.Status.ObservedGeneration < old.Generation || old.Status.UpdateRevision == "" {
		return ErrRequeue
	}
	if pod.Labels[appsv1.StatefulSetRevisionLabel] == old.Status.UpdateRevision {
		return nil
	}
	if err := r.deleteQueryNodePodForRebuild(ctx, mc, pod, grace); err != nil {
		return err
	}
	return ErrRequeue
}
