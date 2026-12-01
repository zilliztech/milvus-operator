package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// Resolve Service and Secret context exactly as ReconcileDeployments does;
// renderer-only tests miss defaults triggered by other namespace resources.
func legacyStorageContext(t *testing.T, r *MilvusReconciler, mc v1beta1.Milvus) context.Context {
	t.Helper()
	ctx := context.Background()
	port, err := r.getMinioPortEnvIfServiceExists(ctx, mc)
	require.NoError(t, err)
	credentials, err := r.resolveStorageSecretRefEnv(ctx, mc)
	require.NoError(t, err)
	return contextWithStorageEndpointEnv(ctx, append(port, credentials...))
}

func legacyStorageObjects(mc v1beta1.Milvus) []client.Object {
	return []client.Object{
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "minio", Namespace: mc.Namespace}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: mc.Spec.Dep.Storage.SecretRef, Namespace: mc.Namespace},
			Data: map[string][]byte{AccessKey: []byte("test-user"), SecretKey: []byte("test-password")}},
	}
}

func TestOperatorUpgradeWithNamespaceStorageContext(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	require.NoError(t, clientgoscheme.AddToScheme(env.Reconciler.Scheme))
	fixtures := append(loadLegacyOperatorFixtures(t), loadLegacyOperatorFixtureFile(t, "customized.json", 2)...)
	for _, fixture := range fixtures {
		for _, workload := range fixture.Workloads {
			t.Run(fixture.Name+"/"+workload.Component, func(t *testing.T) {
				mc := fixture.Milvus.DeepCopy()
				mc.Default()
				r := env.Reconciler
				r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(legacyStorageObjects(*mc)...).Build()
				ctx := legacyStorageContext(t, r, *mc)
				component := fixtureComponent(t, *mc, workload.Component)
				deployment := workload.Deployment.DeepCopy()
				for range 2 {
					require.NoError(t, r.updateDeployment(ctx, *mc, deployment, component))
					require.Equal(t, workload.Deployment.Spec.Template, deployment.Spec.Template)
				}
				if componentUsesTwoDeployments(*mc, component) {
					biz := NewDeployControllerBizUtil(component, r.Client, nil)
					rendered := biz.RenderPodTemplateWithoutGroupID(ctx, *mc, &workload.Deployment.Spec.Template, component, false)
					require.Equal(t, workload.Deployment.Spec.Template, *rendered)
				}
				// Exercise the actual entrypoint for standalone, including resource
				// lookup, workload writes, and cleanup (not a mocked updater).
				if mc.Spec.Mode == v1beta1.MilvusModeStandalone {
					require.NoError(t, r.Create(ctx, mc.DeepCopy()))
					require.NoError(t, r.Create(ctx, workload.Deployment.DeepCopy()))
					for range 2 {
						require.NoError(t, r.ReconcileDeployments(context.Background(), *mc))
						var actual appsv1.Deployment
						require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(deployment), &actual))
						require.Equal(t, workload.Deployment.Spec.Template, actual.Spec.Template)
					}
				}
			})
		}
	}
}

