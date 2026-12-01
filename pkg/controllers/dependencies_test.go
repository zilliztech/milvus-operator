package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakekubernetes "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/helm"
	"github.com/zilliztech/milvus-operator/pkg/helm/values"
)

func TestLocalHelmReconciler_ReconcilePanic(t *testing.T) {
	t.Skip("some how this case alone can pass, but go test failed when adding this")
	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	settings := cli.New()
	logger := ctrl.Log.WithName("test")

	mockManager := NewMockManager(mockCtrl)
	mockConfig := &rest.Config{}
	mockManager.EXPECT().GetConfig().Return(mockConfig).AnyTimes()

	ctx := context.TODO()
	request := helm.ChartRequest{}
	rec := MustNewLocalHelmReconciler(settings, logger, mockManager)

	mc := v1beta1.Milvus{}
	mc.Default()

	// Test with invalid helm driver
	os.Setenv("HELM_DRIVER", "bad")
	assert.Panics(t, func() { rec.Reconcile(ctx, request, mc) })

	// Test with nil manager
	os.Setenv("HELM_DRIVER", "secrets")
	assert.Panics(t, func() { MustNewLocalHelmReconciler(settings, logger, nil) })
}

func TestLocalHelmReconciler_Reconcile(t *testing.T) {
	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	mockHelm := helm.NewMockClient(mockCtrl)
	helm.SetDefaultClient(mockHelm)

	settings := cli.New()
	logger := ctrl.Log.WithName("test")

	// Create a mock manager
	mockManager := NewMockManager(mockCtrl)

	// Create a mock rest.Config
	mockConfig := &rest.Config{}

	// Setup expectations for the manager
	mockManager.EXPECT().GetConfig().Return(mockConfig).AnyTimes()

	ctx := context.TODO()
	request := helm.ChartRequest{}
	rec := MustNewLocalHelmReconciler(settings, logger, mockManager)
	errTest := errors.New("test")

	mc := v1beta1.Milvus{}
	mc.Default()

	t.Run("ReleaseExist failed", func(t *testing.T) {
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(false, errTest)
		err := rec.Reconcile(ctx, request, mc)
		assert.Error(t, err)
	})

	t.Run("not existed, install pulsar", func(t *testing.T) {
		request.Chart = helm.GetChartPathByName(Pulsar)
		request.Values = make(map[string]interface{})
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(false, nil)
		mockHelm.EXPECT().
			Install(gomock.Any(), gomock.Any()).DoAndReturn(
			func(cfg *action.Configuration, request helm.ChartRequest) error {
				assert.True(t, request.Values["initialize"].(bool))
				return nil
			})

		mc := v1beta1.Milvus{}
		mc.Default()

		err := rec.Reconcile(ctx, request, mc)
		assert.NoError(t, err)
	})

	t.Run("existed, get values failed", func(t *testing.T) {
		request.Values = make(map[string]interface{})
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(true, nil)
		mockHelm.EXPECT().GetValues(gomock.Any(), gomock.Any()).Return(nil, errTest)
		err := rec.Reconcile(ctx, request, mc)
		assert.Error(t, err)
	})

	t.Run("existed, get status failed", func(t *testing.T) {
		request.Values = make(map[string]interface{})
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(true, nil)
		mockHelm.EXPECT().GetValues(gomock.Any(), gomock.Any())
		mockHelm.EXPECT().GetStatus(gomock.Any(), gomock.Any()).Return(release.StatusUnknown, errTest)
		err := rec.Reconcile(ctx, request, mc)
		assert.Error(t, err)
	})

	t.Run("existed, not need udpate", func(t *testing.T) {
		request.Values = make(map[string]interface{})
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(true, nil)
		mockHelm.EXPECT().GetValues(gomock.Any(), gomock.Any()).Return(map[string]interface{}{}, nil)
		mockHelm.EXPECT().GetStatus(gomock.Any(), gomock.Any()).Return(release.StatusDeployed, nil)
		err := rec.Reconcile(ctx, request, mc)
		assert.NoError(t, err)
	})

	// existed, pulsar update
	t.Run("existed, pulsar update", func(t *testing.T) {
		request.Chart = helm.GetChartPathByName(Pulsar)
		request.Values["val2"] = true
		mockHelm.EXPECT().
			ReleaseExist(gomock.Any(), gomock.Any()).
			Return(true, nil)
		mockHelm.EXPECT().GetValues(gomock.Any(), gomock.Any()).Return(map[string]interface{}{"initialize": true}, nil)
		mockHelm.EXPECT().GetStatus(gomock.Any(), gomock.Any()).Return(release.StatusDeployed, nil)
		mockHelm.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(
			func(cfg *action.Configuration, request helm.ChartRequest) error {
				initialize := request.Values["initialize"].(bool)
				assert.False(t, initialize)
				assert.True(t, request.Values["val2"].(bool))
				return nil
			})
		err := rec.Reconcile(ctx, request, mc)
		assert.NoError(t, err)
	})
}

