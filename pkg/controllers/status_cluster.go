package controllers

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkv1 "k8s.io/api/networking/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/config"
	"github.com/zilliztech/milvus-operator/pkg/external"
	"github.com/zilliztech/milvus-operator/pkg/util"
)

//go:generate mockgen -package=controllers -source=status_cluster.go -destination=status_cluster_mock.go

const (
	MessageEtcdReady         = "Etcd endpoints is healthy"
	MessageEtcdNotReady      = "All etcd endpoints are unhealthy"
	MessageStorageReady      = "Storage endpoints is healthy"
	MessageStorageNotReady   = "All Storage endpoints are unhealthy"
	MessageMsgStreamReady    = "MsgStream is ready"
	MessageMsgStreamNotReady = "MsgStream is not ready"
	MessageSecretNotExist    = "Secret not exist"
	MessageKeyNotExist       = "storage Secret requires a complete credential pair (accesskey/secretkey, rootUser/rootPassword, or AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY)"
	MessageDecodeErr         = "accesskey or secretkey decode error"
	MessageMilvusHealthy     = "All Milvus components are healthy"
	MessageMilvusStopped     = "All Milvus components are stopped"
	MessageMilvusStopping    = "All Milvus components are stopping"
	// SSL related messages
	MessageStorageSSLCertSecretNotExist = "SSL CA certificate secret not exist"
	MessageStorageSSLCertKeyNotExist    = "CA certificate not found in secret, expected key: ca.crt"
	MessageStorageSSLCertLoadFailed     = "Failed to load CA certificate"
)

var (
	S3ReadyCondition = v1beta1.MilvusCondition{
		Type:   v1beta1.StorageReady,
		Status: GetConditionStatus(true),
		Reason: v1beta1.ReasonS3Ready,
	}
	Debug = false
)

type EtcdEndPointHealth struct {
	Ep     string `json:"endpoint"`
	Health bool   `json:"health"`
	Error  string `json:"error,omitempty"`
}

// MilvusStatusSyncerInterface abstracts MilvusStatusSyncer
type MilvusStatusSyncerInterface interface {
	RunIfNot()
	UpdateStatusForNewGeneration(ctx context.Context, mc *v1beta1.Milvus, checkDependency bool) error
}

type MilvusStatusSyncer struct {
	ctx context.Context
	client.Client
	logger              logr.Logger
	deployStatusUpdater componentsDeployStatusUpdater

	sync.Once
}

func NewMilvusStatusSyncer(ctx context.Context, client client.Client, logger logr.Logger) *MilvusStatusSyncer {
	ctx = ctrl.LoggerInto(ctx, logger)
	return &MilvusStatusSyncer{
		ctx:                 ctx,
		Client:              client,
		deployStatusUpdater: newComponentsDeployStatusUpdaterImpl(client),
		logger:              logger,
	}
}

var unhealthySyncInterval = 30 * time.Second

func (r *MilvusStatusSyncer) RunIfNot() {
	r.Do(func() {
		go LoopWithInterval(r.ctx, r.syncUnealthyOrUpdating, unhealthySyncInterval, r.logger)
		go LoopWithInterval(r.ctx, r.syncHealthyUpdated, unhealthySyncInterval*2, r.logger)
		go LoopWithInterval(r.ctx, r.updateMetrics, unhealthySyncInterval, r.logger)
	})
}

// we use global variable for the convenience of testing
var (
	healthyCount   int
	unhealthyCount int
	deletingCount  int
	creatingCount  int
)

func (r *MilvusStatusSyncer) updateMetrics() error {
	milvusList := &v1beta1.MilvusList{}
	err := r.List(r.ctx, milvusList)
	if err != nil {
		return errors.Wrap(err, "list milvus failed")
	}
	healthyCount = 0
	unhealthyCount = 0
	deletingCount = 0
	creatingCount = 0
	for i := range milvusList.Items {
		mc := &milvusList.Items[i]
		switch mc.Status.Status {
		case v1beta1.StatusHealthy:
			healthyCount++
		case v1beta1.StatusUnhealthy:
			unhealthyCount++
		case v1beta1.StatusDeleting:
			deletingCount++
		default:
			creatingCount++
		}
	}
	milvusTotalCountCollector.WithLabelValues(string(v1beta1.StatusHealthy)).Set(float64(healthyCount))
	milvusTotalCountCollector.WithLabelValues(string(v1beta1.StatusUnhealthy)).Set(float64(unhealthyCount))
	milvusTotalCountCollector.WithLabelValues(string(v1beta1.StatusDeleting)).Set(float64(deletingCount))
	milvusTotalCountCollector.WithLabelValues(string(v1beta1.StatusPending)).Set(float64(creatingCount))
	return nil
}

