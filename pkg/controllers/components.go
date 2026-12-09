package controllers

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/util"
)

// const name or ports
const (
	EtcdMetricPortName = "client"
	MetricPortName     = "metrics"
	MetricPath         = "/metrics"

	RestfulPortName    = "restful"
	AdditionalPortName = "additional"

	MixCoordName      = v1beta1.MixCoordName
	RootCoordName     = v1beta1.RootCoordName
	DataCoordName     = v1beta1.DataCoordName
	QueryCoordName    = v1beta1.QueryCoordName
	IndexCoordName    = v1beta1.IndexCoordName
	DataNodeName      = v1beta1.DataNodeName
	QueryNodeName     = v1beta1.QueryNodeName
	IndexNodeName     = v1beta1.IndexNodeName
	ProxyName         = v1beta1.ProxyName
	StandaloneName    = v1beta1.StandaloneName
	StreamingNodeName = v1beta1.StreamingNodeName
	CdcName           = v1beta1.CdcName
	MilvusName        = "milvus"

	MixCoordFieldName      = "MixCoord"
	RootCoordFieldName     = "RootCoord"
	DataCoordFieldName     = "DataCoord"
	QueryCoordFieldName    = "QueryCoord"
	IndexCoordFieldName    = "IndexCoord"
	DataNodeFieldName      = "DataNode"
	QueryNodeFieldName     = "QueryNode"
	IndexNodeFieldName     = "IndexNode"
	StreamingNodeFieldName = "StreamingNode"
	ProxyFieldName         = "Proxy"
	StandaloneFieldName    = "Standalone"
	CdcFieldName           = "Cdc"

	MetricPort        = 9091
	MultiplePorts     = -1
	NoPort            = 0
	RootCoordPort     = 53100
	DataCoordPort     = 13333
	QueryCoordPort    = 19531
	IndexCoordPort    = 31000
	IndexNodePort     = 21121
	QueryNodePort     = 21123
	DataNodePort      = 21124
	StreamingNodePort = 22222
	ProxyPort         = 19530
	// TODO: use configurable port?
	MilvusPort     = ProxyPort
	StandalonePort = MilvusPort
)

// MilvusComponent contains basic info of a milvus cluster component
type MilvusComponent struct {
	Name            string
	FieldName       string
	DefaultPort     int32
	DeploymentGroup *v1beta1.DeploymentGroup
}

// define MilvusComponents
var (
	MixCoord      = MilvusComponent{Name: MixCoordName, FieldName: MixCoordFieldName, DefaultPort: MultiplePorts}
	RootCoord     = MilvusComponent{Name: RootCoordName, FieldName: RootCoordFieldName, DefaultPort: RootCoordPort}
	DataCoord     = MilvusComponent{Name: DataCoordName, FieldName: DataCoordFieldName, DefaultPort: DataCoordPort}
	QueryCoord    = MilvusComponent{Name: QueryCoordName, FieldName: QueryCoordFieldName, DefaultPort: QueryCoordPort}
	IndexCoord    = MilvusComponent{Name: IndexCoordName, FieldName: IndexCoordFieldName, DefaultPort: IndexCoordPort}
	DataNode      = MilvusComponent{Name: DataNodeName, FieldName: DataNodeFieldName, DefaultPort: DataNodePort}
	QueryNode     = MilvusComponent{Name: QueryNodeName, FieldName: QueryNodeFieldName, DefaultPort: QueryNodePort}
	IndexNode     = MilvusComponent{Name: IndexNodeName, FieldName: IndexNodeFieldName, DefaultPort: IndexNodePort}
	StreamingNode = MilvusComponent{Name: StreamingNodeName, FieldName: StreamingNodeFieldName, DefaultPort: StreamingNodePort}
	Proxy         = MilvusComponent{Name: ProxyName, FieldName: ProxyFieldName, DefaultPort: ProxyPort}
	Cdc           = MilvusComponent{Name: CdcName, FieldName: CdcFieldName, DefaultPort: NoPort}

	// Milvus standalone
	MilvusStandalone = MilvusComponent{Name: StandaloneName, FieldName: StandaloneFieldName, DefaultPort: StandalonePort}

	MixtureComponents = []MilvusComponent{
		MixCoord, DataNode, QueryNode, IndexNode, Proxy, MilvusStandalone,
	}

	MilvusComponents = []MilvusComponent{
		RootCoord, DataCoord, QueryCoord, IndexCoord, DataNode, QueryNode, IndexNode, Proxy, MilvusStandalone,
	}

	StandaloneComponents = []MilvusComponent{
		MilvusStandalone,
	}

	MilvusCoords = []MilvusComponent{
		RootCoord, DataCoord, QueryCoord, IndexCoord,
	}

	Milvus2_6Components = []MilvusComponent{
		MixCoord, DataNode, StreamingNode, QueryNode, Proxy, MilvusStandalone,
	}

	// coordConfigFieldName is a map of coordinator's name to config field name
	coordConfigFieldName = map[string]string{
		RootCoordName:  "rootCoord",
		DataCoordName:  "dataCoord",
		IndexCoordName: "indexCoord",
		QueryCoordName: "queryCoord",
	}
)