func TestLocalHelmReconciler_PulsarInitialization(t *testing.T) {
	for _, chart := range []string{values.Pulsar, values.PulsarV3} {
		for _, tt := range []struct {
			name           string
			install        bool
			initialized    *bool
			legacy         bool
			status         release.Status
			ready          corev1.ConditionStatus
			valuesChanged  bool
			wantUpdate     bool
			wantInitialize bool
		}{
			{name: "new install persists initialization", install: true, wantInitialize: true},
			{name: "failed install retry retains jobs", initialized: ptr.To(true), status: release.StatusFailed, wantUpdate: true, wantInitialize: true},
			{name: "early values update retains jobs", initialized: ptr.To(true), status: release.StatusDeployed, valuesChanged: true, wantUpdate: true, wantInitialize: true},
			{name: "unknown readiness retains jobs", initialized: ptr.To(true), status: release.StatusFailed, ready: corev1.ConditionUnknown, wantUpdate: true, wantInitialize: true},
			{name: "waiting does not update release", initialized: ptr.To(true), status: release.StatusDeployed},
			{name: "ready disables initialization durably", initialized: ptr.To(true), status: release.StatusDeployed, ready: corev1.ConditionTrue, wantUpdate: true},
			{name: "completed initialization does not update again", initialized: ptr.To(false), status: release.StatusDeployed, ready: corev1.ConditionTrue},
			{name: "later outage does not reinitialize", initialized: ptr.To(false), status: release.StatusFailed, ready: corev1.ConditionFalse, wantUpdate: true},
			{name: "legacy release stays unchanged", status: release.StatusDeployed, ready: corev1.ConditionTrue},
			{name: "legacy initialize true stays unchanged", legacy: true, initialized: ptr.To(true), status: release.StatusDeployed, ready: corev1.ConditionTrue},
			{name: "legacy initialize true outage does not reinitialize", legacy: true, initialized: ptr.To(true), status: release.StatusFailed, wantUpdate: true},
			{name: "legacy failed upgrade does not reinitialize", status: release.StatusFailed, wantUpdate: true},
			{name: "legacy values update does not reinitialize", status: release.StatusDeployed, valuesChanged: true, wantUpdate: true},
		} {
			t.Run(chart+"/"+tt.name, func(t *testing.T) {
				mockCtrl := gomock.NewController(t)
				mockHelm := helm.NewMockClient(mockCtrl)
				helm.SetDefaultClient(mockHelm)
				t.Cleanup(func() { helm.SetDefaultClient(&helm.LocalClient{}) })
				mockManager := NewMockManager(mockCtrl)
				mockManager.EXPECT().GetConfig().Return(&rest.Config{}).AnyTimes()
				// A fresh reconciler must recover initialization from the release,
				// including after an operator restart during a failed install.
				rec := MustNewLocalHelmReconciler(cli.New(), ctrl.Log.WithName("test"), mockManager)
				request := helm.ChartRequest{
					ReleaseName: "milvus-pulsar",
					Namespace:   "test",
					Chart:       helm.GetChartPathByName(chart),
					Values:      map[string]interface{}{},
				}
				mc := v1beta1.Milvus{}
				if tt.ready != "" {
					mc.Status.Conditions = []v1beta1.MilvusCondition{{Type: v1beta1.MsgStreamReady, Status: tt.ready}}
				}
				checkRequest := func(_ *action.Configuration, got helm.ChartRequest) error {
					assert.Equal(t, tt.wantInitialize, got.Values["initialize"], "initialization jobs must survive until Pulsar is ready")
					assert.Equal(t, tt.wantInitialize, got.Values[pulsarInitializingValue], "persist initialization state across restarts")
					if tt.valuesChanged {
						assert.Equal(t, "new-value", got.Values["test-value"])
					}
					return nil
				}
				mockHelm.EXPECT().ReleaseExist(gomock.Any(), request.ReleaseName).Return(!tt.install, nil)
				storedValues := map[string]interface{}{}
				if tt.initialized != nil {
					storedValues["initialize"] = *tt.initialized
					if !tt.legacy {
						storedValues[pulsarInitializingValue] = *tt.initialized
					}
				}
				originalValues := maps.Clone(storedValues)
				if tt.install {
					mockHelm.EXPECT().Install(gomock.Any(), gomock.Any()).DoAndReturn(checkRequest)
				} else {
					mockHelm.EXPECT().GetValues(gomock.Any(), request.ReleaseName).Return(storedValues, nil)
					mockHelm.EXPECT().GetStatus(gomock.Any(), request.ReleaseName).Return(tt.status, nil)
					if tt.valuesChanged {
						request.Values["test-value"] = "new-value"
					}
					if tt.wantUpdate {
						mockHelm.EXPECT().Update(gomock.Any(), gomock.Any()).DoAndReturn(checkRequest)
					}
				}
				assert.NoError(t, rec.Reconcile(context.Background(), request, mc))
				assert.Equal(t, originalValues, storedValues, "comparison must not change stored initialization state")
			})
		}
	}
}

