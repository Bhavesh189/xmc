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

package experiment_test

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	cloudspanner "cloud.google.com/go/spanner"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
	spannerexp "xmanager_cloud/internal/storage/spanner/experiment"
	spannerutils "xmanager_cloud/internal/storage/spanner/utils"
	"xmanager_cloud/internal/validator"
)

func seedStaleStudyTestExperiment(
	ctx context.Context,
	t *testing.T,
	s *spanner.Storage,
	client *cloudspanner.Client,
	xid int64,
	expType essmsgpb.Experiment_ExperimentType,
	activeState essmsgpb.ExperimentStatus_ActiveState,
	finalizationPending bool,
	createTime time.Time,
	lastReconcileTime *time.Time,
) {
	t.Helper()
	exp := &essmsgpb.Experiment{
		Name:           validator.ConstructExperimentName(xid),
		Title:          "stale-study-test",
		Creator:        "test@example.com",
		Urls:           []*essmsgpb.Url{},
		Tags:           []string{},
		Resources:      []*essmsgpb.ResourceSet{},
		ExperimentType: expType,
		Status: &essmsgpb.ExperimentStatus{
			ActiveState:              activeState,
			LaunchState:              essmsgpb.ExperimentStatus_LAUNCHING,
			StudyFinalizationPending: finalizationPending,
			UpdateTime:               timestamppb.New(createTime),
		},
		CreateTime: timestamppb.New(createTime),
		UpdateTime: timestamppb.New(createTime),
	}
	if expType == essmsgpb.Experiment_STUDY {
		exp.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
	}
	if err := s.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		return tx.Experiments.InsertExperiment(ctx, exp)
	}); err != nil {
		t.Fatalf("InsertExperiment(%d) failed: %v", xid, err)
	}

	cols := []string{"BitReversedXid", "CreateTime"}
	vals := []any{spannerutils.ReverseBits(xid), createTime.UTC()}
	if lastReconcileTime != nil {
		cols = append(cols, "LastReconcileTime")
		vals = append(vals, lastReconcileTime.UTC())
	}
	if _, err := client.Apply(ctx, []*cloudspanner.Mutation{
		cloudspanner.Update("Experiments", cols, vals),
	}); err != nil {
		t.Fatalf("Apply(timestamps for %d) failed: %v", xid, err)
	}
}

func TestListStaleStudies(t *testing.T) {
	ctx := context.Background()

	t.Run("validation_errors", func(t *testing.T) {
		var nilRepo *spannerexp.Repository
		if _, _, err := nilRepo.ListStaleStudies(ctx, time.Now().UTC(), 10, ""); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("nilRepo.ListStaleStudies() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
		emptyRepo := &spannerexp.Repository{}
		if _, _, err := emptyRepo.ListStaleStudies(ctx, time.Now().UTC(), 10, ""); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("emptyRepo.ListStaleStudies() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
	})

	_, essClient := emulator.Setup(ctx, t)
	s, err := spanner.NewStorage(essClient)
	if err != nil {
		t.Fatalf("NewStorage() failed: %v", err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-30 * time.Second)

	t.Run("invalid_arguments", func(t *testing.T) {
		tests := []struct {
			name      string
			cutoff    time.Time
			pageSize  int
			pageToken string
			wantErr   error
		}{
			{name: "zero_cutoff", cutoff: time.Time{}, pageSize: 10, wantErr: grpcerr.ErrInvalidArgument},
			{name: "zero_page_size", cutoff: cutoff, pageSize: 0, wantErr: grpcerr.ErrInvalidArgument},
			{name: "negative_page_size", cutoff: cutoff, pageSize: -1, wantErr: grpcerr.ErrInvalidArgument},
			{name: "invalid_page_token", cutoff: cutoff, pageSize: 10, pageToken: "not-an-int", wantErr: storage.ErrInvalidPageToken},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if _, _, err := s.ListStaleStudies(ctx, tc.cutoff, tc.pageSize, tc.pageToken); !errors.Is(err, tc.wantErr) {
					t.Errorf("ListStaleStudies() error = %v, want %v", err, tc.wantErr)
				}
			})
		}
	})

	staleTime := cutoff.Add(-1 * time.Second)
	exactCutoff := cutoff
	freshTime := cutoff.Add(1 * time.Second)
	oldCreate := cutoff.Add(-10 * time.Minute)

	// Included studies:
	// 101: ACTIVE, never ticked, CreateTime < cutoff (> 30s)
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 101, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, staleTime, nil)
	// 102: ACTIVE, ticked, LastReconcileTime < cutoff (> 30s)
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 102, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &staleTime)
	// 103: INACTIVE + study_finalization_pending = true, stale heartbeat
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 103, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, true, oldCreate, &staleTime)
	// 104: INACTIVE + study_finalization_pending = true, never ticked, stale CreateTime
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 104, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, true, staleTime, nil)

	// Excluded experiments:
	// 201: ACTIVE, never ticked, CreateTime == cutoff (exact 30s boundary excluded)
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 201, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, exactCutoff, nil)
	// 202: ACTIVE, ticked, LastReconcileTime == cutoff (exact 30s boundary excluded)
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 202, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &exactCutoff)
	// 203: ACTIVE, old CreateTime but fresh LastReconcileTime (> cutoff)
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 203, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &freshTime)
	// 204: INACTIVE + study_finalization_pending = false, stale
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 204, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, false, oldCreate, &staleTime)
	// 205: STANDARD experiment, ACTIVE, stale
	seedStaleStudyTestExperiment(ctx, t, s, essClient, 205, essmsgpb.Experiment_STANDARD, essmsgpb.ExperimentStatus_ACTIVE, false, staleTime, nil)

	t.Run("filtering_and_boundary_semantics", func(t *testing.T) {
		got, nextToken, err := s.ListStaleStudies(ctx, cutoff, 20, "")
		if err != nil {
			t.Fatalf("ListStaleStudies() failed: %v", err)
		}
		if nextToken != "" {
			t.Errorf("nextToken = %q, want empty", nextToken)
		}
		sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
		want := []int64{101, 102, 103, 104}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("ListStaleStudies() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("multi_page_pagination", func(t *testing.T) {
		var collected []int64
		var pageToken string
		pages := 0
		for {
			page, next, err := s.ListStaleStudies(ctx, cutoff, 2, pageToken)
			if err != nil {
				t.Fatalf("ListStaleStudies(page %d) failed: %v", pages, err)
			}
			if len(page) > 2 {
				t.Fatalf("page %d len = %d, want <= 2", pages, len(page))
			}
			collected = append(collected, page...)
			pages++
			if next == "" {
				break
			}
			pageToken = next
		}
		if pages != 2 {
			t.Errorf("pages = %d, want 2", pages)
		}
		// Order must be strictly increasing by BitReversedXid.
		for i := 1; i < len(collected); i++ {
			if spannerutils.ReverseBits(collected[i-1]) >= spannerutils.ReverseBits(collected[i]) {
				t.Errorf("results not ordered by BitReversedXid ASC: %v", collected)
			}
		}
		sort.Slice(collected, func(i, j int) bool { return collected[i] < collected[j] })
		want := []int64{101, 102, 103, 104}
		if diff := cmp.Diff(want, collected); diff != "" {
			t.Errorf("paginated ListStaleStudies() mismatch (-want +got):\n%s", diff)
		}
	})
}
