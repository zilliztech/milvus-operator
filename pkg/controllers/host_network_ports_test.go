package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestHostNetworkProxyReconcile(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		hostNetwork, defaultPorts bool
		storedTool, targetTool    string
	}{
		{"upgrade with defaulted template", true, true, "tools:old", "tools:new"},
		{"downgrade with defaulted template", true, true, "tools:new", "tools:old"},
		{"host network with unset template ports", true, false, "tools:old", "tools:new"},
		{"ordinary pod network", false, false, "tools:old", "tools:new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			defer env.checkMocks()
			mc := env.Inst.DeepCopy()
			mc.Spec.Mode = v1beta1.MilvusModeCluster
			mc.Spec.Com.Proxy = &v1beta1.MilvusProxy{}
			mc.Spec.Com.Proxy.HostNetwork = tc.hostNetwork
			mc.Spec.Com.UpdateToolImage = false
			mc.Spec.Com.ToolImage = tc.targetTool
			tpl := &corev1.PodTemplateSpec{}
			render := func(force bool) {
				u := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, Proxy)
				updatePodTemplate(u, tpl, map[string]string{}, force)
			}
			render(true)
			require.Equal(t, tc.hostNetwork, tpl.Spec.HostNetwork)
			require.Len(t, tpl.Spec.Containers[0].Ports, 2)
			require.Equal(t, tc.targetTool, tpl.Spec.InitContainers[0].Image)

			// Simulate a stored template from the previous operator.
			tpl.Spec.InitContainers[0].Image = tc.storedTool
			if tc.defaultPorts {
				for i := range tpl.Spec.Containers[0].Ports {
					p := &tpl.Spec.Containers[0].Ports[i]
					p.HostPort = p.ContainerPort
				}
			}
			before := tpl.DeepCopy()
			render(false)
			require.Equal(t, tc.storedTool, tpl.Spec.InitContainers[0].Image)
			require.Equal(t, before, tpl, "no changes on operator replacement")

			// A real CR port change must still roll and adopt the new tools image.
			mc.Spec.Com.Proxy.Port = 19531
			render(false)
			require.Equal(t, int32(19531), tpl.Spec.Containers[0].Ports[0].ContainerPort)
			require.Zero(t, tpl.Spec.Containers[0].Ports[0].HostPort)
			require.Equal(t, tc.targetTool, tpl.Spec.InitContainers[0].Image)
			if tc.defaultPorts {
				tpl.Spec.Containers[0].Ports[0].HostPort = 19531
			}
			rolled := tpl.DeepCopy()
			render(false)
			require.Equal(t, rolled, tpl, "no second rollout")

			if tc.hostNetwork {
				mc.Spec.Com.Proxy.HostNetwork = false
				render(false)
				require.False(t, tpl.Spec.HostNetwork)
				for _, p := range tpl.Spec.Containers[0].Ports {
					require.Zero(t, p.HostPort)
				}
			}
		})
	}
}

func TestHostNetworkDeclaredContainerPorts(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	mc := env.Inst.DeepCopy()
	mc.Spec.Com.Standalone.HostNetwork = true
	helper := func(name string, port int32) v1beta1.Values {
		var value v1beta1.Values
		require.NoError(t, value.FromObject(corev1.Container{
			Name:  name,
			Image: "helper:test",
			Ports: []corev1.ContainerPort{{ContainerPort: port}},
		}))
		return value
	}
	mc.Spec.Com.Standalone.SideCars = []v1beta1.Values{helper("agent", 8080)}
	mc.Spec.Com.Standalone.InitContainers = []v1beta1.Values{helper("setup", 8081)}
	dep := &appsv1.Deployment{}
	dep.Namespace = mc.Namespace
	reconcile := func() {
		u := newMilvusDeploymentUpdater(*mc, env.Reconciler.Scheme, MilvusStandalone)
		require.NoError(t, updateDeployment(dep, u))
	}
	reconcile()
	spec := &dep.Spec.Template.Spec
	require.True(t, spec.HostNetwork)
	require.NotEqual(t, -1, GetContainerIndex(spec.Containers, "agent"))
	require.NotEqual(t, -1, GetContainerIndex(spec.InitContainers, "setup"))
	for _, containers := range [][]corev1.Container{spec.Containers, spec.InitContainers} {
		for _, c := range containers {
			for i := range c.Ports {
				c.Ports[i].HostPort = c.Ports[i].ContainerPort
			}
		}
	}
	before := dep.Spec.Template.DeepCopy()
	reconcile()
	require.Equal(t, before, &dep.Spec.Template)
}

