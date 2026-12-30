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
	"testing"
	"time"

	cloudspanner "cloud.google.com/go/spanner"
	fmpb "google.golang.org/protobuf/types/known/fieldmaskpb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
	spannerexp "xmanager_cloud/internal/storage/spanner/experiment"
	spannerutils "xmanager_cloud/internal/storage/spanner/utils"
)

func readLastReconcileTime(ctx context.Context, t *testing.T, client *cloudspanner.Client, xid int64) cloudspanner.NullTime {
	t.Helper()
	row, err := client.Single().ReadRow(ctx, "Experiments", cloudspanner.Key{spannerutils.ReverseBits(xid)}, []string{"LastReconcileTime"})
	if err != nil {
		t.Fatalf("ReadRow(LastReconcileTime) failed: %v", err)
	}
	var got cloudspanner.NullTime
	if err := row.ColumnByName("LastReconcileTime", &got); err != nil {
		t.Fatalf("ColumnByName(LastReconcileTime) failed: %v", err)
	}
	return got
}

func TestRecordStudyReconcileHeartbeat(t *testing.T) {
	ctx := context.Background()

	t.Run("validation_errors", func(t *testing.T) {
		var nilRepo *spannerexp.Repository
		if err := nilRepo.RecordStudyReconcileHeartbeat(ctx, 1, time.Now().UTC()); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("nilRepo.RecordStudyReconcileHeartbeat() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
		emptyRepo := &spannerexp.Repository{}
		if err := emptyRepo.RecordStudyReconcileHeartbeat(ctx, 1, time.Now().UTC()); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("emptyRepo.RecordStudyReconcileHeartbeat() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
	})

	_, essClient := emulator.Setup(ctx, t)
	s, err := spanner.NewStorage(essClient)
	if err != nil {
		t.Fatalf("NewStorage() failed: %v", err)
	}

	t.Run("invalid_arguments", func(t *testing.T) {
		tests := []struct {
			name string
			xid  int64
			ts   time.Time
		}{
			{name: "zero_xid", xid: 0, ts: time.Now().UTC()},
			{name: "negative_xid", xid: -5, ts: time.Now().UTC()},
			{name: "zero_time", xid: 1, ts: time.Time{}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if err := s.RecordStudyReconcileHeartbeat(ctx, tc.xid, tc.ts); !errors.Is(err, grpcerr.ErrInvalidArgument) {
					t.Errorf("RecordStudyReconcileHeartbeat(%d, %v) error = %v, want %v", tc.xid, tc.ts, err, grpcerr.ErrInvalidArgument)
				}
			})
		}
	})

	t.Run("not_found", func(t *testing.T) {
		if err := s.RecordStudyReconcileHeartbeat(ctx, 999999, time.Now().UTC()); !errors.Is(err, grpcerr.ErrNotFound) {
			t.Errorf("RecordStudyReconcileHeartbeat(missing) error = %v, want %v", err, grpcerr.ErrNotFound)
		}
	})

	t.Run("monotonic_and_preserves_update_times", func(t *testing.T) {
		const xid = int64(501)
		created := spanner.CreateBlankExperiment(ctx, t, s, xid)
		origUpdateTime := created.GetUpdateTime().AsTime()
		origStatusUpdateTime := created.GetStatus().GetUpdateTime().AsTime()

		if got := readLastReconcileTime(ctx, t, essClient, xid); got.Valid {
			t.Fatalf("initial LastReconcileTime = %v, want NULL", got.Time)
		}

		t1 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		t2 := t1.Add(30 * time.Second)
		t0 := t1.Add(-30 * time.Second)

		if err := s.RecordStudyReconcileHeartbeat(ctx, xid, t1); err != nil {
			t.Fatalf("RecordStudyReconcileHeartbeat(t1) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essClient, xid); !got.Valid || !got.Time.Equal(t1) {
			t.Fatalf("LastReconcileTime after t1 = (%v, valid=%v), want %v", got.Time, got.Valid, t1)
		}

		if err := s.RecordStudyReconcileHeartbeat(ctx, xid, t2); err != nil {
			t.Fatalf("RecordStudyReconcileHeartbeat(t2) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essClient, xid); !got.Valid || !got.Time.Equal(t2) {
			t.Fatalf("LastReconcileTime after t2 = (%v, valid=%v), want %v", got.Time, got.Valid, t2)
		}

		// Older and equal timestamps must not regress LastReconcileTime.
		for _, stale := range []time.Time{t0, t1, t2} {
			if err := s.RecordStudyReconcileHeartbeat(ctx, xid, stale); err != nil {
				t.Fatalf("RecordStudyReconcileHeartbeat(%v) failed: %v", stale, err)
			}
			if got := readLastReconcileTime(ctx, t, essClient, xid); !got.Valid || !got.Time.Equal(t2) {
				t.Fatalf("LastReconcileTime after stale %v = (%v, valid=%v), want %v", stale, got.Time, got.Valid, t2)
			}
		}

		after, err := s.FetchExperiment(ctx, xid)
		if err != nil {
			t.Fatalf("FetchExperiment() failed: %v", err)
		}
		if !after.GetUpdateTime().AsTime().Equal(origUpdateTime) {
			t.Errorf("Experiments.UpdateTime changed: got %v, want %v", after.GetUpdateTime().AsTime(), origUpdateTime)
		}
		if !after.GetStatus().GetUpdateTime().AsTime().Equal(origStatusUpdateTime) {
			t.Errorf("Status.update_time changed: got %v, want %v", after.GetStatus().GetUpdateTime().AsTime(), origStatusUpdateTime)
		}

		// Partial UpdateExperiment must preserve LastReconcileTime (no DEFAULT reset).
		if _, err := s.UpdateExperiment(ctx, &storage.ExperimentUpdate{
			XID:        xid,
			Experiment: &essmsgpb.Experiment{Title: "updated-title"},
			UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
		}); err != nil {
			t.Fatalf("UpdateExperiment(title) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essClient, xid); !got.Valid || !got.Time.Equal(t2) {
			t.Fatalf("LastReconcileTime after UpdateExperiment(title) = (%v, valid=%v), want %v", got.Time, got.Valid, t2)
		}
	})
}
