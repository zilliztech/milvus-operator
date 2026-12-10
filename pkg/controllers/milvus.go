package controllers

import (
	"context"
	"fmt"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/helm"
	"github.com/zilliztech/milvus-operator/pkg/util"
)

func IsSetDefaultDone(mc *v1beta1.Milvus) bool {
	return mc.Status.Status != ""
}

// SetDefaultStatus update status if default not set; return true if updated, return false if not, return err if update failed
func (r *MilvusReconciler) SetDefaultStatus(ctx context.Context, mc *v1beta1.Milvus) error {
	if mc.Status.Status == "" {
		mc.Status.Status = v1beta1.StatusPending
		mc.Status.RollingMode = mc.Spec.Com.RollingMode
		mc.Status.CurrentImage = mc.Spec.Com.Image
		mc.Status.CurrentVersion = mc.Spec.Com.Version
		// metrics
		milvusStatusCollector.WithLabelValues(mc.Namespace, mc.Name).
			Set(MilvusStatusToCode(mc.Status.Status, mc.GetAnnotations()[MaintainingAnnotation] == "true"))

		err := r.Client.Status().Update(ctx, mc)
		return errors.Wrapf(err, "set mc default status[%s/%s] failed", mc.Namespace, mc.Name)
	} else if mc.Status.CurrentImage == "" {
		mc.Status.CurrentImage = mc.Spec.Com.Image
		mc.Status.CurrentVersion = mc.Spec.Com.Version
		err := r.Client.Status().Update(ctx, mc)
		return errors.Wrapf(err, "set mc current image and version[%s/%s] failed", mc.Namespace, mc.Name)
	}
	return nil
}

func (r *MilvusReconciler) ReconcileAll(ctx context.Context, mc v1beta1.Milvus) error {
	// Freeze dependency reconciliation too, before the parallel reconcilers
	// can apply a spec edit made during a sequential storage migration.
	if _, err := sequentialStorageLock(mc); err != nil {
		return err
	}
	reconcilers := []Func{
		r.ReconcileEtcd,
		r.ReconcileMsgStream,
		r.ReconcileMinio,
		r.ReconcileTei,
		r.ReconcileMilvus,
	}
	err := defaultGroupRunner.Run(reconcilers, ctx, mc)
	return errors.Wrap(err, "reconcile milvus")
}

func (r *MilvusReconciler) ReconcileMilvus(ctx context.Context, mc v1beta1.Milvus) error {
	if _, err := sequentialStorageLock(mc); err != nil {
		return err
	}
	// Status sync can clear dependency conditions before workloads observe an
	// upgrade stop. Still reconcile zero replicas and suspend managed HPAs.
	upgradeStopping := isUpgradeStopping(mc) && isMilvusStoppingForReconcile(mc)
	if !IsDependencyReady(mc.Status.Conditions) && !upgradeStopping {
		return nil
	}

	if !isMilvusStoppingForReconcile(mc) {
		if err := r.validateStorageCAForWorkloads(ctx, &mc); err != nil {
			return err
		}
	}
	if err := r.ReconcileConfigMaps(ctx, mc); err != nil {
		return fmt.Errorf("configmap: %w", err)
	}

	comReconcilers := []Func{
		r.ReconcilePVCs,
		r.ReconcileDeployments,
		r.ReconcileHPAs,
		r.ReconcilePDBs,
		r.ReconcileServices,
		r.ReconcileIngress,
		r.ReconcilePodMonitor,
	}
	err := defaultGroupRunner.Run(comReconcilers, ctx, mc)
	return errors.Wrap(err, "reconcile milvus")
}

func (r *MilvusReconciler) batchDeletePVC(ctx context.Context, namespace, labelKey, labelValue string) error {
	pvcList := &corev1.PersistentVolumeClaimList{}
	if err := r.List(ctx, pvcList, &client.ListOptions{
		Namespace: namespace,
		LabelSelector: labels.SelectorFromSet(map[string]string{
			labelKey: labelValue,
		}),
	}); err != nil {
		return err
	}

	for _, pvc := range pvcList.Items {
		if err := r.Delete(ctx, &pvc); err != nil {
			return errors.Wrapf(err, "delete pvc %s/%s failed", namespace, pvc.Name)
		} else {
			r.logger.Info("pvc deleted", "name", pvc.Name, "namespace", pvc.Namespace)
		}
	}
	return nil
}

