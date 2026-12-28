package controllers

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/google/go-cmp/cmp"
	pkgErrs "github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

type deploymentUpdater interface {
	GetIntanceName() string
	GetComponent() MilvusComponent
	GetRestfulPort() int32
	GetControllerRef() metav1.Object
	GetScheme() *runtime.Scheme
	GetReplicas() *int32
	GetSideCars() []corev1.Container
	GetInitContainers() []corev1.Container
	GetConfCheckSum() string
	GetMergedComponentSpec() ComponentSpec
	GetArgs() []string
	GetSecretRef() string
	GetKafkaSecretRef() string
	GetStorageEndpointEnv() []corev1.EnvVar
	GetMilvus() *v1beta1.Milvus
	RollingUpdateImageDependencyReady() bool
	HasHookConfig() bool
	IsHPAEnabled() bool
	GetHPASpec() *v1beta1.HPASpec
}

var preservedMetadataPrefixes = []string{
	"kubectl.kubernetes.io/",
	v1beta1.MilvusIO,
	"deployment.kubernetes.io/",
}

// preserveExistingMetadataKeys copies explicitly shared system metadata into a
// freshly rendered desired map. CR-rendered values win when a key is present in
// both maps.
func preserveExistingMetadataKeys(desired, existing map[string]string, keys ...string) map[string]string {
	result := MergeLabels(desired)
	for _, key := range keys {
		if _, desiredByCR := result[key]; desiredByCR {
			continue
		}
		if value, exists := existing[key]; exists {
			result[key] = value
		}
	}
	return result
}

// preserveExistingMetadataPrefixes retains labels and annotations in
// namespaces owned by kubectl, Kubernetes Deployment controllers, and the
// Milvus operator. Deployment groups cannot use these prefixes, so preserved
// keys cannot conflict with declaratively managed group metadata.
func preserveExistingMetadataPrefixes(desired, existing map[string]string) map[string]string {
	result := MergeLabels(desired)
	for key, value := range existing {
		if _, desiredByCR := result[key]; desiredByCR {
			continue
		}
		for _, prefix := range preservedMetadataPrefixes {
			if strings.HasPrefix(key, prefix) {
				result[key] = value
				break
			}
		}
	}
	return result
}

// desiredDeploymentLabels returns the labels a grouped Deployment would
// receive if it were created from the current CR. rolloutSlot is empty for
// one-Deployment workloads.
func desiredDeploymentLabels(instance string, component MilvusComponent, rolloutSlot string, existing map[string]string) map[string]string {
	labels := component.GetSelectorLabels(instance)
	if component.DeploymentGroup != nil {
		labels = MergeLabels(component.DeploymentGroup.Labels, labels)
	}
	labels = preserveExistingMetadataPrefixes(labels, existing)
	if rolloutSlot != "" {
		v1beta1.Labels().SetGroupIDStr(component.Name, labels, rolloutSlot)
	}
	return labels
}

func desiredDeploymentAnnotations(component MilvusComponent, existing map[string]string) map[string]string {
	if component.DeploymentGroup == nil {
		return MergeAnnotations(existing)
	}
	return preserveExistingMetadataPrefixes(component.DeploymentGroup.Annotations, existing)
}

func desiredPodTemplateLabels(updater deploymentUpdater, appLabels, existing map[string]string) map[string]string {
	component := updater.GetComponent()
	labels := MergeLabels(updater.GetMergedComponentSpec().PodLabels, appLabels)
	if component.Name == ProxyName || component.Name == StandaloneName {
		labels[v1beta1.ServiceLabel] = v1beta1.TrueStr
	}
	labels = preserveExistingMetadataPrefixes(labels, existing)
	rolloutSlotKey := v1beta1.GetComponentGroupIdLabel(component.Name)
	if rolloutSlot, exists := existing[rolloutSlotKey]; exists {
		labels[rolloutSlotKey] = rolloutSlot
	}
	return labels
}

func desiredPodTemplateAnnotations(updater deploymentUpdater, existing map[string]string) map[string]string {
	annotations := MergeAnnotations(updater.GetMergedComponentSpec().PodAnnotations)
	annotations[v1beta1.PodAnnotationUsingConfigMap] = updater.GetMilvus().GetActiveConfigMap()
	if !updater.GetMilvus().IsUpdateConfigMapOnly() {
		annotations[AnnotationCheckSum] = updater.GetConfCheckSum()
	} else {
		annotations = preserveExistingMetadataKeys(annotations, existing, AnnotationCheckSum)
	}
	return preserveExistingMetadataPrefixes(annotations, existing)
}

func updateDeploymentWithoutPodTemplate(deployment *appsv1.Deployment, updater deploymentUpdater) error {
	mergedComSpec := updater.GetMergedComponentSpec()
	deployment.Spec.Paused = mergedComSpec.Paused
	deployment.Spec.Strategy = GetDeploymentStrategy(updater.GetMilvus(), updater.GetComponent())
	if updater.GetMilvus().IsRollingUpdateEnabled() {
		deployment.Spec.MinReadySeconds = 30
	}
	deployment.Spec.ProgressDeadlineSeconds = int32Ptr(oneMonthSeconds)
	if !updater.GetMilvus().Spec.Com.EnableManualMode {
		updateDeploymentReplicas(deployment, updater)
	}
	return nil
}

