package v1beta1

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func pdbValues(data map[string]interface{}) *Values {
	return &Values{Data: data}
}

func TestValidatePodDisruptionBudgets(t *testing.T) {
	newClusterMilvus := func() *Milvus {
		m := &Milvus{}
		m.Name = "test-milvus"
		m.Spec.Mode = MilvusModeCluster
		m.Default()
		return m
	}

	t.Run("valid maxUnavailable int and AlwaysAllow", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.QueryNode.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"maxUnavailable":             1,
			"unhealthyPodEvictionPolicy": "AlwaysAllow",
		})
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
		_, err = m.ValidateUpdate(newClusterMilvus())
		assert.NoError(t, err)
	})

	t.Run("valid minAvailable percentage and IfHealthyBudget", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"minAvailable":               "50%",
			"unhealthyPodEvictionPolicy": "IfHealthyBudget",
		})
		_, err := m.ValidateCreate()
		assert.NoError(t, err)
	})

	t.Run("invalid empty PDB spec", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = pdbValues(map[string]interface{}{})
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid PDB with only unhealthyPodEvictionPolicy", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"unhealthyPodEvictionPolicy": "AlwaysAllow",
		})
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid both minAvailable and maxUnavailable set", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"minAvailable":   1,
			"maxUnavailable": 1,
		})
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one of minAvailable or maxUnavailable must be specified")
	})

	t.Run("invalid negative int", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.DataNode.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"maxUnavailable": -1,
		})
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "nonnegative integer or percentage")
	})

	t.Run("invalid percentage over 100%", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.QueryNode.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"minAvailable": "101%",
		})
		_, err := m.ValidateCreate()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "must not exceed 100%")
	})

	t.Run("invalid unhealthyPodEvictionPolicy", func(t *testing.T) {
		m := newClusterMilvus()
		m.Spec.Com.Proxy.PodDisruptionBudget = pdbValues(map[string]interface{}{
			"maxUnavailable":             1,
			"unhealthyPodEvictionPolicy": "InvalidPolicy",
		})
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
