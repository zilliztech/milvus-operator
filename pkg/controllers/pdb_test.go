package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	policyv1 "k8s.io/api/policy/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestReconcilePDBs(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	mockClient := env.MockClient
	ctx := env.ctx

	t.Run("no PDB spec, no existing PDBs", func(t *testing.T) {
		mc := env.Inst
		mc.Spec.Mode = v1beta1.MilvusModeStandalone
		mc.Default()

		mockClient.EXPECT().List(gomock.Any(), gomock.AssignableToTypeOf(&policyv1.PodDisruptionBudgetList{}), gomock.Any()).
			Return(nil)

		err := r.ReconcilePDBs(ctx, mc)
		assert.NoError(t, err)
	})

	t.Run("error propagated from invalid component PDB", func(t *testing.T) {
		mc := env.Inst
		mc.Spec.Mode = v1beta1.MilvusModeStandalone
		one := intstr.FromInt(1)
		mc.Spec.Com.Standalone = &v1beta1.MilvusStandalone{}
		mc.Spec.Com.Standalone.PodDisruptionBudget = &v1beta1.PodDisruptionBudgetSpec{
			MinAvailable:   &one,
			MaxUnavailable: &one,
		}
		mc.Default()

		err := r.ReconcilePDBs(ctx, mc)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "minAvailable and maxUnavailable")
	})

	t.Run("cleans up stale PDB when component leaves active topology (e.g. CDC disabled)", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		one := intstr.FromInt(1)
		mc.Spec.Com.Proxy.PodDisruptionBudget = &v1beta1.PodDisruptionBudgetSpec{
			MaxUnavailable: &one,
		}
		// CDC is nil (disabled / not in GetComponentsBySpec), but an old controlled CDC PDB exists
		isController := true

		mockClient.EXPECT().Get(gomock.Any(), NamespacedName(mc.Namespace, "mc-milvus-proxy-pdb"), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
				existing := obj.(*policyv1.PodDisruptionBudget)
				existing.Name = "mc-milvus-proxy-pdb"
				existing.Namespace = mc.Namespace
				existing.OwnerReferences = []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}}
				existing.Spec = policyv1.PodDisruptionBudgetSpec{
					MaxUnavailable: &one,
					Selector:       &metav1.LabelSelector{MatchLabels: NewComponentAppLabels(mc.Name, Proxy.Name)},
				}
				return nil
			})

		mockClient.EXPECT().List(gomock.Any(), gomock.AssignableToTypeOf(&policyv1.PodDisruptionBudgetList{}), gomock.Any()).
			DoAndReturn(func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
				pdbList := list.(*policyv1.PodDisruptionBudgetList)
				pdbList.Items = []policyv1.PodDisruptionBudget{
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "mc-milvus-proxy-pdb",
							Namespace:       mc.Namespace,
							OwnerReferences: []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}},
						},
					},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name:            "mc-milvus-cdc-pdb",
							Namespace:       mc.Namespace,
							OwnerReferences: []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}},
						},
					},
					{
						// User-managed PDB without controller ownerRef should NOT be deleted
						ObjectMeta: metav1.ObjectMeta{
							Name:      "mc-milvus-datanode-pdb",
							Namespace: mc.Namespace,
						},
					},
				}
				return nil
			})

		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).
			Do(func(_ context.Context, obj client.Object, _ ...client.DeleteOption) {
				assert.Equal(t, "mc-milvus-cdc-pdb", obj.GetName())
			}).Return(nil)

		err := r.ReconcilePDBs(ctx, mc)
		assert.NoError(t, err)
	})
}

