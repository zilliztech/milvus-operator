package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestReconcileAllowPrivilegeEscalation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		context    *corev1.SecurityContext
		previous   *bool
		data       map[string]interface{}
		escalation *bool
	}{
		{name: "no context"},
		{name: "unset stays unset", context: &corev1.SecurityContext{}},
		{name: "admitted false", context: &corev1.SecurityContext{}, previous: boolPtr(false), escalation: boolPtr(false)},
		{name: "null with admission", context: &corev1.SecurityContext{}, previous: boolPtr(false), data: map[string]interface{}{"allowPrivilegeEscalation": nil}, escalation: boolPtr(false)},
		{name: "unprivileged", context: &corev1.SecurityContext{Privileged: boolPtr(false)}, previous: boolPtr(false), escalation: boolPtr(false)},
		{name: "privileged clears implicit false", context: &corev1.SecurityContext{Privileged: boolPtr(true), AllowPrivilegeEscalation: boolPtr(false)}, previous: boolPtr(false)},
		{name: "SYS_ADMIN clears implicit false", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false), Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}}, previous: boolPtr(false)},
		{name: "CAP_SYS_ADMIN clears implicit false", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false), Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"CAP_SYS_ADMIN"}}}, previous: boolPtr(false)},
		{name: "other capability retains false", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN"}}}, previous: boolPtr(false), escalation: boolPtr(false)},
		{name: "dropped SYS_ADMIN retains false", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"SYS_ADMIN"}}}, previous: boolPtr(false), escalation: boolPtr(false)},
		{name: "removed true", context: &corev1.SecurityContext{}, previous: boolPtr(true)},
		{name: "main container retains true", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(true)}, previous: boolPtr(true), escalation: boolPtr(true)},
		{name: "explicit true", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(true)}, previous: boolPtr(false), data: map[string]interface{}{"allowPrivilegeEscalation": true}, escalation: boolPtr(true)},
		{name: "explicit false with SYS_ADMIN", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false), Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}}, data: map[string]interface{}{"allowPrivilegeEscalation": false}, escalation: boolPtr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := &corev1.SecurityContext{AllowPrivilegeEscalation: tc.previous}
			reconcileAllowPrivilegeEscalation(tc.context, previous, v1beta1.Values{Data: tc.data})
			if tc.context == nil {
				return
			}
			require.Equal(t, tc.escalation, tc.context.AllowPrivilegeEscalation)
		})
	}
}

func TestConfigSecurityContextPreservesAdmittedPrivilegeEscalation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous *bool
		data     map[string]interface{}
		want     *bool
	}{
		{name: "legacy unset"},
		{name: "admitted false", previous: boolPtr(false), want: boolPtr(false)},
		{name: "removed true", previous: boolPtr(true)},
		{name: "null without admission", data: map[string]interface{}{"allowPrivilegeEscalation": nil}},
		{name: "null with admission", previous: boolPtr(false), data: map[string]interface{}{"allowPrivilegeEscalation": nil}, want: boolPtr(false)},
		{name: "explicit true overrides false", previous: boolPtr(false), data: map[string]interface{}{"allowPrivilegeEscalation": true}, want: boolPtr(true)},
		{name: "explicit false overrides true", previous: boolPtr(true), data: map[string]interface{}{"allowPrivilegeEscalation": false}, want: boolPtr(false)},
		{name: "privileged skips preservation", previous: boolPtr(false), data: map[string]interface{}{"privileged": true}},
		{name: "SYS_ADMIN skips preservation", previous: boolPtr(false), data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"SYS_ADMIN"}}}},
		{name: "CAP_SYS_ADMIN skips preservation", previous: boolPtr(false), data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"CAP_SYS_ADMIN"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			container := &corev1.Container{SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: tc.previous, RunAsGroup: int64Ptr(1234)}}
			updateConfigSecurityContext(container, v1beta1.Values{Data: tc.data})
			require.Equal(t, tc.want, container.SecurityContext.AllowPrivilegeEscalation)
			require.Nil(t, container.SecurityContext.RunAsGroup, "removed unrelated fields must not survive")
			if tc.previous != nil && container.SecurityContext.AllowPrivilegeEscalation != nil {
				require.NotSame(t, tc.previous, container.SecurityContext.AllowPrivilegeEscalation)
			}
		})
	}
}

func TestPodTemplateSecurityContextUpgradeWithoutAdmission(t *testing.T) {
	for _, tc := range []struct {
		name string
		data map[string]interface{}
	}{
		{name: "omitted"},
		{name: "empty context", data: map[string]interface{}{}},
		{name: "null escalation", data: map[string]interface{}{"allowPrivilegeEscalation": nil}},
		{name: "custom UID", data: map[string]interface{}{"runAsUser": int64(2000)}},
		{name: "SYS_ADMIN", data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"SYS_ADMIN"}}}},
		{name: "CAP_SYS_ADMIN", data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"CAP_SYS_ADMIN"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			inst := env.Inst.DeepCopy()
			inst.Spec.Mode = v1beta1.MilvusModeCluster
			inst.Default()
			inst.Spec.Com.UpdateToolImage = false
			inst.Spec.Com.ToolImage = "tools:test"
			inst.Spec.Com.SecurityContext = v1beta1.Values{Data: tc.data}
			env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
			biz := NewDeployControllerBizUtil(QueryNode, env.MockClient, nil)
			ctx := context.Background()
			stored := biz.RenderPodTemplateWithoutGroupID(ctx, *inst, nil, QueryNode, true)
			// The previous operator left escalation unset when no admission policy filled it.
			for _, containers := range [][]corev1.Container{stored.Spec.InitContainers, stored.Spec.Containers} {
				for i := range containers {
					if containers[i].SecurityContext != nil {
						containers[i].SecurityContext.AllowPrivilegeEscalation = nil
					}
				}
			}
			for round := 0; round < 3; round++ {
				desired := biz.RenderPodTemplateWithoutGroupID(ctx, *inst, stored, QueryNode, false)
				require.False(t, biz.IsPodTemplateChanged(ctx, &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: *stored}}, desired), "operator upgrade triggered a rollout in round %d", round)
				stored = desired.DeepCopy()
			}
		})
	}
}