func IsMilvusDeploymentsComplete(m *v1beta1.Milvus) bool {
	components := GetComponentsBySpec(m.Spec)
	status := m.Status.ComponentsDeployStatus
	for _, component := range components {
		if status[component.Name].GetState() != v1beta1.DeploymentComplete {
			return false
		}
	}
	return true
}

// GetComponentsBySpec returns the components by the spec
func GetComponentsBySpec(spec v1beta1.MilvusSpec) []MilvusComponent {
	var ret = []MilvusComponent{}
	if spec.UseCdc() {
		ret = append(ret, Cdc)
	}
	// standalone mode
	if spec.Mode != v1beta1.MilvusModeCluster {
		ret = append(ret, StandaloneComponents...)
		return ret
	}
	// cluster mode, version >= 2.6
	if spec.IsVersionGreaterThan2_6() {
		ret = append(ret, Milvus2_6Components...)
		return ret
	}
	// cluster mode, version < 2.6
	if spec.UseMixCoord() {
		ret = append(ret, MixtureComponents...)
	} else {
		ret = append(ret, MilvusComponents...)
	}
	if spec.UseStreamingNode() {
		ret = append(ret, StreamingNode)
	}
	return ret
}

// isMilvusStoppingForReconcile accounts for autoscaled workloads when deciding
// whether to stop dependency checks, health evaluation, and rollout tracking.
// An upgrade explicitly suspends HPA control while all static replicas are zero.
func isMilvusStoppingForReconcile(mc v1beta1.Milvus) bool {
	if !mc.Spec.IsStopping() {
		return false
	}
	if !isUpgradeStopping(mc) {
		for _, component := range GetComponentWorkloadsBySpec(mc.Spec) {
			if component.IsHPAEnabled(mc.Spec) {
				return false
			}
		}
	}
	return true
}

// IsIdleClusterStandalone reports whether standalone has zero desired replicas
// in cluster mode and is not managed by an explicit HPA.
func IsIdleClusterStandalone(spec v1beta1.MilvusSpec, component MilvusComponent) bool {
	if !component.Is(MilvusStandalone) || spec.Mode != v1beta1.MilvusModeCluster {
		return false
	}
	standalone := spec.Com.Standalone
	if standalone != nil && standalone.HPA != nil {
		return false
	}
	return standalone == nil || standalone.Replicas == nil || *standalone.Replicas == 0
}

// containsComponent reports whether components contains a component with the given name.
func containsComponent(components []MilvusComponent, name string) bool {
	for _, c := range components {
		if c.Name == name {
			return true
		}
	}
	return false
}

