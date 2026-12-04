package controllers

import (
	"context"

	"github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/zilliztech/milvus-operator/apis/milvus.io/v1beta1"
)

//go:generate mockgen -package=controllers -source=deploy_ctrl.go -destination=./deploy_ctrl_mock.go DeployController,DeployControllerBiz,DeployModeChanger

// DeployController controls milvus deployments
type DeployController interface {
	Reconcile(context.Context, v1beta1.Milvus, MilvusComponent) error
}

var _ DeployController = &DeployControllerImpl{}

// DeployControllerImpl is the implementation of DeployController
type DeployControllerImpl struct {
	bizFactory               DeployControllerBizFactory
	oneDeployModeController  DeployController
	rollingModeStatusUpdater RollingModeStatusUpdater
}

// NewDeployController returns a DeployController
func NewDeployController(
	bizFactory DeployControllerBizFactory,
	oneDeployModeController DeployController,
	rollingModeStatusUpdater RollingModeStatusUpdater) *DeployControllerImpl {
	return &DeployControllerImpl{
		bizFactory:               bizFactory,
		oneDeployModeController:  oneDeployModeController,
		rollingModeStatusUpdater: rollingModeStatusUpdater,
	}
}

func (c *DeployControllerImpl) Reconcile(ctx context.Context, mc v1beta1.Milvus, component MilvusComponent) error {
	logger := ctrl.LoggerFrom(ctx).WithName("deploy-ctrl").WithValues("component", component.Name)
	err := c.rollingModeStatusUpdater.Update(ctx, &mc)
	if err != nil {
		return errors.Wrap(err, "update milvus rolling mode status")
	}
	biz := c.bizFactory.GetBiz(component)
	deployMode, err := biz.CheckDeployMode(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "check deploy mode")
	}
	switch deployMode {
	case v1beta1.OneDeployMode:
		isUpdating, err := biz.IsUpdating(ctx, mc)
		if err != nil {
			return errors.Wrap(err, "check if updating")
		}
		if isUpdating {
			logger.Info("one deployment mode, still updating")
			//  fallback to one deployment mode controller
			return c.oneDeployModeController.Reconcile(ctx, mc, component)
		}

		err = biz.MarkDeployModeChanging(ctx, mc, true)
		if err != nil {
			return err
		}
		err = biz.ChangeToTwoDeployMode(ctx, mc)
		if err != nil {
			return errors.Wrap(err, "change to two deployment mode")
		}
		fallthrough
	case v1beta1.TwoDeployMode:
		err = biz.MarkDeployModeChanging(ctx, mc, false)
		if err != nil {
			return err
		}
	default:
		err = errors.Errorf("unknown deploy mode: %d", deployMode)
		logger.Error(err, "switch case by deployMode")
		return err
	}

	// is already in two deployment mode
	err = biz.HandleCreate(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "handle create")
	}

	if biz.IsPaused(ctx, mc) {
		return nil
	}

	if mc.Spec.Com.EnableManualMode {
		return biz.HandleManualMode(ctx, mc)
	}

	// An upgrade stop overrides HPA ownership until startMilvus restores it.
	if ReplicasValue(component.GetReplicas(mc.Spec)) == 0 && (!component.IsHPAEnabled(mc.Spec) || isUpgradeStopping(mc)) {
		return biz.HandleStop(ctx, mc)
	}

	err = biz.HandleRolling(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "handle rolling")
	}

	err = biz.HandleScaling(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "handle scaling")
	}

	return nil
}

// DeployControllerBiz are the business logics of DeployController, abstracted for unit test
type DeployControllerBiz interface {
	// backward compatible logic
	CheckDeployMode(ctx context.Context, mc v1beta1.Milvus) (v1beta1.ComponentDeployMode, error)
	IsUpdating(ctx context.Context, mc v1beta1.Milvus) (bool, error)
	DeployModeChanger

	// 2 deployment mode logic
	IsPaused(ctx context.Context, mc v1beta1.Milvus) bool
	HandleCreate(ctx context.Context, mc v1beta1.Milvus) error
	HandleStop(ctx context.Context, mc v1beta1.Milvus) error
	HandleScaling(ctx context.Context, mc v1beta1.Milvus) error
	HandleRolling(ctx context.Context, mc v1beta1.Milvus) error
	HandleManualMode(ctx context.Context, mc v1beta1.Milvus) error
}

