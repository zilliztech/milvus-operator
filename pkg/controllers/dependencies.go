package controllers

import (
	"context"
	"fmt"
	"maps"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/cli"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/disk"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/helm"
	"github.com/zilliztech/milvus-operator/pkg/helm/values"
)

func newDeleteOptionsOnlySts() *metav1.DeleteOptions {
	gracePeriodSeconds := int64(0)
	propagationPolicy := metav1.DeletePropagationOrphan
	return &metav1.DeleteOptions{
		GracePeriodSeconds: &gracePeriodSeconds,
		PropagationPolicy:  &propagationPolicy,
	}
}

//go:generate mockgen -package=controllers -source=dependencies.go -destination=dependencies_mock.go HelmReconciler

const (
	Etcd     = "etcd"
	Minio    = "minio"
	Pulsar   = "pulsar"
	PulsarV3 = "pulsar-v3"
	Kafka    = "kafka"
	Tei      = "tei"
)

// HelmReconciler reconciles Helm releases
type HelmReconciler interface {
	NewHelmCfg(namespace string) *action.Configuration
	Reconcile(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error
	GetValues(namespace, release string) (map[string]interface{}, error)
}

type Chart = string
type Values = map[string]interface{}

// LocalHelmReconciler implements HelmReconciler at local
type LocalHelmReconciler struct {
	helmSettings *cli.EnvSettings
	logger       logr.Logger
	mgr          manager.Manager
	clientset    kubernetes.Interface
}

func MustNewLocalHelmReconciler(helmSettings *cli.EnvSettings, logger logr.Logger, mgr manager.Manager) *LocalHelmReconciler {
	config := mgr.GetConfig()
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		panic(fmt.Sprintf("Failed to create Kubernetes clientset: %v", err))
	}

	return &LocalHelmReconciler{
		helmSettings: helmSettings,
		logger:       logger,
		mgr:          mgr,
		clientset:    clientset,
	}
}

func (l LocalHelmReconciler) NewHelmCfg(namespace string) *action.Configuration {
	cfg := new(action.Configuration)
	helmLogger := func(format string, v ...interface{}) {
		l.logger.Info(fmt.Sprintf(format, v...))
	}

	// cfg.Init will never return err, only panic if bad driver
	_ = cfg.Init(
		getRESTClientGetterFromClient(l.helmSettings, namespace, l.mgr),
		namespace,
		os.Getenv("HELM_DRIVER"),
		helmLogger,
	)

	return cfg
}

func getRESTClientGetterFromClient(env *cli.EnvSettings, namespace string, mgr manager.Manager) genericclioptions.RESTClientGetter {
	return &clientRESTClientGetter{
		namespace:  namespace,
		kubeConfig: env.KubeConfig,
		mgr:        mgr,
	}
}

type clientRESTClientGetter struct {
	namespace  string
	kubeConfig string
	mgr        manager.Manager
}

func (c *clientRESTClientGetter) ToRESTConfig() (*rest.Config, error) {
	// Get the config from the client
	return c.mgr.GetConfig(), nil
}

func (c *clientRESTClientGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	config, err := c.ToRESTConfig()
	if err != nil {
		return nil, err
	}

	return disk.NewCachedDiscoveryClientForConfig(
		config,
		"",
		"",
		45*time.Minute,
	)
}

func (c *clientRESTClientGetter) ToRESTMapper() (meta.RESTMapper, error) {
	discoveryClient, err := c.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}
	return restmapper.NewDeferredDiscoveryRESTMapper(discoveryClient), nil
}

func (c *clientRESTClientGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if c.kubeConfig != "" {
		loadingRules.ExplicitPath = c.kubeConfig
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		loadingRules,
		&clientcmd.ConfigOverrides{
			CurrentContext: "",
			Context: clientcmdapi.Context{
				Namespace: c.namespace,
			},
		})
}

func IsPulsarChartPath(chartPath string) bool {
	return chartPath == helm.GetChartPathByName(values.Pulsar) ||
		chartPath == helm.GetChartPathByName(values.PulsarV3)
}