func TestPreserveDefaultHostPorts(t *testing.T) {
	current := []corev1.Container{
		{Name: "other", Ports: []corev1.ContainerPort{{ContainerPort: 80, HostPort: 80}}},
		{Name: "sidecar", Ports: []corev1.ContainerPort{
			{ContainerPort: 8080, HostPort: 8080, Protocol: corev1.ProtocolTCP},
			{ContainerPort: 9090, HostPort: 9090, Protocol: corev1.ProtocolTCP},
			{ContainerPort: 10000, HostPort: 11000},
		}},
	}
	original := (&corev1.PodSpec{Containers: current}).DeepCopy()
	desired := []corev1.Container{{Name: "sidecar", Ports: []corev1.ContainerPort{
		{ContainerPort: 9090, Protocol: corev1.ProtocolTCP},
		{Name: "renamed", ContainerPort: 8080, Protocol: corev1.ProtocolTCP},
		{ContainerPort: 8080, Protocol: corev1.ProtocolUDP},
		{ContainerPort: 8080, Protocol: corev1.ProtocolTCP, HostIP: "127.0.0.1"},
		{ContainerPort: 8080, Protocol: corev1.ProtocolTCP, HostPort: 8888},
		{ContainerPort: 80},
		{ContainerPort: 10000},
	}}}
	want := (&corev1.PodSpec{Containers: desired}).DeepCopy()
	want.Containers[0].Ports[0].HostPort = 9090
	preserveDefaultHostPorts(desired, current)
	require.Equal(t, want.Containers, desired)
	require.Equal(t, original.Containers, current)
}

func TestHostNetworkRollbackToPreviousDeployment(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	defer env.checkMocks()
	env.MockClient.EXPECT().Scheme().Return(env.Reconciler.Scheme).AnyTimes()
	mc := env.Inst.DeepCopy()
	mc.Spec.Mode = v1beta1.MilvusModeCluster
	mc.Spec.Com.Image = "milvus:v2.6.23"
	mc.Spec.Com.Version = "2.6.23"
	mc.Spec.Com.ImageUpdateMode = v1beta1.ImageUpdateModeAll
	mc.Spec.Com.QueryNode = &v1beta1.MilvusQueryNode{}
	mc.Spec.Com.QueryNode.Replicas = int32Ptr(1)
	mc.Spec.Com.QueryNode.HostNetwork = true
	sidecar := corev1.Container{
		Name: "helper", Image: "helper:test",
		Ports: []corev1.ContainerPort{{ContainerPort: 8080}},
	}
	setSidecar := func(mc *v1beta1.Milvus, hostPort int32) {
		sidecar.Ports[0].HostPort = hostPort
		var value v1beta1.Values
		require.NoError(t, value.FromObject(sidecar))
		mc.Spec.Com.QueryNode.SideCars = []v1beta1.Values{value}
	}
	setSidecar(mc, 0)
	biz := NewDeployControllerBizUtil(QueryNode, env.Reconciler.Client, nil)
	previous := &appsv1.Deployment{}
	previous.Spec.Template = *biz.RenderPodTemplateWithoutGroupID(ctx, *mc, nil, QueryNode, true)

	next := mc.DeepCopy()
	next.Spec.Com.Image = "milvus:v2.6.24"
	next.Spec.Com.Version = "2.6.24"
	setSidecar(next, 8080)
	current := &appsv1.Deployment{}
	current.Spec.Template = *biz.RenderPodTemplateWithoutGroupID(ctx, *next, nil, QueryNode, true)

	candidate := biz.RenderPodTemplateWithoutGroupID(ctx, *mc, &current.Spec.Template, QueryNode, false)
	require.True(t, biz.ShouldRollback(ctx, current, previous, candidate),
		"reverting the CR must let HandleRolling switch back to the previous Deployment")
	sidecarIdx := GetContainerIndex(candidate.Spec.Containers, "helper")
	require.NotEqual(t, -1, sidecarIdx)
	require.Equal(t, int32(8080), candidate.Spec.Containers[sidecarIdx].Ports[0].HostPort)
	require.Zero(t, previous.Spec.Template.Spec.Containers[sidecarIdx].Ports[0].HostPort)

	// A real port change must still keep the previous Deployment from matching.
	candidate.Spec.Containers[sidecarIdx].Ports[0].Protocol = corev1.ProtocolUDP
	require.False(t, biz.ShouldRollback(ctx, current, previous, candidate))
}