func TestCreateOrUpdatePDB(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	mockClient := env.MockClient
	ctx := env.ctx

	t.Run("create new PDB with maxUnavailable and AlwaysAllow", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		one := intstr.FromInt(1)
		alwaysAllow := policyv1.AlwaysAllow
		pdbSpec := &v1beta1.PodDisruptionBudgetSpec{
			MaxUnavailable:             &one,
			UnhealthyPodEvictionPolicy: &alwaysAllow,
		}

		mockClient.EXPECT().Get(gomock.Any(), NamespacedName(mc.Namespace, "mc-milvus-proxy-pdb"), gomock.Any()).
			Return(kerrors.NewNotFound(schema.GroupResource{}, "not-found"))
		mockClient.EXPECT().Create(gomock.Any(), gomock.Any()).
			Do(func(_ context.Context, obj client.Object, _ ...client.CreateOption) {
				pdb := obj.(*policyv1.PodDisruptionBudget)
				assert.Equal(t, "mc-milvus-proxy-pdb", pdb.Name)
				assert.Equal(t, mc.Namespace, pdb.Namespace)
				assert.Equal(t, &one, pdb.Spec.MaxUnavailable)
				assert.Nil(t, pdb.Spec.MinAvailable)
				assert.Equal(t, &alwaysAllow, pdb.Spec.UnhealthyPodEvictionPolicy)
				assert.Equal(t, NewComponentAppLabels(mc.Name, Proxy.Name), pdb.Spec.Selector.MatchLabels)
				assert.True(t, metav1.IsControlledBy(pdb, &mc))
			}).Return(nil)

		err := r.createOrUpdatePDB(ctx, mc, Proxy, pdbSpec)
		assert.NoError(t, err)
	})

	t.Run("update existing controlled PDB when spec changes", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		two := intstr.FromInt(2)
		one := intstr.FromInt(1)
		isController := true
		pdbSpec := &v1beta1.PodDisruptionBudgetSpec{
			MinAvailable: &two,
		}

		mockClient.EXPECT().Get(gomock.Any(), NamespacedName(mc.Namespace, "mc-milvus-querynode-pdb"), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
				existing := obj.(*policyv1.PodDisruptionBudget)
				existing.Name = "mc-milvus-querynode-pdb"
				existing.Namespace = mc.Namespace
				existing.OwnerReferences = []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}}
				existing.Spec = policyv1.PodDisruptionBudgetSpec{
					MaxUnavailable: &one,
					Selector: &metav1.LabelSelector{
						MatchLabels: NewComponentAppLabels(mc.Name, QueryNode.Name),
					},
				}
				return nil
			})
		mockClient.EXPECT().Update(gomock.Any(), gomock.Any()).
			Do(func(_ context.Context, obj client.Object, _ ...client.UpdateOption) {
				pdb := obj.(*policyv1.PodDisruptionBudget)
				assert.Equal(t, &two, pdb.Spec.MinAvailable)
				assert.Nil(t, pdb.Spec.MaxUnavailable)
			}).Return(nil)

		err := r.createOrUpdatePDB(ctx, mc, QueryNode, pdbSpec)
		assert.NoError(t, err)
	})

	t.Run("no update when existing controlled PDB matches desired", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		one := intstr.FromInt(1)
		isController := true
		pdbSpec := &v1beta1.PodDisruptionBudgetSpec{
			MaxUnavailable: &one,
		}

		mockClient.EXPECT().Get(gomock.Any(), NamespacedName(mc.Namespace, "mc-milvus-querynode-pdb"), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
				existing := obj.(*policyv1.PodDisruptionBudget)
				existing.Name = "mc-milvus-querynode-pdb"
				existing.Namespace = mc.Namespace
				existing.OwnerReferences = []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}}
				existing.Spec = policyv1.PodDisruptionBudgetSpec{
					MaxUnavailable: &one,
					Selector: &metav1.LabelSelector{
						MatchLabels: NewComponentAppLabels(mc.Name, QueryNode.Name),
					},
				}
				return nil
			})

		err := r.createOrUpdatePDB(ctx, mc, QueryNode, pdbSpec)
		assert.NoError(t, err)
	})

	t.Run("error when existing PDB with same name is not controlled by Milvus", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		one := intstr.FromInt(1)
		pdbSpec := &v1beta1.PodDisruptionBudgetSpec{
			MaxUnavailable: &one,
		}

		mockClient.EXPECT().Get(gomock.Any(), NamespacedName(mc.Namespace, "mc-milvus-proxy-pdb"), gomock.Any()).
			DoAndReturn(func(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
				existing := obj.(*policyv1.PodDisruptionBudget)
				existing.Name = "mc-milvus-proxy-pdb"
				existing.Namespace = mc.Namespace
				// No OwnerReference -> user-managed PDB
				return nil
			})

		err := r.createOrUpdatePDB(ctx, mc, Proxy, pdbSpec)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "mc-milvus-proxy-pdb")
		assert.Contains(t, err.Error(), "not controlled by Milvus")
	})
}