func (r *MilvusStatusSyncer) syncUnealthyOrUpdating() error {
	startTime := time.Now()
	r.logger.Info("syncUnealthyOrUpdating start", "time", startTime)
	// use func to avoid capture
	defer func() {
		r.logger.Info("syncUnealthyOrUpdating end", "duration", time.Since(startTime))
	}()
	milvusList := &v1beta1.MilvusList{}
	err := r.List(r.ctx, milvusList)
	if err != nil {
		return errors.Wrap(err, "list milvus failed")
	}
	var argsArray = make([]*v1beta1.Milvus, 0, config.MaxConcurrentHealthCheck)
	var ret error
	for i := range milvusList.Items {
		mc := &milvusList.Items[i]
		if mc.Status.Status == "" ||
			(mc.Status.Status == v1beta1.StatusHealthy &&
				IsMilvusConditionTrueByType(mc.Status.Conditions, v1beta1.MilvusUpdated)) ||
			mc.DeletionTimestamp != nil {
			continue
		}
		argsArray = append(argsArray, &milvusList.Items[i])
		if len(argsArray) >= config.MaxConcurrentHealthCheck {
			err = defaultGroupRunner.RunDiffArgs(r.UpdateStatusRoutine, r.ctx, argsArray)
			if err != nil {
				ret = err
			}
			argsArray = make([]*v1beta1.Milvus, 0, config.MaxConcurrentHealthCheck)
		}
	}
	err = defaultGroupRunner.RunDiffArgs(r.UpdateStatusRoutine, r.ctx, argsArray)
	if err != nil {
		ret = err
	}
	return errors.Wrap(ret, "UpdateStatus failed")
}

func (r *MilvusStatusSyncer) syncHealthyUpdated() error {
	startTime := time.Now()
	r.logger.Info("syncHealthyUpdated start", "time", startTime)
	// use func to avoid capture
	defer func() {
		r.logger.Info("syncHealthyUpdated end", "duration", time.Since(startTime))
	}()
	milvusList := &v1beta1.MilvusList{}
	err := r.List(r.ctx, milvusList)
	if err != nil {
		return errors.Wrap(err, "list milvus failed")
	}
	var argsArray = make([]*v1beta1.Milvus, 0, config.MaxConcurrentHealthCheck)
	var ret error
	for i := range milvusList.Items {
		mc := &milvusList.Items[i]
		if mc.DeletionTimestamp != nil ||
			mc.Status.Status != v1beta1.StatusHealthy ||
			!IsMilvusConditionTrueByType(mc.Status.Conditions, v1beta1.MilvusUpdated) {
			continue
		}
		argsArray = append(argsArray, &milvusList.Items[i])
		if len(argsArray) >= config.MaxConcurrentHealthCheck {
			err = defaultGroupRunner.RunDiffArgs(r.UpdateStatusRoutine, r.ctx, argsArray)
			if err != nil {
				ret = err
			}
			argsArray = make([]*v1beta1.Milvus, 0, config.MaxConcurrentHealthCheck)
		}
	}
	err = defaultGroupRunner.RunDiffArgs(r.UpdateStatusRoutine, r.ctx, argsArray)
	if err != nil {
		ret = err
	}
	return errors.Wrap(ret, "UpdateStatus failed")
}

