package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestWorkloadExplicitEscalationLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name      string
		admission bool
	}{{"without admission", false}, {"with admission", true}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			mc := env.Inst.DeepCopy()
			mc.Spec.Mode = v1beta1.MilvusModeCluster
			mc.Default()
			component := mc.Spec.Com.QueryNode
			component.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": false}}
			makeContainer := func(name string) v1beta1.Values {
				return v1beta1.Values{Data: map[string]interface{}{"name": name, "image": "helper:test", "securityContext": map[string]interface{}{"allowPrivilegeEscalation": false}}}
			}
			component.InitContainers = []v1beta1.Values{makeContainer("setup")}
			component.SideCars = []v1beta1.Values{makeContainer("agent")}

			dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: mc.Namespace}}
			update := func() {
				require.NoError(t, updateDeployment(dep, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, QueryNode)))
			}
			update()
			require.Equal(t, "agent,config,querynode,setup", dep.Annotations[explicitEscalationFalseAnnotation])
			// Bootstrapping an existing template only adds workload metadata.
			delete(dep.Annotations, explicitEscalationFalseAnnotation)
			before := dep.Spec.Template.DeepCopy()
			update()
			require.Equal(t, before, &dep.Spec.Template)
			require.Equal(t, "agent,config,querynode,setup", dep.Annotations[explicitEscalationFalseAnnotation])

			component.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": nil}}
			delete(component.InitContainers[0].Data, "securityContext")
			component.SideCars[0].Data["securityContext"] = map[string]interface{}{"readOnlyRootFilesystem": true}
			update()
			require.NotContains(t, dep.Annotations, explicitEscalationFalseAnnotation)
			for _, containers := range [][]corev1.Container{dep.Spec.Template.Spec.Containers, dep.Spec.Template.Spec.InitContainers} {
				for _, c := range containers {
					if c.SecurityContext != nil {
						require.Nil(t, c.SecurityContext.AllowPrivilegeEscalation, c.Name)
					}
				}
			}
			for range 3 {
				if tc.admission {
					admitDefaultPrivilegeEscalation(&dep.Spec.Template)
				}
				stored := dep.Spec.Template.DeepCopy()
				update()
				require.Equal(t, stored, &dep.Spec.Template)
			}
		})
	}
}

func TestDeclaredContainerEscalationOverrides(t *testing.T) {
	for _, tc := range []struct {
		name    string
		desired *corev1.SecurityContext
		want    *bool
	}{
		{"admitted", nil, boolPtr(false)},
		{"restricted", &corev1.SecurityContext{ReadOnlyRootFilesystem: boolPtr(true)}, boolPtr(false)},
		{"explicit true", &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(true)}, boolPtr(true)},
		{"explicit false", &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false)}, boolPtr(false)},
		{"privileged", &corev1.SecurityContext{Privileged: boolPtr(true)}, nil},
		{"admin", &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desired := corev1.Container{Name: "agent", SecurityContext: tc.desired}
			before := desired.DeepCopy()
			stored := []corev1.Container{{Name: "agent", SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false)}}}
			got := updateDeclaredContainer(stored, desired)
			require.Equal(t, tc.want, got[0].SecurityContext.AllowPrivilegeEscalation)
			require.Equal(t, before, &desired)
		})
	}
}

