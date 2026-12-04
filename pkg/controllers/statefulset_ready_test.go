package controllers

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestSequentialStorageReadyPeriod(t *testing.T) {
	period, err := sequentialStorageReadyPeriod(v1beta1.Milvus{})
	require.NoError(t, err)
	require.Equal(t, 15*time.Second, period)
	for _, raw := range []string{"", "0", "-1", "1.5", "15s", " 15", "15 ", "invalid", "2147483648", "9223372036854775807"} {
		t.Run("invalid/"+raw, func(t *testing.T) {
			_, err := sequentialStorageReadyPeriod(v1beta1.Milvus{ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{sequentialStorageReadyAnnotation: raw},
			}})
			require.ErrorContains(t, err, sequentialStorageReadyAnnotation)
		})
	}
	for _, seconds := range []int64{1, 5, 15, 45, 2147483647} {
		period, err := sequentialStorageReadyPeriod(v1beta1.Milvus{ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{sequentialStorageReadyAnnotation: fmt.Sprint(seconds)},
		}})
		require.NoError(t, err)
		require.Equal(t, time.Duration(seconds)*time.Second, period)
	}
}

func sequentialReadyState(t *testing.T, r *MilvusReconciler, mc v1beta1.Milvus, component MilvusComponent) *statefulSetStorageState {
	t.Helper()
	svc := &corev1.Service{}
	require.NoError(t, r.Get(context.Background(), NamespacedName(mc.Namespace, component.GetDeploymentName(mc.Name)), svc))
	state, err := readStatefulSetStorageState(svc)
	require.NoError(t, err)
	return state
}

func TestSequentialStorageReadyCondition(t *testing.T) {
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{
		Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().Add(-20 * time.Second)),
	}}}}
	require.True(t, sequentialStoragePodReady(pod, 15*time.Second))
	require.False(t, sequentialStoragePodReady(pod, 45*time.Second))
	for name, mutate := range map[string]func(*corev1.Pod){
		"terminating":       func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now },
		"pending":           func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending },
		"not ready":         func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse },
		"unknown":           func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionUnknown },
		"missing condition": func(p *corev1.Pod) { p.Status.Conditions = nil },
		"missing timestamp": func(p *corev1.Pod) { p.Status.Conditions[0].LastTransitionTime = metav1.Time{} },
		"future timestamp": func(p *corev1.Pod) {
			p.Status.Conditions[0].LastTransitionTime = metav1.NewTime(time.Now().Add(time.Minute))
		},
		"ready again": func(p *corev1.Pod) { p.Status.Conditions[0].LastTransitionTime = metav1.Now() },
	} {
		t.Run(name, func(t *testing.T) {
			copy := pod.DeepCopy()
			mutate(copy)
			require.False(t, sequentialStoragePodReady(copy, time.Second))
		})
	}
}

func TestSequentialStorageConfiguredReadyLifecycle(t *testing.T) {
	for _, node := range []MilvusComponent{QueryNode, DataNode, IndexNode} {
		for _, attach := range []bool{true, false} {
			for _, seconds := range []int{0, 5, 45} { // zero means omit the annotation
				t.Run(fmt.Sprintf("%s/attach=%t/seconds=%d", node.Name, attach, seconds), func(t *testing.T) {
					r, mc, component, old := sequentialFixture(t, attach, false, node)
					ctx := context.Background()
					waitSeconds := seconds
					if seconds == 0 {
						waitSeconds = 15
					} else {
						mc.Annotations[sequentialStorageReadyAnnotation] = fmt.Sprint(seconds)
						require.NoError(t, r.Update(ctx, mc))
					}
					tooYoung := max(0, waitSeconds-10)
					setAge := func(ordinal, age int) {
						pod := &corev1.Pod{}
						require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, fmt.Sprintf("%s-%d", old.Name, ordinal)), pod))
						pod.Status.Conditions[0].LastTransitionTime = metav1.NewTime(time.Now().Add(-time.Duration(age) * time.Second))
						require.NoError(t, r.Status().Update(ctx, pod))
					}
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue) // lock
					setAge(0, tooYoung)
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
					state := sequentialReadyState(t, r, *mc, component)
					require.Nil(t, state.Pending, "wait before recording the original Pods")
					setAge(0, waitSeconds+5)
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue) // journal
					setAge(0, tooYoung)
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
					require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(old), old))
					require.Nil(t, old.DeletionTimestamp, "wait before orphaning the controller")
					setAge(0, waitSeconds+5)
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue) // orphan
					current := sequentialAdopt(t, r, mc, component, old)
					var claims []*corev1.PersistentVolumeClaim
					if !attach {
						claims = append(claims, storageRemovalPVC(t, r, old, fmt.Sprintf("qn-data-%s-0", old.Name)))
					}
					for i := 0; i < 3; i++ {
						// Re-read the CR and Ready timestamp after a controller restart.
						r = &MilvusReconciler{Client: r.Client, Scheme: r.Scheme}
						require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
						pod := &corev1.Pod{}
						require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, fmt.Sprintf("%s-%d", old.Name, i)), pod))
						require.NotNil(t, pod.DeletionTimestamp)
						pod.Finalizers = nil
						require.NoError(t, r.Update(ctx, pod))
						sequentialCreatePod(t, r, current, i, types.UID(fmt.Sprintf("new-%d", i)))
						setAge(i, tooYoung)
						require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
						require.NotNil(t, sequentialReadyState(t, r, *mc, component).Pending)
						if i < 2 {
							peer := &corev1.Pod{}
							require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, fmt.Sprintf("%s-%d", old.Name, i+1)), peer))
							require.Nil(t, peer.DeletionTimestamp, "wait before deleting the next Pod")
						}
						for _, claim := range claims {
							require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(claim), &corev1.PersistentVolumeClaim{}))
						}
						setAge(i, waitSeconds+5)
					}
					for i := 0; i < 6; i++ {
						err := sequentialStep(t, r, mc, component)
						require.True(t, err == nil || err == ErrRequeue, "%v", err)
					}
					require.Nil(t, sequentialReadyState(t, r, *mc, component).Pending)
					require.Empty(t, mc.Annotations[statefulSetStorageLockAnnotation])
				})
			}
		}
	}
}