func (r *MilvusStatusSyncer) UpdateStatusRoutine(ctx context.Context, mc *v1beta1.Milvus) error {
	// add namespace/name to logger for periodic status sync
	logger := ctrl.LoggerFrom(ctx).WithValues("namespace", mc.Namespace, "name", mc.Name)
	ctx = ctrl.LoggerInto(ctx, logger)

	// ignore if default status not set
	if !IsSetDefaultDone(mc) {
		return nil
	}
	// ObservedGeneration not up to date meaning it is being reconciled
	if mc.Status.ObservedGeneration < mc.Generation {
		return nil
	}
	// some default values may not be set if there's an upgrade
	// so we call default again to ensure
	mc.Default()

	err := r.UpdateStatusForNewGeneration(ctx, mc, true)
	return errors.Wrapf(err, "UpdateStatus for milvus[%s/%s]", mc.Namespace, mc.Name)
}

func (r *MilvusStatusSyncer) checkDependencyConditions(ctx context.Context, mc *v1beta1.Milvus) error {
	if !isMilvusStoppingForReconcile(*mc) {
		funcs := []Func{
			r.GetEtcdCondition,
			r.GetMinioCondition,
			r.GetMsgStreamCondition,
		}
		ress := defaultGroupRunner.RunWithResult(funcs, ctx, *mc)
		errTexts := []string{}
		for _, res := range ress {
			if res.Err == nil {
				UpdateCondition(&mc.Status, res.Data.(v1beta1.MilvusCondition))
			} else {
				errTexts = append(errTexts, res.Err.Error())
			}
		}
		if len(errTexts) > 0 {
			return fmt.Errorf("check dependency conditions error: %s", strings.Join(errTexts, ":"))
		}
		return nil
	}
	// is stopping, remove all dependency conditions
	RemoveConditions(&mc.Status, []v1beta1.MilvusConditionType{
		v1beta1.EtcdReady,
		v1beta1.StorageReady,
		v1beta1.MsgStreamReady,
	})
	return nil
}

// UpdateStatusForNewGeneration updates the status of the Milvus CR. if given checkDependency = true, it will check the dependency conditions
func (r *MilvusStatusSyncer) UpdateStatusForNewGeneration(ctx context.Context, mc *v1beta1.Milvus, checkDependency bool) error {
	beginStatus := mc.Status.DeepCopy()
	mc.Status.ObservedGeneration = mc.Generation

	if Debug {
		checkDependency = false
	}

	if checkDependency {
		err := r.checkDependencyConditions(ctx, mc)
		if err != nil {
			return errors.Wrap(err, "check dependency conditions failed")
		}
	}

	err := r.UpdateIngressStatus(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "update ingress status failed")
	}

	err = r.deployStatusUpdater.Update(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "update deploy status failed")
	}

	mc.Status.Endpoint = r.GetMilvusEndpoint(ctx, *mc)

	milvusCond, err := GetComponentConditionGetter().GetMilvusInstanceCondition(ctx, r.Client, *mc)
	if err != nil {
		return err
	}
	UpdateCondition(&mc.Status, milvusCond)
	err = r.syncUpdatedCondition(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "handle terminating pods failed")
	}

	// set current milvus version annotation based on Spec when milvus is ready and updated
	if IsMilvusConditionTrueByType(mc.Status.Conditions, v1beta1.MilvusReady) &&
		IsMilvusConditionTrueByType(mc.Status.Conditions, v1beta1.MilvusUpdated) {
		mc.Status.CurrentImage = mc.Spec.Com.Image
		mc.Status.CurrentVersion = mc.Spec.Com.Version
	}

	statusInfo := MilvusHealthStatusInfo{
		LastState:  mc.Status.Status,
		IsStopping: isMilvusStoppingForReconcile(*mc),
		IsHealthy:  milvusCond.Status == corev1.ConditionTrue,
	}
	mc.Status.Status = statusInfo.GetMilvusHealthStatus()
	if IsEqual(beginStatus, &mc.Status) {
		return nil
	}

	ctrl.LoggerFrom(ctx).Info("update status", "diff", util.DiffStr(beginStatus, &mc.Status))
	return r.Status().Update(ctx, mc)
}

func (r *MilvusStatusSyncer) syncUpdatedCondition(ctx context.Context, mc *v1beta1.Milvus) error {
	updatedCond := GetMilvusUpdatedCondition(mc)
	err := r.handleTerminatingPods(ctx, mc, &updatedCond)
	if err != nil {
		return err
	}
	UpdateCondition(&mc.Status, updatedCond)
	return nil
}

