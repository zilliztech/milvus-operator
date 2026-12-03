package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestDefaultAllowPrivilegeEscalationCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name       string
		context    *corev1.SecurityContext
		escalation *bool
	}{
		{name: "no context"},
		{name: "default", context: &corev1.SecurityContext{}, escalation: boolPtr(false)},
		{name: "unprivileged", context: &corev1.SecurityContext{Privileged: boolPtr(false)}, escalation: boolPtr(false)},
		{name: "privileged", context: &corev1.SecurityContext{Privileged: boolPtr(true)}},
		{name: "SYS_ADMIN", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}}},
		{name: "CAP_SYS_ADMIN", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"CAP_SYS_ADMIN"}}}},
		{name: "other capability", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"NET_ADMIN"}}}, escalation: boolPtr(false)},
		{name: "dropped SYS_ADMIN", context: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"SYS_ADMIN"}}}, escalation: boolPtr(false)},
		{name: "explicit true", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(true)}, escalation: boolPtr(true)},
		{name: "explicit false with SYS_ADMIN", context: &corev1.SecurityContext{AllowPrivilegeEscalation: boolPtr(false), Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}}, escalation: boolPtr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defaultAllowPrivilegeEscalation(tc.context)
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

func TestConfigSecurityContextDefaultAppliedOnRollout(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	inst := env.Inst.DeepCopy()
	inst.Spec.Com.UpdateToolImage = false
	updater := newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
	template := &corev1.PodTemplateSpec{}
	updatePodTemplate(updater, template, map[string]string{}, true)
	idx := GetContainerIndex(template.Spec.InitContainers, configContainerName)
	require.GreaterOrEqual(t, idx, 0)
	require.Equal(t, boolPtr(false), template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation, "new containers get the default")
	template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation = nil
	before := template.DeepCopy()
	updatePodTemplate(updater, template, map[string]string{}, false)
	require.Equal(t, before, template, "ordinary reconciliation must not apply a new default")
	inst.Spec.Com.Standalone.PodLabels = map[string]string{"rollout": "1"}
	updater = newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
	updatePodTemplate(updater, template, map[string]string{}, false)
	require.Equal(t, boolPtr(false), template.Spec.InitContainers[idx].SecurityContext.AllowPrivilegeEscalation)
	before = template.DeepCopy()
	updatePodTemplate(updater, template, map[string]string{}, false)
	require.Equal(t, before, template, "a real rollout must converge too")
}