// GetComponentWorkloadsBySpec expands logical Milvus components into their
// independently reconciled Kubernetes workloads. Components without groups
// keep their legacy workload identity.
func GetComponentWorkloadsBySpec(spec v1beta1.MilvusSpec) []MilvusComponent {
	components := GetComponentsBySpec(spec)
	ret := make([]MilvusComponent, 0, len(components))
	for _, component := range components {
		groups := component.GetDeploymentGroups(spec)
		if len(groups) == 0 {
			ret = append(ret, component)
			continue
		}
		sort.SliceStable(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
		for i := range groups {
			group := groups[i]
			workload := component
			workload.DeploymentGroup = &group
			ret = append(ret, workload)
		}
	}
	return ret
}

func (c MilvusComponent) GetDeploymentGroups(spec v1beta1.MilvusSpec) []v1beta1.DeploymentGroup {
	switch c.Name {
	case ProxyName:
		if spec.Com.Proxy != nil {
			return append([]v1beta1.DeploymentGroup(nil), spec.Com.Proxy.Groups...)
		}
	case DataNodeName:
		if spec.Com.DataNode != nil {
			return append([]v1beta1.DeploymentGroup(nil), spec.Com.DataNode.Groups...)
		}
	case QueryNodeName:
		if spec.Com.QueryNode != nil {
			return append([]v1beta1.DeploymentGroup(nil), spec.Com.QueryNode.Groups...)
		}
	case StreamingNodeName:
		if spec.Com.StreamingNode != nil {
			return append([]v1beta1.DeploymentGroup(nil), spec.Com.StreamingNode.Groups...)
		}
	}
	return nil
}

func (c MilvusComponent) Is(component MilvusComponent) bool {
	return c.Name == component.Name
}

func (c MilvusComponent) GetDeploymentGroupName() string {
	if c.DeploymentGroup == nil {
		return ""
	}
	return c.DeploymentGroup.Name
}

// GetStateKey scopes CR annotations/labels used by the rollout controller.
// Existing ungrouped components retain their legacy key. Grouped workloads use
// a bounded stable hash so Kubernetes qualified-name limits are never exceeded.
func (c MilvusComponent) GetStateKey() string {
	if c.DeploymentGroup == nil {
		return c.Name
	}
	hash := sha256.Sum256([]byte(c.DeploymentGroup.Name))
	return fmt.Sprintf("%s-%x", c.Name, hash[:8])
}

func (c MilvusComponent) GetDisplayName() string {
	if c.DeploymentGroup == nil {
		return c.Name
	}
	return fmt.Sprintf("%s/%s", c.Name, c.DeploymentGroup.Name)
}

func (c MilvusComponent) GetSelectorLabels(instance string) map[string]string {
	labels := NewComponentAppLabels(instance, c.Name)
	if c.DeploymentGroup != nil {
		labels[v1beta1.DeploymentGroupLabel] = c.DeploymentGroup.Name
	}
	return labels
}

func (c MilvusComponent) MatchesDeploymentGroup(objLabels map[string]string) bool {
	return objLabels[v1beta1.DeploymentGroupLabel] == c.GetDeploymentGroupName()
}

// IsCoord return if it's a coord by its name
func (c MilvusComponent) IsCoord() bool {
	if c.Name == MixCoordName {
		return true
	}
	return strings.HasSuffix(c.Name, "coord")
}

// IsCoord return if it's a coord by its name
func (c MilvusComponent) IsStandalone() bool {
	return c.Name == StandaloneName
}

// IsCoord return if it's a node by its name
func (c MilvusComponent) IsNode() bool {
	return strings.HasSuffix(c.Name, "node")
}

func HasCoordsSpec(m *v1beta1.Milvus) bool {
	return m.Spec.Com.DataCoord != nil || m.Spec.Com.QueryCoord != nil || m.Spec.Com.IndexCoord != nil || m.Spec.Com.RootCoord != nil
}

func SetCoordsNil(m *v1beta1.Milvus) {
	m.Spec.Com.DataCoord = nil
	m.Spec.Com.QueryCoord = nil
	m.Spec.Com.IndexCoord = nil
	m.Spec.Com.RootCoord = nil
}

// GetLeastReplicasRegardingHPA returns the least replicas for the component regarding HPA
func (c MilvusComponent) GetLeastReplicasRegardingHPA(spec v1beta1.MilvusSpec) int32 {
	replicas := ReplicasValue(c.GetReplicas(spec))
	isHPA := replicas < 0
	if isHPA {
		return 1
	}
	return replicas
}

// GetReplicas returns the replicas for the component
func (c MilvusComponent) GetReplicas(spec v1beta1.MilvusSpec) *int32 {
	if c.DeploymentGroup != nil {
		return c.DeploymentGroup.Replicas
	}
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)
	if componentField.IsNil() {
		// default replica is 1
		return int32Ptr(1)
	}
	replicas, _ := componentField.Elem().
		FieldByName("Component").
		FieldByName("Replicas").Interface().(*int32)
	return replicas
}

// GetHPASpec returns the HPA spec for the component
func (c MilvusComponent) GetHPASpec(spec v1beta1.MilvusSpec) *v1beta1.HPASpec {
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)
	if componentField.IsNil() {
		return nil
	}
	hpa, _ := componentField.Elem().
		FieldByName("Component").
		FieldByName("HPA").Interface().(*v1beta1.HPASpec)
	return hpa
}