func (r *MilvusStatusSyncer) handleTerminatingPods(ctx context.Context, mc *v1beta1.Milvus, updatedCond *v1beta1.MilvusCondition) error {
	terminatingPodList, err := ListMilvusTerminatingPods(ctx, r.Client, *mc)
	if err != nil {
		return err
	}
	hasTerminatingPod := len(terminatingPodList.Items) > 0
	if hasTerminatingPod {
		updatedCond.Status = corev1.ConditionFalse
		updatedCond.Reason = v1beta1.ReasonMilvusComponentsUpdating
		updatedCond.Message = v1beta1.MsgMilvusHasTerminatingPods

		if mc.Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeForce {
			err := ExecKillIfTerminating(ctx, terminatingPodList)
			if err != nil {
				// not fatal, so we just print it
				ctrl.LoggerFrom(ctx).Error(err, "kill terminating pod failed")
			}
		}
	}
	return nil
}

func (r *MilvusStatusSyncer) UpdateIngressStatus(ctx context.Context, mc *v1beta1.Milvus) error {
	ingress := mc.Spec.GetServiceComponent().Ingress
	if ingress == nil {
		mc.Status.IngressStatus = networkv1.IngressStatus{}
		return nil
	}
	key := client.ObjectKeyFromObject(mc)
	key.Name += "-milvus"
	status, err := getIngressStatus(ctx, r.Client, key)
	if err != nil {
		return errors.Wrap(err, "get ingress status failed")
	}
	mc.Status.IngressStatus = *status
	return nil
}

func getIngressStatus(ctx context.Context, client client.Client, key client.ObjectKey) (*networkv1.IngressStatus, error) {
	ingress := &networkv1.Ingress{}
	err := client.Get(ctx, key, ingress)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return &networkv1.IngressStatus{}, nil
		}
		return nil, err
	}
	return ingress.Status.DeepCopy(), nil
}

func (r *MilvusStatusSyncer) GetMilvusEndpoint(ctx context.Context, mc v1beta1.Milvus) string {
	component := MilvusStandalone
	if mc.Spec.Mode == v1beta1.MilvusModeCluster {
		component = Proxy
	}
	info := MilvusEndpointInfo{
		Namespace:   mc.Namespace,
		Name:        mc.Name,
		ServiceType: component.GetServiceType(mc.Spec),
		Port:        component.GetComponentPort(mc.Spec),
	}
	return GetMilvusEndpoint(ctx, r.logger, r.Client, info)
}

// GetKafkaConfFromCR get kafka config from CR
func GetKafkaConfFromCR(mc v1beta1.Milvus) (*external.CheckKafkaConfig, error) {
	if _, err := parseKafkaSecretRefs(&mc); err != nil {
		return nil, err
	}
	return external.GetKafkaConfFromCR(mc)
}

func (r *MilvusStatusSyncer) GetMsgStreamCondition(
	ctx context.Context, mc v1beta1.Milvus) (v1beta1.MilvusCondition, error) {
	var eps []string
	var getter func() v1beta1.MilvusCondition
	switch mc.Spec.Dep.MsgStreamType {
	case v1beta1.MsgStreamTypePulsar:
		getter = external.NewPulsarConditionGetter(&mc).GetCondition
		eps = mc.Spec.Dep.Pulsar.GetEndpoints()
	case v1beta1.MsgStreamTypeKafka:
		kafkaConf, err := GetKafkaConfFromCR(mc)
		if err != nil {
			return v1beta1.MilvusCondition{
				Type:    v1beta1.MsgStreamReady,
				Status:  corev1.ConditionUnknown,
				Message: err.Error(),
			}, nil
		}
		// the referenced secret takes precedence over the plaintext config
		if mc.Spec.Dep.Kafka.SecretRef != "" {
			kafkaSecret, err := getKafkaSecret(ctx, r.Client, mc)
			if err != nil {
				return v1beta1.MilvusCondition{
					Type:    v1beta1.MsgStreamReady,
					Status:  corev1.ConditionUnknown,
					Message: err.Error(),
				}, nil
			}
			kafkaConf.SASLUsername = kafkaSecret.Username
			kafkaConf.SASLPassword = kafkaSecret.Password
			kafkaConf.CACert = kafkaSecret.CACert
		}
		kafkaConf.SecretReader = kafkaSecretReader(ctx, r.Client)
		kafkaConf.BrokerList = mc.Spec.Dep.Kafka.BrokerList
		getter = wrapKafkaConditonGetter(ctx, r.logger, mc.Spec.Dep.Kafka, *kafkaConf)
		eps = mc.Spec.Dep.Kafka.BrokerList
	case v1beta1.MsgStreamTypeWoodPecker:
		if !mc.Spec.Dep.WoodPecker.External {
			// embedded woodpecker runs inside milvus, assume ok
			return msgStreamReadyCondition, nil
		}
		eps = mc.Spec.Dep.WoodPecker.SeedEndpoints()
		getter = external.NewTCPDialConditionGetter(v1beta1.MsgStreamReady, eps).GetCondition
	default:
		// default built-in mqs, assume ok
		return msgStreamReadyCondition, nil
	}
	return GetCondition(getter, eps), nil
}

