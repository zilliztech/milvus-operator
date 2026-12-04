package controllers

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	policyv1 "k8s.io/api/policy/v1"
	policyv1beta1 "k8s.io/api/policy/v1beta1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestSetupWithManagerPDBWatch(t *testing.T) {
	for _, test := range []struct {
		name    string
		version schema.GroupVersion
		watches int
	}{
		{name: "policy/v1 supports PDB watch", version: policyv1.SchemeGroupVersion, watches: 4},
		{name: "policy/v1beta1 keeps other watches", version: policyv1beta1.SchemeGroupVersion, watches: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, v1beta1.AddToScheme(scheme))
			mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{test.version})
			mapper.Add(test.version.WithKind("PodDisruptionBudget"), meta.RESTScopeNamespace)
			mgr := NewMockManager(gomock.NewController(t))
			mgr.EXPECT().GetRESTMapper().Return(mapper).AnyTimes()
			mgr.EXPECT().GetScheme().Return(scheme).AnyTimes()
			mgr.EXPECT().GetLogger().Return(logr.Discard())
			mgr.EXPECT().GetControllerOptions().Return(ctrlconfig.Controller{SkipNameValidation: ptr.To(true)}).AnyTimes()
			mgr.EXPECT().Add(gomock.Any()).Return(nil)
			// The builder requests the cache once per watch. Milvus, Deployment,
			// and Secret watches are always registered.
			mgr.EXPECT().GetCache().Return(nil).Times(test.watches)

			require.NoError(t, (&MilvusReconciler{}).SetupWithManager(mgr))
		})
	}

	t.Run("discovery errors are returned", func(t *testing.T) {
		mgr := NewMockManager(gomock.NewController(t))
		mgr.EXPECT().GetRESTMapper().Return(failingPDBDiscoveryMapper{})

		require.ErrorIs(t, (&MilvusReconciler{}).SetupWithManager(mgr), assert.AnError)
	})
}

type failingPDBDiscoveryMapper struct {
	meta.RESTMapper
}