var Finalize = func(ctx context.Context, r *MilvusReconciler, mc v1beta1.Milvus) error {
	deletingReleases := map[string]bool{}
	if !mc.Spec.Dep.Etcd.External && mc.Spec.Dep.Etcd.InCluster.DeletionPolicy == v1beta1.DeletionPolicyDelete {
		deletingReleases[mc.Name+"-etcd"] = mc.Spec.Dep.Etcd.InCluster.PVCDeletion
	}

	switch mc.Spec.Dep.MsgStreamType {
	case v1beta1.MsgStreamTypeKafka:
		if !mc.Spec.Dep.Kafka.External && mc.Spec.Dep.Kafka.InCluster.DeletionPolicy == v1beta1.DeletionPolicyDelete {
			deletingReleases[mc.Name+"-kafka"] = mc.Spec.Dep.Kafka.InCluster.PVCDeletion
		}
	case v1beta1.MsgStreamTypePulsar:
		if !mc.Spec.Dep.Pulsar.External && mc.Spec.Dep.Pulsar.InCluster.DeletionPolicy == v1beta1.DeletionPolicyDelete {
			deletingReleases[mc.Name+"-pulsar"] = mc.Spec.Dep.Pulsar.InCluster.PVCDeletion
		}
	default:
		builtInMQ := mc.Spec.Dep.GetMilvusBuiltInMQ()
		if builtInMQ == nil {
			break
		}
		// delete data pvc if need
		persist := builtInMQ.Persistence
		if persist.Enabled && persist.PVCDeletion {
			pvcName := getPVCNameByInstName(mc.Name)
			pvc := &corev1.PersistentVolumeClaim{}
			pvc.Namespace = mc.Namespace
			pvc.Name = pvcName
			if err := r.Delete(ctx, pvc); err != nil && !kerrors.IsNotFound(err) {
				return errors.Wrap(err, "delete data pvc failed")
			} else {
				r.logger.Info("pvc deleted", "name", pvc.Name, "namespace", pvc.Namespace)
			}
		}
	}

	if !mc.Spec.Dep.Storage.External && mc.Spec.Dep.Storage.InCluster.DeletionPolicy == v1beta1.DeletionPolicyDelete {
		deletingReleases[mc.Name+"-minio"] = mc.Spec.Dep.Storage.InCluster.PVCDeletion
	}

	if mc.Spec.Dep.Tei.Enabled && mc.Spec.Dep.Tei.InCluster.DeletionPolicy == v1beta1.DeletionPolicyDelete {
		deletingReleases[mc.Name+"-tei"] = mc.Spec.Dep.Tei.InCluster.PVCDeletion
	}

	if len(deletingReleases) > 0 {
		cfg := r.helmReconciler.NewHelmCfg(mc.Namespace)

		errs := []error{}
		for releaseName, deletePVC := range deletingReleases {
			if err := helm.Uninstall(cfg, releaseName); err != nil {
				errs = append(errs, err)
				continue
			}

			if deletePVC {
				// for etcd charts
				err := r.batchDeletePVC(ctx, mc.Namespace, AppLabelInstance, releaseName)
				if err != nil {
					err = errors.Wrapf(err, "delete pvc with label %s=%s failed", AppLabelInstance, releaseName)
					errs = append(errs, err)
					continue
				}
				// for pulsar & minio charts
				err = r.batchDeletePVC(ctx, mc.Namespace, HelmReleaseLabel, releaseName)
				if err != nil {
					err = errors.Wrapf(err, "delete pvc with label %s=%s failed", HelmReleaseLabel, releaseName)
					errs = append(errs, err)
					continue
				}
			}
		}

		if len(errs) > 0 {
			return errors.New(util.JoinErrors(errs))
		}
	}

	return nil
}