func updateDeploymentReplicas(deployment *appsv1.Deployment, updater deploymentUpdater) {
	// mutate replicas if HPA is not enabled
	if !updater.IsHPAEnabled() {
		deployment.Spec.Replicas = updater.GetReplicas()
		return
	}

	// HPA enabled - only set replicas if currently 0 (HPA cannot scale from 0)
	if getDeployReplicas(deployment) == 0 {
		minReplicas := int32(1)
		if hpaSpec := updater.GetHPASpec(); hpaSpec != nil && hpaSpec.MinReplicas != nil {
			minReplicas = *hpaSpec.MinReplicas
		}
		deployment.Spec.Replicas = int32Ptr(int(minReplicas))
	}
}

func updateDeployment(deployment *appsv1.Deployment, updater deploymentUpdater) error {
	component := updater.GetComponent()
	appLabels := component.GetSelectorLabels(updater.GetIntanceName())
	if component.DeploymentGroup != nil {
		deployment.Labels = desiredDeploymentLabels(updater.GetIntanceName(), component, "", deployment.Labels)
		deployment.Annotations = desiredDeploymentAnnotations(component, deployment.Annotations)
	} else {
		deployment.Labels = MergeLabels(deployment.Labels, appLabels)
	}
	if err := SetControllerReference(updater.GetControllerRef(), deployment, updater.GetScheme()); err != nil {
		return pkgErrs.Wrap(err, "set controller reference")
	}
	isCreating := deployment.Spec.Selector == nil
	if isCreating {
		deployment.Spec.Selector = new(metav1.LabelSelector)
		deployment.Spec.Selector.MatchLabels = appLabels
	}
	err := updateDeploymentWithoutPodTemplate(deployment, updater)
	if err != nil {
		return err
	}
	isStopped := getDeployReplicas(deployment) == 0
	forceUpdateAll := isCreating || isStopped
	updateWorkloadPodTemplate(updater, deployment, &deployment.Spec.Template, appLabels, forceUpdateAll)
	return nil
}

var podTemplateLogger = logf.Log.WithName("pod-template")

func updatePodTemplate(
	updater deploymentUpdater,
	template *corev1.PodTemplateSpec,
	appLabels map[string]string,
	forceUpdateAll bool,
) {
	renderPodTemplate(updater, template, template.DeepCopy(), appLabels, forceUpdateAll)
}

func renderPodTemplate(updater deploymentUpdater, template, currentTemplate *corev1.PodTemplateSpec, appLabels map[string]string, forceUpdateAll bool) {

	updatePodMeta(template, appLabels, updater)
	updateInitContainers(template, updater)
	updateUserDefinedVolumes(template, updater)
	updateScheduleSpec(template, updater)
	updateMilvusContainer(template, updater, forceUpdateAll)
	updateStorageCA(template, updater.GetMilvus(), updater.GetComponent().Name)
	mc := updater.GetMilvus()
	injectKafkaSecretsIntoTemplate(template, currentTemplate, mc, updater.GetComponent().Name, updater.GetMergedComponentSpec())
	updateSidecars(template, updater)
	updateNetworkSettings(template, updater)
	if currentTemplate.Spec.HostNetwork && template.Spec.HostNetwork {
		preserveDefaultHostPorts(template.Spec.Containers, currentTemplate.Spec.Containers)
		preserveDefaultHostPorts(template.Spec.InitContainers, currentTemplate.Spec.InitContainers)
	}

	if updater.GetMilvus().Spec.Com.RunAsNonRoot {
		// Keep the previous default on existing workloads. Adding an FSGroup
		// merely because the operator was upgraded would restart their Pods.
		var fsGroup *int64
		if template.Spec.SecurityContext != nil {
			fsGroup = template.Spec.SecurityContext.FSGroup
		}
		template.Spec.SecurityContext = &corev1.PodSecurityContext{
			RunAsNonRoot: &updater.GetMilvus().Spec.Com.RunAsNonRoot,
			RunAsUser:    int64Ptr(1000),
			FSGroup:      fsGroup,
		}
	}

	var hasUpdates = !IsEqual(currentTemplate, template)
	switch {
	case hasUpdates:
		podTemplateLogger.WithValues(
			"namespace", updater.GetMilvus().Namespace,
			"milvus", updater.GetMilvus().Name).
			Info("pod template updated by crd", "diff", cmp.Diff(currentTemplate, template))
	case forceUpdateAll:
	default:
		// no updates, no default changes
		return
	}

	// some defaults change will cause rolling update
	// so we only perform when rolling update or when caller explicitly ask for it
	updateSomeFieldsOnlyWhenRolling(template, updater)
}