func TestLocalHelmReconciler_reconcilePVCs(t *testing.T) {
	mockCtrl := gomock.NewController(t)
	defer mockCtrl.Finish()

	settings := cli.New()
	logger := ctrl.Log.WithName("test")
	mockManager := NewMockManager(mockCtrl)
	mockConfig := &rest.Config{}
	mockManager.EXPECT().GetConfig().Return(mockConfig).AnyTimes()

	scheme := runtime.NewScheme()
	err := v1beta1.AddToScheme(scheme)
	assert.NoError(t, err)
	err = appsv1.AddToScheme(scheme)
	assert.NoError(t, err)
	err = corev1.AddToScheme(scheme)
	assert.NoError(t, err)

	fakeClient := fakeclient.NewClientBuilder().WithScheme(scheme).Build()
	mockManager.EXPECT().GetClient().Return(fakeClient).AnyTimes()

	ctx := context.TODO()
	rec := MustNewLocalHelmReconciler(settings, logger, mockManager)

	t.Run("success case", func(t *testing.T) {
		fakeClientset := fakekubernetes.NewClientset()
		rec.clientset = fakeClientset

		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-etcd",
				Namespace: "test-namespace",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: ptr.To(int32(3)),
			},
		}
		_, err = fakeClientset.AppsV1().StatefulSets("test-namespace").Create(ctx, sts, metav1.CreateOptions{})
		assert.NoError(t, err)

		for i := 0; i < 3; i++ {
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      fmt.Sprintf("data-test-etcd-%d", i),
					Namespace: "test-namespace",
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("5Gi"),
						},
					},
				},
			}
			_, err = fakeClientset.CoreV1().PersistentVolumeClaims("test-namespace").Create(ctx, pvc, metav1.CreateOptions{})
			assert.NoError(t, err)
		}

		mc := v1beta1.Milvus{}
		mc.Default()

		err = rec.reconcilePVCs(ctx, "test-namespace", "test-etcd", "5Gi", "10Gi", mc)
		assert.NoError(t, err)

		for i := 0; i < 3; i++ {
			pvc, err := fakeClientset.CoreV1().PersistentVolumeClaims("test-namespace").Get(ctx, fmt.Sprintf("data-test-etcd-%d", i), metav1.GetOptions{})
			assert.NoError(t, err)
			assert.Equal(t, "10Gi", pvc.Spec.Resources.Requests.Storage().String())
		}

		_, err = fakeClientset.AppsV1().StatefulSets("test-namespace").Get(ctx, "test-etcd", metav1.GetOptions{})
		assert.NoError(t, err)
	})

	t.Run("sts not found and no saved object, skip reconciliation", func(t *testing.T) {
		fakeClientset := fakekubernetes.NewClientset()
		rec.clientset = fakeClientset

		mc := v1beta1.Milvus{}
		mc.Default()

		// STS not found, saved ControllerRevision also not found → should skip (return nil)
		err = rec.reconcilePVCs(ctx, "test-namespace", "non-existent", "5Gi", "10Gi", mc)
		assert.NoError(t, err)
	})

	t.Run("sts not found, saved object get error (non-NotFound)", func(t *testing.T) {
		fakeClientset := fakekubernetes.NewClientset()
		rec.clientset = fakeClientset

		// Keep the revision valid JSON while making the saved StatefulSet fail decoding.
		cr := &appsv1.ControllerRevision{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "bad-sts-old-sts",
				Namespace: "test-namespace",
			},
			Data: runtime.RawExtension{Raw: []byte(`{"spec":{"replicas":"invalid"}}`)},
		}
		err = fakeClient.Create(ctx, cr)
		assert.NoError(t, err)
		defer fakeClient.Delete(ctx, cr) //nolint:errcheck

		mc := v1beta1.Milvus{}
		mc.Default()

		err = rec.reconcilePVCs(ctx, "test-namespace", "bad-sts", "5Gi", "10Gi", mc)
		assert.Error(t, err)
	})

	t.Run("error getting PVC", func(t *testing.T) {
		fakeClientset := fakekubernetes.NewClientset()
		rec.clientset = fakeClientset

		sts := &appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-etcd",
				Namespace: "test-namespace",
			},
			Spec: appsv1.StatefulSetSpec{
				Replicas: ptr.To(int32(1)),
			},
		}
		_, err = fakeClientset.AppsV1().StatefulSets("test-namespace").Create(ctx, sts, metav1.CreateOptions{})
		assert.NoError(t, err)

		mc := v1beta1.Milvus{}
		mc.Default()

		err = rec.reconcilePVCs(ctx, "test-namespace", "test-etcd", "5Gi", "10Gi", mc)
		assert.Error(t, err)
	})

	t.Run("invalid storage size", func(t *testing.T) {
		fakeClientset := fakekubernetes.NewClientset()
		rec.clientset = fakeClientset

		mc := v1beta1.Milvus{}
		mc.Default()

		// newSize is unparseable → should fail at resource.ParseQuantity before touching the STS
		err = rec.reconcilePVCs(ctx, "test-namespace", "test-etcd", "5Gi", "invalid", mc)
		assert.Error(t, err)
	})
}

