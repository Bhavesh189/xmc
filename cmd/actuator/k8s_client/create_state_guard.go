// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package k8sclient

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	esspb "xmanager_cloud/api/protos/experiment"
	actuatortaskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/actuator/actuationerrors"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/validator"
)

func shouldSkipCreateForState(state esspb.WorkUnitStatus_WorkUnitState) bool {
	switch state {
	case esspb.WorkUnitStatus_STOPPING,
		esspb.WorkUnitStatus_STOPPED,
		esspb.WorkUnitStatus_COMPLETED,
		esspb.WorkUnitStatus_FAILED:
		return true
	default:
		return false
	}
}

func (c *Client) checkCreateWorkUnitAllowed(ctx context.Context, target string) error {
	if c.storage == nil {
		return fmt.Errorf("storage client is not initialized; refusing to create JobSet for target %q", target)
	}

	xid, wid, targetEID, err := validator.ValidateWorkUnitExecutionName(target)
	if err != nil {
		return fmt.Errorf("failed to parse target %q: %w", target, err)
	}

	wue, err := c.storage.FetchCurrentWorkUnitExecution(ctx, xid, wid)
	if err != nil {
		if errors.Is(err, grpcerr.ErrNotFound) || status.Code(err) == codes.NotFound {
			return actuationerrors.NewCreateSkippedError("work unit for target %q not found in storage", target)
		}
		return actuationerrors.MarkRetryable(fmt.Errorf("failed to fetch current work unit execution for %q: %w", target, err))
	}

	if wue == nil {
		return actuationerrors.NewCreateSkippedError("current work unit execution for target %q is missing in storage", target)
	}

	_, _, currentEID, err := validator.ValidateWorkUnitExecutionName(wue.GetName())
	if err != nil {
		return fmt.Errorf("failed to parse stored execution name %q for target %q: %w", wue.GetName(), target, err)
	}
	if currentEID != targetEID {
		return actuationerrors.NewCreateSkippedError(
			"target %q superseded by execution %d", target, currentEID,
		)
	}
	if state := wue.GetStatus().GetState(); shouldSkipCreateForState(state) {
		return actuationerrors.NewCreateSkippedError(
			"target %q is in state %s", target, state.String(),
		)
	}
	return nil
}

func (c *Client) createOrFindJobSet(ctx context.Context, payload *actuatortaskpb.ActuatorPayload) (*unstructured.Unstructured, error) {
	act := payload.GetAction().GetCreate()
	priorities := Priorities{
		WorkUnitPriority:   payload.GetWorkUnit().GetPriority(),
		ExperimentPriority: act.GetExperimentPriority(),
	}

	jobSet, err := c.createJobSet(ctx, payload.GetWorkUnit(), payload.GetTarget(), act.GetAuthor(), payload.GetCreateTime().AsTime(), priorities)
	if err == nil {
		return jobSet, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, err
	}

	existing, vErr := c.verifyDuplicateJobSet(ctx, payload)
	if vErr != nil {
		return nil, vErr
	}
	logging.Info(ctx, "JobSet already exists for target and matches execution ID, treating as duplicate success", "target", payload.GetTarget())
	return existing, nil
}

func (c *Client) createWorkUnitWithStateGuard(ctx context.Context, payload *actuatortaskpb.ActuatorPayload) error {
	target := payload.GetTarget()
	if err := c.checkCreateWorkUnitAllowed(ctx, target); err != nil {
		return err
	}

	jobSet, err := c.createOrFindJobSet(ctx, payload)
	if err != nil {
		return err
	}
	if jobSet == nil {
		return fmt.Errorf("createOrFindJobSet returned nil JobSet for target %q", target)
	}

	recheckErr := c.checkCreateWorkUnitAllowed(ctx, target)
	if recheckErr == nil {
		return nil
	}
	if !errors.Is(recheckErr, actuationerrors.ErrCreateSkipped) {
		return recheckErr
	}

	namespace := jobSet.GetNamespace()
	if namespace == "" {
		namespace = getNamespaceFromWorkUnit(payload.GetWorkUnit())
	}
	if delErr := c.deleteJobSetByUID(ctx, namespace, jobSet.GetName(), jobSet.GetUID()); delErr != nil {
		return actuationerrors.MarkRetryable(fmt.Errorf(
			"work unit %q became ineligible after JobSet creation (%v), and cleanup failed: %w",
			target, recheckErr, delErr,
		))
	}
	return recheckErr
}