// Older API servers default hostPort to containerPort on host-network
// workload templates. Preserve that default only where it was observed.
func preserveDefaultHostPorts(desired, current []corev1.Container) {
	for i := range desired {
		idx := GetContainerIndex(current, desired[i].Name)
		if idx < 0 {
			continue
		}
		for j, port := range desired[i].Ports {
			if port.HostPort != 0 {
				continue
			}
			// Match the full port definition, including protocol and host IP.
			port.HostPort = port.ContainerPort
			if slices.Contains(current[idx].Ports, port) {
				desired[i].Ports[j].HostPort = port.HostPort
			}
		}
	}
}

func updateNetworkSettings(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	mergedComSpec := updater.GetMergedComponentSpec()
	template.Spec.HostNetwork = mergedComSpec.HostNetwork

	if len(mergedComSpec.DNSPolicy) > 0 {
		template.Spec.DNSPolicy = mergedComSpec.DNSPolicy
	}
}

func updatePodMeta(template *corev1.PodTemplateSpec, appLabels map[string]string, updater deploymentUpdater) {
	mergedComSpec := updater.GetMergedComponentSpec()
	if updater.GetComponent().DeploymentGroup != nil {
		template.Labels = desiredPodTemplateLabels(updater, appLabels, template.Labels)
		template.Annotations = desiredPodTemplateAnnotations(updater, template.Annotations)
		return
	}
	if template.Labels == nil {
		template.Labels = map[string]string{}
	}
	template.Labels = MergeLabels(template.Labels, mergedComSpec.PodLabels)
	template.Labels = MergeLabels(template.Labels, appLabels)
	if template.Annotations == nil {
		template.Annotations = map[string]string{}
	}
	template.Annotations = MergeAnnotations(template.Annotations, mergedComSpec.PodAnnotations)
	m := updater.GetMilvus()
	if !m.IsUpdateConfigMapOnly() {
		template.Annotations[AnnotationCheckSum] = updater.GetConfCheckSum()
	}
}

func updateInitContainers(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	configContainerIdx := GetContainerIndex(template.Spec.InitContainers, configContainerName)
	spec := updater.GetMilvus().Spec
	if configContainerIdx < 0 || spec.Com.UpdateToolImage {
		updateConfigContainer(template, updater)
	} else {
		// Security settings follow the CR even when the tools image is retained.
		mergedComSpec := updater.GetMergedComponentSpec()
		updateConfigSecurityContext(&template.Spec.InitContainers[configContainerIdx], mergedComSpec.SecurityContext)
		// Explicit resources apply now; the default waits for the next rollout,
		// so upgrading the operator does not restart pods.
		if mergedComSpec.ToolResources != nil {
			template.Spec.InitContainers[configContainerIdx].Resources = configContainerResources(mergedComSpec, updater.GetInitContainers())
		}
	}

	initContainers := updater.GetInitContainers()
	if len(initContainers) > 0 {
		for _, c := range initContainers {
			fillContainerDefaultValues(&c)
			template.Spec.InitContainers = updateDeclaredContainer(template.Spec.InitContainers, c)
		}
	}
}

func updateConfigContainer(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	configContainerIdx := GetContainerIndex(template.Spec.InitContainers, configContainerName)
	spec := updater.GetMilvus().Spec
	mergedComSpec := updater.GetMergedComponentSpec()
	initContainers := updater.GetInitContainers()
	resources := configContainerResources(mergedComSpec, initContainers)
	if configContainerIdx < 0 {
		template.Spec.InitContainers = append(template.Spec.InitContainers, corev1.Container{})
		configContainerIdx = len(template.Spec.InitContainers) - 1
	}
	container := &template.Spec.InitContainers[configContainerIdx]
	renderInitContainer(container, spec.Com.ToolImage, mergedComSpec.SecurityContext, resources)
	// The full render can run after the user's config init-container override.
	// Preserve an explicit escalation choice with the same precedence here.
	for _, c := range initContainers {
		if c.Name == configContainerName && c.SecurityContext != nil && c.SecurityContext.AllowPrivilegeEscalation != nil {
			// Apply the explicitly declared privilege mode alongside escalation.
			// Otherwise a valid nonprivileged override can be combined with
			// privileged=true or SYS_ADMIN inherited from the component.
			override := c.SecurityContext.DeepCopy()
			sc := container.SecurityContext
			sc.AllowPrivilegeEscalation = override.AllowPrivilegeEscalation
			if override.Privileged != nil {
				sc.Privileged = override.Privileged
			}
			if override.Capabilities != nil {
				if sc.Capabilities == nil {
					sc.Capabilities = override.Capabilities
				} else {
					if override.Capabilities.Add != nil {
						sc.Capabilities.Add = override.Capabilities.Add
					}
					if override.Capabilities.Drop != nil {
						sc.Capabilities.Drop = override.Capabilities.Drop
					}
				}
			}
		}
	}
}

