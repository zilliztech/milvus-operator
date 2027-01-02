package controllers

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"helm.sh/helm/v3/pkg/action"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/helm"
	"github.com/zilliztech/milvus-operator/pkg/helm/values"
)

func TestSupportsLayeredConfig(t *testing.T) {
	for _, tt := range []struct {
		image, version string
		want           bool
	}{
		{"milvus:v2.4.23", "", false},
		{"milvus:v2.5.0", "", true},
		{"registry:5000/milvus:v2.6.20", "", true},
		{"milvus:v3.0.0-beta", "", true},
		{"milvus:latest", "", false},
		{"registry:5000/milvus", "", false},
		{"milvus@sha256:abcd", "", false},
		{"milvus@sha256:abcd", "2.6.20", true},
		{"milvus:v2.6.20", "2.4.23", false},
		{"milvus:v2.6.20", "invalid", false},
	} {
		t.Run(tt.image+tt.version, func(t *testing.T) { assert.Equal(t, tt.want, supportsLayeredConfig(tt.image, tt.version)) })
	}
}

func TestResolveStorageSecretRefEnv(t *testing.T) {
	for _, keys := range [][2]string{{AccessKey, SecretKey}, {"rootUser", "rootPassword"}, {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}} {
		t.Run(keys[0], func(t *testing.T) {
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "storage", Namespace: "test"}, Data: map[string][]byte{keys[0]: []byte("user"), keys[1]: []byte("password")}}
			r := MilvusReconciler{Client: fake.NewClientBuilder().WithObjects(secret).Build()}
			mc := v1beta1.Milvus{ObjectMeta: metav1.ObjectMeta{Namespace: "test"}}
			mc.Spec.Dep.Storage.SecretRef = "storage"
			env, checksum, err := r.resolveStorageSecretRef(context.Background(), mc)
			assert.Equal(t, keys[0] == "AWS_ACCESS_KEY_ID", checksum != "")
			require.NoError(t, err)
			require.Len(t, env, 4)
			for i, e := range env {
				assert.Equal(t, keys[i/2], e.ValueFrom.SecretKeyRef.Key)
				assert.Empty(t, e.Value)
			}
			mc.Spec.Dep.Storage.SecretRef = "missing"
			_, _, err = r.resolveStorageSecretRef(context.Background(), mc)
			require.Error(t, err)
			mc.Spec.Dep.Storage.SecretRef = ""
			env, _, err = r.resolveStorageSecretRef(context.Background(), mc)
			require.NoError(t, err)
			assert.Empty(t, env)
		})
	}
}

func TestLayeredContainerTransition(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Com.Image = "milvus:v2.6.23"
	mc.Spec.Com.Version = "2.6.23"
	updater := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)
	updater.storageEndpointEnv = GetStorageSecretRefEnv(updater.GetSecretRef())
	template := &corev1.PodTemplateSpec{}
	updatePodTemplate(updater, template, map[string]string{}, true)
	require.Len(t, template.Spec.InitContainers, 1)
	seen := map[string]bool{}
	for _, e := range template.Spec.Containers[0].Env {
		assert.False(t, seen[e.Name], "duplicate environment variable %s", e.Name)
		seen[e.Name] = true
	}
	assert.Contains(t, template.Spec.Containers[0].Env, corev1.EnvVar{Name: layeredConfigEnv, Value: "true"})
	first := template.DeepCopy()
	updatePodTemplate(updater, template, map[string]string{}, false)
	assert.Equal(t, first, template, "reconcile must be idempotent")

	mc.Spec.Com.Image = "milvus:v2.4.23"
	mc.Spec.Com.Version = "2.4.23"
	mc.Spec.Com.ImageUpdateMode = v1beta1.ImageUpdateModeAll
	updater = newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)
	updatePodTemplate(updater, template, map[string]string{}, false)
	assert.Contains(t, template.Spec.Containers[0].Env, corev1.EnvVar{Name: layeredConfigEnv, Value: "false"})

	// An unrelated rollout while the image upgrade is blocked must use the retained image.
	mc.Spec.Com.EnableRollingUpdate = boolPtr(true)
	mc.Spec.Com.ImageUpdateMode = v1beta1.ImageUpdateModeRollingUpgrade
	mc.Generation = mc.Status.ObservedGeneration + 1
	mc.Spec.Com.Image = "milvus:custom"
	mc.Spec.Com.Version = "2.6.25"
	mc.Spec.Com.Standalone.PodLabels = map[string]string{"rollout": "1"}
	updater = newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)
	updatePodTemplate(updater, template, map[string]string{}, false)
	require.Equal(t, "milvus:v2.4.23", template.Spec.Containers[0].Image)
	assert.Contains(t, template.Spec.Containers[0].Env, corev1.EnvVar{Name: layeredConfigEnv, Value: "false"})
}