// DeployModeChanger changes deploy mode
type DeployModeChanger interface {
	MarkDeployModeChanging(ctx context.Context, mc v1beta1.Milvus, changing bool) error
	ChangeToTwoDeployMode(ctx context.Context, mc v1beta1.Milvus) error
}

var _ DeployControllerBiz = &DeployControllerBizImpl{}

// DeployControllerBizImpl implements DeployControllerBiz
type DeployControllerBizImpl struct {
	component MilvusComponent
	DeployModeChanger
	util DeployControllerBizUtil
	cli  client.Client
}

func NewDeployControllerBizImpl(component MilvusComponent, util DeployControllerBizUtil, modeChanger DeployModeChanger, cli client.Client) *DeployControllerBizImpl {
	return &DeployControllerBizImpl{
		component:         component,
		DeployModeChanger: modeChanger,
		util:              util,
		cli:               cli,
	}
}

func (c *DeployControllerBizImpl) CheckDeployMode(ctx context.Context, mc v1beta1.Milvus) (v1beta1.ComponentDeployMode, error) {
	switch mc.Status.RollingMode {
	case v1beta1.RollingModeV3:
		return v1beta1.TwoDeployMode, nil
	case v1beta1.RollingModeV2:
		if c.component.Is(QueryNode) {
			return v1beta1.TwoDeployMode, nil
		}
		fallthrough
	default:
		// check in cluster
	}
	if v1beta1.Labels().IsChangingMode(mc, c.component.GetStateKey()) {
		return v1beta1.OneDeployMode, nil
	}
	mode, err := c.checkDeployModeInCluster(ctx, mc)
	if err != nil {
		return mode, errors.Wrap(err, "check rolling mode in cluster")
	}
	return mode, nil
}

func (c *DeployControllerBizImpl) checkDeployModeInCluster(ctx context.Context, mc v1beta1.Milvus) (v1beta1.ComponentDeployMode, error) {
	_, err := c.util.GetOldDeploy(ctx, mc, c.component)
	if err == nil {
		return v1beta1.OneDeployMode, nil
	}
	if kerrors.IsNotFound(err) {
		return v1beta1.TwoDeployMode, nil
	}
	return v1beta1.DeployModeUnknown, errors.Wrap(err, "get deployments")
}

func (c *DeployControllerBizImpl) IsUpdating(ctx context.Context, mc v1beta1.Milvus) (bool, error) {
	if v1beta1.Labels().IsChangingMode(mc, c.component.GetStateKey()) {
		return false, nil
	}
	if isMilvusStoppingForReconcile(mc) {
		return false, nil
	}
	if mc.Status.ObservedGeneration < mc.Generation {
		return true, nil
	}
	cond := v1beta1.GetMilvusConditionByType(&mc.Status, v1beta1.MilvusUpdated)
	if cond == nil || cond.Status != corev1.ConditionTrue {
		return true, nil
	}
	return false, nil
}

func (c *DeployControllerBizImpl) IsPaused(ctx context.Context, mc v1beta1.Milvus) bool {
	if mc.Spec.Com.Paused {
		return true
	}
	return c.component.GetComponentSpec(mc.Spec).Paused
}