// TODO: rename as GetStorageCondition
func (r *MilvusStatusSyncer) GetMinioCondition(
	ctx context.Context, mc v1beta1.Milvus) (v1beta1.MilvusCondition, error) {
	info := StorageConditionInfo{
		Namespace:      mc.Namespace,
		Bucket:         GetMinioBucket(mc.Spec.Conf.Data),
		Storage:        mc.Spec.Dep.Storage,
		UseSSL:         GetMinioSecure(mc.Spec.Conf.Data),
		UseIAM:         GetMinioUseIAM(mc.Spec.Conf.Data),
		IAMEndpoint:    GetMinioIAMEndpoint(mc.Spec.Conf.Data),
		StorageAccount: GetAzureStorageAccount(mc.Spec.Conf.Data),
		UseVirtualHost: ShouldUseVirtualHost(mc.Spec.Conf.Data),
	}
	getter := wrapMinioConditionGetter(ctx, r.logger, r.Client, info)
	probeKey := []string{info.Storage.Endpoint}
	if ssl := info.Storage.SSL; ssl != nil && ssl.Enabled && ssl.CAConfigMapRef != "" {
		// A CA ConfigMap is namespace-scoped. Do not reuse a probe made for
		// another Milvus resource that connects to the same endpoint.
		probeKey = append(probeKey, "storage-ca:"+mc.Namespace+"/"+mc.Name)
	}
	return GetCondition(getter, probeKey), nil
}

func (r *MilvusStatusSyncer) GetEtcdCondition(ctx context.Context, mc v1beta1.Milvus) (v1beta1.MilvusCondition, error) {
	getter := wrapEtcdConditionGetter(ctx, &mc, mc.Spec.Dep.Etcd.Endpoints)
	return GetCondition(getter, mc.Spec.Dep.Etcd.Endpoints), nil
}

type componentsDeployStatusUpdater interface {
	Update(ctx context.Context, mc *v1beta1.Milvus) error
}

type componentsDeployStatusUpdaterImpl struct {
	client.Client
}

func newComponentsDeployStatusUpdaterImpl(c client.Client) componentsDeployStatusUpdater {
	return &componentsDeployStatusUpdaterImpl{Client: c}
}

