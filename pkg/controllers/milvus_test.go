package controllers

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/helm"
)

func TestCluster_Finalize(t *testing.T) {
	env := newTestEnv(t)
	r := env.Reconciler
	mockClient := env.MockClient
	ctx := env.ctx
	m := env.Inst
	mockHelm := helm.NewMockClient(env.Ctrl)
	helm.SetDefaultClient(mockHelm)
	errTest := errors.New("test")
	m.Spec.Mode = v1beta1.MilvusModeCluster
	m.Spec.Dep.MsgStreamType = v1beta1.MsgStreamTypePulsar
	m.Default()

	t.Run("no delete", func(t *testing.T) {
		err := Finalize(ctx, r, m)
		assert.NoError(t, err)
	})

	t.Run("etcd delete pvc", func(t *testing.T) {
		defer env.checkMocks()
		m.Spec.Dep.Etcd.InCluster.DeletionPolicy = v1beta1.DeletionPolicyDelete
		m.Spec.Dep.Etcd.InCluster.PVCDeletion = true
		mockHelm.EXPECT().Uninstall(gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()).
			Do(func(ctx context.Context, list client.ObjectList, opts ...client.ListOption) {
				pvcList := list.(*corev1.PersistentVolumeClaimList)
				pvcList.Items = []corev1.PersistentVolumeClaim{
					{},
				}
			})
		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any())
		err := Finalize(ctx, r, m)
		assert.NoError(t, err)
	})

	t.Run("pulsar delete pvc", func(t *testing.T) {
		defer env.checkMocks()
		m.Spec.Dep.Etcd.InCluster.DeletionPolicy = v1beta1.DeletionPolicyRetain
		m.Spec.Dep.Pulsar.InCluster.DeletionPolicy = v1beta1.DeletionPolicyDelete
		m.Spec.Dep.Pulsar.InCluster.PVCDeletion = true
		mockHelm.EXPECT().Uninstall(gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()).
			Do(func(ctx context.Context, list client.ObjectList, opts ...client.ListOption) {
				pvcList := list.(*corev1.PersistentVolumeClaimList)
				pvcList.Items = []corev1.PersistentVolumeClaim{
					{},
				}
			})
		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any())
		err := Finalize(ctx, r, m)
		assert.NoError(t, err)
	})

	t.Run("storage uninstall failed", func(t *testing.T) {
		defer env.checkMocks()
		m.Spec.Dep.Pulsar.InCluster.DeletionPolicy = v1beta1.DeletionPolicyRetain
		m.Spec.Dep.Storage.InCluster.DeletionPolicy = v1beta1.DeletionPolicyDelete
		m.Spec.Dep.Storage.InCluster.PVCDeletion = true
		mockHelm.EXPECT().Uninstall(gomock.Any(), gomock.Any()).Return(errTest)
		err := Finalize(ctx, r, m)
		assert.Error(t, err)
	})

	t.Run("storage list failed", func(t *testing.T) {
		defer env.checkMocks()
		mockHelm.EXPECT().Uninstall(gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()).
			Do(func(ctx context.Context, list client.ObjectList, opts ...client.ListOption) {
				pvcList := list.(*corev1.PersistentVolumeClaimList)
				pvcList.Items = []corev1.PersistentVolumeClaim{
					{},
				}
			}).Return(errTest)
		err := Finalize(ctx, r, m)
		assert.Error(t, err)
	})

	t.Run("storage delete failed", func(t *testing.T) {
		defer env.checkMocks()
		mockHelm.EXPECT().Uninstall(gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any())
		mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()).
			Do(func(ctx context.Context, list client.ObjectList, opts ...client.ListOption) {
				pvcList := list.(*corev1.PersistentVolumeClaimList)
				pvcList.Items = []corev1.PersistentVolumeClaim{
					{},
				}
			})
		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(errTest)
		err := Finalize(ctx, r, m)
		assert.Error(t, err)
	})

	t.Run("dependency external ignored", func(t *testing.T) {
		m.Spec.Dep.Etcd.External = true
		m.Spec.Dep.Pulsar.External = true
		m.Spec.Dep.Storage.External = true
		m.Spec.Dep.Etcd.InCluster = nil
		m.Spec.Dep.Pulsar.InCluster = nil
		m.Spec.Dep.Storage.InCluster = nil
		err := Finalize(ctx, r, m)
		assert.NoError(t, err)
	})

	t.Run("delete built-in mq pvc, ignore not found error", func(t *testing.T) {
		defer env.checkMocks()

		m.Spec.Dep.MsgStreamType = v1beta1.MsgStreamTypeRocksMQ
		m.Spec.Dep.RocksMQ.Persistence.Enabled = true
		m.Spec.Dep.RocksMQ.Persistence.PVCDeletion = true

		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(k8sErrors.NewNotFound(schema.GroupResource{}, "mockErr"))
		err := Finalize(ctx, r, m)
		assert.NoError(t, err)
	})

	t.Run("delete built-in mq pvc, return error if not-found is not the error", func(t *testing.T) {
		defer env.checkMocks()

		m.Spec.Dep.MsgStreamType = v1beta1.MsgStreamTypeRocksMQ
		m.Spec.Dep.RocksMQ.Persistence.Enabled = true
		m.Spec.Dep.RocksMQ.Persistence.PVCDeletion = true

		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Return(k8sErrors.NewConflict(schema.GroupResource{}, "mockErr", errors.New("mockErr")))
		err := Finalize(ctx, r, m)
		assert.Error(t, err)
	})

}