func (c *DeployControllerBizImpl) HandleCreate(ctx context.Context, mc v1beta1.Milvus) error {
	currentDeployment, lastDeployment, err := c.util.GetDeploys(ctx, mc)
	if err == nil {
		return c.reconcileDeploymentGroupMetadata(ctx, mc, currentDeployment, lastDeployment)
	}
	switch err {
	case ErrNotFound:
		err := c.util.MarkMilvusComponentGroupId(ctx, mc, c.component, 0)
		if err != nil {
			return errors.Wrapf(err, "mark milvus %s group id to %d", c.component.Name, 0)
		}
		err = c.util.CreateDeploy(ctx, mc, nil, 0)
		if err != nil {
			return errors.Wrapf(err, "create %s deployment 0", c.component.Name)
		}
	case ErrNoLastDeployment:
		currentGroupID, err := GetDeploymentGroupId(currentDeployment)
		if err != nil {
			return err
		}
		return c.util.CreateDeploy(ctx, mc, nil, 1-currentGroupID)
	default:
		return errors.Wrapf(err, "get %s deploys", c.component.Name)
	}
	return nil
}

func (c *DeployControllerBizImpl) reconcileDeploymentGroupMetadata(ctx context.Context, mc v1beta1.Milvus, deployments ...*appsv1.Deployment) error {
	if c.component.DeploymentGroup == nil {
		return nil
	}
	updated := false
	for _, deployment := range deployments {
		if deployment == nil {
			continue
		}
		rolloutSlot := v1beta1.Labels().GetLabelGroupID(c.component.Name, deployment)
		labels := desiredDeploymentLabels(mc.Name, c.component, rolloutSlot, deployment.Labels)
		annotations := desiredDeploymentAnnotations(c.component, deployment.Annotations)
		if IsEqual(labels, deployment.Labels) && IsEqual(annotations, deployment.Annotations) {
			continue
		}
		deployment.Labels = labels
		deployment.Annotations = annotations
		if err := c.cli.Update(ctx, deployment); err != nil {
			return errors.Wrap(err, "update deployment group metadata")
		}
		updated = true
	}
	if !updated {
		return nil
	}
	return errors.Wrap(ErrRequeue, "deployment group metadata updated")
}

func (c *DeployControllerBizImpl) HandleStop(ctx context.Context, mc v1beta1.Milvus) error {
	currentDeploy, lastDeploy, err := c.util.GetDeploys(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "get querynode deploys")
	}
	err = c.stopDeployIfNot(ctx, currentDeploy)
	if err != nil {
		return errors.Wrap(err, "stop current deployment")
	}
	err = c.stopDeployIfNot(ctx, lastDeploy)
	if err != nil {
		return errors.Wrap(err, "stop last deployment")
	}
	if !v1beta1.Labels().IsComponentRolling(mc, c.component.GetStateKey()) {
		return nil
	}
	// mark rolling finished
	v1beta1.Labels().SetComponentRolling(&mc, c.component.GetStateKey(), false)
	ctrl.LoggerFrom(ctx).Info("component stopped, mark rolling finished", "component", c.component.Name)
	return c.cli.Update(ctx, &mc)
}

func (c *DeployControllerBizImpl) stopDeployIfNot(ctx context.Context, deploy *appsv1.Deployment) error {
	if deploy != nil {
		if getDeployReplicas(deploy) != 0 {
			deploy.Spec.Replicas = int32Ptr(0)
			err := c.cli.Update(ctx, deploy)
			if err != nil {
				return errors.Wrap(err, "stop current deployment")
			}
		}
	}
	return nil
}

func (c *DeployControllerBizImpl) HandleScaling(ctx context.Context, mc v1beta1.Milvus) error {
	currentDeploy, lastDeploy, err := c.util.GetDeploys(ctx, mc)
	if err != nil {
		return errors.Wrap(err, "get querynode deploys")
	}
	return c.util.ScaleDeployments(ctx, mc, currentDeploy, lastDeploy)
}