func updateScheduleSpec(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	mergedComSpec := updater.GetMergedComponentSpec()
	if len(mergedComSpec.SchedulerName) > 0 {
		template.Spec.SchedulerName = mergedComSpec.SchedulerName
	}
	if mergedComSpec.RuntimeClassName != "" {
		runtimeClassName := mergedComSpec.RuntimeClassName
		template.Spec.RuntimeClassName = &runtimeClassName
	} else {
		template.Spec.RuntimeClassName = nil
	}
	template.Spec.Affinity = mergedComSpec.Affinity
	template.Spec.Tolerations = mergedComSpec.Tolerations
	template.Spec.TopologySpreadConstraints = mergedComSpec.TopologySpreadConstraints
	template.Spec.NodeSelector = mergedComSpec.NodeSelector
	template.Spec.ImagePullSecrets = mergedComSpec.ImagePullSecrets
	template.Spec.ServiceAccountName = mergedComSpec.ServiceAccountName
	template.Spec.PriorityClassName = mergedComSpec.PriorityClassName
	if mergedComSpec.TerminationGracePeriodSeconds != nil {
		template.Spec.TerminationGracePeriodSeconds = int64Ptr(*mergedComSpec.TerminationGracePeriodSeconds)
		if template.Annotations == nil {
			template.Annotations = map[string]string{}
		}
		template.Annotations[v1beta1.TerminationGracePeriodManagedAnnotation] = v1beta1.TrueStr
	} else if template.Annotations[v1beta1.TerminationGracePeriodManagedAnnotation] == v1beta1.TrueStr {
		delete(template.Annotations, v1beta1.TerminationGracePeriodManagedAnnotation)
		template.Spec.TerminationGracePeriodSeconds = int64Ptr(int64(oneMonthSeconds))
	}
}

func updateUserDefinedVolumes(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	userDefinedVolumes := []corev1.Volume{}
	volumesInCRSpec := updater.GetMergedComponentSpec().Volumes
	for _, volumeValues := range volumesInCRSpec {
		var volume corev1.Volume
		volumeValues.MustAsObj(&volume)
		fillConfigMapVolumeDefaultValues(&volume)
		fillSecretVolumeDefaultValues(&volume)
		userDefinedVolumes = append(userDefinedVolumes, volume)
	}
	builtInMq := updater.GetMilvus().Spec.Dep.GetMilvusBuiltInMQ()

	if builtInMq != nil {
		if builtInMq.Persistence.Enabled {
			rocketMqPvcName := getPVCNameByInstName(updater.GetIntanceName())
			if len(builtInMq.Persistence.PersistentVolumeClaim.ExistingClaim) > 0 {
				rocketMqPvcName = builtInMq.Persistence.PersistentVolumeClaim.ExistingClaim
			}
			userDefinedVolumes = append(userDefinedVolumes, persisentDataVolumeByName(rocketMqPvcName))
		} else {
			userDefinedVolumes = append(userDefinedVolumes, emptyDirDataVolume())
		}
	}

	for _, volume := range userDefinedVolumes {
		addVolume(&template.Spec.Volumes, volume)
	}
}

func updateBuiltInVolumes(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	template.Annotations[v1beta1.PodAnnotationUsingConfigMap] = updater.GetMilvus().GetActiveConfigMap()
	builtInVolumes := []corev1.Volume{
		configVolumeByName(updater.GetMilvus().GetActiveConfigMap()),
		toolVolume,
	}
	if secretRef := updater.GetKafkaSecretRef(); secretRef != "" {
		builtInVolumes = append(builtInVolumes, kafkaCAVolumeBySecret(secretRef))
	}
	for _, volume := range builtInVolumes {
		addVolume(&template.Spec.Volumes, volume)
	}
}

// pruneStorageCredentialEnv removes credentials absent from the desired env.
// Keep existing positions for desired names so reconciliation stays idempotent.
func pruneStorageCredentialEnv(env, desired []corev1.EnvVar) []corev1.EnvVar {
	desiredNames := make(map[string]bool, len(desired))
	for _, variable := range desired {
		desiredNames[variable.Name] = true
	}
	result := make([]corev1.EnvVar, 0, len(env))
	for _, variable := range env {
		switch variable.Name {
		case "MINIO_ACCESS_KEY", "MINIO_ACCESS_KEY_ID", "MINIO_SECRET_KEY", "MINIO_SECRET_ACCESS_KEY", "KAFKA_SASLUSERNAME", "KAFKA_SASLPASSWORD", "KAFKA_SSL_TLSKEYPASSWORD":
			if !desiredNames[variable.Name] {
				continue
			}
		}
		result = append(result, variable)
	}
	return result
}