// Stored only in Helm values to distinguish new installs from legacy releases
// that may retain initialize=true long after their initialization completed.
const pulsarInitializingValue = "milvusOperatorInitializing"

// ReconcileHelm reconciles Helm releases
func (l LocalHelmReconciler) Reconcile(ctx context.Context, request helm.ChartRequest, mc v1beta1.Milvus) error {
	cfg := l.NewHelmCfg(request.Namespace)

	exist, err := helm.ReleaseExist(cfg, request.ReleaseName)
	if err != nil {
		return err
	}

	logger := ctrl.LoggerFrom(ctx)
	if !exist {
		if IsPulsarChartPath(request.Chart) {
			if request.Values == nil {
				request.Values = map[string]interface{}{}
			}
			request.Values["initialize"] = true
			request.Values[pulsarInitializingValue] = true
		}
		logger.Info("helm install values", "values", request.Values)
		return helm.Install(cfg, request)
	}

	vals, err := helm.GetValues(cfg, request.ReleaseName)
	if err != nil {
		return err
	}

	status, err := helm.GetStatus(cfg, request.ReleaseName)
	if err != nil {
		return err
	}

	initialize := false
	initializationComplete := false
	if IsPulsarChartPath(request.Chart) {
		// Both charts render initialization Jobs only on install or when
		// initialize is true. Preserve them across retries, then durably finish
		// initialization once Pulsar is ready. Legacy releases lack our marker:
		// leave them unchanged and never reinitialize them during an upgrade.
		initialize, _ = vals[pulsarInitializingValue].(bool)
		initializationComplete = initialize && IsMilvusConditionTrueByType(mc.Status.Conditions, v1beta1.MsgStreamReady)
		initialize = initialize && !initializationComplete
		vals = maps.Clone(vals)
		delete(vals, "initialize")
		delete(vals, pulsarInitializingValue)
	}

	deepEqual := reflect.DeepEqual(vals, request.Values)
	needUpdate := helm.NeedUpdate(status)
	if deepEqual && !needUpdate && !initializationComplete {
		return nil
	}

	if IsPulsarChartPath(request.Chart) {
		if request.Values == nil {
			request.Values = map[string]interface{}{}
		}
		request.Values["initialize"] = initialize
		request.Values[pulsarInitializingValue] = initialize
	}

	logger.Info("update helm", "namespace", request.Namespace, "release", request.ReleaseName, "needUpdate", needUpdate, "deepEqual", deepEqual)
	if !deepEqual {
		logger.Info("update helm values", "old", vals, "new", request.Values)
	}

	if strings.Contains(request.ReleaseName, Etcd) {
		oldPersistence := vals["persistence"]
		if oldPersistence == nil {
			return fmt.Errorf("old opersistence is nil")
		}
		oldPersistenceMap, ok := oldPersistence.(map[string]interface{})
		if !ok {
			return fmt.Errorf("old persistence is not a map")
		}
		oldSize := oldPersistenceMap["size"]
		if oldSize == nil {
			return fmt.Errorf("old persistence size is nil")
		}
		oldSizeStr, ok := oldSize.(string)
		if !ok {
			return fmt.Errorf("old persistence size is not a string")
		}

		newPersistence := request.Values["persistence"]
		if newPersistence == nil {
			return fmt.Errorf("new persistence is nil")
		}
		newPersistenceMap, ok := newPersistence.(map[string]interface{})
		if !ok {
			return fmt.Errorf("new persistence is not a map")
		}
		newSize := newPersistenceMap["size"]
		if newSize == nil {
			return fmt.Errorf("new persistence size is nil")
		}
		newSizeStr, ok := newSize.(string)
		if !ok {
			return fmt.Errorf("new persistence size is not a string")
		}
		logger.Info("reconcile PVC", "old size:", oldSizeStr, "new size:", newSizeStr, "release", request.ReleaseName)
		if err := l.reconcilePVCs(ctx, request.Namespace, request.ReleaseName, oldSizeStr, newSizeStr, mc); err != nil {
			return err
		}
	}

	return helm.Update(cfg, request)
}