// IsHPAEnabled returns true if HPA is enabled for the component
func (c MilvusComponent) IsHPAEnabled(spec v1beta1.MilvusSpec) bool {
	return c.GetHPASpec(spec) != nil
}

// GetHPAName returns the name of the HPA for the component
func (c MilvusComponent) GetHPAName(instanceName string) string {
	return fmt.Sprintf("%s-milvus-%s-hpa", instanceName, c.Name)
}

// GetPDBSpec returns the decoded PodDisruptionBudget spec for the component
func (c MilvusComponent) GetPDBSpec(spec v1beta1.MilvusSpec) (*v1beta1.PodDisruptionBudgetSpec, error) {
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)
	if componentField.IsNil() {
		return nil, nil
	}
	pdbRaw, _ := componentField.Elem().
		FieldByName("Component").
		FieldByName("PodDisruptionBudget").Interface().(*v1beta1.Values)
	return v1beta1.ParsePodDisruptionBudget(pdbRaw)
}

// GetPDBName returns the name of the PodDisruptionBudget for the component
func (c MilvusComponent) GetPDBName(instanceName string) string {
	return fmt.Sprintf("%s-milvus-%s-pdb", instanceName, c.Name)
}

// GetReplicas returns the replicas for the component
func (c MilvusComponent) SetReplicas(spec v1beta1.MilvusSpec, replicas *int32) error {
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)

	// if is nil
	if componentField.IsNil() {
		return fmt.Errorf("component %s is nil", c.Name)
	}
	if c.DeploymentGroup != nil {
		groupsField := componentField.Elem().FieldByName("Groups")
		if !groupsField.IsValid() {
			return fmt.Errorf("component %s does not support deployment groups", c.Name)
		}
		groups, _ := groupsField.Interface().([]v1beta1.DeploymentGroup)
		for i := range groups {
			if groups[i].Name == c.DeploymentGroup.Name {
				groups[i].Replicas = replicas
				groupsField.Set(reflect.ValueOf(groups))
				return nil
			}
		}
		return fmt.Errorf("deployment group %s/%s not found", c.Name, c.DeploymentGroup.Name)
	}

	componentField.Elem().
		FieldByName("Component").
		FieldByName("Replicas").Set(reflect.ValueOf(replicas))
	return nil
}

var mixtureRunCommands = []string{"mixture", "-rootcoord", "-querycoord", "-datacoord", "-indexcoord"}

// String returns the name of the component
func (c MilvusComponent) GetRunCommands() []string {
	if c.Name == MixCoordName {
		return mixtureRunCommands
	}
	return []string{c.Name}
}

// String returns the name of the component
func (c MilvusComponent) GetName() string {
	return c.Name
}

// GetDeploymentName returns the name of the component deployment
func (c MilvusComponent) GetDeploymentName(instance string) string {
	name := fmt.Sprintf("%s-milvus-%s", instance, c.Name)
	if c.DeploymentGroup != nil {
		name += "-" + c.DeploymentGroup.Name
	}
	return name
}

// GetServiceInstanceName returns the name of the component service
func GetServiceInstanceName(instance string) string {
	return instance + "-milvus"
}

// GetContainerName returns the name of the component container
func (c MilvusComponent) GetContainerName() string {
	return c.Name
}

// SetStatusReplica sets the replica status of the component, input status should not be nil
func (c MilvusComponent) SetStatusReplicas(status *v1beta1.MilvusReplicas, replicas int) {
	reflect.ValueOf(status).Elem().FieldByName(c.FieldName).SetInt(int64(replicas))
}

// SetStatusReplica sets the replica status of the component, input status should not be nil
func (c MilvusComponent) GetMilvusReplicas(status *v1beta1.MilvusReplicas) int {
	return int(reflect.ValueOf(status).Elem().FieldByName(c.FieldName).Int())
}

// GetPortName returns the port name of the component container
func (c MilvusComponent) GetPortName() string {
	if c.Name == StandaloneName || c.Name == ProxyName {
		return MilvusName
	}
	return c.Name
}

func (c MilvusComponent) IsService() bool {
	return c.Is(Proxy) || c.Is(MilvusStandalone)
}