func TestSequentialStorageReadyPeriodChangeAndPeerGroups(t *testing.T) {
	for _, node := range []MilvusComponent{QueryNode, DataNode} {
		t.Run(node.Name, func(t *testing.T) {
			r, mc, component, old := sequentialFixture(t, true, true, node)
			ctx := context.Background()
			for i := 0; i < 3; i++ {
				require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			}
			current := sequentialAdopt(t, r, mc, component, old)
			peer := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "other-group-0", Namespace: mc.Namespace,
				Labels: NewComponentAppLabels(mc.Name, component.Name)},
				Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{
					Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().Add(-20 * time.Second)),
				}}}}
			require.NoError(t, r.Create(ctx, peer))
			mc.Annotations[sequentialStorageReadyAnnotation] = "45"
			require.NoError(t, r.Update(ctx, mc))
			r = &MilvusReconciler{Client: r.Client, Scheme: r.Scheme}
			require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			pod := &corev1.Pod{}
			require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, current.Name+"-0"), pod))
			require.Nil(t, pod.DeletionTimestamp, "another group must meet the configured interval too")
			// Removing the annotation restores the default without changing the spec lock.
			delete(mc.Annotations, sequentialStorageReadyAnnotation)
			require.NoError(t, r.Update(ctx, mc))
			r = &MilvusReconciler{Client: r.Client, Scheme: r.Scheme}
			require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(pod), pod))
			require.NotNil(t, pod.DeletionTimestamp)
		})
	}
}

func TestSequentialStorageInvalidReadyPeriodBlocksMutation(t *testing.T) {
	for _, stage := range []string{"before lock", "before orphan", "before replacement"} {
		t.Run(stage, func(t *testing.T) {
			r, mc, component, old := sequentialFixture(t, true, false)
			ctx := context.Background()
			if stage != "before lock" {
				for i := 0; i < 2; i++ {
					require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
				}
			}
			if stage == "before replacement" {
				require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
				old = sequentialAdopt(t, r, mc, component, old)
			}
			mc.Annotations[sequentialStorageReadyAnnotation] = "0"
			require.NoError(t, r.Update(ctx, mc))
			require.ErrorContains(t, sequentialStep(t, r, mc, component), sequentialStorageReadyAnnotation)
			sts := &appsv1.StatefulSet{}
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(old), sts))
			require.Nil(t, sts.DeletionTimestamp)
			for i := 0; i < 3; i++ {
				pod := &corev1.Pod{}
				require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, fmt.Sprintf("%s-%d", old.Name, i)), pod))
				require.Nil(t, pod.DeletionTimestamp)
			}
			if stage == "before lock" {
				require.Empty(t, mc.Annotations[statefulSetStorageLockAnnotation])
			}
			// A metadata-only correction resumes the existing operation.
			delete(mc.Annotations, sequentialStorageReadyAnnotation)
			require.NoError(t, r.Update(ctx, mc))
			require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
		})
	}
}