func (c *DeployControllerBizImpl) renderCurrentTemplate(ctx context.Context, mc v1beta1.Milvus, current *appsv1.Deployment, force bool) (*corev1.PodTemplateSpec, escalationDeclarations) {
	updater := newMilvusDeploymentUpdater(mc, nil, c.component)
	names := explicitEscalationContainers(updater)
	input := &current.Spec.Template
	released := releasedEscalationNames(current.Annotations[explicitEscalationFalseAnnotation], names)
	changed := false
	if len(released) > 0 {
		input = input.DeepCopy()
		changed = clearReleasedEscalation(input, released)
	}
	desired := c.util.RenderPodTemplateWithoutGroupID(ctx, mc, input, c.component, force)
	// The renderer compared against the cleared copy. If the release is the
	// only difference, pick up rollout-only defaults without forcing an image
	// update before the Milvus component dependencies are ready.
	if changed && !force && IsEqual(input, desired) {
		updateSomeFieldsOnlyWhenRolling(desired, updater)
	}
	return desired, names
}

func (c *DeployControllerBizImpl) HandleRolling(ctx context.Context, mc v1beta1.Milvus) error {
	currentDeploy, lastDeploy, err := c.util.GetDeploys(ctx, mc)
	if err != nil {
		return errors.Wrapf(err, "get [%s] deploys", c.component.Name)
	}
	if currentDeploy == nil {
		return errors.Errorf("[%s]'s current deployment not found", c.component.Name)
	}
	podTemplate, names := c.renderCurrentTemplate(ctx, mc, currentDeploy, false)

	if c.util.ShouldRollback(ctx, currentDeploy, lastDeploy, podTemplate) {
		currentDeploy = lastDeploy
		return c.util.PrepareNewRollout(ctx, mc, currentDeploy, podTemplate)
	}

	lastRolloutFinished, err := c.util.LastRolloutFinished(ctx, mc, currentDeploy, lastDeploy)
	if err != nil {
		return errors.Wrap(err, "check last rollout")
	}
	if !lastRolloutFinished {
		return nil
	}

	if c.util.IsPodTemplateChanged(ctx, currentDeploy, podTemplate) {
		if getDeployReplicas(currentDeploy) > 0 {
			// if current deployment already has replicas, we need to update the other deployment
			// lastRolloutFinished promises that the last deployment has 0 replicas
			currentDeploy = lastDeploy
		}
		return c.util.PrepareNewRollout(ctx, mc, currentDeploy, podTemplate)
	}

	if recordExplicitEscalation(currentDeploy, names) {
		return c.util.UpdateAndRequeue(ctx, currentDeploy)
	}
	return nil
}

func (c *DeployControllerBizImpl) HandleManualMode(ctx context.Context, mc v1beta1.Milvus) error {
	currentDeploy, _, err := c.util.GetDeploys(ctx, mc)
	if err != nil {
		return errors.Wrapf(err, "get [%s] deploys", c.component.Name)
	}
	if currentDeploy == nil {
		return errors.Errorf("[%s]'s current deployment not found", c.component.Name)
	}
	logger := ctrl.LoggerFrom(ctx).WithName("manual-mode").WithValues("component", c.component.Name)
	ctx = ctrl.LoggerInto(ctx, logger)
	podTemplate, names := c.renderCurrentTemplate(ctx, mc, currentDeploy, true)
	templateChanged := c.util.IsPodTemplateChanged(ctx, currentDeploy, podTemplate)
	// should not update deploy with replicas if it's in manual mode
	if getDeployReplicas(currentDeploy) != 0 {
		if templateChanged {
			return errors.Wrapf(ErrRequeue,
				"[%s]'s active deployment pod template is out of sync in manual mode", c.component.Name)
		}
		if recordExplicitEscalation(currentDeploy, names) {
			return c.util.UpdateAndRequeue(ctx, currentDeploy)
		}
		return nil
	}
	needUpdate := recordExplicitEscalation(currentDeploy, names)
	needUpdate = c.util.RenewDeployAnnotation(ctx, mc, currentDeploy) || needUpdate
	if templateChanged {
		needUpdate = true
		updatePodTemplateTwoDeployMode(ctx, c.component, currentDeploy, podTemplate)
	}
	if !needUpdate {
		return nil
	}
	return c.util.UpdateAndRequeue(ctx, currentDeploy)
}