// GetServiceType returns the type of the component service
func (c MilvusComponent) GetServiceType(spec v1beta1.MilvusSpec) corev1.ServiceType {
	if c.Is(Proxy) || c.Is(MilvusStandalone) {
		return spec.GetServiceComponent().ServiceType
	}
	return corev1.ServiceTypeClusterIP

}

// GetServicePorts returns the ports of the component service
func (c MilvusComponent) GetServicePorts(spec v1beta1.MilvusSpec) []corev1.ServicePort {
	servicePorts := []corev1.ServicePort{}
	targetPort := intstr.FromString(c.GetPortName())
	if spec.Com.TargetPortType == v1beta1.ServiceTargetPortTypInteger {
		targetPort = intstr.FromInt32(c.GetComponentPort(spec))
	}

	servicePorts = append(servicePorts, corev1.ServicePort{
		Name:       c.GetPortName(),
		Protocol:   corev1.ProtocolTCP,
		Port:       c.GetComponentPort(spec),
		TargetPort: targetPort,
	})

	targetPort = intstr.FromString(MetricPortName)
	if spec.Com.TargetPortType == v1beta1.ServiceTargetPortTypInteger {
		targetPort = intstr.FromInt32(MetricPort)
	}
	servicePorts = append(servicePorts, corev1.ServicePort{
		Name:       MetricPortName,
		Protocol:   corev1.ProtocolTCP,
		Port:       MetricPort,
		TargetPort: targetPort,
	})

	sideCars := c.GetSideCars(spec)
	for _, sideCar := range sideCars {
		for _, port := range sideCar.Ports {
			if len(port.Name) > 0 {
				targetPort = intstr.FromString(port.Name)
			}
			if spec.Com.TargetPortType == v1beta1.ServiceTargetPortTypInteger {
				targetPort = intstr.FromInt32(port.ContainerPort)
			}
			servicePort := corev1.ServicePort{
				Name:       port.Name,
				Protocol:   port.Protocol,
				Port:       port.ContainerPort,
				TargetPort: targetPort,
			}
			servicePorts = append(servicePorts, servicePort)
		}
	}

	restfulPort := c.GetRestfulPort(spec)
	if restfulPort != 0 {
		targetPort = intstr.FromString(RestfulPortName)
		if spec.Com.TargetPortType == v1beta1.ServiceTargetPortTypInteger {
			targetPort = intstr.FromInt32(restfulPort)
		}
		servicePorts = append(servicePorts, corev1.ServicePort{
			Name:       RestfulPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       restfulPort,
			TargetPort: targetPort,
		})
	}

	if c.IsService() {
		if port := spec.GetServiceComponent().AdditionalPort; port > 0 {
			targetPort = intstr.FromString(AdditionalPortName)
			if spec.Com.TargetPortType == v1beta1.ServiceTargetPortTypInteger {
				targetPort = intstr.FromInt32(port)
			}
			servicePorts = append(servicePorts, corev1.ServicePort{
				Name: AdditionalPortName, Protocol: corev1.ProtocolTCP,
				Port: port, TargetPort: targetPort,
			})
		}
	}
	return servicePorts
}

// GetComponentPort returns the port of the component
func (c MilvusComponent) GetComponentPort(spec v1beta1.MilvusSpec) int32 {
	if c.Is(Proxy) || c.Is(MilvusStandalone) {
		svcPort := spec.GetServiceComponent().Port
		if svcPort > 0 {
			return svcPort
		}
	}
	return c.DefaultPort
}

// GetComponentPort returns the port of the component
func (c MilvusComponent) GetRestfulPort(spec v1beta1.MilvusSpec) int32 {
	if c.Is(Proxy) || c.Is(MilvusStandalone) {
		return spec.GetServiceComponent().ServiceRestfulPort
	}
	return 0
}

// GetSideCars returns the component sidecar containers
func (c MilvusComponent) GetSideCars(spec v1beta1.MilvusSpec) []corev1.Container {
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)
	if componentField.IsNil() {
		return nil
	}

	values, _ := componentField.Elem().
		FieldByName("Component").
		FieldByName("SideCars").Interface().([]v1beta1.Values)

	sidecars := make([]corev1.Container, 0)
	for _, v := range values {
		var sidecar corev1.Container
		v.MustAsObj(&sidecar)
		fillContainerDefaultValues(&sidecar)
		sidecars = append(sidecars, sidecar)
	}

	return sidecars
}