func (l *LocalHelmReconciler) reconcilePVCs(ctx context.Context, namespace, releaseName, oldSize, newSize string, mc v1beta1.Milvus) error {
	logger := ctrl.LoggerFrom(ctx)
	logger.Info("Reconciling PVCs", "namespace", namespace, "release", releaseName, "oldSize", oldSize, "newSize", newSize)

	stsName := releaseName
	newQuantity, err := resource.ParseQuantity(newSize)
	if err != nil {
		return fmt.Errorf("failed to parse new size: %v", err)
	}

	// Create K8sUtil instance for saving/getting objects
	k8sUtil := NewK8sUtil(l.mgr.GetClient())

	// Generate save name for the StatefulSet
	saveName := fmt.Sprintf("%s-old-sts", releaseName)

	// Try to get the current StatefulSet
	currentSts, err := l.clientset.AppsV1().StatefulSets(namespace).Get(ctx, stsName, metav1.GetOptions{})
	if err != nil {
		if kerrors.IsNotFound(err) {
			logger.Info("StatefulSet not found, trying to restore from saved object", "name", stsName)

			// Try to get saved StatefulSet
			savedSts := &appsv1.StatefulSet{}
			key := client.ObjectKey{Name: saveName, Namespace: namespace}
			err = k8sUtil.GetSavedObject(ctx, key, savedSts)
			if err != nil {
				if kerrors.IsNotFound(err) {
					logger.Info("StatefulSet not found and no saved StatefulSet to restore, skipping PVC reconciliation", "saveName", saveName)
					return nil
				}
				return fmt.Errorf("failed to get saved StatefulSet: %v", err)
			}

			// Create new StatefulSet from saved object
			err := l.createNewStatefulSet(ctx, namespace, stsName, savedSts, l.getCurrentStorageSize(savedSts))
			if err != nil {
				return err
			}
			currentSts = savedSts
		} else {
			return fmt.Errorf("failed to get StatefulSet: %v", err)
		}
	}

	// StatefulSet exists, check if storage size needs update
	currentStorageSize := l.getCurrentStorageSize(currentSts)
	if currentStorageSize.Equal(newQuantity) {
		logger.Info("Storage size already updated, nothing to do", "name", stsName, "size", newQuantity.String())
		return nil
	}

	logger.Info("Storage size needs update, performing delete & create procedure",
		"name", stsName,
		"currentSize", currentStorageSize.String(),
		"newSize", newQuantity.String())

	// Update all related PVCs
	for i := 0; i < int(*currentSts.Spec.Replicas); i++ {
		pvcName := fmt.Sprintf("data-%s-%d", releaseName, i)
		pvc, err := l.clientset.CoreV1().PersistentVolumeClaims(namespace).Get(ctx, pvcName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("failed to get PVC %s: %v", pvcName, err)
		}

		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = newQuantity
		_, err = l.clientset.CoreV1().PersistentVolumeClaims(namespace).Update(ctx, pvc, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("failed to update PVC %s: %v", pvcName, err)
		}
		logger.Info("Updated PVC size", "pvc", pvcName, "newSize", newSize)
	}

	if len(currentSts.Spec.VolumeClaimTemplates) > 0 {
		currentSts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] = newQuantity
	}

	err = l.clientset.AppsV1().ControllerRevisions(namespace).Delete(ctx, saveName, metav1.DeleteOptions{})
	if err != nil && !kerrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete controller revision: %v", err)
	}

	// Wait for the ControllerRevision to be deleted
	err = l.waitForControllerRevisionsDeletion(ctx, namespace, saveName)
	if err != nil {
		return fmt.Errorf("failed to wait for StatefulSet deletion: %v", err)
	}

	// Save the new StatefulSet before deletion sts
	err = k8sUtil.SaveObject(ctx, mc, saveName, currentSts)
	if err != nil {
		return fmt.Errorf("failed to save StatefulSet: %v", err)
	}
	logger.Info("StatefulSet saved successfully", "name", stsName, "saveName", saveName)

	// Delete the old StatefulSet
	deleteOptions := newDeleteOptionsOnlySts()
	err = l.clientset.AppsV1().StatefulSets(namespace).Delete(ctx, stsName, *deleteOptions)
	if err != nil {
		return fmt.Errorf("failed to delete StatefulSet: %v", err)
	}
	logger.Info("StatefulSet deleted successfully", "name", stsName)

	// Wait for the StatefulSet to be deleted
	err = l.waitForStatefulSetDeletion(ctx, namespace, stsName)
	if err != nil {
		return fmt.Errorf("failed to wait for StatefulSet deletion: %v", err)
	}

	// Create a new StatefulSet with updated storage size
	return l.createNewStatefulSet(ctx, namespace, stsName, currentSts, newQuantity)
}

