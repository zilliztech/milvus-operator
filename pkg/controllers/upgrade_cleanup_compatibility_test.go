package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestIndexNodeStatefulSetCleanupWaitsForUpgrade(t *testing.T) {
	for _, scenario := range []string{"statefulset", "orphaned claims", "deployment"} {
		t.Run(scenario, func(t *testing.T) {
			r, mc, component, sts := storageRemovalFixture(t, false, IndexNode)
			ctx := context.Background()
			claim := storageRemovalPVC(t, r, sts, "qn-data-"+sts.Name+"-0")
			if scenario != "statefulset" {
				removeCleanupFixtureStatefulSet(t, r, sts)
			}
			deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
				Name: sts.Name, Namespace: mc.Namespace, Labels: component.GetSelectorLabels(mc.Name),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(&mc, v1beta1.GroupVersion.WithKind("Milvus"))},
			}}
			if scenario == "deployment" {
				require.NoError(t, r.Create(ctx, deployment))
			}
			mc.Spec.Com.Image, mc.Spec.Com.Version = "milvus:v2.6.15", "2.6.15"
			// The requested version has changed, but the running Proxy is still old.
			mc.Status.ComponentsDeployStatus = map[string]v1beta1.ComponentDeployStatus{
				ProxyName: {Image: "milvus:v2.5.25"},
			}
			require.False(t, Proxy.IsImageUpdated(&mc))
			for range 2 {
				require.NoError(t, r.cleanupStatefulSetWorkloadModes(ctx, mc))
				require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(claim), &corev1.PersistentVolumeClaim{}))
				if scenario == "statefulset" {
					current := &appsv1.StatefulSet{}
					require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), current))
					require.Nil(t, current.DeletionTimestamp)
				}
				if scenario == "deployment" {
					require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(deployment), &appsv1.Deployment{}))
				}
				// Seeing the requested image alone is not sufficient: the Proxy
				// rollout must also be complete. Recreate the reconciler as well.
				mc.Status.ComponentsDeployStatus[ProxyName] = v1beta1.ComponentDeployStatus{Image: mc.Spec.Com.Image}
				r = &MilvusReconciler{Client: r.Client, Scheme: r.Scheme}
			}
			mc.Status.ComponentsDeployStatus[ProxyName] = v1beta1.ComponentDeployStatus{
				Image: mc.Spec.Com.Image,
				Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{
					Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue,
					Reason: v1beta1.NewReplicaSetAvailableReason,
				}}},
			}
			require.True(t, Proxy.IsImageUpdated(&mc))
			require.ErrorIs(t, r.cleanupStatefulSetWorkloadModes(ctx, mc), ErrRequeue)
			switch scenario {
			case "statefulset":
				current := &appsv1.StatefulSet{}
				require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(sts), current))
				require.NotNil(t, current.DeletionTimestamp)
			case "orphaned claims":
				require.True(t, kerrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(claim), &corev1.PersistentVolumeClaim{})))
			case "deployment":
				require.True(t, kerrors.IsNotFound(r.Get(ctx, client.ObjectKeyFromObject(deployment), &appsv1.Deployment{})))
			}
		})
	}
}

func TestHPAUpdateRequiresOwnership(t *testing.T) {
	for _, ownership := range []string{"owned", "unowned", "previous-instance", "non-controller"} {
		for _, matching := range []bool{false, true} {
			t.Run(ownership+map[bool]string{false: "/different-spec", true: "/matching-spec"}[matching], func(t *testing.T) {
				env := newTestEnv(t)
				defer env.checkMocks()
				r := env.Reconciler
				require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
				mc := env.Inst
				mc.UID = "current-instance"
				spec := &v1beta1.HPASpec{MaxReplicas: 5}
				hpa, err := r.buildHPA(env.ctx, mc, MilvusStandalone, spec, "desired")
				require.NoError(t, err)
				hpa.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(&mc, v1beta1.GroupVersion.WithKind("Milvus"))}
				switch ownership {
				case "unowned":
					hpa.OwnerReferences = nil
				case "previous-instance":
					hpa.OwnerReferences[0].UID = "previous-instance"
				case "non-controller":
					hpa.OwnerReferences[0].Controller = boolPtr(false)
				}
				if !matching {
					hpa.Spec.ScaleTargetRef.Name = "user-workload"
				}
				before := hpa.DeepCopy()
				r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(hpa).Build()
				err = r.createOrUpdateHPA(env.ctx, mc, MilvusStandalone, spec, "desired")
				actual := &autoscalingv2.HorizontalPodAutoscaler{}
				require.NoError(t, r.Get(env.ctx, client.ObjectKeyFromObject(hpa), actual))
				if ownership == "owned" {
					require.NoError(t, err)
					require.Equal(t, "desired", actual.Spec.ScaleTargetRef.Name)
				} else {
					require.ErrorContains(t, err, "not controlled by this Milvus")
					require.Equal(t, before.Spec, actual.Spec)
					require.Equal(t, before.OwnerReferences, actual.OwnerReferences)
				}
			})
		}
	}
}

func TestRolloutDiscoveryIgnoresForeignDeployments(t *testing.T) {
	for _, grouped := range []bool{false, true} {
		for _, ownership := range []string{"unowned", "previous-instance", "non-controller"} {
			t.Run(ownership+map[bool]string{false: "/legacy", true: "/grouped"}[grouped], func(t *testing.T) {
				env := newTestEnv(t)
				defer env.checkMocks()
				r := env.Reconciler
				require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
				mc := env.Inst
				mc.UID = "current-instance"
				component := QueryNode
				if grouped {
					component.DeploymentGroup = &v1beta1.DeploymentGroup{Name: "az-a"}
				}
				owner := *metav1.NewControllerRef(&mc, v1beta1.GroupVersion.WithKind("Milvus"))
				old := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
					Name: "owned-legacy", Namespace: mc.Namespace,
					Labels: component.GetSelectorLabels(mc.Name), OwnerReferences: []metav1.OwnerReference{owner},
				}}
				foreign := old.DeepCopy()
				foreign.Name = "foreign-legacy"
				switch ownership {
				case "unowned":
					foreign.OwnerReferences = nil
				case "previous-instance":
					foreign.OwnerReferences[0].UID = "previous-instance"
				case "non-controller":
					foreign.OwnerReferences[0].Controller = boolPtr(false)
				}
				current, standby, foreignSlot := old.DeepCopy(), old.DeepCopy(), foreign.DeepCopy()
				current.Name, standby.Name, foreignSlot.Name = "owned-current", "owned-standby", "foreign-slot"
				v1beta1.Labels().SetGroupID(component.Name, current.Labels, 0)
				v1beta1.Labels().SetGroupID(component.Name, standby.Labels, 1)
				v1beta1.Labels().SetGroupID(component.Name, foreignSlot.Labels, 0)
				v1beta1.Labels().SetCurrentGroupID(&mc, component.GetStateKey(), 0)
				r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(old, foreign, current, standby, foreignSlot).Build()
				legacy, err := NewK8sUtil(r.Client).GetOldDeploy(env.ctx, mc, component)
				require.NoError(t, err)
				require.Equal(t, old.Name, legacy.Name)
				actualCurrent, actualStandby, err := NewDeployControllerBizUtil(component, r.Client, nil).GetDeploys(env.ctx, mc)
				require.NoError(t, err)
				require.Equal(t, current.Name, actualCurrent.Name)
				require.Equal(t, standby.Name, actualStandby.Name)
			})
		}
	}
}
