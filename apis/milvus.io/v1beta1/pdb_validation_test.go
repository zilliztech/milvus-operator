package v1beta1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestValidatePodDisruptionBudgets(t *testing.T) {
	intVal := func(v int) *intstr.IntOrString {
		x := intstr.FromInt(v)
		return &x
	}
	strVal := func(v string) *intstr.IntOrString {
		x := intstr.FromString(v)
		return &x
	}
	policyVal := func(v policyv1.UnhealthyPodEvictionPolicyType) *policyv1.UnhealthyPodEvictionPolicyType {
		return &v
	}

	newClusterMilvus := func() *Milvus {
		m := &Milvus{}
		m.Name = "test-milvus"
		m.Spec.Mode = MilvusModeCluster
		m.Default()
		return m
	}

	t.Run("valid maxUnavailable int and AlwaysAllow", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.QueryNode.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MaxUnavailable:             intVal(1),
			UnhealthyPodEvictionPolicy: policyVal(policyv1.AlwaysAllow),
		}
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
		_, err = m.ValidateUpdate(newClusterMilvus())
		assert.NoError(t, err)
	})

	t.Run("valid minAvailable percentage and IfHealthyBudget", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MinAvailable:               strVal("50%"),
			UnhealthyPodEvictionPolicy: policyVal(policyv1.IfHealthyBudget),
		}
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
	})

	t.Run("invalid empty PDB spec", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = &PodDisruptionBudgetSpec{}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid PDB with only unhealthyPodEvictionPolicy", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			UnhealthyPodEvictionPolicy: policyVal(policyv1.AlwaysAllow),
		}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid both minAvailable and maxUnavailable set", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MinAvailable:   intVal(1),
			MaxUnavailable: intVal(1),
		}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid negative int", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.DataNode.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MaxUnavailable: intVal(-1),
		}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nonnegative integer or percentage")
	})

	t.Run("invalid percentage over 100%", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.QueryNode.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MinAvailable: strVal("101%"),
		}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "must not exceed 100%")
	})

	t.Run("invalid unhealthyPodEvictionPolicy", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = &PodDisruptionBudgetSpec{
			MaxUnavailable:             intVal(1),
			UnhealthyPodEvictionPolicy: policyVal(policyv1.UnhealthyPodEvictionPolicyType("InvalidPolicy")),
		}
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "unhealthyPodEvictionPolicy")
	})
}

func TestValidateTerminationGracePeriodSeconds(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	boolPtr := func(v bool) *bool { return &v }
	newClusterMilvus := func() *Milvus {
		m := &Milvus{}
		m.Name = "test-milvus"
		m.Spec.Mode = MilvusModeCluster
		m.Default()
		return m
	}

	t.Run("valid global and component values", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.TerminationGracePeriodSeconds = int64Ptr(120)
		m.Spec.Com.QueryNode.TerminationGracePeriodSeconds = int64Ptr(0)
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
	})

	t.Run("reject global value <= 30 when proxy inherits it with rolling update enabled", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.TerminationGracePeriodSeconds = int64Ptr(30)
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "must be greater than 30")
	})

	t.Run("allow global value <= 30 when proxy overrides to > 30", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.TerminationGracePeriodSeconds = int64Ptr(10)
		m.Spec.Com.Proxy.TerminationGracePeriodSeconds = int64Ptr(60)
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
	})

	t.Run("reject proxy value <= 30 when rolling update enabled", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.TerminationGracePeriodSeconds = int64Ptr(10)
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "spec.components.proxy.terminationGracePeriodSeconds")
	})

	t.Run("allow proxy value <= 30 when rolling update disabled", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.EnableRollingUpdate = boolPtr(false)
		m.Spec.Com.Proxy.TerminationGracePeriodSeconds = int64Ptr(10)
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
	})

	t.Run("invalid negative global value", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.TerminationGracePeriodSeconds = int64Ptr(-1)
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "spec.components.terminationGracePeriodSeconds")
	})

	t.Run("invalid negative component value", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.TerminationGracePeriodSeconds = int64Ptr(-5)
		_, err := m.ValidateUpdate(newClusterMilvus())
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "spec.components.proxy.terminationGracePeriodSeconds")
	})
}