func updateMilvusContainer(template *corev1.PodTemplateSpec, updater deploymentUpdater, forceUpdateImage bool) {
	mergedComSpec := updater.GetMergedComponentSpec()

	containerIdx := GetContainerIndex(template.Spec.Containers, updater.GetComponent().Name)
	isCreating := containerIdx < 0
	if containerIdx < 0 {
		template.Spec.Containers = append(
			template.Spec.Containers,
			corev1.Container{Name: updater.GetComponent().Name},
		)
		containerIdx = len(template.Spec.Containers) - 1
	}
	container := &template.Spec.Containers[containerIdx]
	previousImage := container.Image
	hasLayeredConfig := false
	for _, e := range container.Env {
		if e.Name == layeredConfigEnv {
			hasLayeredConfig = true
		}
	}
	container.Args = updater.GetArgs()
	storageEnv := updater.GetStorageEndpointEnv()
	if !isCreating && !forceUpdateImage {
		// The service-link workaround was absent in older operators. Merely
		// detecting a Service named minio must not roll an existing workload.
		// Keep credential resolution and already-present port updates active.
		hasMinioPort := false
		for _, variable := range container.Env {
			if variable.Name == "MINIO_PORT" {
				hasMinioPort = true
				break
			}
		}
		if !hasMinioPort {
			filtered := make([]corev1.EnvVar, 0, len(storageEnv))
			for _, variable := range storageEnv {
				if variable.Name != "MINIO_PORT" {
					filtered = append(filtered, variable)
				}
			}
			storageEnv = filtered
		}
	}
	env := MergeEnvVar(storageEnv, mergedComSpec.Env)
	env = MergeEnvVar(env, GetStorageSecretRefEnv(updater.GetSecretRef()))
	env = MergeEnvVar(env, GetKafkaSecretRefEnv(updater.GetKafkaSecretRef()))
	mc := updater.GetMilvus()
	refs, _ := parseKafkaSecretRefs(mc)
	if mc.Spec.Dep.MsgStreamType == v1beta1.MsgStreamTypeKafka {
		env = MergeEnvVar(env, kafkaSecretEnv(refs))
	}
	// Resolved storage Secret keys override the legacy default key names.
	for _, resolved := range updater.GetStorageEndpointEnv() {
		if resolved.ValueFrom != nil && resolved.ValueFrom.SecretKeyRef != nil {
			env = MergeEnvVar(env, []corev1.EnvVar{resolved})
		}
	}
	// Storage credentials are regenerated from the current spec. A merge alone
	// retains SecretKeyRefs after storage.secretRef is removed (for example, IAM).
	container.Env = MergeEnvVar(pruneStorageCredentialEnv(container.Env, env), env)
	metricPort := corev1.ContainerPort{
		Name:          MetricPortName,
		ContainerPort: MetricPort,
		Protocol:      corev1.ProtocolTCP,
	}
	componentName := updater.GetComponent().Name
	if componentName == ProxyName || componentName == StandaloneName {
		container.Ports = []corev1.ContainerPort{
			{
				Name:          updater.GetComponent().GetPortName(),
				ContainerPort: updater.GetComponent().GetComponentPort(updater.GetMilvus().Spec),
				Protocol:      corev1.ProtocolTCP,
			},
			metricPort,
		}
		restfulPort := updater.GetRestfulPort()
		if restfulPort != 0 {
			container.Ports = append(container.Ports, corev1.ContainerPort{
				Name:          RestfulPortName,
				ContainerPort: restfulPort,
				Protocol:      corev1.ProtocolTCP,
			})
		}
		if port := updater.GetMilvus().Spec.GetServiceComponent().AdditionalPort; port > 0 {
			container.Ports = append(container.Ports, corev1.ContainerPort{
				Name: AdditionalPortName, ContainerPort: port, Protocol: corev1.ProtocolTCP,
			})
		}
	} else {
		container.Ports = []corev1.ContainerPort{metricPort}
	}

	for _, volumeMount := range getUserDefinedVolumeMounts(updater) {
		if isRemovalVolumeMount(volumeMount) {
			targetMountPath := extractTargetMountPath(volumeMount)
			removeVolumeMountsByPath(&container.VolumeMounts, targetMountPath)
			podTemplateLogger.Info("removing volumeMount by user request",
				"mountPath", targetMountPath,
				"component", updater.GetComponent().Name)
		} else {
			addVolumeMount(&container.VolumeMounts, volumeMount)
		}
	}

	container.ImagePullPolicy = *mergedComSpec.ImagePullPolicy
	if forceUpdateImage ||
		!updater.GetMilvus().IsRollingUpdateEnabled() || // rolling update is disabled
		updater.GetMilvus().Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeAll || // image update mode is update all
		updater.GetMilvus().Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeForce ||
		updater.RollingUpdateImageDependencyReady() {
		container.Image = mergedComSpec.Image
	}

	container.Resources = *mergedComSpec.Resources
	// An unchanged legacy template must keep its startup path and tools image.
	// Adopt the new default on creation, an explicit image/tool update, or a
	// rollout already required by another Pod-template change (see below).
	if isCreating || forceUpdateImage || hasLayeredConfig || previousImage != container.Image || updater.GetMilvus().Spec.Com.UpdateToolImage {
		updateLayeredConfig(template, updater)
	}

	if mergedComSpec.SecurityContext.Data != nil {
		previousContext := container.SecurityContext.DeepCopy()
		if container.SecurityContext == nil {
			container.SecurityContext = &corev1.SecurityContext{}
		}
		mergedComSpec.SecurityContext.MustAsObj(&container.SecurityContext)
		reconcileAllowPrivilegeEscalation(container.SecurityContext, previousContext, mergedComSpec.SecurityContext)
	}
}

const layeredConfigEnv = "MILVUS_OPERATOR_LAYERED_CONFIG"

