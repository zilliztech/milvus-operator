package v1alpha1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	v1beta1 "github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

func TestMilvusConversion_PDBAndTerminationGracePeriodRoundTrip(t *testing.T) {
	one := intstr.FromInt(1)
	alwaysAllow := policyv1.AlwaysAllow
	grace := int64(120)

	src := &v1beta1.Milvus{}
	src.Name = "standalone-mc"
	src.Namespace = "default"
	src.Spec.Mode = v1beta1.MilvusModeStandalone
	src.Spec.Com.TerminationGracePeriodSeconds = &grace
	src.Spec.Com.Standalone = &v1beta1.MilvusStandalone{
		ServiceComponent: v1beta1.ServiceComponent{
			Component: v1beta1.Component{
				PodDisruptionBudget: &v1beta1.Values{
					Data: map[string]interface{}{
						"maxUnavailable":             1,
						"unhealthyPodEvictionPolicy": "AlwaysAllow",
					},
				},
			},
		},
	}

	alpha := &Milvus{}
	assert.NoError(t, alpha.ConvertFrom(src))
	assert.NotNil(t, alpha.Spec.PodDisruptionBudget)
	parsedAlpha, err := v1beta1.ParsePodDisruptionBudget(alpha.Spec.PodDisruptionBudget)
	assert.NoError(t, err)
	assert.Equal(t, &one, parsedAlpha.MaxUnavailable)
	assert.Equal(t, &alwaysAllow, parsedAlpha.UnhealthyPodEvictionPolicy)
	assert.NotNil(t, alpha.Spec.TerminationGracePeriodSeconds)
	assert.Equal(t, int64(120), *alpha.Spec.TerminationGracePeriodSeconds)

	dst := &v1beta1.Milvus{}
	assert.NoError(t, alpha.ConvertTo(dst))
	assert.NotNil(t, dst.Spec.Com.Standalone.PodDisruptionBudget)
	parsedDst, err := v1beta1.ParsePodDisruptionBudget(dst.Spec.Com.Standalone.PodDisruptionBudget)
	assert.NoError(t, err)
	assert.Equal(t, &one, parsedDst.MaxUnavailable)
	assert.Equal(t, &alwaysAllow, parsedDst.UnhealthyPodEvictionPolicy)
	assert.NotNil(t, dst.Spec.Com.Standalone.TerminationGracePeriodSeconds)
	assert.Equal(t, int64(120), *dst.Spec.Com.Standalone.TerminationGracePeriodSeconds)
}
