// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package validator

import (
	"fmt"

	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
)

const (
	// maxBatchCreateWorkUnits is the maximum number of requests in a BatchCreateWorkUnitsRequest.
	maxBatchCreateWorkUnits = 500
)

// ValidateCreateWorkUnitRequest validates the given CreateWorkUnitRequest.
func ValidateCreateWorkUnitRequest(in *essmsgpb.CreateWorkUnitRequest) error {
	if in == nil {
		return fmt.Errorf("request cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if _, err := ValidateExperimentName(in.GetParent()); err != nil {
		return fmt.Errorf("parent must be in the format experiments/{xid}: %w", err)
	}
	if in.GetWorkUnit() == nil {
		return fmt.Errorf("work_unit cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	wu := in.GetWorkUnit()
	if wu.GetName() != "" {
		return fmt.Errorf("work_unit.name must be empty for CreateWorkUnitRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if wu.GetCreateTime() != nil {
		return fmt.Errorf("work_unit.create_time must be empty for CreateWorkUnitRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if wu.GetUpdateTime() != nil {
		return fmt.Errorf("work_unit.update_time must be empty for CreateWorkUnitRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if wu.GetCurrentWorkUnitExecution() != nil {
		return fmt.Errorf("work_unit.current_work_unit_execution must be empty for CreateWorkUnitRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if err := validateWorkUnitMetadata(wu); err != nil {
		return err
	}
	if wu.GetExecutable() == nil {
		return fmt.Errorf("work_unit.executable cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if wu.GetWorkUnitType() == essmsgpb.WorkUnit_WORK_UNIT_TYPE_UNSPECIFIED {
		return fmt.Errorf("work_unit.work_unit_type cannot be empty: %w", grpcerr.ErrInvalidArgument)
	}
	return validateJobSetExecutable(wu.GetExecutable(), "work_unit.executable")
}

// ValidateBatchCreateWorkUnitsRequest validates the given BatchCreateWorkUnitsRequest and each of
// its requests, and returns the XID of its parent. The parent of each request must be empty or the
// batch parent, work_unit_id must be unset because the server assigns the IDs, and trial IDs must be
// unique within the batch.
func ValidateBatchCreateWorkUnitsRequest(in *essmsgpb.BatchCreateWorkUnitsRequest) (int64, error) {
	xid, err := ValidateExperimentName(in.GetParent())
	if err != nil {
		return 0, fmt.Errorf("parent must be in the format experiments/{xid}: %v: %w", err, grpcerr.ErrInvalidArgument)
	}
	if n := len(in.GetRequests()); n == 0 || n > maxBatchCreateWorkUnits {
		return 0, fmt.Errorf("requests must contain between 1 and %d requests, got %d: %w", maxBatchCreateWorkUnits, n, grpcerr.ErrInvalidArgument)
	}
	trialIDs := make(map[string]bool, len(in.GetRequests()))
	for i, req := range in.GetRequests() {
		if err := validateBatchedCreateWorkUnitRequest(in.GetParent(), req, trialIDs); err != nil {
			return 0, fmt.Errorf("requests[%d]: %w", i, err)
		}
	}
	return xid, nil
}

// validateBatchedCreateWorkUnitRequest validates one request of a batch with parent, and records
// its trial ID, when set, in trialIDs. A nil request or a nil work_unit is rejected.
func validateBatchedCreateWorkUnitRequest(parent string, req *essmsgpb.CreateWorkUnitRequest, trialIDs map[string]bool) error {
	if req == nil {
		return fmt.Errorf("request cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if req.GetParent() != "" && req.GetParent() != parent {
		return fmt.Errorf("parent must be empty or %q: %w", parent, grpcerr.ErrInvalidArgument)
	}
	if req.GetWorkUnitId() != 0 {
		return fmt.Errorf("work_unit_id must be unset, the server assigns work unit IDs: %w", grpcerr.ErrInvalidArgument)
	}
	if err := ValidateCreateWorkUnitRequest(&essmsgpb.CreateWorkUnitRequest{Parent: parent, WorkUnit: req.GetWorkUnit()}); err != nil {
		return err
	}
	trialID := req.GetWorkUnit().GetTrialId()
	if trialID == "" {
		return nil
	}
	if trialIDs[trialID] {
		return fmt.Errorf("work_unit.trial_id %q is not unique in the batch: %w", trialID, grpcerr.ErrInvalidArgument)
	}
	trialIDs[trialID] = true
	return nil
}

func validateWorkUnitMetadata(wu *essmsgpb.WorkUnit) error {
	return validateMetadataLimits("work_unit", wu.GetTags(), wu.GetNotes(), wu.GetUrls())
}