func updateLayeredConfig(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	container := &template.Spec.Containers[GetContainerIndex(template.Spec.Containers, updater.GetComponent().Name)]
	previouslyLayered := false
	for _, e := range container.Env {
		if e.Name == layeredConfigEnv && e.Value == "true" {
			previouslyLayered = true
		}
	}
	mergedComSpec := updater.GetMergedComponentSpec()
	version := ""
	if container.Image == mergedComSpec.Image {
		version = mergedComSpec.Version
	}
	layered := supportsLayeredConfig(container.Image, version)
	container.Env = MergeEnvVar(container.Env, []corev1.EnvVar{{Name: layeredConfigEnv, Value: strconv.FormatBool(layered)}})
	if layered && !previouslyLayered {
		// The new startup path requires the new script, including on existing CRs.
		updateConfigContainer(template, updater)
	}
}

// Explicit versions support custom tags/digests. Unknown versions keep legacy behavior.
func supportsLayeredConfig(image, version string) bool {
	if version == "" {
		if strings.Contains(image, "@") {
			return false
		}
		tag := strings.LastIndex(image, ":")
		if tag <= strings.LastIndex(image, "/") {
			return false
		}
		version = image[tag+1:]
	}
	v, err := semver.ParseTolerant(version)
	return err == nil && (v.Major > 2 || v.Major == 2 && v.Minor >= 5)
}

func updateBuiltInVolumeMounts(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	containerIdx := GetContainerIndex(template.Spec.Containers, updater.GetComponent().Name)
	if containerIdx < 0 {
		return
	}
	container := &template.Spec.Containers[containerIdx]
	builtInVolumeMounts := []corev1.VolumeMount{
		configVolumeMount,
		toolVolumeMount,
	}
	if updater.GetKafkaSecretRef() != "" {
		builtInVolumeMounts = append(builtInVolumeMounts, kafkaCAVolumeMount)
	}
	// Remove obsolete config paths, but keep the current mount in its position.
	// Removing and appending it on every render changes the Pod template order
	// and can trigger an extra StatefulSet rollout after a storage rebuild.
	mounts := container.VolumeMounts[:0]
	for _, mount := range container.VolumeMounts {
		if mount.Name != MilvusConfigVolumeName || mount.MountPath == configVolumeMount.MountPath {
			mounts = append(mounts, mount)
		}
	}
	container.VolumeMounts = mounts
	for _, volumeMount := range builtInVolumeMounts {
		addVolumeMount(&container.VolumeMounts, volumeMount)
	}
}

func getUserDefinedVolumeMounts(updater deploymentUpdater) []corev1.VolumeMount {
	ret := updater.GetMergedComponentSpec().VolumeMounts
	builtInMq := updater.GetMilvus().Spec.Dep.GetMilvusBuiltInMQ()
	if builtInMq != nil {
		ret = append(ret, dataVolumeMount())
	}
	return ret
}

func updateSomeFieldsOnlyWhenRolling(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	// when perform rolling update
	// we add some other perfered updates
	updateLayeredConfig(template, updater)
	updateNonRootDefaults(template, updater)
	updateBuiltInVolumes(template, updater)
	updateBuiltInVolumeMounts(template, updater)
	updateConfigContainer(template, updater)
	componentName := updater.GetComponent().Name
	containerIdx := GetContainerIndex(template.Spec.Containers, updater.GetComponent().Name)
	container := &template.Spec.Containers[containerIdx]
	// Adopt newly introduced service-link defaults only alongside a rollout.
	// Explicit CR environment variables take precedence over the generated port.
	for _, variable := range updater.GetStorageEndpointEnv() {
		if variable.Name != "MINIO_PORT" {
			continue
		}
		for _, explicit := range updater.GetMergedComponentSpec().Env {
			if explicit.Name == variable.Name {
				variable = explicit
			}
		}
		container.Env = MergeEnvVar(container.Env, []corev1.EnvVar{variable})
	}
	if componentName == ProxyName || componentName == StandaloneName {
		template.Labels[v1beta1.ServiceLabel] = v1beta1.TrueStr
	}
	updateProbes(container, updater.GetMergedComponentSpec())
	if componentName == ProxyName || componentName == StandaloneName {
		// When the proxy or standalone receives a SIGTERM,
		// will stop handling new requests immediately
		// but it maybe still not removed from the load balancer.
		// We add sleep 30s to hold the SIGTERM so that
		// the load balancer controller has enough time to remove it.
		container.Lifecycle = &corev1.Lifecycle{
			PreStop: &corev1.LifecycleHandler{
				Exec: &corev1.ExecAction{
					Command: []string{
						"sleep",
						"30",
					},
				},
			},
		}
	}
	// oneMonthSeconds we set both podtemplate.spec.terminationGracePeriodSeconds &
	// deployment.spec.progressDeadlineSeconds to one month, to avoid kill -9 on pod automatically.
	// so that when pod stuck on rolling, the service will still be available.
	// We'll have enough time to find the root cause and handle it gracefully.
	// Respect an explicit user-configured value when provided.
	if updater.GetMergedComponentSpec().TerminationGracePeriodSeconds == nil {
		template.Spec.TerminationGracePeriodSeconds = int64Ptr(int64(oneMonthSeconds))
	}
}

