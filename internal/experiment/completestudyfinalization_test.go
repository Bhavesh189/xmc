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

package experiment_test

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/testing/protocmp"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
)

func seedExperiment(ctx context.Context, t *testing.T, st *spanner.Storage, exp *essmsgpb.Experiment) {
	t.Helper()
	if err := st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		return tx.Experiments.InsertExperiment(ctx, exp)
	}); err != nil {
		t.Fatalf("InsertExperiment(%s) failed: %v", exp.GetName(), err)
	}
}

func seedWorkUnit(ctx context.Context, t *testing.T, st *spanner.Storage, wu *essmsgpb.WorkUnit) {
	t.Helper()
	if err := st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		return tx.WorkUnits.InsertWorkUnits(ctx, []*essmsgpb.WorkUnit{wu})
	}); err != nil {
		t.Fatalf("InsertWorkUnits(%s) failed: %v", wu.GetName(), err)
	}
}

func TestCompleteStudyFinalization(t *testing.T) {
	ctx := context.Background()

	t.Run("clears_pending_and_is_idempotent", func(t *testing.T) {
		_, essClient := emulator.Setup(ctx, t)
		st, _ := spanner.NewStorage(essClient)

		now := time.Now().UTC().Truncate(time.Microsecond)
		study := &essmsgpb.Experiment{
			Name:           "experiments/101",
			Title:          "study",
			Creator:        "user@example.com",
			Urls:           []*essmsgpb.Url{},
			Tags:           []string{},
			Resources:      []*essmsgpb.ResourceSet{},
			ExperimentType: essmsgpb.Experiment_STUDY,
			TypeConfig:     &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()},
			Status: &essmsgpb.ExperimentStatus{
				ActiveState:              essmsgpb.ExperimentStatus_INACTIVE,
				LaunchState:              essmsgpb.ExperimentStatus_COMPLETED,
				StudyFinalizationPending: true,
				UpdateTime:               timestamppb.New(now),
			},
			CreateTime:   timestamppb.New(now),
			UpdateTime:   timestamppb.New(now),
			CompleteTime: timestamppb.New(now),
		}
		seedExperiment(ctx, t, st, study)

		got, err := experiment.CompleteStudyFinalization(ctx, st, 101, nil)
		if err != nil {
			t.Fatalf("CompleteStudyFinalization failed: %v", err)
		}
		if got.GetStatus().GetStudyFinalizationPending() {
			t.Errorf("StudyFinalizationPending = true, want false")
		}

		fetched, err := st.FetchExperiment(ctx, 101)
		if err != nil {
			t.Fatalf("FetchExperiment failed: %v", err)
		}
		if fetched.GetStatus().GetStudyFinalizationPending() {
			t.Errorf("persisted StudyFinalizationPending = true, want false")
		}

		// Repeat call is idempotent and does not mutate UpdateTime.
		got2, err := experiment.CompleteStudyFinalization(ctx, st, 101, nil)
		if err != nil {
			t.Fatalf("idempotent CompleteStudyFinalization failed: %v", err)
		}
		if got2.GetStatus().GetStudyFinalizationPending() {
			t.Errorf("idempotent StudyFinalizationPending = true, want false")
		}
		if !got2.GetUpdateTime().AsTime().Equal(got.GetUpdateTime().AsTime()) {
			t.Errorf("idempotent UpdateTime = %v, want %v", got2.GetUpdateTime().AsTime(), got.GetUpdateTime().AsTime())
		}
	})

	t.Run("not_found", func(t *testing.T) {
		_, essClient := emulator.Setup(ctx, t)
		st, _ := spanner.NewStorage(essClient)

		_, err := experiment.CompleteStudyFinalization(ctx, st, 9999, nil)
		if status.Code(err) != codes.NotFound {
			t.Errorf("CompleteStudyFinalization(missing) code = %v, want NotFound (err=%v)", status.Code(err), err)
		}
	})

	t.Run("non_study_returns_permission_denied", func(t *testing.T) {
		_, essClient := emulator.Setup(ctx, t)
		st, _ := spanner.NewStorage(essClient)

		now := time.Now().UTC().Truncate(time.Microsecond)
		std := &essmsgpb.Experiment{
			Name:           "experiments/102",
			Title:          "std",
			Creator:        "user@example.com",
			Urls:           []*essmsgpb.Url{},
			Tags:           []string{},
			Resources:      []*essmsgpb.ResourceSet{},
			ExperimentType: essmsgpb.Experiment_STANDARD,
			Status: &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_INACTIVE,
				LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
				UpdateTime:  timestamppb.New(now),
			},
			CreateTime:   timestamppb.New(now),
			UpdateTime:   timestamppb.New(now),
			CompleteTime: timestamppb.New(now),
		}
		seedExperiment(ctx, t, st, std)

		_, err := experiment.CompleteStudyFinalization(ctx, st, 102, nil)
		if !errors.Is(err, experiment.ErrCompleteFinalizationNonStudy) || !errors.Is(err, grpcerr.ErrPermissionDenied) {
			t.Errorf("CompleteStudyFinalization(STANDARD) error = %v, want ErrCompleteFinalizationNonStudy", err)
		}
	})

	preconditions := []struct {
		name        string
		activeState essmsgpb.ExperimentStatus_ActiveState
		launchState essmsgpb.ExperimentStatus_LaunchState
	}{
		{
			name:        "active_study",
			activeState: essmsgpb.ExperimentStatus_ACTIVE,
			launchState: essmsgpb.ExperimentStatus_COMPLETED,
		},
		{
			name:        "launching_study",
			activeState: essmsgpb.ExperimentStatus_INACTIVE,
			launchState: essmsgpb.ExperimentStatus_LAUNCHING,
		},
		{
			name:        "failed_study",
			activeState: essmsgpb.ExperimentStatus_INACTIVE,
			launchState: essmsgpb.ExperimentStatus_FAILED,
		},
	}
	for i, tc := range preconditions {
		t.Run(tc.name, func(t *testing.T) {
			_, essClient := emulator.Setup(ctx, t)
			st, _ := spanner.NewStorage(essClient)

			xid := int64(200 + i)
			now := time.Now().UTC().Truncate(time.Microsecond)
			study := &essmsgpb.Experiment{
				Name:           "experiments/" + []string{"200", "201", "202"}[i],
				Title:          tc.name,
				Creator:        "user@example.com",
				Urls:           []*essmsgpb.Url{},
				Tags:           []string{},
				Resources:      []*essmsgpb.ResourceSet{},
				ExperimentType: essmsgpb.Experiment_STUDY,
				TypeConfig:     &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()},
				Status: &essmsgpb.ExperimentStatus{
					ActiveState:              tc.activeState,
					LaunchState:              tc.launchState,
					StudyFinalizationPending: true,
					UpdateTime:               timestamppb.New(now),
				},
				CreateTime: timestamppb.New(now),
				UpdateTime: timestamppb.New(now),
			}
			seedExperiment(ctx, t, st, study)

			_, err := experiment.CompleteStudyFinalization(ctx, st, xid, nil)
			if !errors.Is(err, experiment.ErrCompleteFinalizationPrecondition) || !errors.Is(err, grpcerr.ErrFailedPrecondition) {
				t.Errorf("CompleteStudyFinalization(%s) error = %v, want ErrCompleteFinalizationPrecondition", tc.name, err)
			}
		})
	}

	t.Run("persists_best_trial_and_idempotent_replay_does_not_overwrite", func(t *testing.T) {
		_, essClient := emulator.Setup(ctx, t)
		st, _ := spanner.NewStorage(essClient)
		now := time.Now().UTC().Truncate(time.Microsecond)
		seedExperiment(ctx, t, st, &essmsgpb.Experiment{
			Name: "experiments/301", Title: "study", Creator: "user@example.com",
			Urls: []*essmsgpb.Url{}, Tags: []string{}, Resources: []*essmsgpb.ResourceSet{},
			ExperimentType: essmsgpb.Experiment_STUDY,
			TypeConfig:     &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()},
			Status: &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_INACTIVE, LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
				StudyFinalizationPending: true, UpdateTime: timestamppb.New(now),
			},
			CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now), CompleteTime: timestamppb.New(now),
		})
		seedWorkUnit(ctx, t, st, &essmsgpb.WorkUnit{
			Name: "experiments/301/workUnits/2", TrialId: "trial-stored-2",
			Urls: []*essmsgpb.Url{}, Tags: []string{},
			Executable: &essmsgpb.Executable{SchedulingConstraints: &essmsgpb.SchedulingConstraints{}},
			CurrentWorkUnitExecution: &essmsgpb.WorkUnitExecution{
				Name:       "experiments/301/workUnits/2/executions/1",
				Metadata:   &essmsgpb.WorkUnitExecutionMetadata{},
				Status:     &essmsgpb.WorkUnitStatus{State: essmsgpb.WorkUnitStatus_COMPLETED, StateUpdateTime: timestamppb.New(now)},
				CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now),
			},
			CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now),
		})
		reqResult := &essmsgpb.StudyResult{
			Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND,
			BestTrial: &essmsgpb.StudyResult_BestTrial{
				WorkUnit: "experiments/301/workUnits/2", TrialId: "spoofed-trial-id", ObjectiveValue: 0.0, Step: 42,
			},
		}
		wantResult := &essmsgpb.StudyResult{
			Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND,
			BestTrial: &essmsgpb.StudyResult_BestTrial{
				WorkUnit: "experiments/301/workUnits/2", TrialId: "trial-stored-2", ObjectiveValue: 0.0, Step: 42,
			},
		}
		got, err := experiment.CompleteStudyFinalization(ctx, st, 301, reqResult)
		if err != nil {
			t.Fatalf("CompleteStudyFinalization() error = %v", err)
		}
		if diff := cmp.Diff(wantResult, got.GetStudyResult(), protocmp.Transform()); diff != "" {
			t.Errorf("StudyResult mismatch (-want +got):\n%s", diff)
		}
		// Replay with a different result must not overwrite the stored result.
		gotReplay, err := experiment.CompleteStudyFinalization(ctx, st, 301, &essmsgpb.StudyResult{
			Outcome: essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL,
		})
		if err != nil {
			t.Fatalf("idempotent replay error = %v", err)
		}
		if diff := cmp.Diff(wantResult, gotReplay.GetStudyResult(), protocmp.Transform()); diff != "" {
			t.Errorf("replay overwrote StudyResult (-want +got):\n%s", diff)
		}
		fetched, err := st.FetchExperiment(ctx, 301)
		if err != nil {
			t.Fatalf("FetchExperiment() error = %v", err)
		}
		if diff := cmp.Diff(wantResult, fetched.GetStudyResult(), protocmp.Transform()); diff != "" {
			t.Errorf("persisted StudyResult mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("persists_no_eligible_trial_and_rejects_invalid_results", func(t *testing.T) {
		_, essClient := emulator.Setup(ctx, t)
		st, _ := spanner.NewStorage(essClient)
		now := time.Now().UTC().Truncate(time.Microsecond)
		seedExperiment(ctx, t, st, &essmsgpb.Experiment{
			Name: "experiments/302", Title: "study", Creator: "user@example.com",
			Urls: []*essmsgpb.Url{}, Tags: []string{}, Resources: []*essmsgpb.ResourceSet{},
			ExperimentType: essmsgpb.Experiment_STUDY,
			TypeConfig:     &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()},
			Status: &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_INACTIVE, LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
				StudyFinalizationPending: true, UpdateTime: timestamppb.New(now),
			},
			CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now), CompleteTime: timestamppb.New(now),
		})
		seedWorkUnit(ctx, t, st, &essmsgpb.WorkUnit{
			Name: "experiments/302/workUnits/1", TrialId: "trial-failed",
			Urls: []*essmsgpb.Url{}, Tags: []string{},
			Executable: &essmsgpb.Executable{SchedulingConstraints: &essmsgpb.SchedulingConstraints{}},
			CurrentWorkUnitExecution: &essmsgpb.WorkUnitExecution{
				Name:       "experiments/302/workUnits/1/executions/1",
				Metadata:   &essmsgpb.WorkUnitExecutionMetadata{},
				Status:     &essmsgpb.WorkUnitStatus{State: essmsgpb.WorkUnitStatus_FAILED, StateUpdateTime: timestamppb.New(now)},
				CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now),
			},
			CreateTime: timestamppb.New(now), UpdateTime: timestamppb.New(now),
		})
		invalid := []struct {
			name string
			res  *essmsgpb.StudyResult
		}{
			{name: "unspecified_outcome", res: &essmsgpb.StudyResult{}},
			{name: "no_eligible_with_best", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/302/workUnits/1"}}},
			{name: "best_missing", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND}},
			{name: "nan_objective", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/302/workUnits/1", ObjectiveValue: math.NaN()}}},
			{name: "inf_objective", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/302/workUnits/1", ObjectiveValue: math.Inf(1)}}},
			{name: "wrong_experiment_wu", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/999/workUnits/1", ObjectiveValue: 1.0}}},
			{name: "missing_wu", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/302/workUnits/99", ObjectiveValue: 1.0}}},
			{name: "failed_wu", res: &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &essmsgpb.StudyResult_BestTrial{WorkUnit: "experiments/302/workUnits/1", ObjectiveValue: 1.0}}},
		}
		for _, tc := range invalid {
			if _, err := experiment.CompleteStudyFinalization(ctx, st, 302, tc.res); !errors.Is(err, experiment.ErrCompleteFinalizationInvalidResult) {
				t.Errorf("%s: err = %v, want ErrCompleteFinalizationInvalidResult", tc.name, err)
			}
		}
		got, err := experiment.CompleteStudyFinalization(ctx, st, 302, &essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL})
		if err != nil {
			t.Fatalf("CompleteStudyFinalization(NO_ELIGIBLE_TRIAL) error = %v", err)
		}
		if diff := cmp.Diff(&essmsgpb.StudyResult{Outcome: essmsgpb.StudyResult_NO_ELIGIBLE_TRIAL}, got.GetStudyResult(), protocmp.Transform()); diff != "" {
			t.Errorf("StudyResult mismatch (-want +got):\n%s", diff)
		}
	})
}
