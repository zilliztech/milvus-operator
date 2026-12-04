package controllers

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

type legacyOperatorFixture struct {
	Name      string           `json:"name"`
	Milvus    v1beta1.Milvus   `json:"milvus"`
	Workloads []legacyWorkload `json:"workloads"`
}

type legacyWorkload struct {
	Component  string            `json:"component"`
	Deployment appsv1.Deployment `json:"deployment"`
}

func loadLegacyOperatorFixtures(t *testing.T) []legacyOperatorFixture {
	return loadLegacyOperatorFixtureFile(t, "workloads.json", 12)
}

func loadLegacyOperatorFixtureFile(t *testing.T, file string, count int) []legacyOperatorFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/operator-v1.3.0/" + file)
	require.NoError(t, err)
	var fixtures []legacyOperatorFixture
	require.NoError(t, json.Unmarshal(data, &fixtures))
	require.Len(t, fixtures, count)
	previous := globalCommonInfo.OperatorImageInfo
	globalCommonInfo.OperatorImageInfo = ImageInfo{Image: "operator:upgraded", ImagePullPolicy: corev1.PullIfNotPresent}
	t.Cleanup(func() { globalCommonInfo.OperatorImageInfo = previous })
	return fixtures
}

func fixtureComponent(t *testing.T, mc v1beta1.Milvus, name string) MilvusComponent {
	t.Helper()
	for _, component := range GetComponentsBySpec(mc.Spec) {
		if component.Name == name {
			return component
		}
	}
	t.Fatalf("missing fixture component %s", name)
	return MilvusComponent{}
}

// These Deployments were rendered by the v1.3.0 source, not by the current
// renderer. Preserve their templates and replica counts across an image-only
// operator upgrade, including the QueryNode two-Deployment rendering path.
func TestOperatorUpgradePreservesV130Workloads(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
	for _, fixture := range loadLegacyOperatorFixtures(t) {
		for _, workload := range fixture.Workloads {
			t.Run(fixture.Name+"/"+workload.Component, func(t *testing.T) {
				mc := fixture.Milvus.DeepCopy()
				mc.Default()
				component := fixtureComponent(t, *mc, workload.Component)
				updater := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, component)
				deployment := workload.Deployment.DeepCopy()
				for pass := 0; pass < 2; pass++ {
					require.NoError(t, updateDeployment(deployment, updater))
					require.Equal(t, workload.Deployment.Spec.Template, deployment.Spec.Template)
					require.Equal(t, workload.Deployment.Spec.Replicas, deployment.Spec.Replicas)
				}
				if componentUsesTwoDeployments(*mc, component) {
					biz := NewDeployControllerBizUtil(component, env.Reconciler.Client, nil)
					rendered := biz.RenderPodTemplateWithoutGroupID(env.ctx, *mc, &workload.Deployment.Spec.Template, component, false)
					require.Equal(t, workload.Deployment.Spec.Template, *rendered)
				}
			})
		}
	}
}

func TestOperatorUpgradeDefaultsFollowRequestedRollout(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	for _, fixture := range loadLegacyOperatorFixtures(t) {
		for _, change := range []string{"resources", "image", "tools", "create"} {
			t.Run(fixture.Name+"/"+change, func(t *testing.T) {
				mc := fixture.Milvus.DeepCopy()
				mc.Default()
				workload := fixture.Workloads[0]
				component := fixtureComponent(t, *mc, workload.Component)
				deployment := workload.Deployment.DeepCopy()
				switch change {
				case "resources":
					mc.Spec.Com.Resources.Requests[corev1.ResourceMemory] = mc.Spec.Com.Resources.Limits[corev1.ResourceMemory].DeepCopy()
					memory := mc.Spec.Com.Resources.Requests[corev1.ResourceMemory]
					memory.Set(3 * 1024 * 1024 * 1024)
					mc.Spec.Com.Resources.Requests[corev1.ResourceMemory] = memory
				case "image":
					mc.Spec.Com.Image, mc.Spec.Com.Version = "milvus:v2.6.20", "2.6.20"
					mc.Spec.Com.ImageUpdateMode = v1beta1.ImageUpdateModeAll
				case "tools":
					mc.Spec.Com.UpdateToolImage = true
				case "create":
					deployment.Spec = appsv1.DeploymentSpec{}
				}
				updater := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, component)
				require.NoError(t, updateDeployment(deployment, updater))
				require.NotEqual(t, workload.Deployment.Spec.Template, deployment.Spec.Template)
				idx := GetContainerIndex(deployment.Spec.Template.Spec.Containers, component.Name)
				want := "false"
				if supportsLayeredConfig(mc.Spec.Com.Image, mc.Spec.Com.Version) {
					want = "true"
				}
				require.Contains(t, deployment.Spec.Template.Spec.Containers[idx].Env,
					corev1.EnvVar{Name: layeredConfigEnv, Value: want})
				init := GetContainerIndex(deployment.Spec.Template.Spec.InitContainers, configContainerName)
				require.Equal(t, "operator:upgraded", deployment.Spec.Template.Spec.InitContainers[init].Image)
				if mc.Spec.Com.RunAsNonRoot {
					require.Equal(t, int64Ptr(1000), deployment.Spec.Template.Spec.SecurityContext.FSGroup)
				}
				stable := deployment.DeepCopy()
				require.NoError(t, updateDeployment(deployment, updater))
				require.Equal(t, stable.Spec.Template, deployment.Spec.Template)
			})
		}
	}
}

// Scaling and live configuration changes must not opt legacy Pods into a new
// startup path. An image change waiting on its dependencies must also wait.
func TestOperatorUpgradeChangesWithoutRollout(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	for _, fixture := range loadLegacyOperatorFixtures(t) {
		for _, workload := range fixture.Workloads {
			for _, change := range []string{"scale", "config-only", "image-waiting"} {
				t.Run(fixture.Name+"/"+workload.Component+"/"+change, func(t *testing.T) {
					mc := fixture.Milvus.DeepCopy()
					mc.Default()
					component := fixtureComponent(t, *mc, workload.Component)
					deployment := workload.Deployment.DeepCopy()
					switch change {
					case "scale":
						require.NoError(t, component.SetReplicas(mc.Spec, int32Ptr(3)))
					case "config-only":
						mc.Spec.Conf.Data["log"] = map[string]interface{}{"level": "debug"}
						require.True(t, mc.IsUpdateConfigMapOnly())
					case "image-waiting":
						mc.Spec.Com.Image, mc.Spec.Com.Version = "milvus:v2.6.20", "2.6.20"
						mc.Spec.Com.EnableRollingUpdate = boolPtr(true)
						mc.Generation = mc.Status.ObservedGeneration + 1
					}
					updater := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, component)
					if change == "image-waiting" {
						require.False(t, updater.RollingUpdateImageDependencyReady())
					}
					for pass := 0; pass < 2; pass++ {
						require.NoError(t, updateDeployment(deployment, updater))
						require.Equal(t, workload.Deployment.Spec.Template, deployment.Spec.Template)
					}
					if change == "scale" {
						require.Equal(t, int32Ptr(3), deployment.Spec.Replicas)
					}
				})
			}
		}
	}
}
