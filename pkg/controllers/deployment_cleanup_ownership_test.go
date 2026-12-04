package controllers

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestDeploymentCleanupRequiresOwnership(t *testing.T) {
	for _, cleanup := range []string{"cluster-to-standalone", "old-standalone", "obsolete-component"} {
		for _, ownership := range []string{"owned", "unowned", "previous-instance", "non-controller"} {
			t.Run(cleanup+"/"+ownership, func(t *testing.T) {
				env := newTestEnv(t)
				defer env.checkMocks()
				r := env.Reconciler
				require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
				mc := env.Inst.DeepCopy()
				mc.UID = "current-instance"
				mc.Spec.Mode = v1beta1.MilvusModeStandalone
				mc.Default()
				ready := newDeployment("ready", StandaloneName, true, int32Ptr(1))
				ready.Labels = NewComponentAppLabels(mc.Name, StandaloneName)
				ready.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(mc, v1beta1.GroupVersion.WithKind("Milvus"))}
				candidate := newDeployment(IndexNode.GetDeploymentName(mc.Name), IndexNodeName, false, int32Ptr(1))
				candidate.Labels = NewComponentAppLabels(mc.Name, IndexNodeName)
				if cleanup == "old-standalone" {
					candidate.Labels = NewComponentAppLabels(mc.Name, MilvusName)
				}
				if ownership != "unowned" {
					owner := *metav1.NewControllerRef(mc, v1beta1.GroupVersion.WithKind("Milvus"))
					if ownership == "previous-instance" {
						owner.UID = "previous-instance"
					}
					if ownership == "non-controller" {
						owner.Controller = boolPtr(false)
					}
					candidate.OwnerReferences = []metav1.OwnerReference{owner}
				} else {
					candidate.OwnerReferences = nil
				}
				r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(&ready, &candidate).Build()
				ctx := context.Background()
				switch cleanup {
				case "cluster-to-standalone":
					require.NoError(t, r.CleanupDeploymentClusterToStandalone(ctx, *mc))
				case "old-standalone":
					require.NoError(t, r.RemoveOldStandlone(ctx, *mc))
				case "obsolete-component":
					require.NoError(t, r.DeleteDeploymentsIfExists(ctx, *mc, IndexNode))
				}
				var actual appsv1.Deployment
				err := r.Get(ctx, client.ObjectKeyFromObject(&candidate), &actual)
				if ownership == "owned" {
					require.True(t, err != nil && client.IgnoreNotFound(err) == nil, "expected deletion, got %v", err)
				} else {
					require.NoError(t, err)
					require.Equal(t, candidate.Spec, actual.Spec)
				}
			})
		}
	}
}

func TestForeignStandaloneCannotAuthorizeCleanup(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	require.NoError(t, clientgoscheme.AddToScheme(r.Scheme))
	mc := env.Inst.DeepCopy()
	mc.UID = "current-instance"
	mc.Spec.Mode = v1beta1.MilvusModeStandalone
	mc.Default()
	foreign := newDeployment("foreign", StandaloneName, true, int32Ptr(1))
	foreign.OwnerReferences = nil
	foreign.Labels = NewComponentAppLabels(mc.Name, StandaloneName)
	owned := newDeployment("owned", QueryNodeName, false, int32Ptr(1))
	owned.Labels = NewComponentAppLabels(mc.Name, QueryNodeName)
	owned.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(mc, v1beta1.GroupVersion.WithKind("Milvus"))}
	r.Client = fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(&foreign, &owned).Build()
	ctx := context.Background()
	require.NoError(t, r.CleanupDeploymentClusterToStandalone(ctx, *mc))
	var actual appsv1.Deployment
	require.NoError(t, r.Get(ctx, client.ObjectKeyFromObject(&owned), &actual))
}