func (l *LocalHelmReconciler) createNewStatefulSet(ctx context.Context, namespace, name string, templateSts *appsv1.StatefulSet, newQuantity resource.Quantity) error {
	newSts := templateSts.DeepCopy()
	newSts.ResourceVersion = ""
	newSts.Status = appsv1.StatefulSetStatus{}
	// Update storage size in VolumeClaimTemplates
	for i := range newSts.Spec.VolumeClaimTemplates {
		newSts.Spec.VolumeClaimTemplates[i].Spec.Resources.Requests[corev1.ResourceStorage] = newQuantity
	}

	_, err := l.clientset.AppsV1().StatefulSets(namespace).Create(ctx, newSts, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("failed to create new StatefulSet: %v", err)
	}

	ctrl.LoggerFrom(ctx).Info("New StatefulSet created successfully", "name", name, "storageSize", newQuantity.String())
	return nil
}

func (l *LocalHelmReconciler) getCurrentStorageSize(sts *appsv1.StatefulSet) resource.Quantity {
	if len(sts.Spec.VolumeClaimTemplates) > 0 {
		if storageRequest, exists := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]; exists {
			return storageRequest
		}
	}
	// Return zero quantity if no storage found
	return resource.Quantity{}
}

func (l *LocalHelmReconciler) waitForControllerRevisionsDeletion(ctx context.Context, namespace, name string) error {
	for {
		_, err := l.clientset.AppsV1().ControllerRevisions(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("context cancelled while waiting for ControllerRevision deletion")
		case <-time.After(5 * time.Second):
			// Continue waiting
		}
	}
}

func (l *LocalHelmReconciler) waitForStatefulSetDeletion(ctx context.Context, namespace, name string) error {
	for {
		_, err := l.clientset.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("context cancelled while waiting for StatefulSet deletion")
		case <-time.After(5 * time.Second):
			// Continue waiting
		}
	}
}

func (l *LocalHelmReconciler) GetValues(namespace, release string) (map[string]interface{}, error) {
	cfg := l.NewHelmCfg(namespace)
	exist, err := helm.ReleaseExist(cfg, release)
	if err != nil {
		return nil, err
	}
	if !exist {
		return map[string]interface{}{}, nil
	}
	return helm.GetValues(cfg, release)
}

func (r *MilvusReconciler) ReconcileEtcd(ctx context.Context, mc v1beta1.Milvus) error {
	if mc.Spec.Dep.Etcd.External {
		return nil
	}

	// Ensure ChartVersion is populated (only fills if empty)
	if err := r.ensureEtcdChartVersion(ctx, &mc); err != nil {
		return err
	}

	request := helm.GetChartRequest(mc, values.DependencyKindEtcd, Etcd)
	return r.helmReconciler.Reconcile(ctx, request, mc)
}