func TestClusterReconciler_ReconcileDeps(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	ctx := env.ctx
	m := env.Inst
	mockHelm := NewMockHelmReconciler(env.Ctrl)
	r.helmReconciler = mockHelm
	icc := new(v1beta1.InClusterConfig)

	m.Spec.Dep.Etcd.InCluster = icc
	m.Spec.Dep.Etcd.InCluster.ChartVersion = values.ChartVersionEtcdV8

	// internal reconcile helm
	mockHelm.EXPECT().Reconcile(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error {
			assert.Equal(t, request.Chart, helm.GetChartPathByName(values.EtcdV8))
			return nil
		})
	assert.NoError(t, r.ReconcileEtcd(ctx, m))

	// external ignored
	m.Spec.Dep.Etcd.External = true
	assert.NoError(t, r.ReconcileEtcd(ctx, m))

	m.Spec.Dep.Storage.InCluster = icc
	storageHelm := helm.NewMockClient(env.Ctrl)
	helm.SetDefaultClient(storageHelm)
	mockHelm.EXPECT().NewHelmCfg(gomock.Any()).Return(&action.Configuration{})
	storageHelm.EXPECT().ReleaseExist(gomock.Any(), gomock.Any()).Return(false, nil)
	// internal reconcile helm
	mockHelm.EXPECT().Reconcile(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error {
			assert.Equal(t, request.Chart, helm.GetChartPathByName(values.Silo))
			return nil
		})
	assert.NoError(t, r.ReconcileMinio(ctx, m))

	// external ignored
	m.Spec.Dep.Storage.External = true
	assert.NoError(t, r.ReconcileMinio(ctx, m))

	m.Spec.Dep.Pulsar.InCluster = icc
	// internal reconcile helm
	mockHelm.EXPECT().Reconcile(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error {
			assert.Equal(t, request.Chart, helm.GetChartPathByName(Pulsar))
			return nil
		})
	assert.NoError(t, r.ReconcilePulsar(ctx, m))

	// external ignored
	m.Spec.Dep.Pulsar.External = true
	assert.NoError(t, r.ReconcilePulsar(ctx, m))

	t.Run("tei reconcile", func(t *testing.T) {
		m.Spec.Dep.Tei.Enabled = true
		m.Spec.Dep.Tei.InCluster = icc
		mockHelm.EXPECT().Reconcile(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error {
				assert.Equal(t, request.Chart, helm.GetChartPathByName(Tei))
				return nil
			})
		assert.NoError(t, r.ReconcileTei(ctx, m))
		m.Spec.Dep.Tei.Enabled = false
	})
}

