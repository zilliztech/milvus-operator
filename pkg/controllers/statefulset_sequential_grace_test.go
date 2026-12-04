package controllers

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestSequentialStorageTerminationGrace(t *testing.T) {
	for _, tc := range []struct {
		name       string
		component  MilvusComponent
		annotation string
		podGrace   int64
		wantGrace  *int64
	}{
		{"querynode-override", QueryNode, "120", int64(oneMonthSeconds), int64Ptr(120)},
		{"querynode-default", QueryNode, "", int64(oneMonthSeconds), int64Ptr(60)},
		{"default-preserves-shorter-grace", QueryNode, "", 10, int64Ptr(10)},
		{"default-preserves-zero-pod-grace", QueryNode, "", 0, nil},
		{"preserve-shorter-grace", QueryNode, "60", 10, int64Ptr(10)},
		{"preserve-zero-pod-grace", QueryNode, "60", 0, nil},
		{"datanode-default-unchanged", DataNode, "", int64(oneMonthSeconds), nil},
		{"indexnode-default-unchanged", IndexNode, "", int64(oneMonthSeconds), nil},
		{"datanode-ignores-querynode-option", DataNode, "60", int64(oneMonthSeconds), nil},
		{"indexnode-ignores-querynode-option", IndexNode, "60", int64(oneMonthSeconds), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, mc, component, old := sequentialFixture(t, false, false, tc.component)
			ctx := context.Background()
			delete(mc.Annotations, queryNodeRebuildGracePeriodAnnotation)
			if tc.annotation != "" {
				mc.Annotations[queryNodeRebuildGracePeriodAnnotation] = tc.annotation
			}
			require.NoError(t, r.Update(ctx, mc))
			claim := storageRemovalPVC(t, r, old, "qn-data-"+old.Name+"-0")
			pod := &corev1.Pod{}
			require.NoError(t, r.Get(ctx, NamespacedName(mc.Namespace, old.Name+"-0"), pod))
			pod.Spec.TerminationGracePeriodSeconds = &tc.podGrace
			require.NoError(t, r.Update(ctx, pod))
			deletes := 0
			r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				options := (&client.DeleteOptions{}).ApplyOptions(opts)
				if _, ok := obj.(*appsv1.StatefulSet); ok {
					require.Equal(t, metav1.DeletePropagationOrphan, *options.PropagationPolicy)
					require.Zero(t, deletes, "orphaning must preserve every Pod")
				}
				if p, ok := obj.(*corev1.Pod); ok {
					deletes++
					require.Equal(t, old.Name+"-0", p.Name)
					require.Equal(t, tc.wantGrace, options.GracePeriodSeconds)
					require.Equal(t, p.UID, *options.Preconditions.UID)
					require.Equal(t, p.ResourceVersion, *options.Preconditions.ResourceVersion)
				}
				return c.Delete(ctx, obj, opts...)
			}})
			for i := 0; i < 3; i++ {
				require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			}
			sequentialAdopt(t, r, mc, component, old)
			require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			require.Equal(t, 1, deletes)
			// Restart with only persisted state. A terminating Pod still blocks
			// subsequent ordinals and PVC cleanup; its deadline is not reset.
			r = &MilvusReconciler{Client: r.Client, Scheme: r.Scheme}
			for i := 0; i < 2; i++ {
				require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
			}
			require.Equal(t, 1, deletes)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(claim), claim))
			require.Nil(t, claim.DeletionTimestamp)
		})
	}
}

func TestSequentialStorageDefaultGraceDoesNotRollUnchangedWorkload(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		t.Run(fmt.Sprintf("grouped=%t", grouped), func(t *testing.T) {
			r, mc, component, sts := storageRemovalFixture(t, grouped)
			ctx := context.Background()
			require.NoError(t, r.Create(ctx, &mc))
			pod := sequentialCreatePod(t, r, sts, 0, "existing-pod")
			before := sts.Spec.Template.DeepCopy()
			r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
				t.Fatal("the default must not trigger a workload or Pod replacement")
				return nil
			}})
			for i := 0; i < 3; i++ {
				require.NoError(t, r.cleanupStatefulSetWorkloadModes(ctx, mc))
				require.NoError(t, r.ReconcileComponentStatefulSet(ctx, mc, component))
			}
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), sts))
			require.Equal(t, *before, sts.Spec.Template)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(pod), pod))
			require.Nil(t, pod.DeletionTimestamp)
			require.Equal(t, int64Ptr(int64(oneMonthSeconds)), pod.Spec.TerminationGracePeriodSeconds)
			require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(&mc), &mc))
			require.False(t, hasStorageMigrationLock(mc))
		})
	}
}

func TestSequentialStorageRejectsInvalidTerminationGrace(t *testing.T) {
	for _, pending := range []bool{false, true} {
		for _, raw := range []string{"", "0", "-1", "abc", "2147483648"} {
			t.Run(fmt.Sprintf("pending=%t/value=%q", pending, raw), func(t *testing.T) {
				r, mc, component, old := sequentialFixture(t, true, false)
				ctx := context.Background()
				if pending {
					for i := 0; i < 3; i++ {
						require.ErrorIs(t, sequentialStep(t, r, mc, component), ErrRequeue)
					}
					sequentialAdopt(t, r, mc, component, old)
				}
				mc.Annotations[queryNodeRebuildGracePeriodAnnotation] = raw
				require.NoError(t, r.Update(ctx, mc))
				r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
					t.Fatal("invalid grace must block controller, Pod and PVC deletion")
					return nil
				}})
				require.ErrorContains(t, sequentialStep(t, r, mc, component), queryNodeRebuildGracePeriodAnnotation)
				require.Equal(t, pending, hasStorageMigrationLock(*mc), "invalid input must not acquire a new lock")
			})
		}
	}
}
