/*
Copyright 2021.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	pkgErr "github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlbuilder "sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	milvusv1beta1 "github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/config"
)

const (
	MilvusFinalizerName         = "milvus.milvus.io/finalizer"
	ForegroundDeletionFinalizer = "foregroundDeletion"
	PauseReconcileAnnotation    = "milvus.io/pause-reconcile"
	MaintainingAnnotation       = "milvus.io/maintaining"
)

// MilvusReconciler reconciles a Milvus object
type MilvusReconciler struct {
	client.Client
	Scheme         *runtime.Scheme
	logger         logr.Logger
	helmReconciler HelmReconciler
	statusSyncer   MilvusStatusSyncerInterface
	deployCtrl     DeployController
	record         record.EventRecorder
}

//+kubebuilder:rbac:groups=milvus.io,resources=milvuses,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=milvus.io,resources=milvuses/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=milvus.io,resources=milvuses/finalizers,verbs=update
//+kubebuilder:rbac:groups=apps,resources=deployments;replicasets;statefulsets;controllerrevisions,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=pods;pods/exec;configmaps;serviceaccounts;secrets;services;persistentvolumeclaims;persistentvolumes,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="",resources=events,verbs=create;patch
//+kubebuilder:rbac:groups="policy",resources=poddisruptionbudgets;podsecuritypolicies,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="rbac.authorization.k8s.io",resources=roles;rolebindings;clusterroles;clusterrolebindings,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="networking.k8s.io",resources=ingresses,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="monitoring.coreos.com",resources=servicemonitors;podmonitors,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="autoscaling",resources=horizontalpodautoscalers,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups="apiextensions.k8s.io",resources=customresourcedefinitions,verbs=list;get;watch
//+kubebuilder:rbac:groups="storage.k8s.io",resources=storageclasses,verbs=get;list;watch

// below wrong statements are introduced by pulsar helm chart. we have to keep them before pulsar fixes.
//+kubebuilder:rbac:groups="";extensions;apps,resources=statefulsets;deployments;pods;secrets;services;ingresses,verbs=get;list;watch;create;update;patch;delete

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.8.3/pkg/reconcile
func (r *MilvusReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.statusSyncer.RunIfNot()
	globalCommonInfo.InitIfNot(r.Client)
	logger := ctrl.LoggerFrom(ctx)
	ctx = ctrl.LoggerInto(ctx, logger)
	if !config.IsDebug() {
		defer func() {
			if err := recover(); err != nil {
				logger.Error(err.(error), "reconcile panic captured")
			}
		}()
	}

	milvus := &milvusv1beta1.Milvus{}
	if err := r.Get(ctx, req.NamespacedName, milvus); err != nil {
		if errors.IsNotFound(err) {
			// The resource may have be deleted after reconcile request coming in
			// Reconcile is done
			return ctrl.Result{}, nil
		}

		return ctrl.Result{}, fmt.Errorf("error get milvus : %w", err)
	}

	// Finalize
	if milvus.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(milvus, MilvusFinalizerName) {
			controllerutil.AddFinalizer(milvus, MilvusFinalizerName)
			err := r.Update(ctx, milvus)
			if err != nil {
				return ctrl.Result{}, err
			}
		}
	} else {
		if milvus.Status.Status != milvusv1beta1.StatusDeleting {
			logger.Info("deleting milvus")
			milvus.Status.Status = milvusv1beta1.StatusDeleting
			if err := r.Status().Update(ctx, milvus); err != nil {
				return ctrl.Result{}, err
			}
		}

		stopped, err := CheckMilvusStopped(ctx, r.Client, *milvus)
		if !stopped || err != nil {
			if err != nil {
				logger.Error(err, "deleting milvus: check milvus stopped failed")
			} else {
				if !controllerutil.ContainsFinalizer(milvus, ForegroundDeletionFinalizer) {
					// delete self again with foreground deletion
					logger.Info("change background delete to foreground")
					if err := r.Delete(ctx, milvus, client.PropagationPolicy(metav1.DeletePropagationForeground)); err != nil {
						return ctrl.Result{}, err
					}
				}
				logger.Info("deleting milvus: not all pod stopped, requeue")
			}
			return ctrl.Result{RequeueAfter: unhealthySyncInterval}, err
		}

		if controllerutil.ContainsFinalizer(milvus, MilvusFinalizerName) {
			logger.Info("finalizing milvus")
			if err := Finalize(ctx, r, *milvus); err != nil {
				return ctrl.Result{}, err
			}
			// metrics
			logger.Info("deleted milvus")
			milvusStatusCollector.DeleteLabelValues(milvus.Namespace, milvus.Name)
			controllerutil.RemoveFinalizer(milvus, MilvusFinalizerName)
			err := r.Update(ctx, milvus)
			return ctrl.Result{}, err
		}
		// Stop reconciliation as the item is being deleted
		return ctrl.Result{RequeueAfter: unhealthySyncInterval}, nil
	}

	err := r.VerifyCR(ctx, milvus)
	if err != nil {
		return ctrl.Result{}, pkgErr.Wrap(err, "verify cr")
	}

	old := milvus.DeepCopy()
	milvus.Default()

	if milvus.GetAnnotations()[PauseReconcileAnnotation] == "true" {
		return ctrl.Result{}, nil
	}

	if !IsEqual(old.Spec, milvus.Spec) {
		diff, _ := diffObject(old, milvus)
		logger.Info("SetDefault: " + string(diff))
		err := r.Update(ctx, milvus)
		if err != nil {
			return ctrl.Result{}, err
		}
	}

	err = r.ReconcileLegacyValues(ctx, old, milvus)
	if err != nil {
		return ctrl.Result{}, err
	}

	err = r.SetDefaultStatus(ctx, milvus)
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.SyncKafkaSaslCheckSum(ctx, milvus); err != nil {
		return ctrl.Result{}, pkgErr.Wrap(err, "sync kafka sasl checksum")
	}

	if err := r.ReconcileAll(ctx, *milvus); err != nil {
		if pkgErr.Is(err, ErrRequeue) {
			logger.Info("requeue", "err", err.Error())
			return ctrl.Result{RequeueAfter: unhealthySyncInterval / 2}, nil
		}
		logger.Info("reconcileAll", "err", err.Error())
		return ctrl.Result{}, err
	}

	// not check dependency, to avoid blocking too long
	if err := r.statusSyncer.UpdateStatusForNewGeneration(ctx, milvus, false); err != nil {
		return ctrl.Result{}, err
	}
	// metrics
	milvusStatusCollector.WithLabelValues(milvus.Namespace, milvus.Name).
		Set(MilvusStatusToCode(milvus.Status.Status, milvus.GetAnnotations()[MaintainingAnnotation] == "true"))

	return ctrl.Result{}, nil
}

func (r *MilvusReconciler) VerifyCR(ctx context.Context, milvus *milvusv1beta1.Milvus) error {
	if milvus.Status.ObservedGeneration >= milvus.Generation {
		// already verified
		return nil
	}
	err := milvus.Spec.Com.Probes.AsObject(&milvusv1beta1.Probes{})
	if err != nil {
		return pkgErr.Wrap(err, "verify custom probes")
	}
	for i, volume := range milvus.Spec.Com.Volumes {
		err := volume.AsObject(&corev1.Volume{})
		if err != nil {
			return pkgErr.Wrapf(err, "verify custom volume %d", i)
		}
	}
	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *MilvusReconciler) SetupWithManager(mgr ctrl.Manager) error {
	builder := ctrl.NewControllerManagedBy(mgr).
		For(&milvusv1beta1.Milvus{}).
		Owns(&appsv1.Deployment{}, ctrlbuilder.WithPredicates(rolloutDeploymentDeletionPredicate())).
		// reconcile when a secret referenced by the milvus spec changes
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.mapSecretToMilvusRequests),
			ctrlbuilder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		// For(&milvusv1alpha1.MilvusCluster{}).
		// Owns(&corev1.ConfigMap{}).
		// Owns(&corev1.Service{}).
		// WithEventFilter(&MilvusPredicate{}).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: config.MaxConcurrentReconcile,
		})

	/* if config.IsDebug() {
		builder.WithEventFilter(DebugPredicate())
	} */

	// Register the PDB watch only if the API is served. A missing informer
	// would prevent the controller from starting on older clusters.
	pdbGVK := policyv1.SchemeGroupVersion.WithKind("PodDisruptionBudget")
	if _, err := mgr.GetRESTMapper().RESTMapping(pdbGVK.GroupKind(), pdbGVK.Version); err == nil {
		builder.Owns(&policyv1.PodDisruptionBudget{}, ctrlbuilder.WithPredicates(pdbEventPredicate()))
	} else if !meta.IsNoMatchError(err) {
		return pkgErr.Wrap(err, "discover policy/v1 PDBs")
	}

	return builder.Complete(r)
}

