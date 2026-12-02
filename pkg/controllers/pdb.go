package controllers

import (
	"context"

	"github.com/pkg/errors"
	policyv1 "k8s.io/api/policy/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// ReconcilePDBs reconciles all PodDisruptionBudget resources for the Milvus instance
func (r *MilvusReconciler) ReconcilePDBs(ctx context.Context, mc v1beta1.Milvus) error {
	for _, component := range GetComponentsBySpec(mc.Spec) {
		if err := r.reconcileComponentPDB(ctx, mc, component); err != nil {
			return errors.Wrapf(err, "reconcile PDB for component %s", component.Name)
		}
	}
	return nil
}

func (r *MilvusReconciler) reconcileComponentPDB(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent) error {
	pdbSpec := component.GetPDBSpec(mc.Spec)

	if pdbSpec == nil || isUpgradeStopping(mc) {
		return r.deletePDBIfExists(ctx, mc, component)
	}

	if pdbSpec.MinAvailable != nil && pdbSpec.MaxUnavailable != nil {
		return errors.Errorf("invalid PDB spec for component %s: minAvailable and maxUnavailable cannot both be specified", component.Name)
	}

	return r.createOrUpdatePDB(ctx, mc, component, pdbSpec)
}

// deletePDBIfExists deletes the PDB if it exists and is controlled by this Milvus instance.
// User-managed PDBs are left untouched.
func (r *MilvusReconciler) deletePDBIfExists(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent) error {
	pdbName := component.GetPDBName(mc.Name)
	pdb := &policyv1.PodDisruptionBudget{}

	err := r.Get(ctx, NamespacedName(mc.Namespace, pdbName), pdb)
	if err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return errors.Wrap(err, "get PDB")
	}

	if !metav1.IsControlledBy(pdb, &mc) {
		ctrl.LoggerFrom(ctx).Info("PDB exists but is not controlled by this Milvus instance, skipping deletion", "name", pdbName)
		return nil
	}

	ctrl.LoggerFrom(ctx).Info("Deleting PDB", "name", pdbName)
	if err := r.Delete(ctx, pdb); err != nil {
		return errors.Wrap(err, "delete PDB")
	}
	return nil
}

func (r *MilvusReconciler) createOrUpdatePDB(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent, pdbSpec *v1beta1.PodDisruptionBudgetSpec) error {
	pdbName := component.GetPDBName(mc.Name)
	logger := ctrl.LoggerFrom(ctx)

	desiredPDB, err := r.buildPDB(mc, component, pdbSpec)
	if err != nil {
		return errors.Wrap(err, "build PDB")
	}

	existing := &policyv1.PodDisruptionBudget{}
	err = r.Get(ctx, NamespacedName(mc.Namespace, pdbName), existing)
	if err != nil {
		if kerrors.IsNotFound(err) {
			logger.Info("Creating PDB", "name", pdbName)
			return r.Create(ctx, desiredPDB)
		}
		return errors.Wrap(err, "get PDB")
	}

	if !IsEqual(existing.Spec, desiredPDB.Spec) {
		existing.Spec = desiredPDB.Spec
		logger.Info("Updating PDB", "name", pdbName)
		return r.Update(ctx, existing)
	}

	return nil
}

func (r *MilvusReconciler) buildPDB(mc v1beta1.Milvus, component MilvusComponent, pdbSpec *v1beta1.PodDisruptionBudgetSpec) (*policyv1.PodDisruptionBudget, error) {
	appLabels := NewComponentAppLabels(mc.Name, component.Name)
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      component.GetPDBName(mc.Name),
			Namespace: mc.Namespace,
			Labels:    appLabels,
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable:               pdbSpec.MinAvailable,
			MaxUnavailable:             pdbSpec.MaxUnavailable,
			UnhealthyPodEvictionPolicy: pdbSpec.UnhealthyPodEvictionPolicy,
			Selector: &metav1.LabelSelector{
				MatchLabels: NewComponentAppLabels(mc.Name, component.Name),
			},
		},
	}

	if err := ctrl.SetControllerReference(&mc, pdb, r.Scheme); err != nil {
		return nil, errors.Wrap(err, "set controller reference for PDB")
	}

	return pdb, nil
}