// GetInitContainers returns the component init containers
func (c MilvusComponent) GetInitContainers(spec v1beta1.MilvusSpec) []corev1.Container {
	componentField := reflect.ValueOf(spec.Com).FieldByName(c.FieldName)
	if componentField.IsNil() {
		return nil
	}

	values, _ := componentField.Elem().
		FieldByName("Component").
		FieldByName("InitContainers").Interface().([]v1beta1.Values)

	initConainers := make([]corev1.Container, 0)
	for _, v := range values {
		var initContainer corev1.Container
		if err := v.AsObject(&initContainer); err == nil {
			initConainers = append(initConainers, initContainer)
		}
	}

	return initConainers
}

// GetComponentSpec returns the component spec
func (c MilvusComponent) GetComponentSpec(spec v1beta1.MilvusSpec) v1beta1.ComponentSpec {
	value := reflect.ValueOf(spec.Com).FieldByName(c.FieldName).Elem().FieldByName("ComponentSpec")
	comSpec, _ := value.Interface().(v1beta1.ComponentSpec)
	return comSpec
}

func (c MilvusComponent) GetDependenciesFor2_6Upgrade(spec v1beta1.MilvusSpec) []MilvusComponent {
	if spec.Mode != v1beta1.MilvusModeCluster {
		return []MilvusComponent{}
	}
	return upgrade26ClusterDependencyGraph.GetDependencies(c)
}

func (c MilvusComponent) GetDependencies(spec v1beta1.MilvusSpec) []MilvusComponent {
	if spec.Mode != v1beta1.MilvusModeCluster {
		return []MilvusComponent{}
	}
	// cluster mode
	var depGraph = clusterDependencyGraph

	isDowngrade := spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeRollingDowngrade
	if spec.UseMixCoord() {
		depGraph = mixCoordClusterDependencyGraph
	}
	if spec.UseStreamingNode() {
		depGraph = streamingNodeClusterDependencyGraph
	}
	if isDowngrade {
		return depGraph.GetReversedDependencies(c)
	}
	return depGraph.GetDependencies(c)
}

// IsImageUpdated returns whether the image of the component is updated
func (c MilvusComponent) IsImageUpdated(m *v1beta1.Milvus) bool {
	if m.Status.ComponentsDeployStatus == nil {
		return false
	}
	deployStatus := m.Status.ComponentsDeployStatus[c.GetName()]
	if m.Spec.Com.Image != deployStatus.Image {
		return false
	}

	if deployStatus.GetState() != v1beta1.DeploymentComplete {
		return false
	}

	return true
}

// GetConfCheckSum returns the checksum of the component configuration
func GetConfCheckSum(spec v1beta1.MilvusSpec) string {
	return getConfCheckSum(spec, nil)
}

// GetConfCheckSumWithRefs returns the checksum of the component configuration, including
// the credentials read from referenced secrets
func GetConfCheckSumWithRefs(m *v1beta1.Milvus) string {
	return getConfCheckSum(m.Spec, m.GetAnnotations())
}

func getConfCheckSum(spec v1beta1.MilvusSpec, annotations map[string]string) string {
	conf := map[string]interface{}{}
	conf["conf"] = spec.Conf.Data
	conf["etcd-endpoints"] = spec.Dep.Etcd.Endpoints
	conf["pulsar-endpoint"] = spec.Dep.Pulsar.Endpoint
	// Keep legacy checksums unchanged when the optional broker list is unused.
	if len(spec.Dep.Pulsar.Endpoints) > 0 {
		conf["pulsar-endpoints"] = spec.Dep.Pulsar.Endpoints
	}
	conf["kafka-brokerList"] = spec.Dep.Kafka.BrokerList
	conf["storage-endpoint"] = spec.Dep.Storage.Endpoint
	if spec.Dep.WoodPecker.External {
		conf["woodpecker-external"] = spec.Dep.WoodPecker.External
		conf["woodpecker-quorumBufferPools"] = spec.Dep.WoodPecker.QuorumBufferPools
	}
	// only set when used, to keep the checksum of other instances unchanged
	if spec.Dep.Kafka.SecretRef != "" {
		conf["kafka-secretRef"] = spec.Dep.Kafka.SecretRef
	}
	if sum := annotations[v1beta1.KafkaSaslCheckSumAnnotation]; sum != "" {
		conf["kafka-sasl-checksum"] = sum
	}

	b, err := json.Marshal(conf)
	if err != nil {
		return ""
	}

	return util.CheckSum(b)
}