func TestCluster_SetDefaultStatus(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	mockClient := env.MockClient
	mockStatusCli := NewMockK8sStatusClient(env.Ctrl)
	ctx := env.ctx
	errTest := errors.New("test")

	// no status, set default failed
	t.Run("no status, set default failed", func(t *testing.T) {
		m := env.Inst
		mockClient.EXPECT().Status().Return(mockStatusCli).Times(1)
		mockStatusCli.EXPECT().Update(gomock.Any(), gomock.Any()).Return(errTest)
		err := r.SetDefaultStatus(ctx, &m)
		assert.Error(t, err)
	})

	t.Run("no status, set default ok", func(t *testing.T) {
		m := env.Inst
		mockClient.EXPECT().Status().Return(mockStatusCli)
		mockStatusCli.EXPECT().Update(gomock.Any(), gomock.Any())
		err := r.SetDefaultStatus(ctx, &m)
		assert.NoError(t, err)
	})

	t.Run("has status, missing currentImage, set default ok", func(t *testing.T) {
		m := env.Inst
		m.Status.Status = v1beta1.StatusPending
		mockClient.EXPECT().Status().Return(mockStatusCli).Times(1)
		mockStatusCli.EXPECT().Update(gomock.Any(), gomock.Any())
		err := r.SetDefaultStatus(ctx, &m)
		assert.NoError(t, err)
	})

	t.Run("has status and current image, not set", func(t *testing.T) {
		m := env.Inst
		m.Status.Status = v1beta1.StatusPending
		m.Status.CurrentImage = "milvusdb/milvus:2.6.0"
		err := r.SetDefaultStatus(ctx, &m)
		assert.NoError(t, err)
	})
}

func TestCluster_ReconcileAll(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	ctx := env.ctx
	m := env.Inst

	mockGroup := NewMockGroupRunner(env.Ctrl)
	defaultGroupRunner = mockGroup

	mockGroup.EXPECT().Run(gomock.Len(5), gomock.Any(), m)

	err := r.ReconcileAll(ctx, m)
	assert.NoError(t, err)
}

