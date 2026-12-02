package controllers

import (
	"context"

	"github.com/pkg/errors"
	policyv1 "k8s.io/api/policy/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

// ReconcilePDBs reconciles all PodDisruptionBudget resources for the Milvus instance
func (r *MilvusReconciler) ReconcilePDBs(ctx context.Context, mc v1beta1.Milvus) error {
	desiredPDBs := make(map[string]struct{})
	if !isUpgradeStopping(mc) {
		for _, component := range GetComponentsBySpec(mc.Spec) {
			pdbSpec := component.GetPDBSpec(mc.Spec)
			if pdbSpec == nil {
				continue
			}
			if pdbSpec.MinAvailable != nil && pdbSpec.MaxUnavailable != nil {
				return errors.Errorf("reconcile PDB for component %s: invalid PDB spec: minAvailable and maxUnavailable cannot both be specified", component.Name)
			}
			if err := r.createOrUpdatePDB(ctx, mc, component, pdbSpec); err != nil {
				return errors.Wrapf(err, "reconcile PDB for component %s", component.Name)
			}
			desiredPDBs[component.GetPDBName(mc.Name)] = struct{}{}
		}
	}

	return r.cleanupStalePDBs(ctx, mc, desiredPDBs)
}

// cleanupStalePDBs deletes operator-controlled PDBs belonging to this Milvus instance
// that are no longer desired (e.g., PDB config removed, component disabled/removed from
// active topology, or upgrade stopping). User-managed PDBs are left untouched.
func (r *MilvusReconciler) cleanupStalePDBs(ctx context.Context, mc v1beta1.Milvus, desiredPDBs map[string]struct{}) error {
	pdbList := &policyv1.PodDisruptionBudgetList{}
	if err := r.List(ctx, pdbList, &client.ListOptions{
		Namespace:     mc.Namespace,
		LabelSelector: labels.SelectorFromSet(NewAppLabels(mc.Name)),
	}); err != nil {
		return errors.Wrap(err, "list PDBs")
	}

	logger := ctrl.LoggerFrom(ctx)
	for i := range pdbList.Items {
		pdb := &pdbList.Items[i]
		if _, wanted := desiredPDBs[pdb.Name]; wanted {
			continue
		}
		if !metav1.IsControlledBy(pdb, &mc) {
			logger.Info("PDB exists but is not controlled by this Milvus instance, skipping deletion", "name", pdb.Name)
			continue
		}
		logger.Info("Deleting stale PDB", "name", pdb.Name)
		if err := r.Delete(ctx, pdb); err != nil && !kerrors.IsNotFound(err) {
			return errors.Wrapf(err, "delete PDB %s", pdb.Name)
		}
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

	if !metav1.IsControlledBy(existing, &mc) {
		return errors.Errorf("PDB %s/%s already exists and is not controlled by Milvus %s", mc.Namespace, pdbName, mc.Name)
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
