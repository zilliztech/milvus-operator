package v1beta1

import (
	monitoringv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

type ComponentType string

const (
	RootCoord     ComponentType = "rootCoord"
	DataCoord     ComponentType = "dataCoord"
	QueryCoord    ComponentType = "queryCoord"
	IndexCoord    ComponentType = "indexCoord"
	DataNode      ComponentType = "dataNode"
	QueryNode     ComponentType = "queryNode"
	IndexNode     ComponentType = "indexNode"
	StreamingNode ComponentType = "streamingNode"
	Proxy         ComponentType = "proxy"
	Cdc           ComponentType = "cdc"

	MixCoordName      = "mixcoord"
	RootCoordName     = "rootcoord"
	DataCoordName     = "datacoord"
	QueryCoordName    = "querycoord"
	IndexCoordName    = "indexcoord"
	DataNodeName      = "datanode"
	QueryNodeName     = "querynode"
	IndexNodeName     = "indexnode"
	ProxyName         = "proxy"
	StandaloneName    = "standalone"
	StreamingNodeName = "streamingnode"
	CdcName           = "cdc"
)

var (
	MilvusComponentTypes = []ComponentType{
		RootCoord, DataCoord, QueryCoord, IndexCoord, DataNode, QueryNode, IndexNode, Proxy,
	}
	MilvusCoordTypes = []ComponentType{
		RootCoord, DataCoord, QueryCoord, IndexCoord,
	}
)

func (t ComponentType) String() string {
	return string(t)
}

type ComponentSpec struct {
	// Paused is used to pause the component's deployment rollout
	// +kubebuilder:validation:Optional
	Paused bool `json:"paused"`

	// +kubebuilder:validation:Optional
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// +kubebuilder:validation:Optional
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// +kubebuilder:validation:Optional
	Image string `json:"image,omitempty"`

	// Version specifies the version of the image, users can specify their desired version
	// The tag of image will be used if not specified
	// +kubebuilder:validation:Optional
	Version string `json:"version,omitempty"`

	// Commands override the default commands & args of the container
	// +kubebuilder:validation:Optional
	Commands []string `json:"commands,omitempty"`

	// RunWithSubProcess whether to run milvus with flag --run-with-subprocess
	// note: supported in 2.2.15, 2.3.2+
	// +kubebuilder:validation:Optional
	RunWithSubProcess *bool `json:"runWithSubProcess,omitempty"`

	// +kubebuilder:validation:Optional
	ImagePullPolicy *corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// +kubebuilder:validation:Optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// +kubebuilder:validation:Optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// SchedulerName is the name of the scheduler to use for one component
	// +kubebuilder:validation:Optional
	SchedulerName string `json:"schedulerName,omitempty"`

	// RuntimeClassName specifies the Kubernetes RuntimeClass to use for the component pods.
	// +kubebuilder:validation:Optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`

	// +kubebuilder:validation:Optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// +kubebuilder:validation:Optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// +kubebuilder:validation:Optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// +kubebuilder:validation:Optional
	TopologySpreadConstraints []corev1.TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty"`

	// +kubebuilder:validation:Optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// ToolResources is the compute resources of the config init container.
	// Defaults to the component's CPU and memory, which keeps the pod's effective request
	// and QoS class unchanged. Set to {} to leave the init container without resources.
	// The default is applied on the next rollout, an explicit value immediately.
	// +kubebuilder:validation:Optional
	ToolResources *corev1.ResourceRequirements `json:"toolResources,omitempty"`

	// +kubebuilder:validation:Optional
	VolumeMounts []corev1.VolumeMount `json:"volumeMounts,omitempty"`

	// Volumes is same as corev1.Volume, we use a Values here to avoid the CRD become too large
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Volumes []Values `json:"volumes,omitempty"`

	// ServiceAccountName usually used for situations like accessing s3 with IAM role
	// +kubebuilder:validation:Optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// PriorityClassName indicates the pod's priority.
	// +kubebuilder:validation:Optional
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// HostNetwork indicates whether to use host network
	// +kubebuilder:validation:Optional
	HostNetwork bool `json:"hostNetwork,omitempty"`

	// DNSPolicy indicates the pod's DNS policy
	// +kubebuilder:validation:Optional
	DNSPolicy corev1.DNSPolicy `json:"dnsPolicy,omitempty"`

	// Probes has fields startupProbe, livenessProbe, readinessProbe
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +nullable
	Probes Values `json:"probes,omitempty"`

	// SecurityContext defines the pod's security context
	// structure is same as corev1.SecurityContext, we use a Values here to avoid the CRD become too large
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +nullable
	SecurityContext Values `json:"securityContext,omitempty"`

	// RollingUpdate specifies the standard Kubernetes Deployment rollingUpdate parameters
	// and is only used when the operator selects a RollingUpdate strategy.
	// +kubebuilder:validation:Optional
	// +nullable
	RollingUpdate *appsv1.RollingUpdateDeployment `json:"rollingUpdate,omitempty"`

	// TerminationGracePeriodSeconds overrides the pod termination grace period in seconds.
	// When unset, the operator keeps its default rolling-update grace period.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds,omitempty"`
}

// Probes is the actual struct for the Probes field in ComponentSpec
type Probes struct {
	StartupProbe   *corev1.Probe `json:"startupProbe,omitempty"`
	LivenessProbe  *corev1.Probe `json:"livenessProbe,omitempty"`
	ReadinessProbe *corev1.Probe `json:"readinessProbe,omitempty"`
}

// ImageUpdateMode is how the milvus components' image should be updated. works only when rolling update is enabled.
type ImageUpdateMode string

const (
	// ImageUpdateModeRollingUpgrade means all components' image will be updated in a rolling upgrade order
	ImageUpdateModeRollingUpgrade ImageUpdateMode = "rollingUpgrade"
	// ImageUpdateModeRollingDowngrade means all components' image will be updated in a rolling downgrade order
	ImageUpdateModeRollingDowngrade ImageUpdateMode = "rollingDowngrade"
	// ImageUpdateModeAll means all components' image will be updated immediately to spec.image
	ImageUpdateModeAll ImageUpdateMode = "all"
	// ImageUpdateModeForce means all components' image will be updated immediately to spec.image
	// and kills the terminated pods to speed up the process
	ImageUpdateModeForce ImageUpdateMode = "force"
)

type MilvusComponents struct {
	ComponentSpec `json:",inline"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum:={"string", "integer"}
	// +kubebuilder:default:="string"
	TargetPortType ServiceTargetPortType `json:"targetPortType,omitempty"`

	// ImageUpdateMode is how the milvus components' image should be updated. works only when rolling update is enabled.
	// forceUpgrade will update all pods' image immediately, and kills the terminated pods to speed up the process
	// +kubebuilder:validation:Enum=rollingUpgrade;rollingDowngrade;all;force
	// +kubebuilder:default:="rollingUpgrade"
	// +kubebuilder:validation:Optional
	ImageUpdateMode ImageUpdateMode `json:"imageUpdateMode,omitempty"`

	// Note: it's still in beta, do not use for production. EnableRollingUpdate whether to enable rolling update for milvus component
	// there is nearly zero downtime for rolling update
	// +kubebuilder:validation:Optional
	EnableRollingUpdate *bool `json:"enableRollingUpdate,omitempty"`

	// +kubebuilder:validation:Optional
	DisableMetric bool `json:"disableMetric"`

	// MetricInterval the interval of PodMonitor metric scraping in string
	// +kubebuilder:validation:Optional
	MetricInterval monitoringv1.Duration `json:"metricInterval"`

	// MetricLabels labels to be assigned to samples before ingestion
	// +kubebuilder:validation:Optional
	MetricLabels map[string]string `json:"metricLabels,omitempty"`

	// ToolImage specify tool image to merge milvus config to original one in image, default uses same image as milvus-operator
	// +kubebuilder:validation:Optional
	ToolImage string `json:"toolImage,omitempty"`

	// DummyImage specify dummy image to use when creating an alternative deploy for rolling update
	// when rollingMode is v2 or v3
	// +kubebuilder:validation:Optional
	DummyImage string `json:"dummyImage,omitempty"`

	// UpdateToolImage when milvus-operator upgraded, whether milvus should restart to update the tool image, too
	// otherwise, the tool image will be updated when milvus deploy's podTemplate changed
	// +kubebuilder:validation:Optional
	UpdateToolImage bool `json:"updateToolImage,omitempty"`

	// UpdateConfigMapOnly when enabled, will not rollout pods. By default pods will be restarted when configmap changed
	// +kubebuilder:validation:Optional
	// +nullable
	UpdateConfigMapOnly *bool `json:"updateConfigMapOnly,omitempty"`

	// RollingMode is the rolling mode for milvus components, default to 2
	// +kubebuilder:validation:Optional
	RollingMode RollingMode `json:"rollingMode,omitempty"`

	// EnableManualMode when enabled milvus-operator will no longer track the replicas of each deployment
	EnableManualMode bool `json:"enableManualMode,omitempty"`

	// ActiveConfigMap default to the name of the Milvus CR.
	// It's useful when rollingMode set to v3, i.e. every component have 2 deployments.
	// When set, all new rollout deployment will change to use this configmap.
	// Since Milvus now supports dynamic config reload, configmap changing may affect the running pods.
	// Ideally there should be one configmap for the old running deployment, one for upcoming rollout.
	// So that changing for the active configmap won't affect the running pods,
	// note: the active configmap won't switch automatically
	// because we may want to change configmap for existing pods
	// so it's hard to determine when to switch. you need to switch it manually.
	// if EnableManualMode is set to false, changes will be applied to all configmaps
	ActiveConfigMap string `json:"activeConfigMap,omitempty"`

	// RunAsNonRoot whether to run milvus as non-root user
	// this disables some certain features
	// +kubebuilder:validation:Optional
	RunAsNonRoot bool `json:"runAsNonRoot,omitempty"`

	// StreamingMode whether to enable streaming mode by default
	// +kubebuilder:validation:Optional
	// +nullable
	StreamingMode *bool `json:"streamingMode,omitempty"`

	// +kubebuilder:validation:Optional
	Proxy *MilvusProxy `json:"proxy,omitempty"`

	// +kubebuilder:validation:Optional
	MixCoord *MilvusMixCoord `json:"mixCoord,omitempty"`

	// +kubebuilder:validation:Optional
	RootCoord *MilvusRootCoord `json:"rootCoord,omitempty"`

	// +kubebuilder:validation:Optional
	IndexCoord *MilvusIndexCoord `json:"indexCoord,omitempty"`

	// +kubebuilder:validation:Optional
	DataCoord *MilvusDataCoord `json:"dataCoord,omitempty"`

	// +kubebuilder:validation:Optional
	QueryCoord *MilvusQueryCoord `json:"queryCoord,omitempty"`

	// +kubebuilder:validation:Optional
	IndexNode *MilvusIndexNode `json:"indexNode,omitempty"`

	// +kubebuilder:validation:Optional
	DataNode *MilvusDataNode `json:"dataNode,omitempty"`

	// +kubebuilder:validation:Optional
	QueryNode *MilvusQueryNode `json:"queryNode,omitempty"`

	// +kubebuilder:validation:Optional
	StreamingNode *MilvusStreamingNode `json:"streamingNode,omitempty"`

	// +kubebuilder:validation:Optional
	Standalone *MilvusStandalone `json:"standalone,omitempty"`

	// +kubebuilder:validation:Optional
	Cdc *MilvusCdc `json:"cdc,omitempty"`
}

// HPASpec defines the HPA configuration for a component
type HPASpec struct {
	// MinReplicas is the minimum number of replicas (default: 1)
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`

	// MaxReplicas is the maximum number of replicas
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas"`

	// Metrics contains the specifications for scaling metrics
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Metrics []Values `json:"metrics,omitempty"`

	// Behavior configures the scaling behavior
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +nullable
	Behavior Values `json:"behavior,omitempty"`
}

// PodDisruptionBudgetSpec is the typed struct for the PodDisruptionBudget field in Component.
type PodDisruptionBudgetSpec struct {
	// An eviction is allowed if at least "minAvailable" pods selected by
	// the component selector will still be available after the eviction.
	// Mutually exclusive with MaxUnavailable.
	MinAvailable *intstr.IntOrString `json:"minAvailable,omitempty"`

	// An eviction is allowed if at most "maxUnavailable" pods selected by
	// the component selector are unavailable after the eviction.
	// Mutually exclusive with MinAvailable.
	MaxUnavailable *intstr.IntOrString `json:"maxUnavailable,omitempty"`

	// UnhealthyPodEvictionPolicy defines the criteria for when unhealthy pods
	// should be considered for eviction. Supported values are IfHealthyBudget and AlwaysAllow.
	UnhealthyPodEvictionPolicy *policyv1.UnhealthyPodEvictionPolicyType `json:"unhealthyPodEvictionPolicy,omitempty"`
}

// ParsePodDisruptionBudget decodes a Values-encoded PodDisruptionBudget into a typed spec.
func ParsePodDisruptionBudget(v *Values) (*PodDisruptionBudgetSpec, error) {
	if v == nil {
		return nil, nil
	}
	spec := &PodDisruptionBudgetSpec{}
	if err := v.AsObject(spec); err != nil {
		return nil, err
	}
	return spec, nil
}

type Component struct {
	ComponentSpec `json:",inline"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=-1
	// when replicas is -1, it means the replicas should be managed by HPA
	Replicas *int32 `json:"replicas,omitempty"`

	// HPA defines the Horizontal Pod Autoscaler configuration
	// +kubebuilder:validation:Optional
	HPA *HPASpec `json:"hpa,omitempty"`

	// PodDisruptionBudget defines the PodDisruptionBudget configuration for this component.
	// Structure is PodDisruptionBudgetSpec (minAvailable, maxUnavailable, unhealthyPodEvictionPolicy).
	// Uses Values to keep the generated CRD within Kubernetes' 262144-byte annotation limit.
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +nullable
	PodDisruptionBudget *Values `json:"podDisruptionBudget,omitempty"`

	// SideCars is same as []corev1.Container, we use a Values here to avoid the CRD become too large
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	SideCars []Values `json:"sidecars,omitempty"`

	// SideCars is same as []corev1.Container, we use a Values here to avoid the CRD become too large
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	InitContainers []Values `json:"initContainers,omitempty"`
}

// DeploymentGroup describes one independently deployed workload for a Milvus
// component. Deployment groups are Kubernetes workload identities and do not
// implicitly create or configure Milvus resource groups.
type DeploymentGroup struct {
	// Name is the stable deployment-group identity and is used as a Kubernetes
	// name suffix and label value.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Replicas is the desired number of pods in this deployment group. A value
	// of -1 relinquishes replica management to an external HPA.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=-1
	Replicas *int32 `json:"replicas"`

	// Labels are applied to both the Deployment and pod template. Reserved
	// operator labels cannot be overridden.
	// +kubebuilder:validation:Optional
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations are applied to both the Deployment and pod template.
	// +kubebuilder:validation:Optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// ExtraEnv is merged over global and component environment variables by
	// variable name.
	// +kubebuilder:validation:Optional
	ExtraEnv []corev1.EnvVar `json:"extraEnv,omitempty"`

	// +kubebuilder:validation:Optional
	NodeSelector *map[string]string `json:"nodeSelector,omitempty"`

	// +kubebuilder:validation:Optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`

	// +kubebuilder:validation:Optional
	Tolerations *[]corev1.Toleration `json:"tolerations,omitempty"`

	// +kubebuilder:validation:Optional
	TopologySpreadConstraints *[]corev1.TopologySpreadConstraint `json:"topologySpreadConstraints,omitempty"`
}

type MilvusQueryNode struct {
	Component `json:",inline"`

	// Groups splits QueryNode into independently configured Kubernetes
	// workloads. QueryNode keeps its existing two-deployment rollout behavior
	// within every group.
	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Groups []DeploymentGroup `json:"groups,omitempty"`

	// StatefulSet, when enabled, deploys QueryNode as a StatefulSet instead of a
	// Deployment, so each replica gets a stable identity and dedicated PVC(s) via
	// volumeClaimTemplates. In this mode QueryNode uses the StatefulSet's native
	// rolling update instead of the two-deployment blue/green rollout, so it
	// cannot be combined with rollingMode v3.
	// +kubebuilder:validation:Optional
	StatefulSet *ComponentStatefulSet `json:"statefulSet,omitempty"`
}

// ComponentStatefulSet configures a component's StatefulSet deployment mode.
type ComponentStatefulSet struct {
	// Enabled turns on StatefulSet mode for the component.
	// +kubebuilder:validation:Optional
	Enabled bool `json:"enabled,omitempty"`

	// VolumeClaimTemplates is same as []corev1.PersistentVolumeClaimTemplate.
	// We use Values here to avoid the CRD becoming too large. Reference a
	// template by its metadata.name from the component's volumeMounts to mount
	// the per-replica PVC.
	// +kubebuilder:validation:Optional
	// +kubebuilder:pruning:PreserveUnknownFields
	VolumeClaimTemplates []Values `json:"volumeClaimTemplates,omitempty"`
}

// StatefulSetEnabled reports whether QueryNode should be deployed as a StatefulSet.
func (q *MilvusQueryNode) StatefulSetEnabled() bool {
	return q != nil && q.StatefulSet != nil && q.StatefulSet.Enabled
}

type MilvusDataNode struct {
	Component `json:",inline"`

	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Groups []DeploymentGroup `json:"groups,omitempty"`

	// StatefulSet, when enabled, deploys DataNode as a StatefulSet instead of a
	// Deployment, so each replica gets a stable identity and dedicated PVC(s) via
	// volumeClaimTemplates. Cannot be combined with rollingMode v3.
	// +kubebuilder:validation:Optional
	StatefulSet *ComponentStatefulSet `json:"statefulSet,omitempty"`
}

// StatefulSetEnabled reports whether DataNode should be deployed as a StatefulSet.
func (d *MilvusDataNode) StatefulSetEnabled() bool {
	return d != nil && d.StatefulSet != nil && d.StatefulSet.Enabled
}

type MilvusIndexNode struct {
	Component `json:",inline"`

	// StatefulSet, when enabled, deploys IndexNode as a StatefulSet instead of a
	// Deployment, so each replica gets a stable identity and dedicated PVC(s) via
	// volumeClaimTemplates. Cannot be combined with rollingMode v3.
	// +kubebuilder:validation:Optional
	StatefulSet *ComponentStatefulSet `json:"statefulSet,omitempty"`
}

// StatefulSetEnabled reports whether IndexNode should be deployed as a StatefulSet.
func (i *MilvusIndexNode) StatefulSetEnabled() bool {
	return i != nil && i.StatefulSet != nil && i.StatefulSet.Enabled
}

type MilvusProxy struct {
	ServiceComponent `json:",inline"`

	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Groups []DeploymentGroup `json:"groups,omitempty"`
}

// MilvusMixCoord is a mixture of rootCoord, indexCoord, queryCoord & dataCoord
type MilvusMixCoord struct {
	Component `json:",inline"`
}

type MilvusRootCoord struct {
	Component `json:",inline"`
}

type MilvusDataCoord struct {
	Component `json:",inline"`
}

type MilvusQueryCoord struct {
	Component `json:",inline"`
}

type MilvusIndexCoord struct {
	Component `json:",inline"`
}

type MilvusStreamingNode struct {
	Component `json:",inline"`

	// +kubebuilder:validation:Optional
	// +listType=map
	// +listMapKey=name
	Groups []DeploymentGroup `json:"groups,omitempty"`
}

type MilvusStandalone struct {
	ServiceComponent `json:",inline"`
}

// Milvus CDC is a component that does the change data capture for milvus
type MilvusCdc struct {
	Component `json:",inline"`
}

// ServiceComponent is the milvus component that exposes service
type ServiceComponent struct {
	Component `json:",inline"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum={"ClusterIP", "NodePort", "LoadBalancer"}
	// +kubebuilder:default="ClusterIP"
	ServiceType corev1.ServiceType `json:"serviceType,omitempty"`

	// ServiceIPFamilyPolicy controls IP family allocation for the client Service.
	// When omitted, Kubernetes defaults apply to new Services and existing Services
	// keep their current policy. Removing this field does not reset the policy.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=SingleStack;PreferDualStack;RequireDualStack
	ServiceIPFamilyPolicy *corev1.IPFamilyPolicy `json:"serviceIPFamilyPolicy,omitempty"`

	// Port of grpc service, if not set or <=0, default to 19530
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// +kubebuilder:validation:Optional
	ServiceRestfulPort int32 `json:"serviceRestfulPort,omitempty"`

	// AdditionalPort exposes one additional TCP listener on the Milvus container
	// and client Service. The Service port is named "additional" and the
	// container port is named "additional". Zero or omitted declares no additional port.
	// The Milvus process must be configured separately to listen on this port.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	AdditionalPort int32 `json:"additionalPort,omitempty"`

	// +kubebuilder:validation:Optional
	ServiceLabels map[string]string `json:"serviceLabels,omitempty"`

	// +kubebuilder:validation:Optional
	ServiceAnnotations map[string]string `json:"serviceAnnotations,omitempty"`

	// +kubebuilder:validation:Optional
	Ingress *MilvusIngress `json:"ingress,omitempty"`
}