func TestEnsureEtcdChartVersion(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	ctx := env.ctx
	mockHelm := NewMockHelmReconciler(env.Ctrl)
	r.helmReconciler = mockHelm

	t.Run("external etcd skipped", func(t *testing.T) {
		mc := v1beta1.Milvus{}
		mc.Default()
		mc.Spec.Dep.Etcd.External = true
		assert.NoError(t, r.ensureEtcdChartVersion(ctx, &mc))
	})

	t.Run("nil InCluster error", func(t *testing.T) {
		mc := v1beta1.Milvus{}
		mc.Default()
		mc.Spec.Dep.Etcd.InCluster = nil
		err := r.ensureEtcdChartVersion(ctx, &mc)
		assert.EqualError(t, err, "etcd inCluster config is required when etcd is not external")
	})

	t.Run("ChartVersion already set no error", func(t *testing.T) {
		mc := v1beta1.Milvus{}
		mc.Default()
		mc.Spec.Dep.Etcd.InCluster.ChartVersion = values.ChartVersionEtcdV6
		assert.NoError(t, r.ensureEtcdChartVersion(ctx, &mc))
		assert.Equal(t, values.ChartVersionEtcdV6, mc.Spec.Dep.Etcd.InCluster.ChartVersion)
	})

	// Version detection tests
	runDetectTest := func(name, chartVer string, expect values.ChartVersion, errContains string) {
		t.Run(name, func(t *testing.T) {
			mockHelmClient := helm.NewMockClient(env.Ctrl)
			helm.SetDefaultClient(mockHelmClient)
			mockHelm.EXPECT().NewHelmCfg(gomock.Any()).Return(&action.Configuration{})
			mockHelmClient.EXPECT().ReleaseExist(gomock.Any(), "test-etcd").Return(chartVer != "", nil)
			if chartVer != "" {
				mockHelmClient.EXPECT().GetChartVersion(gomock.Any(), "test-etcd").Return(chartVer, nil)
			}
			if errContains == "" {
				env.MockClient.EXPECT().Update(gomock.Any(), gomock.Any()).Return(nil)
			}

			mc := v1beta1.Milvus{}
			mc.Default()
			mc.Name = "test"
			mc.Spec.Dep.Etcd.InCluster.ChartVersion = ""
			err := r.ensureEtcdChartVersion(ctx, &mc)

			if errContains != "" {
				assert.ErrorContains(t, err, errContains)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, expect, mc.Spec.Dep.Etcd.InCluster.ChartVersion)
			}
		})
	}

	runDetectTest("not exist defaults v8", "", values.ChartVersionEtcdV8, "")
	runDetectTest("detects v6", "6.3.3", values.ChartVersionEtcdV6, "")
	runDetectTest("detects v8", "8.12.0", values.ChartVersionEtcdV8, "")
	runDetectTest("unsupported version", "5.0.0", "", "unsupported")
	runDetectTest("invalid semver", "invalid", "", "failed to parse")
}