// GetMilvusConfCheckSum returns the checksum of the component configuration
func GetMilvusConfCheckSum(spec v1beta1.MilvusSpec) string {
	conf := map[string]interface{}{}
	conf["conf"] = spec.Conf.Data
	conf["etcd-endpoints"] = spec.Dep.Etcd.Endpoints
	conf["storage-endpoint"] = spec.Dep.Storage.Endpoint

	b, err := json.Marshal(conf)
	if err != nil {
		return ""
	}

	return util.CheckSum(b)
}

func GetDefaultStartupProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt(9091),
			},
		},
		TimeoutSeconds:   3,
		PeriodSeconds:    10,
		FailureThreshold: 18, // 3 mintues timeout in startup as used to be
		SuccessThreshold: 1,
	}
}

func GetDefaultLivenessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt(9091),
			},
		},
		TimeoutSeconds:   10,
		PeriodSeconds:    15,
		FailureThreshold: 3,
		SuccessThreshold: 1,
	}
}

func GetDefaultReadinessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path:   "/healthz",
				Port:   intstr.FromInt(9091),
				Scheme: corev1.URISchemeHTTP,
			},
		},
		TimeoutSeconds:   3,
		PeriodSeconds:    15,
		FailureThreshold: 2,
		SuccessThreshold: 1,
	}
}
func (c MilvusComponent) GetDeploymentStrategy(ms *v1beta1.MilvusSpec) appsv1.DeploymentStrategy {
	configs := ms.Conf.Data
	var useRollingUpdate bool
	switch {
	case c.IsCoord() && c.Name != MixCoordName:
		configFieldName := coordConfigFieldName[c.Name]
		useRollingUpdate, _ = util.GetBoolValue(configs, configFieldName, v1beta1.EnableActiveStandByConfig)
	case c.Name == MixCoordName, c.IsStandalone():
		useRollingUpdate = true
		// if any coord disabled ActiveStandBy, we'll not use rolling update
		for _, configFieldName := range coordConfigFieldName {
			enableActiveStandBy, _ := util.GetBoolValue(configs, configFieldName, v1beta1.EnableActiveStandByConfig)
			if !enableActiveStandBy {
				useRollingUpdate = false
				break
			}
		}
	default:
		useRollingUpdate = true
	}

	if useRollingUpdate {
		rollingUpdate := &appsv1.RollingUpdateDeployment{
			MaxUnavailable: &intstr.IntOrString{Type: intstr.Int, IntVal: 0},
			MaxSurge:       &intstr.IntOrString{Type: intstr.Int, IntVal: 1},
		}
		effective := v1beta1.MergeRollingUpdate(ms.Com.RollingUpdate, c.GetComponentSpec(*ms).RollingUpdate)
		rollingUpdate = v1beta1.MergeRollingUpdate(rollingUpdate, effective)
		return appsv1.DeploymentStrategy{
			Type:          appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: rollingUpdate,
		}
	}
	return appsv1.DeploymentStrategy{
		Type: appsv1.RecreateDeploymentStrategyType,
	}
}

type ComponentSpec = v1beta1.ComponentSpec

const (
	CacheSizeEnvVarName = "CACHE_SIZE"
)

var (
	CacheSizeEnvVar = corev1.EnvVar{
		Name: CacheSizeEnvVarName,
		ValueFrom: &corev1.EnvVarSource{
			ResourceFieldRef: &corev1.ResourceFieldSelector{
				Divisor:  resource.MustParse("1Gi"),
				Resource: "limits.memory",
			},
		},
	}
)

