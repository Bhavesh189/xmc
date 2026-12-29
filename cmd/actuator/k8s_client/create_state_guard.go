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
	"strconv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	esspb "xmanager_cloud/api/protos/experiment"
	actuatortaskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/actuator/actuationerrors"
	"xmanager_cloud/internal/grpcerr"
	constants "xmanager_cloud/internal/kubernetes/common/constants"
	"xmanager_cloud/internal/validator"
)

type createGuardVerdict struct {
	skipReason    string
	skipCode      codes.Code
	cleanupJobSet bool
}

func isStorageNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, grpcerr.ErrNotFound) {
		return true
	}
	var grpcStatus interface{ GRPCStatus() *status.Status }
	if errors.As(err, &grpcStatus) && grpcStatus != nil {
		if st := grpcStatus.GRPCStatus(); st != nil && st.Code() == codes.NotFound {
			return true
		}
	}
	return false
}

func isMatchingExecutionJobSet(jobSet *unstructured.Unstructured, targetEid int64) bool {
	if jobSet.GetLabels()[constants.ManagedByLabel] != constants.XmcLabelValue {
		return false
	}
	eidStr := strconv.FormatInt(targetEid, 10)
	return jobSet.GetLabels()[constants.ExecutionIDLabel] == eidStr ||
		jobSet.GetAnnotations()[constants.ExecutionIDLabel] == eidStr
}

func (c *Client) checkWorkUnitForCreate(ctx context.Context, target string) (createGuardVerdict, error) {
	xid, wid, targetEid, err := validator.ValidateWorkUnitExecutionName(target)
	if err != nil {
		return createGuardVerdict{}, fmt.Errorf("failed to extract execution ID from target %q: %w", target, err)
	}
	if c.storage == nil {
		return createGuardVerdict{}, fmt.Errorf("storage client is not initialized; cannot verify work unit state for %q", target)
	}

	exec, err := c.storage.FetchCurrentWorkUnitExecution(ctx, xid, wid)
	if err != nil {
		if isStorageNotFound(err) {
			return createGuardVerdict{
				skipReason:    fmt.Sprintf("skipped create for target %q: work unit %d/%d not found in storage", target, xid, wid),
				skipCode:      codes.NotFound,
				cleanupJobSet: true,
			}, nil
		}
		return createGuardVerdict{}, actuationerrors.MarkRetryable(fmt.Errorf("failed to read work unit %q from storage: %w", target, err))
	}
	return classifyStoredExecutionForCreate(target, targetEid, exec)
}

func classifyStoredExecutionForCreate(target string, targetEid int64, exec *esspb.WorkUnitExecution) (createGuardVerdict, error) {
	if exec == nil {
		return createGuardVerdict{
			skipReason:    fmt.Sprintf("skipped create for target %q: work unit has no current execution in storage", target),
			skipCode:      codes.NotFound,
			cleanupJobSet: true,
		}, nil
	}
	_, _, currentEid, err := validator.ValidateWorkUnitExecutionName(exec.GetName())
	if err != nil {
		return createGuardVerdict{}, fmt.Errorf("failed to parse stored execution name %q: %w", exec.GetName(), err)
	}
	if currentEid != targetEid {
		return createGuardVerdict{
			skipReason:    fmt.Sprintf("skipped create for target %q: current execution ID %d differs from task execution ID %d", target, currentEid, targetEid),
			skipCode:      codes.FailedPrecondition,
			cleanupJobSet: true,
		}, nil
	}
	wuState := exec.GetStatus().GetState()
	switch wuState {
	case esspb.WorkUnitStatus_STOPPING, esspb.WorkUnitStatus_STOPPED:
		return createGuardVerdict{
			skipReason:    fmt.Sprintf("skipped create for target %q: work unit is in state %s", target, wuState.String()),
			skipCode:      codes.FailedPrecondition,
			cleanupJobSet: true,
		}, nil
	case esspb.WorkUnitStatus_COMPLETED, esspb.WorkUnitStatus_FAILED:
		return createGuardVerdict{
			skipReason:    fmt.Sprintf("skipped create for target %q: work unit is in state %s", target, wuState.String()),
			skipCode:      codes.FailedPrecondition,
			cleanupJobSet: false,
		}, nil
	default:
		return createGuardVerdict{}, nil
	}
}

func (c *Client) deleteStaleJobSetForExecution(ctx context.Context, payload *actuatortaskpb.ActuatorPayload) error {
	namespace := getNamespaceFromWorkUnit(payload.GetWorkUnit())
	if namespace == "" {
		return nil
	}
	target := payload.GetTarget()
	_, _, targetEid, err := validator.ValidateWorkUnitExecutionName(target)
	if err != nil {
		return fmt.Errorf("failed to extract execution ID from target %q: %w", target, err)
	}
	jobSet, err := c.getJobSetByTargetAndNamespace(ctx, target, namespace)
	if err != nil {
		return err
	}
	if jobSet == nil || jobSet.GetDeletionTimestamp() != nil || !isMatchingExecutionJobSet(jobSet, targetEid) {
		return nil
	}
	return c.deleteJobSetByUID(ctx, namespace, jobSet.GetName(), jobSet.GetUID())
}

func (c *Client) createWorkUnitWithStateGuard(ctx context.Context, payload *actuatortaskpb.ActuatorPayload) error {
	target := payload.GetTarget()

	verdict, err := c.checkWorkUnitForCreate(ctx, target)
	if err != nil {
		return err
	}
	if verdict.skipReason != "" {
		if verdict.cleanupJobSet {
			if err := c.deleteStaleJobSetForExecution(ctx, payload); err != nil {
				return err
			}
		}
		return actuationerrors.NewCreateSkippedError(verdict.skipCode, verdict.skipReason)
	}

	jobSet, err := c.createOrFindJobSet(ctx, payload)
	if err != nil {
		return err
	}
	if jobSet == nil {
		return fmt.Errorf("failed to create or find JobSet for target %q: returned JobSet is nil", target)
	}

	postVerdict, err := c.checkWorkUnitForCreate(ctx, target)
	if err != nil {
		return err
	}
	if postVerdict.cleanupJobSet {
		if err := c.deleteJobSetByUID(ctx, jobSet.GetNamespace(), jobSet.GetName(), jobSet.GetUID()); err != nil {
			return err
		}
		return actuationerrors.NewCreateSkippedError(postVerdict.skipCode, postVerdict.skipReason)
	}
	return nil
}