func TestLayeredConfigWaitsForRollout(t *testing.T) {
	for _, tc := range []struct {
		name, version, previous, want string
		crEnv                         string
	}{
		{"missing on supported image", "2.6.25", "", "true", ""},
		{"missing on legacy image", "2.4.23", "", "false", ""},
		{"previously disabled", "2.6.25", "false", "true", ""},
		{"previously enabled", "2.4.23", "true", "false", ""},
		{"conflicting CR env", "2.6.25", "true", "true", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			mc := env.Inst.DeepCopy()
			mc.Spec.Com.Image = "milvus:v" + tc.version
			mc.Spec.Com.Version = tc.version
			mc.Spec.Com.UpdateToolImage = false
			mc.Spec.Com.ToolImage = "tools:new"
			if tc.crEnv != "" {
				mc.Spec.Com.Env = append(mc.Spec.Com.Env, corev1.EnvVar{Name: layeredConfigEnv, Value: tc.crEnv})
			}
			template := &corev1.PodTemplateSpec{}
			render := func(force bool) {
				updater := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)
				updatePodTemplate(updater, template, map[string]string{}, force)
			}
			render(true)
			flag := corev1.EnvVar{Name: layeredConfigEnv, Value: tc.want}
			require.Contains(t, template.Spec.Containers[0].Env, flag)

			// An older operator may have omitted the flag or chosen a different mode.
			container := &template.Spec.Containers[0]
			idx := slices.IndexFunc(container.Env, func(e corev1.EnvVar) bool { return e.Name == layeredConfigEnv })
			if tc.previous == "" {
				container.Env = slices.Delete(container.Env, idx, idx+1)
			} else {
				container.Env[idx].Value = tc.previous
			}
			template.Spec.InitContainers[0].Image = "tools:old"
			before := template.DeepCopy()
			render(false)
			require.Equal(t, before, template, "operator upgrade alone must not change the pod template")

			mc.Spec.Com.Standalone.PodLabels = map[string]string{"rollout": "1"}
			render(false)
			assert.Contains(t, template.Spec.Containers[0].Env, flag)
			assert.Equal(t, "tools:new", template.Spec.InitContainers[0].Image)
			rolled := template.DeepCopy()
			render(false)
			assert.Equal(t, rolled, template, "the next reconcile must not trigger a second rollout")
		})
	}
}

func TestStorageChartCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, version, chart string
		exists               bool
		err                  error
	}{
		{"new", "", values.Silo, false, nil},
		{"legacy", "8.0.17", values.Minio, true, nil},
		{"silo", "7.0.2", values.Silo, true, nil},
		{"lookup error", "", "", false, errors.New("lookup failed")},
		{"version error", "", "", true, errors.New("version failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			h := helm.NewMockClient(env.Ctrl)
			helm.SetDefaultClient(h)
			defer helm.SetDefaultClient(&helm.LocalClient{})
			hr := NewMockHelmReconciler(env.Ctrl)
			env.Reconciler.helmReconciler = hr
			hr.EXPECT().NewHelmCfg(gomock.Any()).Return(&action.Configuration{})
			if tc.exists {
				h.EXPECT().ReleaseExist(gomock.Any(), gomock.Any()).Return(true, nil)
				h.EXPECT().GetChartVersion(gomock.Any(), gomock.Any()).Return(tc.version, tc.err)
			} else {
				h.EXPECT().ReleaseExist(gomock.Any(), gomock.Any()).Return(false, tc.err)
			}
			if tc.err == nil {
				hr.EXPECT().Reconcile(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req helm.ChartRequest, _ v1beta1.Milvus) error {
					assert.Equal(t, helm.GetChartPathByName(tc.chart), req.Chart)
					return nil
				})
			}
			err := env.Reconciler.ReconcileMinio(env.ctx, env.Inst)
			assert.ErrorIs(t, err, tc.err)
		})
	}
}

func TestStorageSecretKeys(t *testing.T) {
	for _, names := range [][2]string{{"accesskey", "secretkey"}, {"rootUser", "rootPassword"}, {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}} {
		keys, ok := storageSecretKeys(map[string][]byte{names[0]: []byte("test-user"), names[1]: []byte("test-password")})
		assert.True(t, ok)
		assert.Equal(t, names, [2]string{keys.access, keys.secret})
	}
	_, ok := storageSecretKeys(map[string][]byte{"accesskey": []byte("user"), "rootPassword": []byte("password")})
	assert.False(t, ok, "must not mix legacy and Silo credential pairs")
}
