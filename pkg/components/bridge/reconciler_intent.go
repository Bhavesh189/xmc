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
	"errors"
	"fmt"
	"strconv"
	"strings"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/pkg/components/store"
)

// registerIntent applies intent to CMS regardless of dependency readiness and returns a "waiting on
// dependencies" message when actuation must wait. A CMS rejection because a dependency is not
// registered yet is reported as waiting, not as an error; the intent is retried next pass.
func (r *Reconciler) registerIntent(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) (string, error) {
	waitMsg := unreadyDependenciesMessage(ctx, in)
	err := r.applyIntent(ctx, in, canonicalName, res)
	notRegistered := dependencyNotRegisteredMessage(err)
	if notRegistered == "" {
		return waitMsg, err
	}
	if waitMsg == "" {
		waitMsg = "waiting on dependencies: " + notRegistered
	}
	return waitMsg, nil
}

// dependencyNotRegisteredMessage returns the CMS status message if err (possibly wrapped) is the
// store's FailedPrecondition carrying a google.rpc.ErrorInfo with reason DEPENDENCY_NOT_REGISTERED
// in the components domain, or "" otherwise. It matches the reason only, never the message.
func dependencyNotRegisteredMessage(err error) string {
	info, msg := extractErrorInfo(err)
	if info == nil || info.GetReason() != store.ReasonDependencyNotRegistered {
		return ""
	}
	return msg
}

// dependencyCycleMessage returns the CMS status message if err (possibly wrapped) is the store's
// DEPENDENCY_CYCLE rejection, or "" otherwise.
func dependencyCycleMessage(err error) string {
	info, msg := extractErrorInfo(err)
	if info == nil || info.GetReason() != store.ReasonDependencyCycle {
		return ""
	}
	return msg
}

// stabilityInversionMessage returns the CMS status message if err (possibly wrapped) is the store's
// STABILITY_INVERSION rejection, or "" otherwise.
func stabilityInversionMessage(err error) string {
	info, msg := extractErrorInfo(err)
	if info == nil || info.GetReason() != store.ReasonStabilityInversion {
		return ""
	}
	return msg
}

func stalledIntentRejection(err error) (string, string) {
	if msg := dependencyCycleMessage(err); msg != "" {
		return ReasonDependencyCycle, msg
	}
	if msg := stabilityInversionMessage(err); msg != "" {
		return ReasonStabilityInversion, msg
	}
	return "", ""
}

func (r *Reconciler) applyIntent(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) error {
	setResp, err := callWithOwnership(ctx, r, in, func(ctx context.Context, src *componentspb.RequestSource) (*componentspb.SetComponentIntentResponse, error) {
		return r.cmsClient.SetComponentIntent(ctx, &componentspb.SetComponentIntentRequest{
			Name:   canonicalName,
			Spec:   in.Spec,
			Source: src,
		})
	})
	if err != nil {
		return r.handleIntentError(ctx, in, canonicalName, res, err)
	}
	setSynced(res, in, ConditionStatusTrue, ReasonCMSSynced, cmsSyncedMessage)
	applyIntentResponse(res, setResp)
	logIntentApplied(ctx, in, canonicalName, res)
	return nil
}

// logIntentApplied logs an applied intent at Info when it committed a CMS generation or ComponentId
// other than the one in status.componentGeneration or status.componentId, or when the custom
// resource reports no generation yet (a new or recreated custom resource adopting a record), and at
// Debug for the idempotent re-apply that every pass performs.
func logIntentApplied(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) {
	if in.ComponentGeneration == 0 || res.ComponentGeneration != in.ComponentGeneration || res.ComponentID != in.ComponentID {
		logging.Info(ctx, "Applied component intent to CMS", "name", canonicalName, "generation", in.Generation,
			"previousComponentGeneration", in.ComponentGeneration, "componentGeneration", res.ComponentGeneration,
			"previousComponentId", in.ComponentID, "componentId", res.ComponentID, "state", res.State.String())
	} else {
		logging.Debug(ctx, "Applied component intent to CMS", "name", canonicalName, "generation", in.Generation,
			"previousComponentGeneration", in.ComponentGeneration, "componentGeneration", res.ComponentGeneration,
			"previousComponentId", in.ComponentID, "componentId", res.ComponentID, "state", res.State.String())
	}
}

// applyIntentResponse copies the CMS state, component generation and ComponentId from a
// SetComponentIntent response into res, leaving res unchanged when the response carries no
// component.
func applyIntentResponse(res *ReconcileResult, setResp *componentspb.SetComponentIntentResponse) {
	if setResp == nil || setResp.GetComponent() == nil {
		return
	}
	component := setResp.GetComponent()
	if accessStatus := component.GetStatus(); accessStatus != nil {
		res.State = accessStatus.GetState()
	}
	if spec := component.GetSpec(); spec != nil && spec.GetGeneration() > 0 {
		res.ComponentGeneration = spec.GetGeneration()
	}
	if id := component.GetComponentId(); id > 0 {
		res.ComponentID = strconv.FormatInt(id, 10)
	}
}

// handleIntentError classifies a SetComponentIntent failure: an ownership or fence rejection is
// recorded on the result and not returned, an unregistered dependency keeps Synced=True (CMS is
// reachable, and registerIntent intercepts the returned intentErr to convert it into a non-error
// dependency wait message so the pass finishes with err == nil via reportGated and advances
// status.observedGeneration), a dependency cycle gates the component, and any other error records
// a CMS sync failure and refreshes the local health of an actuated workload. Every error except an
// ownership rejection returns the wrapped intent error.
func (r *Reconciler) handleIntentError(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult, err error) error {
	if handleOwnershipError(res, in, err) {
		return nil
	}
	intentErr := fmt.Errorf("failed to apply component intent to CMS: %w", err)
	if dependencyNotRegisteredMessage(err) != "" {
		setSynced(res, in, ConditionStatusTrue, ReasonCMSSynced, cmsSyncedMessage)
		return intentErr
	}
	if reason, msg := stalledIntentRejection(err); reason != "" {
		if _, syncErr := r.reportGated(ctx, in, canonicalName, res, reason, msg); syncErr != nil {
			return errors.Join(intentErr, syncErr)
		}
		return intentErr
	}
	recordCMSSyncFailure(res, in, err)
	r.refreshLocalHealth(ctx, in, canonicalName, res, err)
	return intentErr
}

// unreadyDependenciesMessage returns "waiting on dependencies: ..." naming every unready dependency,
// or "" when activation may proceed (disabled, no dependencies, or no resolver configured).
func unreadyDependenciesMessage(ctx context.Context, in ReconcileComponentInput) string {
	if !in.Enabled || in.Dependencies == nil {
		return ""
	}
	var waiting []string
	for _, dep := range in.Spec.GetDependencies() {
		if ready, reason := in.Dependencies.IsDependencyReady(ctx, dep); !ready {
			waiting = append(waiting, fmt.Sprintf("%s (%s)", dep, reason))
		}
	}
	if len(waiting) == 0 {
		return ""
	}
	return "waiting on dependencies: " + strings.Join(waiting, ", ")
}