// ensureEtcdChartVersion ensures ChartVersion is set in the CR.
// If already set, it returns immediately.
// If not set, it detects from existing helm release (v6 or v8 based on major version),
// or defaults to v8 for new deployments. The detected version is persisted to the CR.
func (r *MilvusReconciler) ensureEtcdChartVersion(ctx context.Context, mc *v1beta1.Milvus) error {
	if mc.Spec.Dep.Etcd.InCluster == nil {
		return errors.New("etcd inCluster config is required when etcd is not external")
	}

	// If ChartVersion is already set, no need to detect
	if mc.Spec.Dep.Etcd.InCluster.ChartVersion != "" {
		return nil
	}

	// ChartVersion is empty, need to detect from actual Helm release
	releaseName := mc.Name + "-etcd"
	helmCfg := r.helmReconciler.NewHelmCfg(mc.Namespace)

	exist, err := helm.ReleaseExist(helmCfg, releaseName)
	if err != nil {
		return err
	}

	var detectedVersion values.ChartVersion
	if !exist {
		// No existing release, will use default v8
		detectedVersion = values.ChartVersionEtcdV8
	} else {
		// Get release info to determine chart version
		chartVersionStr, err := helm.GetChartVersion(helmCfg, releaseName)
		if err != nil {
			return errors.Wrapf(err, "failed to get etcd chart version from helm release %s", releaseName)
		}

		// Parse semantic version
		ver, err := semver.ParseTolerant(chartVersionStr)
		if err != nil {
			return errors.Wrapf(err, "failed to parse etcd chart version %s as semantic version", chartVersionStr)
		}

		// Determine version based on major version
		switch ver.Major {
		case 6:
			detectedVersion = values.ChartVersionEtcdV6
		case 8:
			detectedVersion = values.ChartVersionEtcdV8
		default:
			return errors.Errorf("unsupported etcd chart version %s, only major version 6 or 8 are supported", chartVersionStr)
		}
	}

	// Update the CR with detected version
	mc.Spec.Dep.Etcd.InCluster.ChartVersion = detectedVersion
	if err := r.Update(ctx, mc); err != nil {
		return err
	}

	ctrl.LoggerFrom(ctx).Info("etcd ChartVersion detected and set",
		"chartVersion", detectedVersion,
		"releaseName", releaseName)

	return nil
}

func (r *MilvusReconciler) ReconcileMsgStream(ctx context.Context, mc v1beta1.Milvus) error {
	switch mc.Spec.Dep.MsgStreamType {
	case v1beta1.MsgStreamTypeKafka:
		return r.ReconcileKafka(ctx, mc)
	case v1beta1.MsgStreamTypePulsar:
		return r.ReconcilePulsar(ctx, mc)
	default:
		// built in mq or custom mq, do nothing
		return nil
	}
}

func (r *MilvusReconciler) ReconcileKafka(ctx context.Context, mc v1beta1.Milvus) error {
	if mc.Spec.Dep.Kafka.External {
		return nil
	}
	request := helm.GetChartRequest(mc, values.DependencyKindKafka, Kafka)

	return r.helmReconciler.Reconcile(ctx, request, mc)
}

func (r *MilvusReconciler) ReconcilePulsar(ctx context.Context, mc v1beta1.Milvus) error {
	if mc.Spec.Dep.Pulsar.External {
		return nil
	}
	request := helm.GetChartRequest(mc, values.DependencyKindPulsar, Pulsar)

	return r.helmReconciler.Reconcile(ctx, request, mc)
}

func (r *MilvusReconciler) ReconcileMinio(ctx context.Context, mc v1beta1.Milvus) error {
	if mc.Spec.Dep.Storage.External {
		return nil
	}
	request := helm.GetChartRequest(mc, values.DependencyKindStorage, Minio)
	// Existing MinIO releases require an explicit data migration. Do not replace
	// their StatefulSets/PVCs as a side effect of upgrading the operator.
	helmCfg := r.helmReconciler.NewHelmCfg(mc.Namespace)
	exists, err := helm.ReleaseExist(helmCfg, request.ReleaseName)
	if err != nil {
		return err
	}
	if exists {
		version, err := helm.GetChartVersion(helmCfg, request.ReleaseName)
		if err != nil {
			return err
		}
		if strings.HasPrefix(version, "8.") {
			request.Chart = helm.GetChartPathByName(Minio)
			request.Values = mc.Spec.Dep.Storage.InCluster.Values.Data
		}
	}

	return r.helmReconciler.Reconcile(ctx, request, mc)
}

func (r *MilvusReconciler) ReconcileTei(ctx context.Context, mc v1beta1.Milvus) error {
	if !mc.Spec.Dep.Tei.Enabled {
		return nil
	}
	request := helm.GetChartRequest(mc, values.DependencyKindTei, Tei)

	return r.helmReconciler.Reconcile(ctx, request, mc)
}