// These defaults were absent in older operators. Apply them only when a Pod
// is being created or another change already requires replacing it.
func updateNonRootDefaults(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	if !updater.GetMilvus().Spec.Com.RunAsNonRoot {
		return
	}
	template.Spec.SecurityContext.FSGroup = int64Ptr(1000)
	if updater.GetMilvus().Spec.Dep.GetMilvusBuiltInMQ() != nil {
		return
	}
	if GetVolumeIndex(template.Spec.Volumes, MilvusDataVolumeName) < 0 {
		addVolume(&template.Spec.Volumes, emptyDirDataVolume())
	}
	if GetVolumeMountIndex(updater.GetMergedComponentSpec().VolumeMounts, dataVolumeMount().MountPath) < 0 {
		container := &template.Spec.Containers[GetContainerIndex(template.Spec.Containers, updater.GetComponent().Name)]
		addVolumeMount(&container.VolumeMounts, dataVolumeMount())
	}
}

func updateProbes(container *corev1.Container, spec ComponentSpec) {
	probes := v1beta1.Probes{}
	if spec.Probes.Data != nil {
		spec.Probes.MustAsObj(&probes)
	}
	if probes.StartupProbe == nil {
		probes.StartupProbe = GetDefaultStartupProbe()
	}
	if probes.LivenessProbe == nil {
		probes.LivenessProbe = GetDefaultLivenessProbe()
	}
	if probes.ReadinessProbe == nil {
		probes.ReadinessProbe = GetDefaultReadinessProbe()
	}
	container.StartupProbe = probes.StartupProbe
	container.LivenessProbe = probes.LivenessProbe
	container.ReadinessProbe = probes.ReadinessProbe
}

const oneMonthSeconds = 24 * 30 * int(time.Hour/time.Second)

func updateSidecars(template *corev1.PodTemplateSpec, updater deploymentUpdater) {
	sidecars := updater.GetSideCars()
	if len(sidecars) > 0 {
		for _, c := range sidecars {
			template.Spec.Containers = updateDeclaredContainer(template.Spec.Containers, c)
		}
	}
}

// milvusDeploymentUpdater implements deploymentUpdater for milvus
type milvusDeploymentUpdater struct {
	v1beta1.Milvus
	scheme             *runtime.Scheme
	component          MilvusComponent
	storageEndpointEnv []corev1.EnvVar
}

func newMilvusDeploymentUpdater(m v1beta1.Milvus, scheme *runtime.Scheme, component MilvusComponent) *milvusDeploymentUpdater {
	return &milvusDeploymentUpdater{
		Milvus:    m,
		scheme:    scheme,
		component: component,
	}
}

func newMilvusDeploymentUpdaterWithStorageEndpointEnv(
	m v1beta1.Milvus,
	scheme *runtime.Scheme,
	component MilvusComponent,
	storageEndpointEnv []corev1.EnvVar,
) *milvusDeploymentUpdater {
	updater := newMilvusDeploymentUpdater(m, scheme, component)
	updater.storageEndpointEnv = storageEndpointEnv
	return updater
}

type storageEndpointEnvContextKey struct{}

// contextWithStorageEndpointEnv keeps the generated override reconcile-scoped so
// deployment controllers cannot accidentally persist it into the Milvus spec.
func contextWithStorageEndpointEnv(ctx context.Context, env []corev1.EnvVar) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, storageEndpointEnvContextKey{}, env)
}

func storageEndpointEnvFromContext(ctx context.Context) []corev1.EnvVar {
	env, _ := ctx.Value(storageEndpointEnvContextKey{}).([]corev1.EnvVar)
	return env
}

func (m milvusDeploymentUpdater) GetPersistenceConfig() *v1beta1.Persistence {
	return m.Spec.GetPersistenceConfig()
}

func (m milvusDeploymentUpdater) GetIntanceName() string {
	return m.Name
}

func (m milvusDeploymentUpdater) GetPortName() string {
	return m.component.GetPortName()
}

func (m milvusDeploymentUpdater) GetComponent() MilvusComponent {
	return m.component
}

func (m milvusDeploymentUpdater) GetStorageEndpointEnv() []corev1.EnvVar {
	return m.storageEndpointEnv
}

func (m milvusDeploymentUpdater) GetRestfulPort() int32 {
	return m.component.GetRestfulPort(m.Spec)
}

func (m milvusDeploymentUpdater) GetControllerRef() metav1.Object {
	return &m.Milvus
}

func (m milvusDeploymentUpdater) GetScheme() *runtime.Scheme {
	return m.scheme
}

func (m milvusDeploymentUpdater) GetReplicas() *int32 {
	return m.component.GetReplicas(m.Spec)
}

