// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package bridge

import (
	"context"
	"slices"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/internal/logging"
)

// refreshLocalHealth keeps probing the workload of an already-actuated, enabled component while
// CMS is unreachable, so Ready reflects the latest local probe rather than the value from before
// the outage. Health is evaluated at the last evaluated generation, because the new spec has not
// reached CMS; the pass never calls CMS and never changes the workload. Synced stays False.
func (r *Reconciler) refreshLocalHealth(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult, cmsErr error) {
	prev := findCondition(in.ExistingConditions, ConditionTypeReady)
	if !in.Enabled || in.IsDeleting || prev == nil || !r.isActuated(in) {
		return
	}
	local := in
	local.Generation = prev.ObservedGeneration
	r.evaluateLocalHealth(ctx, local, canonicalName, res)
	setSynced(res, in, ConditionStatusFalse, ReasonCMSSyncFailed, cmsErr.Error())
}

// evaluateLocalHealth probes the running workload (3P wrapper status or 1P health) and records
// Ready and access on res without calling CMS or changing the workload. Local failures are recorded
// in Ready, so callers that report their own outcome ignore the probe's error.
func (r *Reconciler) evaluateLocalHealth(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) {
	in.skipCMSSync = true
	if in.Spec.GetType() == componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_3P_WRAPPER {
		_, _ = r.reconcile3PWrapper(ctx, in, canonicalName, res)
		return
	}
	_, _ = r.evaluateHealth(ctx, in, canonicalName, res)
}

// evaluateHealth probes the runtime health of an active component (in.Enabled == true), sets the Ready and
// Reconciling/Stalled conditions, updates state to COMPONENT_STATE_ENABLED (or PENDING_RECONCILIATION), and reports to CMS.
// Note: Disabled components (in.Enabled == false) reach evaluateHealth only through evaluateLocalHealth,
// while their deactivation is blocked and the workload keeps running.
func (r *Reconciler) evaluateHealth(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) (*ReconcileResult, error) {
	isHealthy, reason, healthMsg := r.probeComponentHealth(ctx, in)
	res.Access = &AccessStatus{EnvVars: make(map[string]string)}
	preserveExistingAccess(res, in.ExistingAccess)
	if reason == ReasonHelmStatusUnavailable && preserveHealthConditions(in, res) {
		setSynced(res, in, ConditionStatusTrue, ReasonCMSSynced, cmsSyncedMessage)
		logging.Warn(ctx, "Transient component health check failure; keeping previous health conditions", "name", canonicalName, "generation", in.Generation, "detail", healthMsg)
		return res, nil
	}

	readyStatus := ConditionStatusFalse
	res.State = componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION
	if isHealthy {
		readyStatus = ConditionStatusTrue
		res.State = componentspb.ComponentState_COMPONENT_STATE_ENABLED
	}
	setReadiness(res, in, readyStatus, reason, healthMsg)
	if err := r.syncReadyToCMS(ctx, in, canonicalName, res, readyStatus); err != nil {
		return res, err
	}
	logHealthEvaluated(ctx, in, canonicalName, res)
	return res, nil
}

// logHealthEvaluated logs a health evaluation at Info when it changed the Ready, Reconciling, or
// Stalled condition recorded in the custom resource (see healthConditionsChanged), and at Debug for
// the unchanged result that every periodic pass over a steady component produces. A local-only
// evaluation (in.skipCMSSync, such as a workload kept running while its deactivation is blocked)
// compares Ready only, because its caller sets Reconciling and Stalled afterwards. It logs the final
// Ready condition, which differs from the probe result when reporting to CMS encountered a source conflict.
func logHealthEvaluated(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) {
	condTypes := healthConditionTypes
	if in.skipCMSSync {
		condTypes = []string{ConditionTypeReady}
	}
	var healthy bool
	var reason string
	if ready := findCondition(res.Conditions, ConditionTypeReady); ready != nil {
		healthy, reason = ready.Status == ConditionStatusTrue, ready.Reason
	}
	if conditionsChanged(in.ExistingConditions, res.Conditions, in.Generation, condTypes) {
		logging.Info(ctx, "Evaluated component health", "name", canonicalName, "generation", in.Generation, "state", res.State.String(), "healthy", healthy, "reason", reason)
	} else {
		logging.Debug(ctx, "Evaluated component health", "name", canonicalName, "generation", in.Generation, "state", res.State.String(), "healthy", healthy, "reason", reason)
	}
}

// preserveHealthConditions copies the existing Ready/Reconciling/Stalled conditions into res and derives the state from them.
// It returns false (leaving res untouched) when there is no Ready condition observed at the current generation.
func preserveHealthConditions(in ReconcileComponentInput, res *ReconcileResult) bool {
	idx := slices.IndexFunc(in.ExistingConditions, func(c Condition) bool { return c.Type == ConditionTypeReady })
	if idx < 0 || in.ExistingConditions[idx].ObservedGeneration != in.Generation {
		return false
	}
	res.State = componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION
	if in.ExistingConditions[idx].Status == ConditionStatusTrue {
		res.State = componentspb.ComponentState_COMPONENT_STATE_ENABLED
	}
	deleteCondition(&res.Conditions, ConditionTypeReconciling)
	deleteCondition(&res.Conditions, ConditionTypeStalled)
	for _, c := range in.ExistingConditions {
		if c.Type == ConditionTypeReady || c.Type == ConditionTypeReconciling || c.Type == ConditionTypeStalled {
			upsertCondition(&res.Conditions, c)
		}
	}
	return true
}

// probeComponentHealth returns the health verdict, condition reason, and message for an enabled component.
// 1P components managed by a HelmManager report their real Helm release state; others fall back to the prober.
func (r *Reconciler) probeComponentHealth(ctx context.Context, in ReconcileComponentInput) (bool, string, string) {
	if in.Spec.GetType() == componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT && r.helmManager != nil {
		return r.helmManager.ComponentHealth(ctx, resolveComponentRef(in))
	}
	if r.prober == nil {
		return true, ReasonComponentHealthy, "Component is active"
	}
	healthy, msg := r.prober.ProbeHealth(ctx, in.Spec, in.Namespace)
	if !healthy {
		return false, ReasonHealthProbeFailed, msg
	}
	return true, ReasonComponentHealthy, msg
}