func TestConfigSecurityContextFullRenderPreservesEscalation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		previous *bool
	}{
		{name: "without admission"},
		{name: "admitted false", previous: boolPtr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			inst := env.Inst.DeepCopy()
			inst.Spec.Com.UpdateToolImage = false
			updater := newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
			template := &corev1.PodTemplateSpec{}
			updatePodTemplate(updater, template, map[string]string{}, true)
			idx := GetContainerIndex(template.Spec.InitContainers, configContainerName)
			require.GreaterOrEqual(t, idx, 0)
			require.Nil(t, template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation, "new containers leave the field unset")
			template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation = tc.previous
			before := template.DeepCopy()
			updatePodTemplate(updater, template, map[string]string{}, false)
			require.Equal(t, before, template, "ordinary reconciliation must preserve the observed setting")
			inst.Spec.Com.Standalone.PodLabels = map[string]string{"rollout": "1"}
			updater = newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
			updatePodTemplate(updater, template, map[string]string{}, false)
			require.Equal(t, tc.previous, template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation)
			before = template.DeepCopy()
			updatePodTemplate(updater, template, map[string]string{}, false)
			require.Equal(t, before, template, "a real rollout must converge too")
		})
	}
}

func TestPodTemplateSecurityContextPrivilegeModeTransition(t *testing.T) {
	for _, mode := range []struct {
		name string
		data map[string]interface{}
	}{
		{name: "privileged", data: map[string]interface{}{"privileged": true}},
		{name: "SYS_ADMIN", data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"SYS_ADMIN"}}}},
		{name: "CAP_SYS_ADMIN", data: map[string]interface{}{"capabilities": map[string]interface{}{"add": []interface{}{"CAP_SYS_ADMIN"}}}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				previous  *bool
				specified bool
				value     interface{}
				want      *bool
			}{
				{name: "omitted clears inherited false", previous: boolPtr(false)},
				{name: "null clears inherited false", previous: boolPtr(false), specified: true},
				{name: "omitted keeps unset"},
				{name: "omitted keeps true", previous: boolPtr(true), want: boolPtr(true)},
				{name: "explicit true overrides false", previous: boolPtr(false), specified: true, value: true, want: boolPtr(true)},
				// Keep explicit incompatible input for Kubernetes validation to reject.
				{name: "explicit false overrides true", previous: boolPtr(true), specified: true, value: false, want: boolPtr(false)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					env := newTestEnv(t)
					defer env.checkMocks()
					inst := env.Inst.DeepCopy()
					inst.Spec.Mode = v1beta1.MilvusModeCluster
					inst.Default()
					inst.Spec.Com.UpdateToolImage = false
					env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
					biz := NewDeployControllerBizUtil(QueryNode, env.MockClient, nil)
					ctx := context.Background()
					stored := biz.RenderPodTemplateWithoutGroupID(ctx, *inst, nil, QueryNode, true)
					main := GetContainerIndex(stored.Spec.Containers, QueryNode.Name)
					require.GreaterOrEqual(t, main, 0)
					stored.Spec.Containers[main].SecurityContext = &corev1.SecurityContext{
						AllowPrivilegeEscalation: tc.previous,
						ReadOnlyRootFilesystem:   boolPtr(true),
					}
					data := make(map[string]interface{}, len(mode.data)+1)
					for key, value := range mode.data {
						data[key] = value
					}
					if tc.specified {
						data["allowPrivilegeEscalation"] = tc.value
					}
					inst.Spec.Com.SecurityContext = v1beta1.Values{Data: data}
					desired := biz.RenderPodTemplateWithoutGroupID(ctx, *inst, stored, QueryNode, false)
					require.True(t, biz.IsPodTemplateChanged(ctx, &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: *stored}}, desired), "the requested privilege-mode change must apply")
					require.Equal(t, tc.want, desired.Spec.Containers[main].SecurityContext.AllowPrivilegeEscalation)
					require.Equal(t, boolPtr(true), desired.Spec.Containers[main].SecurityContext.ReadOnlyRootFilesystem, "unrelated existing settings must survive")
					for round := 0; round < 3; round++ {
						stored = desired.DeepCopy()
						desired = biz.RenderPodTemplateWithoutGroupID(ctx, *inst, stored, QueryNode, false)
						require.False(t, biz.IsPodTemplateChanged(ctx, &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: *stored}}, desired), "the requested rollout must converge in round %d", round)
					}
				})
			}
		})
	}
}