// pdbEventPredicate triggers reconciliation when an owned PodDisruptionBudget is
// deleted or its spec (generation) changes, ignoring status-only updates from
// Kubernetes' disruption controller.
func pdbEventPredicate() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return true },
		UpdateFunc: func(e event.UpdateEvent) bool {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				return false
			}
			return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration()
		},
	}
}

// A standby deletion does not necessarily change the status of its Milvus owner.
func rolloutDeploymentDeletionPredicate() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		UpdateFunc:  func(event.UpdateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		DeleteFunc: func(e event.DeleteEvent) bool {
			deployment, ok := e.Object.(*appsv1.Deployment)
			if !ok || deployment == nil {
				return false
			}
			groupID := milvusv1beta1.Labels().GetLabelGroupID(deployment.Labels[AppLabelComponent], deployment)
			return groupID == "0" || groupID == "1"
		},
	}
}

// mapSecretToMilvusRequests returns the milvus instances that reference the secret
func (r *MilvusReconciler) mapSecretToMilvusRequests(ctx context.Context, obj client.Object) []ctrl.Request {
	milvusList := &milvusv1beta1.MilvusList{}
	if err := r.List(ctx, milvusList, client.InNamespace(obj.GetNamespace())); err != nil {
		predicateLog.Error(err, "list milvus for secret", "secret", obj.GetName(), "namespace", obj.GetNamespace())
		return nil
	}

	var requests []ctrl.Request
	for i := range milvusList.Items {
		milvus := &milvusList.Items[i]
		if !milvusReferencesSecret(milvus, obj.GetName()) {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(milvus)})
	}
	return requests
}

