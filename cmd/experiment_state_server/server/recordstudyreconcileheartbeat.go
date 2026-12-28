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

package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
	msgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/validator"
	"xmanager_cloud/internal/workunit"
)

// RecordStudyReconcileHeartbeat monotonically records the latest healthy reconcile heartbeat
// timestamp for a STUDY experiment on behalf of the study controller.
func (h *ExperimentHandler) RecordStudyReconcileHeartbeat(ctx context.Context, req *msgpb.RecordStudyReconcileHeartbeatRequest) (*emptypb.Empty, error) {
	ctx = logging.InjectOperation(ctx, "")
	logging.Debug(ctx, "Record study reconcile heartbeat", "request", req)

	email, _, err := h.auth.AuthenticateUserFromContext(ctx)
	if err != nil {
		return nil, err
	}

	name := req.GetName()
	xid, err := validator.ValidateExperimentName(name)
	if err != nil {
		logging.Warn(ctx, "RecordStudyReconcileHeartbeat validation failed", "name", name, "error", err)
		return nil, fmt.Errorf("RecordStudyReconcileHeartbeat validation failed: %w (%v)", grpcerr.ErrInvalidArgument, err)
	}
	ctx = logging.WithExperimentName(ctx, name)

	if err := workunit.AuthorizeStudyController(ctx, h.storage.Components(), email); err != nil {
		logging.Warn(ctx, "RecordStudyReconcileHeartbeat authorization failed", "user", email, "error", err)
		return nil, mapRecordStudyReconcileHeartbeatAuthError(err)
	}

	exp, err := h.storage.FetchExperiment(ctx, xid)
	if err != nil {
		return nil, mapRecordStudyReconcileHeartbeatStorageError(ctx, name, "fetch experiment", err)
	}
	if exp == nil {
		logging.Warn(ctx, "Experiment not found in storage")
		return nil, fmt.Errorf("experiment with ID %s not found: %w", name, grpcerr.ErrNotFound)
	}
	if exp.GetExperimentType() != msgpb.Experiment_STUDY {
		logging.Warn(ctx, "RecordStudyReconcileHeartbeat denied on non-STUDY experiment", "experiment_type", exp.GetExperimentType().String())
		return nil, fmt.Errorf("RecordStudyReconcileHeartbeat is only supported on STUDY experiments for %s: %w", name, grpcerr.ErrPermissionDenied)
	}

	if err := h.storage.RecordStudyReconcileHeartbeat(ctx, xid, time.Now().UTC()); err != nil {
		return nil, mapRecordStudyReconcileHeartbeatStorageError(ctx, name, "record study reconcile heartbeat", err)
	}

	return &emptypb.Empty{}, nil
}

func mapRecordStudyReconcileHeartbeatAuthError(err error) error {
	if errors.Is(err, workunit.ErrNotStudyController) {
		return fmt.Errorf("only the study controller may call RecordStudyReconcileHeartbeat: %w", grpcerr.ErrPermissionDenied)
	}
	return fmt.Errorf("failed to authorize study controller: %w (%v)", grpcerr.ErrInternal, err)
}

func mapRecordStudyReconcileHeartbeatStorageError(ctx context.Context, name, action string, err error) error {
	if errors.Is(err, grpcerr.ErrNotFound) || status.Code(err) == codes.NotFound {
		logging.Warn(ctx, "Experiment not found in storage")
		return fmt.Errorf("experiment with ID %s not found: %w (%v)", name, grpcerr.ErrNotFound, err)
	}
	logging.Error(ctx, "Failed to "+action+" in storage", "error", err)
	return fmt.Errorf("failed to %s for %s in storage: %w (%v)", action, name, grpcerr.ErrInternal, err)
}