func TestTwoDeploymentEscalationRemoval(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Mode = v1beta1.MilvusModeCluster
	mc.Default()
	mc.Spec.Com.EnableRollingUpdate = boolPtr(true)
	mc.Spec.Com.QueryNode.Replicas = int32Ptr(1)
	mc.Spec.Com.QueryNode.Resources = guaranteedResources("1", "1Gi")
	mc.Spec.Com.QueryNode.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": false}}
	env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
	ctx := context.Background()
	util := NewDeployControllerBizUtil(QueryNode, env.MockClient, nil)
	template := util.RenderPodTemplateWithoutGroupID(ctx, *mc, nil, QueryNode, true)
	template = util.RenderPodTemplateWithoutGroupID(ctx, *mc, template, QueryNode, false)
	template.Spec.InitContainers[0].Resources = corev1.ResourceRequirements{}
	oldImage := template.Spec.Containers[0].Image
	active := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{explicitEscalationFalseAnnotation: "config,querynode"}}, Spec: appsv1.DeploymentSpec{Template: *template, Replicas: int32Ptr(1)}}
	standby := &appsv1.Deployment{}
	mc.Spec.Com.QueryNode.SecurityContext = v1beta1.Values{}
	mc.Generation++
	mc.Spec.Com.Image = "milvus:next"
	require.False(t, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, QueryNode).RollingUpdateImageDependencyReady())
	mock := NewMockDeployControllerBizUtil(env.Ctrl)
	biz := NewDeployControllerBizImpl(QueryNode, mock, nil, env.MockClient)
	mock.EXPECT().GetDeploys(ctx, *mc).Return(active, standby, nil)
	mock.EXPECT().RenderPodTemplateWithoutGroupID(gomock.Any(), *mc, gomock.Any(), QueryNode, false).DoAndReturn(util.RenderPodTemplateWithoutGroupID)
	mock.EXPECT().ShouldRollback(ctx, active, standby, gomock.Any()).Return(false)
	mock.EXPECT().LastRolloutFinished(ctx, *mc, active, standby).Return(true, nil)
	mock.EXPECT().IsPodTemplateChanged(gomock.Any(), active, gomock.Any()).DoAndReturn(util.IsPodTemplateChanged)
	mock.EXPECT().PrepareNewRollout(ctx, *mc, standby, gomock.Any()).DoAndReturn(func(_ context.Context, _ v1beta1.Milvus, _ *appsv1.Deployment, desired *corev1.PodTemplateSpec) error {
		require.Equal(t, oldImage, desired.Spec.Containers[0].Image)
		require.Equal(t, *mc.Spec.Com.QueryNode.Resources, desired.Spec.InitContainers[0].Resources)
		require.Nil(t, desired.Spec.InitContainers[0].SecurityContext.AllowPrivilegeEscalation)
		require.Nil(t, desired.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation)
		return nil
	})
	require.NoError(t, biz.HandleRolling(ctx, *mc))
	require.Equal(t, boolPtr(false), active.Spec.Template.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation)
}

func TestTwoDeploymentAdoptsExplicitEscalationWithoutRollout(t *testing.T) {
	for _, mode := range []string{"rolling", "manual"} {
		t.Run(mode, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			mc := env.Inst.DeepCopy()
			mc.Spec.Mode = v1beta1.MilvusModeCluster
			mc.Default()
			mc.Spec.Com.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": false}}
			env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
			ctx := context.Background()
			util := NewDeployControllerBizUtil(QueryNode, env.MockClient, nil)
			template := util.RenderPodTemplateWithoutGroupID(ctx, *mc, nil, QueryNode, true)
			// Start from an already reconciled workload, including API-server defaults.
			template.Spec.DNSPolicy = corev1.DNSClusterFirst
			template = util.RenderPodTemplateWithoutGroupID(ctx, *mc, template, QueryNode, true)
			active := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: *template.DeepCopy(), Replicas: int32Ptr(1)}}
			mock := NewMockDeployControllerBizUtil(env.Ctrl)
			biz := NewDeployControllerBizImpl(QueryNode, mock, nil, env.MockClient)
			mock.EXPECT().GetDeploys(ctx, *mc).Return(active, nil, nil)
			mock.EXPECT().RenderPodTemplateWithoutGroupID(gomock.Any(), *mc, gomock.Any(), QueryNode, mode == "manual").DoAndReturn(util.RenderPodTemplateWithoutGroupID)
			mock.EXPECT().IsPodTemplateChanged(gomock.Any(), active, gomock.Any()).DoAndReturn(util.IsPodTemplateChanged)
			mock.EXPECT().UpdateAndRequeue(gomock.Any(), active).Return(ErrRequeue)
			if mode == "rolling" {
				mock.EXPECT().ShouldRollback(ctx, active, nil, gomock.Any()).Return(false)
				mock.EXPECT().LastRolloutFinished(ctx, *mc, active, nil).Return(true, nil)
				require.ErrorIs(t, biz.HandleRolling(ctx, *mc), ErrRequeue)
			} else {
				require.Equal(t, ErrRequeue, biz.HandleManualMode(ctx, *mc))
			}
			require.Equal(t, template, &active.Spec.Template)
			require.Equal(t, "config,querynode", active.Annotations[explicitEscalationFalseAnnotation])
		})
	}
}