func TestOperatorUpgradeMinioPortAdoption(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	require.NoError(t, clientgoscheme.AddToScheme(env.Reconciler.Scheme))
	fixture := loadLegacyOperatorFixtures(t)[0]
	workload := fixture.Workloads[0]
	for _, change := range []string{"none", "scale", "config-only", "pod-labels", "image", "tools", "create", "explicit-env", "existing-env", "secret-format"} {
		t.Run(change, func(t *testing.T) {
			mc := fixture.Milvus.DeepCopy()
			mc.Default()
			component := fixtureComponent(t, *mc, workload.Component)
			d := workload.Deployment.DeepCopy()
			r := env.Reconciler
			r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(legacyStorageObjects(*mc)...).Build()
			wantPort := "9000"
			switch change {
			case "scale":
				require.NoError(t, component.SetReplicas(mc.Spec, int32Ptr(3)))
			case "config-only":
				mc.Spec.Conf.Data["log"] = map[string]interface{}{"level": "debug"}
			case "pod-labels":
				mc.Spec.Com.PodLabels = map[string]string{"requested-rollout": "true"}
			case "image":
				mc.Spec.Com.Image, mc.Spec.Com.Version = "milvus:v2.6.20", "2.6.20"
				mc.Spec.Com.ImageUpdateMode = v1beta1.ImageUpdateModeAll
			case "tools":
				mc.Spec.Com.UpdateToolImage = true
			case "create":
				d.Spec = appsv1.DeploymentSpec{}
			case "explicit-env":
				wantPort = "9010"
				mc.Spec.Com.Env = []corev1.EnvVar{{Name: "MINIO_PORT", Value: wantPort}}
			case "existing-env":
				idx := GetContainerIndex(d.Spec.Template.Spec.Containers, component.Name)
				d.Spec.Template.Spec.Containers[idx].Env = append(d.Spec.Template.Spec.Containers[idx].Env, corev1.EnvVar{Name: "MINIO_PORT", Value: "old-port"})
			case "secret-format":
				var secret corev1.Secret
				require.NoError(t, r.Get(context.Background(), NamespacedName(mc.Namespace, mc.Spec.Dep.Storage.SecretRef), &secret))
				secret.Data = map[string][]byte{"rootUser": []byte("test-user"), "rootPassword": []byte("test-password")}
				require.NoError(t, r.Update(context.Background(), &secret))
			}
			ctx := legacyStorageContext(t, r, *mc)
			updater := newMilvusDeploymentUpdaterWithStorageEndpointEnv(*mc, r.Scheme, component, storageEndpointEnvFromContext(ctx))
			require.NoError(t, updateDeployment(d, updater))
			idx := GetContainerIndex(d.Spec.Template.Spec.Containers, component.Name)
			if change == "none" || change == "scale" || change == "config-only" {
				require.Equal(t, workload.Deployment.Spec.Template, d.Spec.Template)
			} else {
				require.Contains(t, d.Spec.Template.Spec.Containers[idx].Env, corev1.EnvVar{Name: "MINIO_PORT", Value: wantPort})
			}
			if change == "secret-format" {
				assertStorageSecretEnv(t, d.Spec.Template.Spec.Containers[idx].Env, mc.Spec.Dep.Storage.SecretRef, [2]string{"rootUser", "rootPassword"})
			}
			stable := d.Spec.Template.DeepCopy()
			require.NoError(t, updateDeployment(d, updater))
			require.Equal(t, *stable, d.Spec.Template)
		})
	}
}

func TestMinioServiceAppearancePreservesStatefulSet(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
	mc := newStatefulSetTestMilvus()
	mc.Spec.Com.QueryNode.Replicas = int32Ptr(2)
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: QueryNode.GetDeploymentName(mc.Name), Namespace: mc.Namespace}}
	// STS did not exist in v1.3.0. This covers an existing current-version
	// StatefulSet when an unrelated Service named minio appears later.
	require.NoError(t, r.updateStatefulSet(context.Background(), mc, sts, QueryNode))
	before := sts.Spec.Template.DeepCopy()
	r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(legacyStorageObjects(mc)...).Build()
	ctx := legacyStorageContext(t, r, mc)
	for range 2 {
		require.NoError(t, r.updateStatefulSet(ctx, mc, sts, QueryNode))
		require.Equal(t, *before, sts.Spec.Template)
	}
	mc.Spec.Com.QueryNode.PodLabels = map[string]string{"requested-rollout": "true"}
	require.NoError(t, r.updateStatefulSet(ctx, mc, sts, QueryNode))
	idx := GetContainerIndex(sts.Spec.Template.Spec.Containers, QueryNodeName)
	require.Contains(t, sts.Spec.Template.Spec.Containers[idx].Env, corev1.EnvVar{Name: "MINIO_PORT", Value: "9000"})
}

func TestOperatorUpgradePreservesLegacyAutoscaledReplicas(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	require.NoError(t, clientgoscheme.AddToScheme(env.Reconciler.Scheme))
	for _, fixture := range loadLegacyOperatorFixtures(t) {
		for _, workload := range fixture.Workloads {
			t.Run(fixture.Name+"/"+workload.Component, func(t *testing.T) {
				mc := fixture.Milvus.DeepCopy()
				mc.Default()
				component := fixtureComponent(t, *mc, workload.Component)
				require.NoError(t, component.SetReplicas(mc.Spec, int32Ptr(-1)))
				r := env.Reconciler
				r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(legacyStorageObjects(*mc)...).Build()
				d := workload.Deployment.DeepCopy()
				d.Spec.Replicas = int32Ptr(4)
				ctx := legacyStorageContext(t, r, *mc)
				for range 2 {
					require.NoError(t, r.updateDeployment(ctx, *mc, d, component))
					require.Equal(t, int32Ptr(4), d.Spec.Replicas)
					require.Equal(t, workload.Deployment.Spec.Template, d.Spec.Template)
				}
			})
		}
	}
}
