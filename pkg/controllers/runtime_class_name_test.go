package controllers

import (
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
)

func TestRuntimeClassName(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()

	sampleDeployment := &appsv1.Deployment{}
	sampleDeployment.Name = "deploy"
	sampleDeployment.Namespace = "ns"

	for _, tc := range []struct {
		name      string
		global    string
		component string
		want      string
	}{
		{name: "unset"},
		{name: "global", global: "nvidia", want: "nvidia"},
		{name: "component", component: "nvidia", want: "nvidia"},
		{name: "component overrides global", global: "kata", component: "nvidia", want: "nvidia"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := env.Inst.DeepCopy()
			inst.Spec.Com.RuntimeClassName = tc.global
			inst.Spec.Com.Standalone.RuntimeClassName = tc.component
			updater := newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
			deployment := sampleDeployment.DeepCopy()

			require.NoError(t, updateDeployment(deployment, updater))
			if tc.want == "" {
				require.Nil(t, deployment.Spec.Template.Spec.RuntimeClassName)
			} else {
				require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
				require.Equal(t, tc.want, *deployment.Spec.Template.Spec.RuntimeClassName)
			}
		})
	}

	t.Run("update and remove runtime class", func(t *testing.T) {
		inst := env.Inst.DeepCopy()
		inst.Spec.Com.RuntimeClassName = "kata"
		inst.Spec.Com.Standalone.RuntimeClassName = "nvidia"
		deployment := sampleDeployment.DeepCopy()

		reconcile := func() {
			t.Helper()
			updater := newMilvusDeploymentUpdater(*inst, env.Reconciler.Scheme, MilvusStandalone)
			require.NoError(t, updateDeployment(deployment, updater))
		}

		reconcile()
		require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
		require.Equal(t, "nvidia", *deployment.Spec.Template.Spec.RuntimeClassName)

		inst.Spec.Com.Standalone.RuntimeClassName = "gvisor"
		reconcile()
		require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
		require.Equal(t, "gvisor", *deployment.Spec.Template.Spec.RuntimeClassName)

		inst.Spec.Com.Standalone.RuntimeClassName = ""
		reconcile()
		require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
		require.Equal(t, "kata", *deployment.Spec.Template.Spec.RuntimeClassName)

		inst.Spec.Com.RuntimeClassName = ""
		reconcile()
		require.Nil(t, deployment.Spec.Template.Spec.RuntimeClassName)
	})
}
