// Copyright 2026 Google LLC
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

package experiment

import (
	"context"
	"fmt"
	"math"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/validator"
)

var (
	// ErrCompleteFinalizationNonStudy is returned when CompleteStudyFinalization is called on a
	// non-STUDY experiment.
	ErrCompleteFinalizationNonStudy = fmt.Errorf("CompleteStudyFinalization is only supported on STUDY experiments: %w", grpcerr.ErrPermissionDenied)

	// ErrCompleteFinalizationPrecondition is returned when CompleteStudyFinalization is called
	// before the study is INACTIVE with launch_state COMPLETED.
	ErrCompleteFinalizationPrecondition = fmt.Errorf("study must be INACTIVE with launch_state COMPLETED before completing finalization: %w", grpcerr.ErrFailedPrecondition)

	// ErrCompleteFinalizationInvalidResult is returned when a supplied StudyResult fails
	// structural, objective-finiteness, ownership, or work-unit state validation.
	ErrCompleteFinalizationInvalidResult = fmt.Errorf("invalid study_result: %w", grpcerr.ErrInvalidArgument)
)

// CompleteStudyFinalization clears study_finalization_pending and optionally persists reqResult for
// a STUDY experiment whose launch has completed and whose child work units are all terminal
// (INACTIVE). It is idempotent when study_finalization_pending is already false and never
// overwrites an already-finalized study's result.
func CompleteStudyFinalization(ctx context.Context, txRunner storage.TransactionRunner, xid int64, reqResult *essmsgpb.StudyResult) (*essmsgpb.Experiment, error) {
	ctx = logging.WithExperimentName(ctx, validator.ConstructExperimentName(xid))
	logging.Info(ctx, "Completing study finalization")

	bestWID, err := validateStudyResultInput(xid, reqResult)
	if err != nil {
		return nil, err
	}

	var updatedExp *essmsgpb.Experiment
	var idempotent bool
	err = txRunner.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		var err error
		updatedExp, err = tx.Experiments.FetchExperiment(ctx, xid)
		if err != nil {
			return err
		}
		if err := validateCompleteStudyFinalization(xid, updatedExp); err != nil {
			return err
		}
		if !updatedExp.GetStatus().GetStudyFinalizationPending() {
			idempotent = true
			return nil
		}
		resolved, err := resolveStudyResult(ctx, tx, xid, bestWID, reqResult)
		if err != nil {
			return err
		}
		now := timestamppb.New(time.Now())
		updatedExp.Status.StudyFinalizationPending = false
		updatedExp.Status.UpdateTime = now
		updatedExp.UpdateTime = now
		if resolved != nil {
			updatedExp.StudyResult = resolved
		}
		return tx.Experiments.UpdateExperimentStatus(ctx, updatedExp)
	})
	if err != nil {
		logging.Error(ctx, "Failed to complete study finalization", "error", err)
		return nil, err
	}
	if idempotent {
		logging.Info(ctx, "Study finalization already completed; returning idempotently")
		return updatedExp, nil
	}
	logging.Info(ctx, "Completed study finalization", "updatedExperiment", updatedExp)
	return updatedExp, nil
}

func validateStudyResultInput(xid int64, res *essmsgpb.StudyResult) (int64, error) {
	if res == nil {
		return 0, nil
	}
	switch res.GetOutcome() {
	case essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL:
		if res.GetBestTrial() != nil {
			return 0, fmt.Errorf("best_trial must be unset for NO_ELIGIBLE_TRIAL: %w", ErrCompleteFinalizationInvalidResult)
		}
		return 0, nil
	case essmsgpb.StudyResult_BEST_TRIAL_FOUND:
		best := res.GetBestTrial()
		if best == nil {
			return 0, fmt.Errorf("best_trial is required for BEST_TRIAL_FOUND: %w", ErrCompleteFinalizationInvalidResult)
		}
		if v := best.GetObjectiveValue(); math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("best_trial.objective_value must be finite: %w", ErrCompleteFinalizationInvalidResult)
		}
		wuXID, wid, err := validator.ValidateWorkUnitName(best.GetWorkUnit())
		if err != nil {
			return 0, fmt.Errorf("invalid best_trial.work_unit %q: %v: %w", best.GetWorkUnit(), err, ErrCompleteFinalizationInvalidResult)
		}
		if wuXID != xid {
			return 0, fmt.Errorf("best_trial.work_unit %q does not belong to experiment %d: %w", best.GetWorkUnit(), xid, ErrCompleteFinalizationInvalidResult)
		}
		return wid, nil
	default:
		return 0, fmt.Errorf("unsupported outcome %v: %w", res.GetOutcome(), ErrCompleteFinalizationInvalidResult)
	}
}

func resolveStudyResult(ctx context.Context, tx *storage.Transaction, xid, bestWID int64, req *essmsgpb.StudyResult) (*essmsgpb.StudyResult, error) {
	if req == nil {
		return nil, nil
	}
	if req.GetOutcome() == essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL {
		return &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL}, nil
	}
	wuName := validator.ConstructWorkUnitName(xid, bestWID)
	wu, err := tx.WorkUnits.FetchWorkUnit(ctx, xid, bestWID)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, fmt.Errorf("work unit %s not found: %w", wuName, ErrCompleteFinalizationInvalidResult)
		}
		return nil, err
	}
	if state := wu.GetCurrentWorkUnitExecution().GetStatus().GetState(); state != essmsgpb.WorkUnitStatus_COMPLETED {
		return nil, fmt.Errorf("work unit %s has state %v, must be COMPLETED: %w", wuName, state, ErrCompleteFinalizationInvalidResult)
	}
	return &essmsgpb.StudyResult{
		Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND,
		BestTrial: &essmsgpb.StudyResult_BestTrial{
			WorkUnit: wuName, TrialId: wu.GetTrialId(), ObjectiveValue: req.GetBestTrial().GetObjectiveValue(), Step: req.GetBestTrial().GetStep(),
		},
	}, nil
}

func validateCompleteStudyFinalization(xid int64, exp *essmsgpb.Experiment) error {
	if exp.GetExperimentType() != essmsgpb.Experiment_STUDY {
		return fmt.Errorf("experiment %d has type %v: %w", xid, exp.GetExperimentType(), ErrCompleteFinalizationNonStudy)
	}
	st := exp.GetStatus()
	if st.GetActiveState() != essmsgpb.ExperimentStatus_INACTIVE || st.GetLaunchState() != essmsgpb.ExperimentStatus_COMPLETED {
		return fmt.Errorf("experiment %d has active_state=%v, launch_state=%v: %w", xid, st.GetActiveState(), st.GetLaunchState(), ErrCompleteFinalizationPrecondition)
	}
	return nil
}
