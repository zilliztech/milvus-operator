package controllers

import (
	"context"

	"github.com/pkg/errors"
	policyv1 "k8s.io/api/policy/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
	"github.com/zilliztech/milvus-operator/pkg/util"
)

type desiredComponentPDB struct {
	component MilvusComponent
	spec      *v1beta1.PodDisruptionBudgetSpec
}

// ReconcilePDBs reconciles all PodDisruptionBudget resources for the Milvus instance.
// It computes the full desired set first, cleans up stale operator-controlled PDBs
// independently, and aggregates per-component errors so a conflict on one component
// does not block cleanup or reconciliation of other components.
func (r *MilvusReconciler) ReconcilePDBs(ctx context.Context, mc v1beta1.Milvus) error {
	desiredPDBs := make(map[string]desiredComponentPDB)
	var errs []error
	if !isUpgradeStopping(mc) {
		for _, component := range GetComponentsBySpec(mc.Spec) {
			pdbSpec, err := component.GetPDBSpec(mc.Spec)
			if err != nil {
				errs = append(errs, errors.Wrapf(err, "reconcile PDB for component %s: invalid PDB spec", component.Name))
				continue
			}
			if pdbSpec == nil {
				continue
			}
			desiredPDBs[component.GetPDBName(mc.Name)] = desiredComponentPDB{
				component: component,
				spec:      pdbSpec,
			}
		}
	}

	pdbList := &policyv1.PodDisruptionBudgetList{}
	if err := r.List(ctx, pdbList, client.InNamespace(mc.Namespace)); err != nil {
		// Clusters older than Kubernetes 1.21 do not serve policy/v1. An
		// instance without an operator-managed PDB can still reconcile.
		if meta.IsNoMatchError(err) && len(desiredPDBs) == 0 && len(errs) == 0 {
			return nil
		}
		return errors.Wrap(err, "list policy/v1 PDBs")
	}

	if err := r.cleanupStalePDBs(ctx, mc, pdbList.Items, desiredPDBs); err != nil {
		errs = append(errs, err)
	}

	for _, item := range desiredPDBs {
		if (item.spec.MinAvailable == nil) == (item.spec.MaxUnavailable == nil) {
			errs = append(errs, errors.Errorf("reconcile PDB for component %s: invalid PDB spec: exactly one of minAvailable or maxUnavailable must be specified", item.component.Name))
			continue
		}
		if err := r.createOrUpdatePDB(ctx, mc, item.component, item.spec, pdbList.Items); err != nil {
			errs = append(errs, errors.Wrapf(err, "reconcile PDB for component %s", item.component.Name))
		}
	}

	if len(errs) > 0 {
		return errors.New(util.JoinErrors(errs))
	}
	return nil
}

// cleanupStalePDBs deletes operator-controlled PDBs belonging to this Milvus instance
// that are no longer desired (e.g., PDB config removed, component disabled/removed from
// active topology, or upgrade stopping). User-managed PDBs are left untouched.
func (r *MilvusReconciler) cleanupStalePDBs(
	ctx context.Context,
	mc v1beta1.Milvus,
	namespacePDBs []policyv1.PodDisruptionBudget,
	desiredPDBs map[string]desiredComponentPDB,
) error {
	logger := ctrl.LoggerFrom(ctx)
	var errs []error
	for i := range namespacePDBs {
		pdb := &namespacePDBs[i]
		if !metav1.IsControlledBy(pdb, &mc) {
			continue
		}
		if _, wanted := desiredPDBs[pdb.Name]; wanted {
			continue
		}
		logger.Info("Deleting stale PDB", "name", pdb.Name)
		if err := r.Delete(ctx, pdb); err != nil && !kerrors.IsNotFound(err) {
			errs = append(errs, errors.Wrapf(err, "delete PDB %s", pdb.Name))
		}
	}
	if len(errs) > 0 {
		return errors.New(util.JoinErrors(errs))
	}
	return nil
}

// findConflictingExternalPDB returns the name of any user-managed (non-controlled)
// PDB in the namespace whose selector matches the component's pods. Kubernetes rejects
// evictions for pods matched by more than one PDB.
func findConflictingExternalPDB(
	mc v1beta1.Milvus,
	component MilvusComponent,
	namespacePDBs []policyv1.PodDisruptionBudget,
) string {
	podLabels := labels.Set(NewComponentAppLabels(mc.Name, component.Name))
	for i := range namespacePDBs {
		pdb := &namespacePDBs[i]
		if metav1.IsControlledBy(pdb, &mc) {
			continue
		}
		if pdb.Spec.Selector == nil {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(pdb.Spec.Selector)
		if err != nil {
			continue
		}
		if sel.Matches(podLabels) {
			return pdb.Name
		}
	}
	return ""
}

func (r *MilvusReconciler) createOrUpdatePDB(
	ctx context.Context,
	mc v1beta1.Milvus,
	component MilvusComponent,
	pdbSpec *v1beta1.PodDisruptionBudgetSpec,
	namespacePDBs []policyv1.PodDisruptionBudget,
) error {
	pdbName := component.GetPDBName(mc.Name)
	logger := ctrl.LoggerFrom(ctx)

	if conflictName := findConflictingExternalPDB(mc, component, namespacePDBs); conflictName != "" {
		return errors.Errorf(
			"PDB %s/%s already matches component %s pods and is not controlled by Milvus %s; delete or narrow the existing PDB before enabling operator-managed podDisruptionBudget",
			mc.Namespace, conflictName, component.Name, mc.Name,
		)
	}

	desiredPDB, err := r.buildPDB(mc, component, pdbSpec)
	if err != nil {
		return errors.Wrap(err, "build PDB")
	}

	existing := &policyv1.PodDisruptionBudget{}
	err = r.Get(ctx, NamespacedName(mc.Namespace, pdbName), existing)
	if err != nil {
		if kerrors.IsNotFound(err) {
			logger.Info("Creating PDB", "name", pdbName)
			if err := r.Create(ctx, desiredPDB); err != nil {
				return err
			}
			if pdbSpec.UnhealthyPodEvictionPolicy != nil && desiredPDB.Spec.UnhealthyPodEvictionPolicy == nil {
				return errors.Errorf(
					"PDB %s/%s: apiserver dropped unhealthyPodEvictionPolicy %q (requires Kubernetes >= 1.27 or PDBUnhealthyPodEvictionPolicy feature gate)",
					mc.Namespace, pdbName, *pdbSpec.UnhealthyPodEvictionPolicy,
				)
			}
			return nil
		}
		return errors.Wrap(err, "get PDB")
	}

	if !metav1.IsControlledBy(existing, &mc) {
		return errors.Errorf("PDB %s/%s already exists and is not controlled by Milvus %s", mc.Namespace, pdbName, mc.Name)
	}

	if !IsEqual(existing.Spec, desiredPDB.Spec) {
		existing.Spec = desiredPDB.Spec
		logger.Info("Updating PDB", "name", pdbName)
		if err := r.Update(ctx, existing); err != nil {
			return err
		}
		if pdbSpec.UnhealthyPodEvictionPolicy != nil && existing.Spec.UnhealthyPodEvictionPolicy == nil {
			return errors.Errorf(
				"PDB %s/%s: apiserver dropped unhealthyPodEvictionPolicy %q (requires Kubernetes >= 1.27 or PDBUnhealthyPodEvictionPolicy feature gate)",
				mc.Namespace, pdbName, *pdbSpec.UnhealthyPodEvictionPolicy,
			)
		}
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