func TestConfigEscalationOverrideOnFullRender(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Com.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": false}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: mc.Namespace}}
	update := func() {
		require.NoError(t, updateDeployment(dep, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)))
	}
	update()
	c := dep.Spec.Template.Spec.InitContainers[0].DeepCopy()
	c.SecurityContext.AllowPrivilegeEscalation = boolPtr(true)
	var custom v1beta1.Values
	require.NoError(t, custom.FromObject(c))
	mc.Spec.Com.Standalone.InitContainers = []v1beta1.Values{custom}
	update()
	require.Equal(t, boolPtr(true), dep.Spec.Template.Spec.InitContainers[0].SecurityContext.AllowPrivilegeEscalation)
	require.Equal(t, MilvusStandalone.Name, dep.Annotations[explicitEscalationFalseAnnotation])
}

func TestEscalationReleaseRespectsRollingImageDependencies(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Mode = v1beta1.MilvusModeCluster
	mc.Default()
	mc.Spec.Com.EnableRollingUpdate = boolPtr(true)
	mc.Spec.Com.QueryNode.Replicas = int32Ptr(1)
	mc.Spec.Com.SecurityContext = v1beta1.Values{Data: map[string]interface{}{"allowPrivilegeEscalation": false}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: mc.Namespace}}
	update := func() {
		require.NoError(t, updateDeployment(dep, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, QueryNode)))
	}
	update()
	idx := GetContainerIndex(dep.Spec.Template.Spec.Containers, QueryNode.Name)
	oldImage := dep.Spec.Template.Spec.Containers[idx].Image
	mc.Generation++
	mc.Spec.Com.Image = "milvus:next"
	mc.Spec.Com.SecurityContext = v1beta1.Values{}
	require.False(t, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, QueryNode).RollingUpdateImageDependencyReady())
	update()
	require.Nil(t, dep.Spec.Template.Spec.Containers[idx].SecurityContext.AllowPrivilegeEscalation)
	require.Equal(t, oldImage, dep.Spec.Template.Spec.Containers[idx].Image)
}

func TestRemovedSidecarRetainsSecurityWhilePresent(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Com.Standalone.SideCars = []v1beta1.Values{{Data: map[string]interface{}{"name": "agent", "image": "agent:test", "securityContext": map[string]interface{}{"allowPrivilegeEscalation": false}}}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: mc.Namespace}}
	update := func() {
		require.NoError(t, updateDeployment(dep, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)))
	}
	update()
	mc.Spec.Com.Standalone.SideCars = nil
	update()
	idx := GetContainerIndex(dep.Spec.Template.Spec.Containers, "agent")
	require.GreaterOrEqual(t, idx, 0)
	require.Equal(t, boolPtr(false), dep.Spec.Template.Spec.Containers[idx].SecurityContext.AllowPrivilegeEscalation)
	require.NotContains(t, dep.Annotations, explicitEscalationFalseAnnotation)
}

func TestConfigEscalationOverrideUsesDeclaredPrivilegeMode(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Com.SecurityContext = v1beta1.Values{Data: map[string]interface{}{
		"privileged": true, "readOnlyRootFilesystem": true,
		"capabilities": map[string]interface{}{"add": []string{"SYS_ADMIN"}, "drop": []string{"ALL"}},
	}}
	mc.Spec.Com.Standalone.InitContainers = []v1beta1.Values{{Data: map[string]interface{}{
		"name": configContainerName, "securityContext": map[string]interface{}{
			"allowPrivilegeEscalation": false, "privileged": false, "capabilities": map[string]interface{}{"add": []string{}},
		},
	}}}
	template := &corev1.PodTemplateSpec{}
	updateConfigContainer(template, newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone))
	sc := template.Spec.InitContainers[0].SecurityContext
	require.Equal(t, boolPtr(false), sc.AllowPrivilegeEscalation)
	require.False(t, requiresPrivilegeEscalation(sc))
	require.Equal(t, boolPtr(true), sc.ReadOnlyRootFilesystem)
	require.Equal(t, []corev1.Capability{"ALL"}, sc.Capabilities.Drop)
}