// MergeComponentSpec merges the src ComponentSpec to dst
func MergeComponentSpec(src, dst ComponentSpec) ComponentSpec {
	dst.PodLabels = MergeLabels(src.PodLabels, dst.PodLabels)
	dst.PodAnnotations = MergeAnnotations(src.PodAnnotations, dst.PodAnnotations)

	if src.Paused {
		dst.Paused = src.Paused
	}

	if len(src.Image) > 0 {
		dst.Image = src.Image
	}

	if len(src.Commands) > 0 {
		dst.Commands = src.Commands
	}

	if src.ImagePullPolicy != nil {
		dst.ImagePullPolicy = src.ImagePullPolicy
	}
	if dst.ImagePullPolicy == nil {
		policy := corev1.PullIfNotPresent
		dst.ImagePullPolicy = &policy
	}

	if len(src.ImagePullSecrets) > 0 {
		dst.ImagePullSecrets = src.ImagePullSecrets
	}

	src.Env = append(src.Env, CacheSizeEnvVar)
	dst.Env = MergeEnvVar(dst.Env, src.Env)

	if len(src.SchedulerName) > 0 {
		dst.SchedulerName = src.SchedulerName
	}

	if len(src.RuntimeClassName) > 0 {
		dst.RuntimeClassName = src.RuntimeClassName
	}

	if len(src.NodeSelector) > 0 {
		dst.NodeSelector = src.NodeSelector
	}

	if src.Affinity != nil {
		dst.Affinity = src.Affinity
	}

	if len(src.Tolerations) > 0 {
		dst.Tolerations = src.Tolerations
	}

	if len(src.TopologySpreadConstraints) > 0 {
		dst.TopologySpreadConstraints = src.TopologySpreadConstraints
	}

	if src.Resources != nil {
		dst.Resources = src.Resources
	}
	if dst.Resources == nil {
		dst.Resources = &corev1.ResourceRequirements{}
	}

	// Keep nil distinct from {}: nil means default to Resources.
	if src.ToolResources != nil {
		dst.ToolResources = src.ToolResources
	}

	if src.VolumeMounts != nil {
		if dst.VolumeMounts == nil {
			dst.VolumeMounts = []corev1.VolumeMount{}
		}
		for _, srcVolumeMount := range src.VolumeMounts {
			idx := GetVolumeMountIndex(dst.VolumeMounts, srcVolumeMount.SubPath)
			if idx < 0 {
				dst.VolumeMounts = append(dst.VolumeMounts, srcVolumeMount)
			} else {
				dst.VolumeMounts[idx] = srcVolumeMount
			}
		}
	}

	if src.Volumes != nil {
		dst.Volumes = src.Volumes
	}

	if len(src.ServiceAccountName) > 0 {
		dst.ServiceAccountName = src.ServiceAccountName
	}

	if len(src.PriorityClassName) > 0 {
		dst.PriorityClassName = src.PriorityClassName
	}

	if src.RunWithSubProcess != nil {
		dst.RunWithSubProcess = src.RunWithSubProcess
	}

	if src.HostNetwork {
		dst.HostNetwork = src.HostNetwork
	}

	if len(src.DNSPolicy) > 0 {
		dst.DNSPolicy = src.DNSPolicy
	}

	if src.Probes.Data != nil {
		dst.Probes = src.Probes
	}

	if src.SecurityContext.Data != nil {
		dst.SecurityContext = src.SecurityContext
	}

	dst.RollingUpdate = v1beta1.MergeRollingUpdate(dst.RollingUpdate, src.RollingUpdate)

	if src.TerminationGracePeriodSeconds != nil {
		v := *src.TerminationGracePeriodSeconds
		dst.TerminationGracePeriodSeconds = &v
	}

	return dst
}

// ApplyDeploymentGroupOverrides overlays the fields owned by a deployment
// group on an already merged global/component spec. Nil scheduling fields
// inherit; explicitly empty maps/slices clear inherited values.
func ApplyDeploymentGroupOverrides(spec ComponentSpec, group *v1beta1.DeploymentGroup) ComponentSpec {
	if group == nil {
		return spec
	}
	spec.PodLabels = MergeLabels(spec.PodLabels, group.Labels)
	spec.PodAnnotations = MergeAnnotations(spec.PodAnnotations, group.Annotations)
	if group.ExtraEnv != nil {
		spec.Env = MergeEnvVar(spec.Env, group.ExtraEnv)
	}
	if group.NodeSelector != nil {
		spec.NodeSelector = *group.NodeSelector
	}
	if group.Affinity != nil {
		spec.Affinity = group.Affinity
	}
	if group.Tolerations != nil {
		spec.Tolerations = *group.Tolerations
	}
	if group.TopologySpreadConstraints != nil {
		spec.TopologySpreadConstraints = *group.TopologySpreadConstraints
	}
	return spec
}