func milvusReferencesSecret(milvus *milvusv1beta1.Milvus, secretName string) bool {
	if storage := milvus.Spec.Dep.Storage; storage.External && storage.SecretRef == secretName {
		return true
	}
	if milvus.Spec.Dep.MsgStreamType != milvusv1beta1.MsgStreamTypeKafka {
		return false
	}
	if milvus.Spec.Dep.Kafka.SecretRef == secretName {
		return true
	}
	refs, err := parseKafkaSecretRefs(milvus)
	if err != nil {
		return false
	}
	for _, ref := range refs.all() {
		if ref != nil && ref.Name == secretName {
			return true
		}
	}
	return false
}

var predicateLog = logf.Log.WithName("predicates").WithName("Milvus")

type MilvusPredicate struct {
	predicate.Funcs
}

func (*MilvusPredicate) Create(e event.CreateEvent) bool {
	if _, ok := e.Object.(*milvusv1beta1.Milvus); !ok {
		return false
	}

	return true
}

func (*MilvusPredicate) Update(e event.UpdateEvent) bool {
	if IsEqual(e.ObjectOld, e.ObjectNew) {
		obj := fmt.Sprintf("%s/%s", e.ObjectNew.GetNamespace(), e.ObjectNew.GetName())
		predicateLog.Info("Update Equal", "obj", obj, "kind", e.ObjectNew.GetObjectKind())
		return false
	}

	return true
}

func (r *MilvusReconciler) ReconcileLegacyValues(ctx context.Context, old, milvus *milvusv1beta1.Milvus) error {
	if !milvus.LegacyNeedSyncValues() {
		return nil
	}

	err := r.syncLegacyValues(ctx, milvus)
	if err != nil {
		return err
	}
	diff, _ := diffObject(old, milvus)
	ctrl.LoggerFrom(ctx).Info("SyncValues: " + string(diff))
	err = r.Update(ctx, milvus)
	return err
}

func (r *MilvusReconciler) syncLegacyValues(ctx context.Context, m *milvusv1beta1.Milvus) error {
	// sync etcd
	if !m.Spec.Dep.Etcd.External {
		releaseValues, err := r.helmReconciler.GetValues(m.Namespace, m.Name+"-etcd")
		if err != nil {
			return err
		}
		m.Spec.Dep.Etcd.InCluster.Values.Data = releaseValues
	}

	// sync mq
	switch m.Spec.Dep.MsgStreamType {
	case milvusv1beta1.MsgStreamTypePulsar:
		if !m.Spec.Dep.Pulsar.External {
			releaseValues, err := r.helmReconciler.GetValues(m.Namespace, m.Name+"-pulsar")
			if err != nil {
				return err
			}
			m.Spec.Dep.Pulsar.InCluster.Values.Data = releaseValues
		}
	case milvusv1beta1.MsgStreamTypeKafka:
		if !m.Spec.Dep.Kafka.External {
			releaseValues, err := r.helmReconciler.GetValues(m.Namespace, m.Name+"-kafka")
			if err != nil {
				return err
			}
			m.Spec.Dep.Kafka.InCluster.Values.Data = releaseValues
		}
	}

	// sync minio
	if !m.Spec.Dep.Storage.External {
		releaseValues, err := r.helmReconciler.GetValues(m.Namespace, m.Name+"-minio")
		if err != nil {
			return err
		}
		m.Spec.Dep.Storage.InCluster.Values.Data = releaseValues
	}

	m.SetLegacySynced()
	return nil
}