func (failingPDBDiscoveryMapper) RESTMapping(schema.GroupKind, ...string) (*meta.RESTMapping, error) {
	return nil, assert.AnError
}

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

	noMatch := &meta.NoKindMatchError{
		GroupKind:        policyv1.SchemeGroupVersion.WithKind("PodDisruptionBudget").GroupKind(),
		SearchedVersions: []string{"v1"},
	}
	for _, test := range []struct {
		name string
		pdb  *v1beta1.Values
		err  error
		fail bool
	}{
		{name: "missing API and no PDB spec", err: noMatch},
		{name: "missing API with a valid PDB spec", pdb: &v1beta1.Values{Data: map[string]interface{}{"maxUnavailable": 1}}, err: noMatch, fail: true},
		{name: "missing API with an invalid PDB spec", pdb: &v1beta1.Values{Data: map[string]interface{}{"maxUnavailable": []int{1}}}, err: noMatch, fail: true},
		{name: "list denied and no PDB spec", err: kerrors.NewForbidden(schema.GroupResource{Group: "policy", Resource: "poddisruptionbudgets"}, "", assert.AnError), fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			mc := env.Inst.DeepCopy()
			mc.Spec.Com.Standalone.PodDisruptionBudget = test.pdb
			mockClient.EXPECT().List(gomock.Any(), gomock.AssignableToTypeOf(&policyv1.PodDisruptionBudgetList{}), gomock.Any()).Return(test.err)

			err := r.ReconcilePDBs(ctx, *mc)
			if test.fail {
				assert.ErrorIs(t, err, test.err)
			} else {
				assert.NoError(t, err)
			}
		})
	}

	t.Run("error propagated from invalid empty or dual-budget PDB", func(t *testing.T) {
		mc := env.Inst
		mc.Spec.Mode = v1beta1.MilvusModeStandalone
		mc.Spec.Com.Standalone = &v1beta1.MilvusStandalone{}
		mc.Spec.Com.Standalone.PodDisruptionBudget = &v1beta1.Values{Data: map[string]interface{}{}}
		mc.Default()

		mockClient.EXPECT().List(gomock.Any(), gomock.AssignableToTypeOf(&policyv1.PodDisruptionBudgetList{}), gomock.Any()).
			Return(nil)

		err := r.ReconcilePDBs(ctx, mc)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable")
	})

	t.Run("conflict on one component does not block stale PDB cleanup on another", func(t *testing.T) {
		mc := env.Inst
		mc.UID = types.UID("milvus-uid-1")
		mc.Spec.Mode = v1beta1.MilvusModeCluster
		mc.Default()
		mc.Spec.Com.Proxy.PodDisruptionBudget = &v1beta1.Values{Data: map[string]interface{}{"maxUnavailable": 1}}
		// QueryNode PDB was removed, CDC is disabled; Proxy has a conflicting external PDB
		isController := true

		mockClient.EXPECT().List(gomock.Any(), gomock.AssignableToTypeOf(&policyv1.PodDisruptionBudgetList{}), gomock.Any()).
			DoAndReturn(func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
				pdbList := list.(*policyv1.PodDisruptionBudgetList)
				pdbList.Items = []policyv1.PodDisruptionBudget{
					{
						// Conflicting external PDB with DIFFERENT name matching proxy pods
						ObjectMeta: metav1.ObjectMeta{
							Name:      "manual-proxy-pdb",
							Namespace: mc.Namespace,
						},
						Spec: policyv1.PodDisruptionBudgetSpec{
							Selector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									AppLabelInstance:  mc.Name,
									AppLabelComponent: Proxy.Name,
								},
							},
						},
					},
					{
						// Stale controlled QueryNode PDB should still be deleted
						ObjectMeta: metav1.ObjectMeta{
							Name:            "mc-milvus-querynode-pdb",
							Namespace:       mc.Namespace,
							OwnerReferences: []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}},
						},
					},
					{
						// Stale controlled CDC PDB (left active topology) should still be deleted
						ObjectMeta: metav1.ObjectMeta{
							Name:            "mc-milvus-cdc-pdb",
							Namespace:       mc.Namespace,
							OwnerReferences: []metav1.OwnerReference{{UID: mc.UID, Controller: &isController}},
						},
					},
				}
				return nil
			})

		deleted := map[string]bool{}
		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Times(2).
			Do(func(_ context.Context, obj client.Object, _ ...client.DeleteOption) {
				deleted[obj.GetName()] = true
			}).Return(nil)

		err := r.ReconcilePDBs(ctx, mc)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "manual-proxy-pdb")
		assert.True(t, deleted["mc-milvus-querynode-pdb"])
		assert.True(t, deleted["mc-milvus-cdc-pdb"])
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

		err := r.createOrUpdatePDB(ctx, mc, Proxy, pdbSpec, nil)
		assert.NoError(t, err)
	})

	t.Run("report error when apiserver drops unhealthyPodEvictionPolicy", func(t *testing.T) {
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
				// Simulate Kubernetes <= 1.26 stripping the field on write
				pdb := obj.(*policyv1.PodDisruptionBudget)
				pdb.Spec.UnhealthyPodEvictionPolicy = nil
			}).Return(nil)

		err := r.createOrUpdatePDB(ctx, mc, Proxy, pdbSpec, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "PDBUnhealthyPodEvictionPolicy")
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

		err := r.createOrUpdatePDB(ctx, mc, QueryNode, pdbSpec, nil)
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
				return nil
			})

		err := r.createOrUpdatePDB(ctx, mc, Proxy, pdbSpec, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "mc-milvus-proxy-pdb")
		assert.Contains(t, err.Error(), "not controlled by Milvus")
	})
}

func TestPDBEventPredicate(t *testing.T) {
	p := pdbEventPredicate()
	oldPDB := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Generation: 1}}
	sameGenPDB := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Generation: 1}}
	newGenPDB := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Generation: 2}}

	assert.False(t, p.Create(event.CreateEvent{Object: oldPDB}))
	assert.False(t, p.Generic(event.GenericEvent{Object: oldPDB}))
	assert.True(t, p.Delete(event.DeleteEvent{Object: oldPDB}))
	assert.False(t, p.Update(event.UpdateEvent{ObjectOld: oldPDB, ObjectNew: sameGenPDB}))
	assert.True(t, p.Update(event.UpdateEvent{ObjectOld: oldPDB, ObjectNew: newGenPDB}))
}
