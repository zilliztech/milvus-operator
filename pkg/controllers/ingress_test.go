package controllers

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	networkingv1 "k8s.io/api/networking/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

var mockSetControllerReference = func(owner, controlled metav1.Object, scheme *runtime.Scheme) error {
	return mockSetControllerReferenceErr
}

var mockSetControllerReferenceErr error

func mockSetCtrlRef(err error) {
	mockSetControllerReferenceErr = err
	SetControllerReference = mockSetControllerReference
}

func TestMilvusClusterReconciler_ReconcileIngress(t *testing.T) {
	env := newTestEnv(t)
	defer env.checkMocks()
	r := env.Reconciler
	mockClient := env.MockClient
	ctx := env.ctx
	mc := env.Inst
	mockErr := errors.New("failed")

	mockRenderer := NewMockingressRendererInterface(env.Ctrl)
	ingressRenderer = mockRenderer

	mc.Spec.Mode = v1beta1.MilvusModeCluster
	mc.Default()
	mc.UID = "milvus-uid"
	key := client.ObjectKey{Namespace: "ns", Name: "mc-milvus"}
	getIngressOwnedBy := func(uid types.UID) {
		mockClient.EXPECT().Get(gomock.Any(), key, gomock.Any()).Do(
			func(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) {
				obj.SetNamespace(key.Namespace)
				obj.SetName(key.Name)
				obj.SetOwnerReferences([]metav1.OwnerReference{{UID: uid, Controller: ptr.To(true)}})
			}).Return(nil)
	}
	expectDelete := func(err error) {
		mockClient.EXPECT().Delete(gomock.Any(), gomock.Any()).Do(
			func(_ context.Context, obj client.Object, _ ...client.DeleteOption) {
				assert.IsType(t, &networkingv1.Ingress{}, obj)
				assert.Equal(t, key, client.ObjectKeyFromObject(obj))
			}).Return(err)
	}
	notFound := kerrors.NewNotFound(networkingv1.Resource("ingress"), key.Name)
	t.Run("disabled", func(t *testing.T) {
		defer env.checkMocks()
		mockClient.EXPECT().Get(gomock.Any(), key, gomock.Any()).Return(notFound)
		assert.NoError(t, r.ReconcileIngress(ctx, mc))
	})

	t.Run("disabled, get failed", func(t *testing.T) {
		defer env.checkMocks()
		mockClient.EXPECT().Get(gomock.Any(), key, gomock.Any()).Return(mockErr)
		assert.ErrorIs(t, r.ReconcileIngress(ctx, mc), mockErr)
	})

	t.Run("disabled, delete ingress", func(t *testing.T) {
		defer env.checkMocks()
		getIngressOwnedBy(mc.UID)
		expectDelete(nil)
		assert.NoError(t, r.ReconcileIngress(ctx, mc))
	})

	t.Run("disabled, ingress already gone", func(t *testing.T) {
		defer env.checkMocks()
		getIngressOwnedBy(mc.UID)
		expectDelete(notFound)
		assert.NoError(t, r.ReconcileIngress(ctx, mc))
	})

	t.Run("disabled, delete failed", func(t *testing.T) {
		defer env.checkMocks()
		getIngressOwnedBy(mc.UID)
		expectDelete(mockErr)
		assert.ErrorIs(t, r.ReconcileIngress(ctx, mc), mockErr)
	})

	t.Run("disabled, keep ingress of another owner", func(t *testing.T) {
		defer env.checkMocks()
		getIngressOwnedBy("another-uid")
		assert.NoError(t, r.ReconcileIngress(ctx, mc))
	})

	mc.Spec.Com.Proxy.Ingress = &v1beta1.MilvusIngress{}
	mockSetCtrlRef(mockErr)
	t.Run("SetControllerReference failed", func(t *testing.T) {
		mockRenderer.EXPECT().Render(gomock.Any(), gomock.Any()).Return(nil)
		err := r.ReconcileIngress(ctx, mc)
		assert.Error(t, err)
	})

	mockSetCtrlRef(nil)
	rendered := networkingv1.Ingress{}
	t.Run("ingress not found, create", func(t *testing.T) {
		defer env.checkMocks()
		mockRenderer.EXPECT().Render(gomock.Any(), gomock.Any()).Return(&rendered)
		mockClient.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).Return(kerrors.NewNotFound(networkingv1.Resource("ingress"), "test"))
		mockClient.EXPECT().Create(gomock.Any(), &rendered).Return(mockErr)
		err := r.ReconcileIngress(ctx, mc)
		assert.Error(t, err)
	})

	t.Run("ingress get failed", func(t *testing.T) {
		defer env.checkMocks()
		mockRenderer.EXPECT().Render(gomock.Any(), gomock.Any()).Return(&rendered)
		mockClient.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).Return(mockErr)
		err := r.ReconcileIngress(ctx, mc)
		assert.Error(t, err)
	})

	t.Run("ingress found, equal not update", func(t *testing.T) {
		defer env.checkMocks()
		mockRenderer.EXPECT().Render(gomock.Any(), gomock.Any()).Return(&rendered)
		mockClient.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).Do(
			func(any1, any2, input interface{}, opt ...any) {
				ingress := input.(*networkingv1.Ingress)
				ingress.Status.LoadBalancer.Ingress = make([]networkingv1.IngressLoadBalancerIngress, 2)
			}).Return(nil)
		err := r.ReconcileIngress(ctx, mc)
		assert.NoError(t, err)
	})

	icn := "class1"
	rendered.Spec.IngressClassName = &icn
	t.Run("ingress found, update", func(t *testing.T) {
		defer env.checkMocks()
		finalizers := []string{"finalizer"}
		mockRenderer.EXPECT().Render(gomock.Any(), gomock.Any()).Return(&rendered)
		mockClient.EXPECT().Get(gomock.Any(), gomock.Any(), gomock.Any()).Do(
			func(any1, any2, input interface{}, opt ...any) {
				ingress := input.(*networkingv1.Ingress)
				ingress.ObjectMeta.Finalizers = finalizers
				ingress.Status.LoadBalancer.Ingress = make([]networkingv1.IngressLoadBalancerIngress, 2)
			}).Return(nil)
		mockClient.EXPECT().Update(gomock.Any(), &rendered).Return(mockErr)
		err := r.ReconcileIngress(ctx, mc)
		assert.Equal(t, finalizers, rendered.Finalizers)
		assert.Error(t, err)
	})
}

func TestIngressRenderer_Render(t *testing.T) {
	env := newTestEnv(t)
	mc := env.Inst
	icn := "class1"
	ingressSpec := v1beta1.MilvusIngress{
		IngressClassName: &icn,
		Labels:           map[string]string{"label1": "value1"},
		Annotations:      map[string]string{"anno1": "value1"},
		Hosts:            []string{"host1", "host2"},
		TLSSecretRefs: map[string][]string{
			"secret1": {"host1", "host2"},
			"secret2": {"host1", "host2"},
		},
	}
	renderer := ingressRendererImpl{}
	ingress := renderer.Render(&mc, ingressSpec)
	assert.Equal(t, mc.Name+"-milvus", ingress.Name)
	assert.Equal(t, mc.Namespace, ingress.Namespace)
	assert.Equal(t, ingress.Labels, ingress.Labels)
	assert.Equal(t, ingress.Annotations, ingress.Annotations)
	assert.Equal(t, ingress.Spec.IngressClassName, ingress.Spec.IngressClassName)

	assert.Len(t, ingress.Spec.Rules, 2)
	assert.Len(t, ingress.Spec.TLS, 2)
	assert.Len(t, ingress.Spec.TLS[0].Hosts, 2)
}
