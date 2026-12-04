package controllers

import (
	"encoding/json"
	"os"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/config"
	"github.com/zilliztech/milvus-operator/pkg/util"
)

func TestExportUpgradeFixtures(t *testing.T) {
	type workload struct {
		Component  string            `json:"component"`
		Deployment appsv1.Deployment `json:"deployment"`
	}
	type fixture struct {
		Name      string         `json:"name"`
		Milvus    v1beta1.Milvus `json:"milvus"`
		Workloads []workload     `json:"workloads"`
	}
	config.Init(util.GetGitRepoRootDir())
	scheme := runtime.NewScheme()
	v1beta1.AddToScheme(scheme)
	globalCommonInfo.OperatorImageInfo = ImageInfo{Image: "operator:v1.3.0", ImagePullPolicy: corev1.PullIfNotPresent}
	var fixtures []fixture
	customized := os.Getenv("FIXTURE_CUSTOMIZED") == "true"
	for _, version := range []string{"2.4.23", "2.5.27", "2.6.15"} {
		for _, mode := range []v1beta1.MilvusMode{v1beta1.MilvusModeStandalone, v1beta1.MilvusModeCluster} {
			for _, nonroot := range []bool{false, true} {
				if customized && (version != "2.5.27" || nonroot) {
					continue
				}
				mc := v1beta1.Milvus{ObjectMeta: metav1.ObjectMeta{Name: "legacy", Namespace: "legacy", UID: "legacy-uid"}}
				mc.Spec.Mode = mode
				mc.Spec.Com.Image = "milvus:v" + version
				mc.Spec.Com.Version = version
				mc.Spec.Com.RunAsNonRoot = nonroot
				mc.Spec.Com.UpdateConfigMapOnly = true
				mc.Spec.Com.Resources = &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("2Gi")}, Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("2Gi")}}
				mc.Default()
				if customized {
					mc.Spec.Com.PodAnnotations = map[string]string{"checksum/kafka-passwords": "user-password-checksum", "checksum/kafka-ssl": "user-ca-checksum"}
					mc.Spec.Com.Env = []corev1.EnvVar{{Name: "MINIO_PORT", Value: "9000"}, {Name: "CUSTOM_SETTING", Value: "keep"}}
					for _, volume := range []string{"kafka-ssl", "kafka-passwords"} {
						mc.Spec.Com.Volumes = append(mc.Spec.Com.Volumes, v1beta1.Values{Data: map[string]interface{}{"name": volume, "secret": map[string]interface{}{"secretName": "user-" + volume}}})
						mc.Spec.Com.VolumeMounts = append(mc.Spec.Com.VolumeMounts, corev1.VolumeMount{Name: volume, MountPath: "/user/" + volume, ReadOnly: true})
					}
					init := []v1beta1.Values{{Data: map[string]interface{}{"name": "user-init", "image": "busybox:1.36", "command": []interface{}{"true"}}}}
					if mode == v1beta1.MilvusModeStandalone {
						mc.Spec.Com.Standalone.InitContainers = init
					} else {
						mc.Spec.Com.QueryNode.InitContainers = init
					}
				}
				name := version + "-" + string(mode)
				if nonroot {
					name += "-nonroot"
				}
				f := fixture{Name: name, Milvus: mc}
				for _, component := range GetComponentsBySpec(mc.Spec) {
					if component.GetReplicas(mc.Spec) == nil || *component.GetReplicas(mc.Spec) <= 0 {
						continue
					}
					dep := appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: component.GetDeploymentName(mc.Name), Namespace: mc.Namespace}}
					if err := updateDeployment(&dep, newMilvusDeploymentUpdater(mc, scheme, component)); err != nil {
						t.Fatal(err)
					}
					f.Workloads = append(f.Workloads, workload{Component: component.Name, Deployment: dep})
				}
				fixtures = append(fixtures, f)
			}
		}
	}
	data, err := json.MarshalIndent(fixtures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("FIXTURE_OUTPUT"), data, 0644); err != nil {
		t.Fatal(err)
	}
}