func (r *componentsDeployStatusUpdaterImpl) Update(ctx context.Context, mc *v1beta1.Milvus) error {
	deployList := &appsv1.DeploymentList{}
	opts := &client.ListOptions{
		Namespace: mc.Namespace,
	}
	opts.LabelSelector = labels.SelectorFromSet(map[string]string{
		AppLabelInstance: mc.GetName(),
		AppLabelName:     "milvus",
	})
	if err := r.List(ctx, deployList, opts); err != nil {
		return errors.Wrap(err, "list deployments failed")
	}
	componentStatuses := make(map[string]v1beta1.ComponentDeployStatus)
	groupStatuses := make(map[string]map[string]v1beta1.ComponentDeployStatus)
	workloadDeployments := makeWorkloadDeploymentMap(*mc, deployList.Items)
	groupedByComponent := make(map[string][]v1beta1.ComponentDeployStatus)
	for _, workload := range GetComponentWorkloadsBySpec(mc.Spec) {
		if componentUsesStatefulSet(*mc, workload) {
			sts, err := getStatefulSetForComponent(ctx, r.Client, *mc, workload)
			if err != nil {
				return errors.Wrapf(err, "get %s statefulset", workload.Name)
			}
			if sts == nil {
				continue
			}
			stsStatus := synthesizeStatefulSetStatus(workload, sts)
			if workload.DeploymentGroup == nil {
				componentStatuses[workload.Name] = stsStatus
				continue
			}
			if groupStatuses[workload.Name] == nil {
				groupStatuses[workload.Name] = make(map[string]v1beta1.ComponentDeployStatus)
			}
			groupStatuses[workload.Name][workload.GetDeploymentGroupName()] = stsStatus
			groupedByComponent[workload.Name] = append(groupedByComponent[workload.Name], stsStatus)
			continue
		}
		status := componentDeployStatus(workload, workloadDeployments[workload.GetStateKey()])
		if workload.DeploymentGroup == nil {
			if workloadDeployments[workload.GetStateKey()] != nil {
				componentStatuses[workload.Name] = status
			}
			continue
		}
		if groupStatuses[workload.Name] == nil {
			groupStatuses[workload.Name] = make(map[string]v1beta1.ComponentDeployStatus)
		}
		groupStatuses[workload.Name][workload.GetDeploymentGroupName()] = status
		groupedByComponent[workload.Name] = append(groupedByComponent[workload.Name], status)
	}
	for component, statuses := range groupedByComponent {
		componentStatuses[component] = aggregateComponentDeployStatuses(statuses)
	}
	mc.Status.ComponentsDeployStatus = componentStatuses
	if len(groupStatuses) == 0 {
		mc.Status.DeploymentGroupsDeployStatus = nil
	} else {
		mc.Status.DeploymentGroupsDeployStatus = groupStatuses
	}
	return nil
}

func componentDeployStatus(component MilvusComponent, deployment *appsv1.Deployment) v1beta1.ComponentDeployStatus {
	if deployment == nil {
		return v1beta1.ComponentDeployStatus{}
	}
	status := v1beta1.ComponentDeployStatus{
		Generation: deployment.Generation,
		Status:     deployment.Status,
	}
	containerIdx := GetContainerIndex(deployment.Spec.Template.Spec.Containers, component.Name)
	if containerIdx >= 0 {
		status.Image = deployment.Spec.Template.Spec.Containers[containerIdx].Image
	}
	return status
}

func aggregateComponentDeployStatuses(statuses []v1beta1.ComponentDeployStatus) v1beta1.ComponentDeployStatus {
	if len(statuses) == 0 {
		return v1beta1.ComponentDeployStatus{}
	}
	ret := v1beta1.ComponentDeployStatus{Image: statuses[0].Image}
	allComplete := true
	allCompleteOrPaused := true
	allAvailable := true
	anyFailed := false
	for _, status := range statuses {
		if status.Generation > ret.Generation {
			ret.Generation = status.Generation
		}
		if status.Image != ret.Image {
			ret.Image = ""
		}
		ret.Status.Replicas += status.Status.Replicas
		ret.Status.UpdatedReplicas += status.Status.UpdatedReplicas
		ret.Status.ReadyReplicas += status.Status.ReadyReplicas
		ret.Status.AvailableReplicas += status.Status.AvailableReplicas
		ret.Status.UnavailableReplicas += status.Status.UnavailableReplicas
		if !DeploymentReady(status.Status) {
			allAvailable = false
		}
		switch status.GetState() {
		case v1beta1.DeploymentComplete:
		case v1beta1.DeploymentPaused:
			allComplete = false
		case v1beta1.DeploymentFailed:
			allComplete = false
			allCompleteOrPaused = false
			anyFailed = true
		default:
			allComplete = false
			allCompleteOrPaused = false
		}
	}
	ret.Status.ObservedGeneration = ret.Generation
	now := metav1.Now()
	condition := appsv1.DeploymentCondition{
		Type:               appsv1.DeploymentProgressing,
		Status:             corev1.ConditionTrue,
		Reason:             "DeploymentGroupsUpdating",
		LastUpdateTime:     now,
		LastTransitionTime: now,
	}
	switch {
	case allComplete:
		condition.Reason = v1beta1.NewReplicaSetAvailableReason
	case allCompleteOrPaused:
		condition.Reason = v1beta1.DeploymentPausedReason
	case anyFailed:
		condition.Status = corev1.ConditionFalse
		condition.Reason = "DeploymentGroupFailed"
	}
	availableStatus := corev1.ConditionFalse
	if allAvailable {
		availableStatus = corev1.ConditionTrue
	}
	ret.Status.Conditions = []appsv1.DeploymentCondition{condition, {
		Type:               appsv1.DeploymentAvailable,
		Status:             availableStatus,
		Reason:             "DeploymentGroupsAggregated",
		LastUpdateTime:     now,
		LastTransitionTime: now,
	}}
	return ret
}