func TestCluster_ReconcileMilvus(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	ctx := env.ctx
	m := env.Inst

	// dep not ready
	err := r.ReconcileMilvus(ctx, m)
	assert.NoError(t, err)

	m.Status.Conditions = []v1beta1.MilvusCondition{
		{
			Type:   v1beta1.EtcdReady,
			Status: corev1.ConditionTrue,
		},
		{
			Type:   v1beta1.MsgStreamReady,
			Status: corev1.ConditionTrue,
		},
		{
			Type:   v1beta1.StorageReady,
			Status: corev1.ConditionTrue,
		},
	}

	legacyMapper := newHPARESTMapper(autoscalingv1.SchemeGroupVersion)
	modernMapper := newHPARESTMapper(autoscalingv1.SchemeGroupVersion, autoscalingv2.SchemeGroupVersion)
	absentMapper := newHPARESTMapper()
	forbidden := k8sErrors.NewForbidden(schema.GroupResource{Group: "autoscaling"}, "", errors.New("discovery denied"))
	cpuHPA := &v1beta1.HPASpec{MaxReplicas: 3}
	advancedHPA := &v1beta1.HPASpec{MaxReplicas: 3, Behavior: v1beta1.Values{Data: map[string]interface{}{"scaleDown": map[string]interface{}{"stabilizationWindowSeconds": 30}}}}

	for _, test := range []struct {
		name        string
		mapper      meta.RESTMapper
		nativeHPA   *v1beta1.HPASpec
		replicas    *int32
		reconcilers int
		wantError   string
		wantCause   error
	}{
		{name: "both APIs prefer v2", mapper: modernMapper, nativeHPA: advancedHPA, reconcilers: 7},
		{name: "v1 fallback without HPA", mapper: legacyMapper, reconcilers: 7},
		{name: "v1 fallback with external HPA", mapper: legacyMapper, replicas: int32Ptr(-1), reconcilers: 7},
		{name: "v1 fallback with native CPU HPA", mapper: legacyMapper, nativeHPA: cpuHPA, reconcilers: 7},
		{name: "v1 rejects advanced HPA", mapper: legacyMapper, nativeHPA: advancedHPA, wantError: "HPA behavior requires autoscaling/v2"},
		{name: "no API without HPA", mapper: absentMapper, reconcilers: 6},
		{name: "no API with native HPA", mapper: absentMapper, nativeHPA: cpuHPA, wantError: "component standalone configures native HPA, which requires autoscaling/v2 or autoscaling/v1"},
		{name: "v2 discovery error", mapper: failingHPARESTMapper{RESTMapper: legacyMapper, version: "v2", err: forbidden}, wantError: "discover autoscaling/v2 HorizontalPodAutoscaler API", wantCause: forbidden},
		{name: "v1 discovery error", mapper: failingHPARESTMapper{RESTMapper: absentMapper, version: "v1", err: forbidden}, wantError: "discover autoscaling/v1 HorizontalPodAutoscaler API", wantCause: forbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t)
			mc := m.DeepCopy()
			mc.Spec.Com.Standalone.HPA = test.nativeHPA
			if test.replicas != nil {
				mc.Spec.Com.Standalone.Replicas = test.replicas
			}
			mockClient := env.MockClient
			mockGroup := NewMockGroupRunner(env.Ctrl)
			previous := defaultGroupRunner
			defaultGroupRunner = mockGroup
			t.Cleanup(func() { defaultGroupRunner = previous })
			discover := mockClient.EXPECT().RESTMapper().Return(test.mapper)

			if test.wantError != "" {
				err := env.Reconciler.ReconcileMilvus(env.ctx, *mc)
				assert.ErrorContains(t, err, test.wantError)
				if test.wantCause != nil {
					assert.ErrorIs(t, err, test.wantCause)
				} else if test.mapper == absentMapper {
					assert.True(t, meta.IsNoMatchError(err))
				}
				return
			}

			gomock.InOrder(
				discover,
				mockClient.EXPECT().List(gomock.Any(), gomock.Any(), gomock.Any()),
				mockClient.EXPECT().
					Get(gomock.Any(), gomock.Any(), gomock.AssignableToTypeOf(&corev1.ConfigMap{})).
					Return(k8sErrors.NewNotFound(schema.GroupResource{}, "")),
				mockClient.EXPECT().
					Get(gomock.Any(), gomock.Any(), gomock.AssignableToTypeOf(&corev1.Secret{})).
					Return(k8sErrors.NewNotFound(schema.GroupResource{}, "mockErr")),
				mockClient.EXPECT().Create(gomock.Any(), gomock.Any()),
				mockGroup.EXPECT().Run(gomock.Len(test.reconcilers), gomock.Any(), *mc),
			)
			assert.NoError(t, env.Reconciler.ReconcileMilvus(env.ctx, *mc))
		})
	}
}

func newHPARESTMapper(versions ...schema.GroupVersion) *meta.DefaultRESTMapper {
	mapper := meta.NewDefaultRESTMapper(versions)
	for _, version := range versions {
		mapper.Add(version.WithKind("HorizontalPodAutoscaler"), meta.RESTScopeNamespace)
	}
	return mapper
}

type failingHPARESTMapper struct {
	meta.RESTMapper
	version string
	err     error
}

func (m failingHPARESTMapper) RESTMapping(kind schema.GroupKind, versions ...string) (*meta.RESTMapping, error) {
	if len(versions) == 1 && versions[0] == m.version {
		return nil, m.err
	}
	return m.RESTMapper.RESTMapping(kind, versions...)
}