// IsHPAEnabled returns true if HPA is enabled for the component
// HPA is enabled when either:
// 1. The component has an HPA spec defined (new approach)
// 2. The replicas is set to -1 (legacy convention for backward compatibility)
func (m milvusDeploymentUpdater) IsHPAEnabled() bool {
	if isUpgradeStopping(m.Milvus) {
		return false
	}
	// Check HPA spec first (new approach takes precedence)
	if m.component.GetHPASpec(m.Spec) != nil {
		return true
	}
	// Fallback to replicas = -1 convention (backward compatibility)
	replicas := m.component.GetReplicas(m.Spec)
	return replicas != nil && *replicas < 0
}

// GetHPASpec returns the HPA spec for the component
func (m milvusDeploymentUpdater) GetHPASpec() *v1beta1.HPASpec {
	return m.component.GetHPASpec(m.Spec)
}

func (m milvusDeploymentUpdater) GetSideCars() []corev1.Container {
	return m.component.GetSideCars(m.Spec)
}

func (m milvusDeploymentUpdater) GetInitContainers() []corev1.Container {
	return m.component.GetInitContainers(m.Spec)
}

func (m milvusDeploymentUpdater) GetDeploymentStrategy() appsv1.DeploymentStrategy {
	if m.Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeForce {
		all := intstr.FromString("100%")
		return appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge:       &all,
				MaxUnavailable: &all,
			},
		}
	}
	return m.component.GetDeploymentStrategy(&m.Spec)
}

func GetDeploymentStrategy(milvus *v1beta1.Milvus, component MilvusComponent) appsv1.DeploymentStrategy {
	if milvus.Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeForce ||
		milvus.Spec.Com.EnableManualMode {
		all := intstr.FromString("100%")
		return appsv1.DeploymentStrategy{
			Type: appsv1.RollingUpdateDeploymentStrategyType,
			RollingUpdate: &appsv1.RollingUpdateDeployment{
				MaxSurge:       &all,
				MaxUnavailable: &all,
			},
		}
	}
	return component.GetDeploymentStrategy(&milvus.Spec)
}

func (m milvusDeploymentUpdater) GetConfCheckSum() string {
	return GetConfCheckSumWithRefs(m.GetMilvus())
}

func (m milvusDeploymentUpdater) GetMergedComponentSpec() ComponentSpec {
	merged := MergeComponentSpec(
		m.component.GetComponentSpec(m.Spec),
		m.Spec.Com.ComponentSpec,
	)
	return ApplyDeploymentGroupOverrides(merged, m.component.DeploymentGroup)
}

func (m milvusDeploymentUpdater) GetArgs() []string {
	var ret []string
	if len(m.GetMergedComponentSpec().Commands) > 0 {
		ret = append([]string{RunScriptPath}, m.GetMergedComponentSpec().Commands...)
	} else {
		ret = append([]string{RunScriptPath, "milvus", "run"}, m.component.GetRunCommands()...)
	}
	if m.GetMergedComponentSpec().RunWithSubProcess == nil ||
		!*m.GetMergedComponentSpec().RunWithSubProcess {
		return ret
	}
	return append(ret, "--run-with-subprocess")
}
func (m milvusDeploymentUpdater) GetSecretRef() string {
	return m.Spec.Dep.Storage.SecretRef
}

func (m milvusDeploymentUpdater) GetKafkaSecretRef() string {
	if m.Spec.Dep.MsgStreamType != v1beta1.MsgStreamTypeKafka {
		return ""
	}
	return m.Spec.Dep.Kafka.SecretRef
}

func (m milvusDeploymentUpdater) GetMilvus() *v1beta1.Milvus {
	return &m.Milvus
}

func (m milvusDeploymentUpdater) RollingUpdateImageDependencyReady() bool {
	if m.Status.ObservedGeneration < m.Generation {
		return false
	}

	// update cdc image first
	if m.component.Name == CdcName {
		return true
	}

	if m.Spec.UseCdc() && !Cdc.IsImageUpdated(m.GetMilvus()) {
		return false
	}

	var deps []MilvusComponent
	if m.IsUpgradingTo26() {
		podTemplateLogger.Info("using upgrading to 2.6 dependency graph", "component", m.component.Name)
		deps = m.component.GetDependenciesFor2_6Upgrade(m.Spec)
	} else {
		deps = m.component.GetDependencies(m.Spec)
	}

	for _, dep := range deps {
		if !dep.IsImageUpdated(m.GetMilvus()) {
			return false
		}
	}
	return true
}

func (m milvusDeploymentUpdater) HasHookConfig() bool {
	return len(m.Spec.HookConf.Data) > 0
}

// IsUpgradingTo26 checks if this is to 2.6 upgrade scenario
func (m milvusDeploymentUpdater) IsUpgradingTo26() bool {
	return m.GetMilvus().Spec.IsVersionGreaterThan2_6() &&
		!m.GetMilvus().IsCurrentImageVersionGreaterThan2_6()
}

// isRemovalVolumeMount checks if this is a removal marker volumeMount
func isRemovalVolumeMount(volumeMount corev1.VolumeMount) bool {
	return volumeMount.Name == "_remove"
}

// extractTargetMountPath extracts the target mount path that needs to be removed
func extractTargetMountPath(volumeMount corev1.VolumeMount) string {
	return volumeMount.MountPath
}