type MilvusHealthStatusInfo struct {
	LastState  v1beta1.MilvusHealthStatus
	IsStopping bool
	IsHealthy  bool
}

func (m MilvusHealthStatusInfo) GetMilvusHealthStatus() v1beta1.MilvusHealthStatus {
	if m.IsStopping {
		return v1beta1.StatusStopped
	}

	if m.IsHealthy {
		return v1beta1.StatusHealthy
	}
	// if !m.IsStopping && !m.IsHealthy
	if m.LastState == v1beta1.StatusHealthy ||
		m.LastState == v1beta1.StatusUnhealthy {
		return v1beta1.StatusUnhealthy
	}

	return v1beta1.StatusPending
}

func GetMilvusUpdatedCondition(m *v1beta1.Milvus) v1beta1.MilvusCondition {
	workloads := GetComponentWorkloadsBySpec(m.Spec)
	var updatingComponent []string
	var isUpdatingImage bool
	for _, workload := range workloads {
		if IsIdleClusterStandalone(m.Spec, workload) {
			continue
		}
		var componentStatus v1beta1.ComponentDeployStatus
		if workload.DeploymentGroup == nil {
			componentStatus = m.Status.ComponentsDeployStatus[workload.Name]
		} else {
			componentStatus = m.Status.DeploymentGroupsDeployStatus[workload.Name][workload.GetDeploymentGroupName()]
		}
		deployState := componentStatus.GetState()
		if deployState != v1beta1.DeploymentComplete && deployState != v1beta1.DeploymentPaused {
			updatingComponent = append(updatingComponent, workload.GetDisplayName())
		} else if v1beta1.Labels().IsComponentRolling(*m, workload.GetStateKey()) {
			updatingComponent = append(updatingComponent, workload.GetDisplayName())
		}
		if m.IsRollingUpdateEnabled() &&
			componentStatus.Image != m.Spec.Com.Image {
			isUpdatingImage = true
		}
	}

	var reason string
	var msg string
	var updated = corev1.ConditionFalse
	switch {
	case isUpdatingImage &&
		m.Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeRollingUpgrade:
		reason = v1beta1.ReasonMilvusUpgradingImage
		msg = fmt.Sprintf("Milvus is performing rolling upgrade pending components[%s]", strings.Join(updatingComponent, ","))
	case isUpdatingImage &&
		m.Spec.Com.ImageUpdateMode == v1beta1.ImageUpdateModeRollingDowngrade:
		reason = v1beta1.ReasonMilvusDowngradingImage
		msg = fmt.Sprintf("{Milvus is performing rolling downgrade, pending components[%s]}", strings.Join(updatingComponent, ","))
	case len(updatingComponent) > 0: // updating
		reason = v1beta1.ReasonMilvusComponentsUpdating
		msg = fmt.Sprintf("Milvus components[%s] are updating", strings.Join(updatingComponent, ","))
	default:
		reason = v1beta1.ReasonMilvusComponentsUpdated
		msg = "Milvus components are all updated"
		updated = corev1.ConditionTrue
	}
	return v1beta1.MilvusCondition{
		Type:    v1beta1.MilvusUpdated,
		Status:  updated,
		Reason:  reason,
		Message: msg,
	}
}
