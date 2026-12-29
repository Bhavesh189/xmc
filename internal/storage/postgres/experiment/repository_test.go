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

//revive:disable:file-length-limit -- Postgres experiment repository integration tests; to be split by operation

package experiment

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	fmpb "google.golang.org/protobuf/types/known/fieldmaskpb"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/postgres/pgdb"
	postgrestest "xmanager_cloud/internal/storage/postgres/testing"
	"xmanager_cloud/internal/validator"
)

var (
	baseTime = time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)

	baseExperiment = &essmsgpb.Experiment{
		Name:     "experiments/100",
		Title:    "Baseline Experiment",
		Creator:  "researcher@example.com",
		Priority: 2,
		Urls:     []*essmsgpb.Url{{Url: "https://example.com/exp/100", DisplayName: "Dashboard"}},
		Tags:     []string{"baseline", "llm"},
		Notes:    "Initial baseline notes",
		Resources: []*essmsgpb.ResourceSet{
			{
				Resources: &essmsgpb.ResourceSet_CpuResources{
					CpuResources: &essmsgpb.CpuResources{CpuMillicores: 2000, MemoryBytes: 4096},
				},
			},
		},
		Status: &essmsgpb.ExperimentStatus{
			ActiveState: essmsgpb.ExperimentStatus_ACTIVE,
			LaunchState: essmsgpb.ExperimentStatus_LAUNCHING,
			UpdateTime:  timestamppb.New(baseTime),
		},
		CreateTime: timestamppb.New(baseTime),
		UpdateTime: timestamppb.New(baseTime),
	}
)

func seedExperiment(ctx context.Context, t *testing.T, pool *pgxpool.Pool, exp *essmsgpb.Experiment) *essmsgpb.Experiment {
	t.Helper()
	err := pgdb.RunInTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return NewTxRepository(tx).InsertExperiment(ctx, exp)
	})
	if err != nil {
		t.Fatalf("InsertExperiment(%q) failed: %v", exp.GetName(), err)
	}
	return exp
}

func TestRepository_ValidationAndNilHandle(t *testing.T) {
	ctx := context.Background()
	nilRepo := NewRepository(nil)
	nilTxRepo := nilRepo.WithTx(nil)

	if _, err := nilRepo.FetchExperiment(ctx, 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("FetchExperiment(0) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilRepo.FetchExperiment(ctx, 1); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.FetchExperiment(1) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := nilRepo.FetchExperimentStatus(ctx, 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("FetchExperimentStatus(0) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilRepo.FetchExperimentStatus(ctx, 1); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.FetchExperimentStatus(1) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := nilRepo.FetchDriftedComponents(ctx, 0, 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("FetchDriftedComponents(0) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilRepo.FetchDriftedComponents(ctx, -1, 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("FetchDriftedComponents(-1) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilRepo.FetchDriftedComponents(ctx, 1, 0); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.FetchDriftedComponents(1) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := nilRepo.FetchExperimentSnapshotComponents(ctx, 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("FetchExperimentSnapshotComponents(0) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilRepo.FetchExperimentSnapshotComponents(ctx, 1); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.FetchExperimentSnapshotComponents(1) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, _, err := nilRepo.ListExperiments(ctx, 10, "", "", "", 0); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.ListExperiments() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := nilRepo.UpdateExperiment(ctx, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("nilRepo.UpdateExperiment(nil) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	validUpdate := &storage.ExperimentUpdate{
		XID:        1,
		Experiment: &essmsgpb.Experiment{Title: "t"},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
	}
	if _, err := nilRepo.UpdateExperiment(ctx, validUpdate); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilRepo.UpdateExperiment(valid) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := nilTxRepo.FetchExperiment(ctx, 1); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilTxRepo.FetchExperiment(1) error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if err := nilTxRepo.InsertExperiment(ctx, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("InsertExperiment(nil) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if err := nilTxRepo.InsertExperiment(ctx, &essmsgpb.Experiment{Name: "bad"}); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("InsertExperiment(bad) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if err := nilTxRepo.InsertExperiment(ctx, baseExperiment); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("nilTxRepo.InsertExperiment() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if err := nilTxRepo.UpdateExperimentStatus(ctx, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("UpdateExperimentStatus(nil) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if err := nilTxRepo.UpdateExperimentResources(ctx, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("UpdateExperimentResources(nil) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
}

func TestExtractExperimentCursor(t *testing.T) {
	if _, err := ExtractExperimentCursor(nil); err == nil {
		t.Error("ExtractExperimentCursor(nil) = nil, want error")
	}
	if _, err := ExtractExperimentCursor(&essmsgpb.Experiment{Name: "bad"}); err == nil {
		t.Error("ExtractExperimentCursor(bad) = nil, want error")
	}

	completeTime := baseTime.Add(time.Hour)
	exp := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.CompleteTime = timestamppb.New(completeTime)
	})
	cursor, err := ExtractExperimentCursor(exp)
	if err != nil {
		t.Fatalf("ExtractExperimentCursor() failed: %v", err)
	}
	if _, hasBitRev := cursor["bit_reversed_xid"]; hasBitRev {
		t.Error("ExtractExperimentCursor() included bit_reversed_xid, want omitted for PostgreSQL")
	}
	if cursor["xid"] != int64(100) || cursor["completed"] != completeTime {
		t.Errorf("ExtractExperimentCursor() = %v, want xid=100 and completed=%v", cursor, completeTime)
	}
}

func TestInsertAndFetchExperiment(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, baseExperiment)

	got, err := repo.FetchExperiment(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperiment(100) failed: %v", err)
	}
	if diff := cmp.Diff(baseExperiment, got, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(100) diff (-want +got):\n%s", diff)
	}

	gotStatus, err := repo.FetchExperimentStatus(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperimentStatus(100) failed: %v", err)
	}
	if diff := cmp.Diff(baseExperiment.GetStatus(), gotStatus, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperimentStatus(100) diff (-want +got):\n%s", diff)
	}

	// Duplicate insert must return ErrAlreadyExists.
	err = pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		return NewTxRepository(tx).InsertExperiment(ctx, baseExperiment)
	})
	if !errors.Is(err, grpcerr.ErrAlreadyExists) {
		t.Errorf("duplicate InsertExperiment error = %v, want %v", err, grpcerr.ErrAlreadyExists)
	}

	// Nil Status must serialize to empty NOT NULL bytea and round-trip as an empty ExperimentStatus.
	nilStatusExp := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = "experiments/101"
		e.Status = nil
	})
	seedExperiment(ctx, t, essPool, nilStatusExp)
	gotNilStatus, err := repo.FetchExperiment(ctx, 101)
	if err != nil {
		t.Fatalf("FetchExperiment(101) failed: %v", err)
	}
	wantNilStatus := prototest.Modify(nilStatusExp, func(e *essmsgpb.Experiment) {
		e.Status = &essmsgpb.ExperimentStatus{}
	})
	if diff := cmp.Diff(wantNilStatus, gotNilStatus, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(101) nil Status diff (-want +got):\n%s", diff)
	}

	if _, err := repo.FetchExperiment(ctx, 99999); !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("FetchExperiment(non-existent) error = %v, want %v", err, grpcerr.ErrNotFound)
	}
	if _, err := repo.FetchExperimentStatus(ctx, 99999); !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("FetchExperimentStatus(non-existent) error = %v, want %v", err, grpcerr.ErrNotFound)
	}
}

func TestExperimentType_RoundTripAndImmutable(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	// experiments/200 is a legacy row inserted without the ExperimentType column (DEFAULT 1).
	postgrestest.SeedExperiment(ctx, t, essPool, 200)
	var exps []*essmsgpb.Experiment
	for i, expType := range []essmsgpb.Experiment_ExperimentType{essmsgpb.Experiment_STANDARD, essmsgpb.Experiment_STUDY} {
		exps = append(exps, seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = validator.ConstructExperimentName(int64(201 + i))
			e.ExperimentType = expType
		})))
	}

	legacy, err := repo.FetchExperiment(ctx, 200)
	if err != nil {
		t.Fatalf("FetchExperiment(200) failed: %v", err)
	}
	if legacy.GetExperimentType() != essmsgpb.Experiment_STANDARD {
		t.Errorf("FetchExperiment(200).ExperimentType = %v, want %v", legacy.GetExperimentType(), essmsgpb.Experiment_STANDARD)
	}
	for i, want := range exps {
		got, err := repo.FetchExperiment(ctx, int64(201+i))
		if err != nil {
			t.Fatalf("FetchExperiment(%d) failed: %v", 201+i, err)
		}
		if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
			t.Errorf("FetchExperiment(%d) diff (-want +got):\n%s", 201+i, diff)
		}
	}

	for filter, want := range map[string][]string{
		`experiment_type = "STANDARD"`: {"experiments/200", "experiments/201"},
		`experiment_type != "STUDY"`:   {"experiments/200", "experiments/201"},
		`experiment_type = "STUDY"`:    {"experiments/202"},
	} {
		gotList, _, err := repo.ListExperiments(ctx, 10, "", filter, "xid", 0)
		if err != nil {
			t.Fatalf("ListExperiments(%s) failed: %v", filter, err)
		}
		var gotNames []string
		for _, exp := range gotList {
			gotNames = append(gotNames, exp.GetName())
		}
		if diff := cmp.Diff(want, gotNames); diff != "" {
			t.Errorf("ListExperiments(%s) names diff (-want +got):\n%s", filter, diff)
		}
	}

	studyXID := int64(202)
	_, err = repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
		XID:        studyXID,
		Experiment: &essmsgpb.Experiment{ExperimentType: essmsgpb.Experiment_STANDARD},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"experiment_type"}},
	})
	if !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("UpdateExperiment(experiment_type) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}

	res, err := repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
		XID:        studyXID,
		Experiment: &essmsgpb.Experiment{Title: "Renamed", ExperimentType: essmsgpb.Experiment_STANDARD},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
	})
	if err != nil {
		t.Fatalf("UpdateExperiment(title) failed: %v", err)
	}
	got, err := repo.FetchExperiment(ctx, studyXID)
	if err != nil {
		t.Fatalf("FetchExperiment(%d) failed: %v", studyXID, err)
	}
	if res.Updated.GetExperimentType() != essmsgpb.Experiment_STUDY || got.GetExperimentType() != essmsgpb.Experiment_STUDY {
		t.Errorf("experiment_type after UpdateExperiment(title) = %v (returned), %v (stored), want %v", res.Updated.GetExperimentType(), got.GetExperimentType(), essmsgpb.Experiment_STUDY)
	}
}

func TestStudyConfig_RoundTripAndImmutable(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	// experiments/300 is a legacy row inserted without the StudyConfig column (NULL).
	postgrestest.SeedExperiment(ctx, t, essPool, 300)
	study := seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = validator.ConstructExperimentName(301)
		e.ExperimentType = essmsgpb.Experiment_STUDY
		e.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
	}))

	legacy, err := repo.FetchExperiment(ctx, 300)
	if err != nil {
		t.Fatalf("FetchExperiment(300) failed: %v", err)
	}
	if legacy.GetStudyConfig() != nil {
		t.Errorf("FetchExperiment(300).StudyConfig = %v, want nil", legacy.GetStudyConfig())
	}
	got, err := repo.FetchExperiment(ctx, 301)
	if err != nil {
		t.Fatalf("FetchExperiment(301) failed: %v", err)
	}
	if diff := cmp.Diff(study, got, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(301) diff (-want +got):\n%s", diff)
	}
	gotList, _, err := repo.ListExperiments(ctx, 10, "", "", "xid", 0)
	if err != nil {
		t.Fatalf("ListExperiments() failed: %v", err)
	}
	wantStudyConfigs := []*essmsgpb.StudyConfig{nil, study.GetStudyConfig()}
	var gotStudyConfigs []*essmsgpb.StudyConfig
	for _, exp := range gotList {
		gotStudyConfigs = append(gotStudyConfigs, exp.GetStudyConfig())
	}
	if diff := cmp.Diff(wantStudyConfigs, gotStudyConfigs, protocmp.Transform()); diff != "" {
		t.Errorf("ListExperiments() study configs diff (-want +got):\n%s", diff)
	}
	// study_config is selectable but holds an opaque proto, so it cannot be filtered on.
	if _, _, err := repo.ListExperiments(ctx, 10, "", `study_config = "x"`, "xid", 0); status.Code(err) != codes.InvalidArgument {
		t.Errorf("ListExperiments(study_config filter) error = %v, want code %v", err, codes.InvalidArgument)
	}

	_, err = repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
		XID:        301,
		Experiment: &essmsgpb.Experiment{TypeConfig: &essmsgpb.Experiment_StudyConfig{StudyConfig: &essmsgpb.StudyConfig{}}},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"study_config"}},
	})
	if !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("UpdateExperiment(study_config) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	res, err := repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
		XID:        301,
		Experiment: &essmsgpb.Experiment{Title: "Renamed"},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
	})
	if err != nil {
		t.Fatalf("UpdateExperiment(title) failed: %v", err)
	}
	if got, err = repo.FetchExperiment(ctx, 301); err != nil {
		t.Fatalf("FetchExperiment(301) failed: %v", err)
	}
	for desc, exp := range map[string]*essmsgpb.Experiment{"returned": res.Updated, "stored": got} {
		if diff := cmp.Diff(study.GetStudyConfig(), exp.GetStudyConfig(), protocmp.Transform()); diff != "" {
			t.Errorf("study_config after UpdateExperiment(title) (%s) diff (-want +got):\n%s", desc, diff)
		}
	}
}

func TestUpdateExperiment(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, baseExperiment)

	update := &storage.ExperimentUpdate{
		XID: 100,
		Experiment: &essmsgpb.Experiment{
			Title:    "Updated Title",
			Notes:    "Updated Notes",
			Priority: 5,
			Tags:     []string{"updated-tag"},
			Urls:     []*essmsgpb.Url{{Url: "https://example.com/new"}},
		},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"title", "notes", "priority", "tags", "urls"}},
	}
	res, err := repo.UpdateExperiment(ctx, update)
	if err != nil {
		t.Fatalf("UpdateExperiment() failed: %v", err)
	}
	if diff := cmp.Diff(baseExperiment, res.Original, protocmp.Transform()); diff != "" {
		t.Errorf("UpdateExperiment Original diff (-want +got):\n%s", diff)
	}
	wantUpdated := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Title = "Updated Title"
		e.Notes = "Updated Notes"
		e.Priority = 5
		e.Tags = []string{"updated-tag"}
		e.Urls = []*essmsgpb.Url{{Url: "https://example.com/new"}}
	})
	if diff := cmp.Diff(wantUpdated, res.Updated, protocmp.Transform(), protocmp.IgnoreFields(&essmsgpb.Experiment{}, "update_time")); diff != "" {
		t.Errorf("UpdateExperiment Updated diff (-want +got):\n%s", diff)
	}
	if !res.Updated.GetUpdateTime().AsTime().After(baseExperiment.GetUpdateTime().AsTime()) {
		t.Errorf("UpdateExperiment UpdateTime = %v, want > %v", res.Updated.GetUpdateTime(), baseExperiment.GetUpdateTime())
	}

	fetched, err := repo.FetchExperiment(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperiment(100) after update failed: %v", err)
	}
	if diff := cmp.Diff(res.Updated, fetched, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(100) after update diff (-want +got):\n%s", diff)
	}

	// No-op update must preserve UpdateTime and return distinct pointers.
	noopRes, err := repo.UpdateExperiment(ctx, update)
	if err != nil {
		t.Fatalf("no-op UpdateExperiment() failed: %v", err)
	}
	if noopRes.Original == noopRes.Updated {
		t.Error("no-op UpdateExperiment returned aliased Original and Updated pointers")
	}
	if diff := cmp.Diff(res.Updated, noopRes.Updated, protocmp.Transform()); diff != "" {
		t.Errorf("no-op UpdateExperiment diff (-want +got):\n%s", diff)
	}

	futureTime := time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute)
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = "experiments/102"
		e.CreateTime = timestamppb.New(futureTime)
		e.UpdateTime = timestamppb.New(futureTime)
	}))
	for i, note := range []string{"back-to-back-1", "back-to-back-2"} {
		stepRes, err := repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
			XID:        102,
			Experiment: &essmsgpb.Experiment{Notes: note},
			UpdateMask: &fmpb.FieldMask{Paths: []string{"notes"}},
		})
		if err != nil {
			t.Fatalf("UpdateExperiment(back-to-back %d) failed: %v", i+1, err)
		}
		wantUpdateTime := futureTime.Add(time.Duration(i+1) * time.Microsecond)
		if got := stepRes.Updated.GetUpdateTime().AsTime(); !got.Equal(wantUpdateTime) {
			t.Errorf("UpdateExperiment(back-to-back %d) UpdateTime = %v, want %v", i+1, got, wantUpdateTime)
		}
	}
}

func TestUpdateExperiment_Errors(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, baseExperiment)

	tests := []struct {
		name    string
		update  *storage.ExperimentUpdate
		wantErr error
	}{
		{
			name:    "nil update",
			update:  nil,
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "empty update mask",
			update: &storage.ExperimentUpdate{
				XID:        100,
				Experiment: &essmsgpb.Experiment{Title: "x"},
				UpdateMask: &fmpb.FieldMask{},
			},
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "zero XID",
			update: &storage.ExperimentUpdate{
				XID:        0,
				Experiment: &essmsgpb.Experiment{Title: "x"},
				UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
			},
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "immutable field creator",
			update: &storage.ExperimentUpdate{
				XID:        100,
				Experiment: &essmsgpb.Experiment{Creator: "other@example.com"},
				UpdateMask: &fmpb.FieldMask{Paths: []string{"creator"}},
			},
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "non-existent experiment",
			update: &storage.ExperimentUpdate{
				XID:        99999,
				Experiment: &essmsgpb.Experiment{Title: "x"},
				UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
			},
			wantErr: grpcerr.ErrNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := repo.UpdateExperiment(ctx, tc.update); !errors.Is(err, tc.wantErr) {
				t.Errorf("UpdateExperiment() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestUpdateExperiment_Concurrent(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, baseExperiment)

	holdTx, err := essPool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin holdTx failed: %v", err)
	}
	defer func() { _ = holdTx.Rollback(ctx) }()
	if _, err := holdTx.Exec(ctx, "SELECT 1 FROM Experiments WHERE Xid = $1 FOR NO KEY UPDATE", 100); err != nil {
		t.Fatalf("lock row in holdTx failed: %v", err)
	}

	updates := []*storage.ExperimentUpdate{
		{
			XID:        100,
			Experiment: &essmsgpb.Experiment{Title: "Concurrent Title", Notes: "Concurrent Notes"},
			UpdateMask: &fmpb.FieldMask{Paths: []string{"title", "notes"}},
		},
		{
			XID:        100,
			Experiment: &essmsgpb.Experiment{Priority: 9, Tags: []string{"concurrent-tag"}},
			UpdateMask: &fmpb.FieldMask{Paths: []string{"priority", "tags"}},
		},
	}

	var wg sync.WaitGroup
	errs := make([]error, len(updates))
	for i, u := range updates {
		wg.Add(1)
		go func(idx int, upd *storage.ExperimentUpdate) {
			defer wg.Done()
			_, errs[idx] = repo.UpdateExperiment(ctx, upd)
		}(i, u)
	}
	time.Sleep(20 * time.Millisecond)
	if err := holdTx.Commit(ctx); err != nil {
		t.Fatalf("Commit holdTx failed: %v", err)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent UpdateExperiment[%d] failed: %v", i, err)
		}
	}

	got, err := repo.FetchExperiment(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperiment(100) failed: %v", err)
	}
	want := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Title = "Concurrent Title"
		e.Notes = "Concurrent Notes"
		e.Priority = 9
		e.Tags = []string{"concurrent-tag"}
	})
	if diff := cmp.Diff(want, got, protocmp.Transform(), protocmp.IgnoreFields(&essmsgpb.Experiment{}, "update_time")); diff != "" {
		t.Errorf("FetchExperiment(100) after concurrent updates diff (-want +got):\n%s", diff)
	}
}

func TestTxRepository_StatusAndResourcesUpdates(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, baseExperiment)

	statusUpdateTime := baseTime.Add(time.Hour)
	resourcesUpdateTime := baseTime.Add(90 * time.Minute)
	completeTime := baseTime.Add(2 * time.Hour)
	newResources := []*essmsgpb.ResourceSet{
		{
			Resources: &essmsgpb.ResourceSet_CpuResources{
				CpuResources: &essmsgpb.CpuResources{CpuMillicores: 4000, MemoryBytes: 8192},
			},
		},
	}

	// UpdateExperimentStatus without bumping exp.UpdateTime must advance UpdateTime from Status.UpdateTime.
	err := pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		txRepo := NewTxRepository(tx)
		exp, err := txRepo.FetchExperiment(ctx, 100)
		if err != nil {
			return err
		}
		exp.Status = &essmsgpb.ExperimentStatus{
			ActiveState: essmsgpb.ExperimentStatus_INACTIVE,
			LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
			UpdateTime:  timestamppb.New(statusUpdateTime),
		}
		exp.CompleteTime = timestamppb.New(completeTime)
		return txRepo.UpdateExperimentStatus(ctx, exp)
	})
	if err != nil {
		t.Fatalf("UpdateExperimentStatus failed: %v", err)
	}
	afterStatus, err := repo.FetchExperiment(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperiment(100) after status update failed: %v", err)
	}
	if !afterStatus.GetUpdateTime().AsTime().Equal(statusUpdateTime) {
		t.Errorf("UpdateTime after status update = %v, want %v", afterStatus.GetUpdateTime().AsTime(), statusUpdateTime)
	}

	err = pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		txRepo := NewTxRepository(tx)
		exp, err := txRepo.FetchExperiment(ctx, 100)
		if err != nil {
			return err
		}
		exp.Resources = newResources
		exp.UpdateTime = timestamppb.New(resourcesUpdateTime)
		return txRepo.UpdateExperimentResources(ctx, exp)
	})
	if err != nil {
		t.Fatalf("UpdateExperimentResources failed: %v", err)
	}

	got, err := repo.FetchExperiment(ctx, 100)
	if err != nil {
		t.Fatalf("FetchExperiment(100) failed: %v", err)
	}
	want := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Status = &essmsgpb.ExperimentStatus{
			ActiveState: essmsgpb.ExperimentStatus_INACTIVE,
			LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
			UpdateTime:  timestamppb.New(statusUpdateTime),
		}
		e.Resources = newResources
		e.UpdateTime = timestamppb.New(resourcesUpdateTime)
		e.CompleteTime = timestamppb.New(completeTime)
	})
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(100) after Tx updates diff (-want +got):\n%s", diff)
	}

	// Updating status or resources of a non-existent experiment must return ErrNotFound.
	missingExp := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/99999" })
	err = pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		return NewTxRepository(tx).UpdateExperimentStatus(ctx, missingExp)
	})
	if !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("UpdateExperimentStatus(missing) error = %v, want %v", err, grpcerr.ErrNotFound)
	}
	err = pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		return NewTxRepository(tx).UpdateExperimentResources(ctx, missingExp)
	})
	if !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("UpdateExperimentResources(missing) error = %v, want %v", err, grpcerr.ErrNotFound)
	}
}

func seedListExperimentsFixture(ctx context.Context, t *testing.T, pool *pgxpool.Pool) []*essmsgpb.Experiment {
	t.Helper()
	t1 := baseTime
	t2 := baseTime.Add(time.Minute)
	t3 := baseTime.Add(2 * time.Minute)
	t4 := baseTime.Add(3 * time.Minute)
	exps := []*essmsgpb.Experiment{
		prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = "experiments/1"
			e.Title = "Alpha Search"
			e.Creator = "alice@example.com"
			e.Priority = 1
			e.Tags = []string{"alpha", "prod"}
			e.Notes = "first note"
			e.Status = &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_ACTIVE,
				LaunchState: essmsgpb.ExperimentStatus_LAUNCHING,
			}
			e.CreateTime = timestamppb.New(t2)
			e.UpdateTime = timestamppb.New(t1)
			e.CompleteTime = nil
		}),
		prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = "experiments/2"
			e.Title = "Beta Vision"
			e.Creator = "bob@example.com"
			e.Priority = 3
			e.Tags = []string{"beta"}
			e.Notes = "second note"
			e.Status = &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_INACTIVE,
				LaunchState: essmsgpb.ExperimentStatus_COMPLETED,
			}
			e.CreateTime = timestamppb.New(t3)
			e.UpdateTime = timestamppb.New(t4)
			e.CompleteTime = timestamppb.New(t2)
		}),
		prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = "experiments/3"
			e.Title = "Gamma Ranking"
			e.Creator = "alice@example.com"
			e.Priority = 2
			e.Tags = []string{"gamma", "prod"}
			e.Notes = "third note"
			e.Status = &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_INACTIVE,
				LaunchState: essmsgpb.ExperimentStatus_FAILED,
			}
			e.CreateTime = timestamppb.New(t1)
			e.UpdateTime = timestamppb.New(t2)
			e.CompleteTime = timestamppb.New(t3)
		}),
		prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = "experiments/4"
			e.Title = "Delta Audio"
			e.Creator = "carol@example.com"
			e.Priority = 1
			e.Tags = []string{"delta"}
			e.Notes = "fourth note"
			e.Status = &essmsgpb.ExperimentStatus{
				ActiveState: essmsgpb.ExperimentStatus_ACTIVE,
				LaunchState: essmsgpb.ExperimentStatus_LAUNCHING,
			}
			e.CreateTime = timestamppb.New(t4)
			e.UpdateTime = timestamppb.New(t3)
			e.CompleteTime = nil
		}),
	}
	for _, exp := range exps {
		seedExperiment(ctx, t, pool, exp)
	}
	return exps
}

func TestListExperiments_FilterAndOrderBy(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)
	exps := seedListExperimentsFixture(ctx, t, essPool)

	tests := []struct {
		name    string
		filter  string
		orderBy string
		want    []*essmsgpb.Experiment
	}{
		{
			name: "default order xid asc",
			want: []*essmsgpb.Experiment{exps[0], exps[1], exps[2], exps[3]},
		},
		{
			name:    "order by xid desc",
			orderBy: "xid desc",
			want:    []*essmsgpb.Experiment{exps[3], exps[2], exps[1], exps[0]},
		},
		{
			name:    "order by created desc",
			orderBy: "created desc",
			want:    []*essmsgpb.Experiment{exps[3], exps[1], exps[0], exps[2]},
		},
		{
			name:    "order by updated desc",
			orderBy: "updated desc",
			want:    []*essmsgpb.Experiment{exps[1], exps[3], exps[2], exps[0]},
		},
		{
			name:   "filter by full text search on title",
			filter: "Vision",
			want:   []*essmsgpb.Experiment{exps[1]},
		},
		{
			name:   "filter by creator and tag",
			filter: `creator = "alice@example.com" AND tags:"prod"`,
			want:   []*essmsgpb.Experiment{exps[0], exps[2]},
		},
		{
			name:   "filter by active_state enum name",
			filter: `active_state = "ACTIVE"`,
			want:   []*essmsgpb.Experiment{exps[0], exps[3]},
		},
		{
			name:   "filter by launch_state enum name",
			filter: `launch_state = "FAILED"`,
			want:   []*essmsgpb.Experiment{exps[2]},
		},
		{
			name:   "filter by priority comparison",
			filter: "priority >= 2",
			want:   []*essmsgpb.Experiment{exps[1], exps[2]},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, nextToken, err := repo.ListExperiments(ctx, 10, "", tc.filter, tc.orderBy, 0)
			if err != nil {
				t.Fatalf("ListExperiments() failed: %v", err)
			}
			if nextToken != "" {
				t.Errorf("nextPageToken = %q, want empty", nextToken)
			}
			if diff := cmp.Diff(tc.want, got, protocmp.Transform()); diff != "" {
				t.Errorf("ListExperiments() diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestListExperiments_MultiPagePaginationAndErrors(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)
	exps := seedListExperimentsFixture(ctx, t, essPool)

	orderCases := []struct {
		orderBy string
		want    []*essmsgpb.Experiment
	}{
		{orderBy: "", want: []*essmsgpb.Experiment{exps[0], exps[1], exps[2], exps[3]}},
		{orderBy: "created asc", want: []*essmsgpb.Experiment{exps[2], exps[0], exps[1], exps[3]}},
		{orderBy: "completed desc", want: []*essmsgpb.Experiment{exps[2], exps[1], exps[0], exps[3]}},
		{orderBy: "completed asc", want: []*essmsgpb.Experiment{exps[0], exps[3], exps[1], exps[2]}},
	}

	for _, tc := range orderCases {
		var collected []*essmsgpb.Experiment
		pageToken := ""
		for page := 0; page < len(exps)+1; page++ {
			got, nextToken, err := repo.ListExperiments(ctx, 1, pageToken, "", tc.orderBy, 0)
			if err != nil {
				t.Fatalf("ListExperiments(orderBy=%q, page=%d) failed: %v", tc.orderBy, page, err)
			}
			collected = append(collected, got...)
			pageToken = nextToken
			if pageToken == "" {
				break
			}
		}
		if diff := cmp.Diff(tc.want, collected, protocmp.Transform()); diff != "" {
			t.Errorf("ListExperiments(orderBy=%q) paginated diff (-want +got):\n%s", tc.orderBy, diff)
		}
	}

	if _, _, err := repo.ListExperiments(ctx, 0, "", "", "", 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("ListExperiments(pageSize=0) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, _, err := repo.ListExperiments(ctx, -1, "", "", "", 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("ListExperiments(pageSize=-1) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, _, err := repo.ListExperiments(ctx, 10, "bad-token", "", "", 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("ListExperiments(bad token) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, _, err := repo.ListExperiments(ctx, 10, "", "unknown_field = 1", "", 0); status.Code(err) != codes.InvalidArgument {
		t.Errorf("ListExperiments(bad filter) code = %v (%v), want %v", status.Code(err), err, codes.InvalidArgument)
	}
	if _, _, err := repo.ListExperiments(ctx, 10, "", "", "unknown_field asc", 0); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("ListExperiments(bad orderBy) error = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
}

func seedComponentAndSnapshot(ctx context.Context, t *testing.T, pool *pgxpool.Pool, xid, componentID int64, name string, state, generation int64, observedGen *int64, lockedGen int64) {
	t.Helper()
	_, err := pool.Exec(ctx,
		"INSERT INTO Components (ComponentId, Name, ComponentClass, ConfigProto, State, Generation, ObservedGeneration, CreateTime, UpdateTime) "+
			"VALUES ($1, $2, 'storage', $3, $4, $5, $6, NOW(), NOW()) "+
			"ON CONFLICT (ComponentId) DO UPDATE SET State = EXCLUDED.State, Generation = EXCLUDED.Generation, ObservedGeneration = EXCLUDED.ObservedGeneration",
		componentID, name, []byte{}, state, generation, observedGen,
	)
	if err != nil {
		t.Fatalf("insert Components(%d) failed: %v", componentID, err)
	}
	_, err = pool.Exec(ctx,
		"INSERT INTO ExperimentComponentSnapshots (Xid, ComponentId, LockedGeneration, ConfigProto) VALUES ($1, $2, $3, $4)",
		xid, componentID, lockedGen, []byte{},
	)
	if err != nil {
		t.Fatalf("insert ExperimentComponentSnapshots(%d, %d) failed: %v", xid, componentID, err)
	}
}

func TestFetchDriftedComponents(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	// 1. Active experiment with consistent snapshot -> no drift.
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/1001" }))
	obs1 := int64(1)
	seedComponentAndSnapshot(ctx, t, essPool, 1001, 201, "clickhouse", 1, 1, &obs1, 1)
	if diffs, err := repo.FetchDriftedComponents(ctx, 1001, 0); err != nil || len(diffs) != 0 {
		t.Errorf("FetchDriftedComponents(consistent) = (%v, %v), want empty", diffs, err)
	}

	// 2. Active experiment with diverged generation and soft-deleted component.
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/1002" }))
	obs2 := int64(2)
	seedComponentAndSnapshot(ctx, t, essPool, 1002, 202, "redpanda", 1, 2, &obs2, 1)
	seedComponentAndSnapshot(ctx, t, essPool, 1002, 203, "deleted-comp", storage.ComponentStateDeleted, 2, &obs2, 1)

	diffs, err := repo.FetchDriftedComponents(ctx, 1002, 0)
	if err != nil {
		t.Fatalf("FetchDriftedComponents(1002) failed: %v", err)
	}
	delName := "deleted-comp"
	redName := "redpanda"
	activeState := int64(1)
	deletedState := int64(storage.ComponentStateDeleted)
	wantDiffs := []storage.ComponentDiff{
		{ComponentID: 203, Name: &delName, LockedGeneration: 1, ObservedGeneration: &obs2, State: &deletedState},
		{ComponentID: 202, Name: &redName, LockedGeneration: 1, ObservedGeneration: &obs2, State: &activeState},
	}
	if diff := cmp.Diff(wantDiffs, diffs); diff != "" {
		t.Errorf("FetchDriftedComponents(1002) diff (-want +got):\n%s", diff)
	}

	// Limit = 1 returns only the first entry sorted by Name ASC.
	limited, err := repo.FetchDriftedComponents(ctx, 1002, 1)
	if err != nil || len(limited) != 1 || limited[0].ComponentID != 203 {
		t.Errorf("FetchDriftedComponents(limit=1) = (%v, %v), want [ComponentID=203]", limited, err)
	}

	// 3. Pending reconciliation (ObservedGeneration IS NULL) is not drifted.
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/1003" }))
	seedComponentAndSnapshot(ctx, t, essPool, 1003, 205, "pending-comp", 1, 1, nil, 1)
	if diffs, err := repo.FetchDriftedComponents(ctx, 1003, 0); err != nil || len(diffs) != 0 {
		t.Errorf("FetchDriftedComponents(pending) = (%v, %v), want empty", diffs, err)
	}

	// 4. Terminal (INACTIVE) experiment is excluded from drift detection.
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = "experiments/1004"
		e.Status = &essmsgpb.ExperimentStatus{ActiveState: essmsgpb.ExperimentStatus_INACTIVE}
	}))
	seedComponentAndSnapshot(ctx, t, essPool, 1004, 206, "terminal-comp", 1, 2, &obs2, 1)
	xid1004, _ := validator.ValidateExperimentName("experiments/1004")
	if diffs, err := repo.FetchDriftedComponents(ctx, xid1004, 0); err != nil || len(diffs) != 0 {
		t.Errorf("FetchDriftedComponents(inactive) = (%v, %v), want empty", diffs, err)
	}

	// 5. Active experiment with no snapshots and non-existent XID both return empty without error.
	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/1005" }))
	if diffs, err := repo.FetchDriftedComponents(ctx, 1005, 0); err != nil || len(diffs) != 0 {
		t.Errorf("FetchDriftedComponents(no snapshots) = (%v, %v), want empty", diffs, err)
	}
	if diffs, err := repo.FetchDriftedComponents(ctx, 99999, 0); err != nil || len(diffs) != 0 {
		t.Errorf("FetchDriftedComponents(non-existent) = (%v, %v), want empty", diffs, err)
	}

	// 6. Missing catalog row mapping (all nullable fields unset).
	missingDiff := toComponentDiff(driftedComponentRow{ComponentID: 204, LockedGeneration: 3})
	if missingDiff.Name != nil || missingDiff.ObservedGeneration != nil || missingDiff.State != nil {
		t.Errorf("toComponentDiff(missing) = %+v, want nil pointers", missingDiff)
	}
}

func TestFetchExperimentSnapshotComponents(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) { e.Name = "experiments/1301" }))

	expSpec := &componentspb.ComponentSpec{
		Stability:               componentspb.ComponentStability_COMPONENT_STABILITY_EXPERIMENTAL,
		AcknowledgeExperimental: true,
	}
	cfgBytes, err := proto.Marshal(&componentspb.Component{
		Name: "components/exp-comp",
		Spec: expSpec,
	})
	if err != nil {
		t.Fatalf("proto.Marshal failed: %v", err)
	}
	_, err = essPool.Exec(ctx,
		"INSERT INTO Components (ComponentId, Name, ComponentClass, ConfigProto, State, Generation, ObservedGeneration, CreateTime, UpdateTime) "+
			"VALUES ($1, $2, 'storage', $3, 1, 1, 1, NOW(), NOW())",
		int64(501), "exp-comp", cfgBytes,
	)
	if err != nil {
		t.Fatalf("insert Components failed: %v", err)
	}
	_, err = essPool.Exec(ctx,
		"INSERT INTO ExperimentComponentSnapshots (Xid, ComponentId, LockedGeneration, ConfigProto) VALUES ($1, $2, $3, $4)",
		int64(1301), int64(501), int64(1), cfgBytes,
	)
	if err != nil {
		t.Fatalf("insert ExperimentComponentSnapshots failed: %v", err)
	}

	got, err := repo.FetchExperimentSnapshotComponents(ctx, 1301)
	if err != nil {
		t.Fatalf("FetchExperimentSnapshotComponents failed: %v", err)
	}
	compName := "exp-comp"
	want := []storage.ExperimentSnapshotComponent{
		{
			ComponentID:      501,
			Name:             &compName,
			LockedGeneration: 1,
			Spec:             expSpec,
		},
	}
	if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperimentSnapshotComponents mismatch (-want +got):\n%s", diff)
	}
}

func TestStudyFinalizationPending_RoundTripAndUpdateStatus(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	// experiments/400 is a legacy/default row (StudyFinalizationPending = FALSE).
	postgrestest.SeedExperiment(ctx, t, essPool, 400)
	study := seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = validator.ConstructExperimentName(401)
		e.ExperimentType = essmsgpb.Experiment_STUDY
		e.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
		e.Status.StudyFinalizationPending = true
	}))

	legacy, err := repo.FetchExperiment(ctx, 400)
	if err != nil {
		t.Fatalf("FetchExperiment(400) failed: %v", err)
	}
	if legacy.GetStatus().GetStudyFinalizationPending() {
		t.Errorf("FetchExperiment(400).StudyFinalizationPending = true, want false")
	}

	got, err := repo.FetchExperiment(ctx, 401)
	if err != nil {
		t.Fatalf("FetchExperiment(401) failed: %v", err)
	}
	if !got.GetStatus().GetStudyFinalizationPending() {
		t.Errorf("FetchExperiment(401).StudyFinalizationPending = false, want true")
	}

	pendingList, _, err := repo.ListExperiments(ctx, 10, "", "study_finalization_pending = true", "xid", 0)
	if err != nil {
		t.Fatalf("ListExperiments(study_finalization_pending = true) failed: %v", err)
	}
	if len(pendingList) != 1 || pendingList[0].GetName() != study.GetName() {
		t.Errorf("ListExperiments(true) = %v, want [%s]", pendingList, study.GetName())
	}

	nonPendingList, _, err := repo.ListExperiments(ctx, 10, "", "study_finalization_pending = false", "xid", 0)
	if err != nil {
		t.Fatalf("ListExperiments(study_finalization_pending = false) failed: %v", err)
	}
	if len(nonPendingList) != 1 || nonPendingList[0].GetName() != "experiments/400" {
		t.Errorf("ListExperiments(false) = %v, want [experiments/400]", nonPendingList)
	}

	got.Status.StudyFinalizationPending = false
	if err := pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		return NewTxRepository(tx).UpdateExperimentStatus(ctx, got)
	}); err != nil {
		t.Fatalf("UpdateExperimentStatus() failed: %v", err)
	}
	cleared, err := repo.FetchExperiment(ctx, 401)
	if err != nil {
		t.Fatalf("FetchExperiment(401) after clear failed: %v", err)
	}
	if cleared.GetStatus().GetStudyFinalizationPending() {
		t.Errorf("StudyFinalizationPending after UpdateExperimentStatus(false) = true, want false")
	}
}

func readLastReconcileTime(ctx context.Context, t *testing.T, pool *pgxpool.Pool, xid int64) *time.Time {
	t.Helper()
	var got *time.Time
	if err := pool.QueryRow(ctx, "SELECT LastReconcileTime FROM Experiments WHERE Xid = $1", xid).Scan(&got); err != nil {
		t.Fatalf("SELECT LastReconcileTime failed: %v", err)
	}
	return got
}

func TestRecordStudyReconcileHeartbeat(t *testing.T) {
	ctx := context.Background()

	t.Run("validation_and_nil_handles", func(t *testing.T) {
		var nilRepo *Repository
		if err := nilRepo.RecordStudyReconcileHeartbeat(ctx, 1, baseTime); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("nilRepo.RecordStudyReconcileHeartbeat() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
		emptyRepo := &Repository{}
		if err := emptyRepo.RecordStudyReconcileHeartbeat(ctx, 1, baseTime); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("emptyRepo.RecordStudyReconcileHeartbeat() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
	})

	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	t.Run("invalid_arguments", func(t *testing.T) {
		tests := []struct {
			name string
			xid  int64
			ts   time.Time
		}{
			{name: "zero_xid", xid: 0, ts: baseTime},
			{name: "negative_xid", xid: -1, ts: baseTime},
			{name: "zero_time", xid: 1, ts: time.Time{}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if err := repo.RecordStudyReconcileHeartbeat(ctx, tc.xid, tc.ts); !errors.Is(err, grpcerr.ErrInvalidArgument) {
					t.Errorf("RecordStudyReconcileHeartbeat(%d, %v) error = %v, want %v", tc.xid, tc.ts, err, grpcerr.ErrInvalidArgument)
				}
			})
		}
	})

	t.Run("not_found", func(t *testing.T) {
		if err := repo.RecordStudyReconcileHeartbeat(ctx, 999999, baseTime); !errors.Is(err, grpcerr.ErrNotFound) {
			t.Errorf("RecordStudyReconcileHeartbeat(missing) error = %v, want %v", err, grpcerr.ErrNotFound)
		}
	})

	t.Run("monotonic_and_preserves_update_times", func(t *testing.T) {
		const xid = int64(502)
		created := seedExperiment(ctx, t, essPool, prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
			e.Name = validator.ConstructExperimentName(xid)
			e.ExperimentType = essmsgpb.Experiment_STUDY
			e.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
		}))
		origUpdateTime := created.GetUpdateTime().AsTime()
		origStatusUpdateTime := created.GetStatus().GetUpdateTime().AsTime()

		if got := readLastReconcileTime(ctx, t, essPool, xid); got != nil {
			t.Fatalf("initial LastReconcileTime = %v, want nil", *got)
		}

		t1 := baseTime.Add(10 * time.Minute)
		t2 := t1.Add(30 * time.Second)
		t0 := t1.Add(-30 * time.Second)

		if err := repo.RecordStudyReconcileHeartbeat(ctx, xid, t1); err != nil {
			t.Fatalf("RecordStudyReconcileHeartbeat(t1) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essPool, xid); got == nil || !got.Equal(t1) {
			t.Fatalf("LastReconcileTime after t1 = %v, want %v", got, t1)
		}

		if err := repo.RecordStudyReconcileHeartbeat(ctx, xid, t2); err != nil {
			t.Fatalf("RecordStudyReconcileHeartbeat(t2) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essPool, xid); got == nil || !got.Equal(t2) {
			t.Fatalf("LastReconcileTime after t2 = %v, want %v", got, t2)
		}

		// Older and equal timestamps must not regress LastReconcileTime.
		for _, stale := range []time.Time{t0, t1, t2} {
			if err := repo.RecordStudyReconcileHeartbeat(ctx, xid, stale); err != nil {
				t.Fatalf("RecordStudyReconcileHeartbeat(%v) failed: %v", stale, err)
			}
			if got := readLastReconcileTime(ctx, t, essPool, xid); got == nil || !got.Equal(t2) {
				t.Fatalf("LastReconcileTime after stale %v = %v, want %v", stale, got, t2)
			}
		}

		after, err := repo.FetchExperiment(ctx, xid)
		if err != nil {
			t.Fatalf("FetchExperiment() failed: %v", err)
		}
		if !after.GetUpdateTime().AsTime().Equal(origUpdateTime) {
			t.Errorf("Experiments.UpdateTime changed: got %v, want %v", after.GetUpdateTime().AsTime(), origUpdateTime)
		}
		if !after.GetStatus().GetUpdateTime().AsTime().Equal(origStatusUpdateTime) {
			t.Errorf("Status.update_time changed: got %v, want %v", after.GetStatus().GetUpdateTime().AsTime(), origStatusUpdateTime)
		}

		// Partial UpdateExperiment must preserve LastReconcileTime.
		if _, err := repo.UpdateExperiment(ctx, &storage.ExperimentUpdate{
			XID:        xid,
			Experiment: &essmsgpb.Experiment{Title: "updated-title"},
			UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
		}); err != nil {
			t.Fatalf("UpdateExperiment(title) failed: %v", err)
		}
		if got := readLastReconcileTime(ctx, t, essPool, xid); got == nil || !got.Equal(t2) {
			t.Fatalf("LastReconcileTime after UpdateExperiment(title) = %v, want %v", got, t2)
		}
	})
}

func seedStaleStudyExperiment(
	ctx context.Context,
	t *testing.T,
	pool *pgxpool.Pool,
	xid int64,
	expType essmsgpb.Experiment_ExperimentType,
	activeState essmsgpb.ExperimentStatus_ActiveState,
	finalizationPending bool,
	createTime time.Time,
	lastReconcileTime *time.Time,
) {
	t.Helper()
	exp := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = validator.ConstructExperimentName(xid)
		e.ExperimentType = expType
		e.CreateTime = timestamppb.New(createTime)
		e.UpdateTime = timestamppb.New(createTime)
		e.Status = &essmsgpb.ExperimentStatus{
			ActiveState:              activeState,
			LaunchState:              essmsgpb.ExperimentStatus_LAUNCHING,
			StudyFinalizationPending: finalizationPending,
			UpdateTime:               timestamppb.New(createTime),
		}
		if expType == essmsgpb.Experiment_STUDY {
			e.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
		} else {
			e.TypeConfig = nil
		}
	})
	seedExperiment(ctx, t, pool, exp)
	if lastReconcileTime != nil {
		if _, err := pool.Exec(ctx, "UPDATE Experiments SET LastReconcileTime = $1 WHERE Xid = $2", lastReconcileTime.UTC(), xid); err != nil {
			t.Fatalf("UPDATE LastReconcileTime(%d) failed: %v", xid, err)
		}
	}
}

func TestListStaleStudies(t *testing.T) {
	ctx := context.Background()

	t.Run("validation_errors", func(t *testing.T) {
		var nilRepo *Repository
		if _, _, err := nilRepo.ListStaleStudies(ctx, baseTime, 10, ""); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("nilRepo.ListStaleStudies() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
		emptyRepo := &Repository{}
		if _, _, err := emptyRepo.ListStaleStudies(ctx, baseTime, 10, ""); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
			t.Errorf("emptyRepo.ListStaleStudies() error = %v, want %v", err, grpcerr.ErrFailedPrecondition)
		}
	})

	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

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
				if _, _, err := repo.ListStaleStudies(ctx, tc.cutoff, tc.pageSize, tc.pageToken); !errors.Is(err, tc.wantErr) {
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
	seedStaleStudyExperiment(ctx, t, essPool, 101, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, staleTime, nil)
	// 102: ACTIVE, ticked, LastReconcileTime < cutoff (> 30s)
	seedStaleStudyExperiment(ctx, t, essPool, 102, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &staleTime)
	// 103: INACTIVE + study_finalization_pending = true, stale heartbeat
	seedStaleStudyExperiment(ctx, t, essPool, 103, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, true, oldCreate, &staleTime)
	// 104: INACTIVE + study_finalization_pending = true, never ticked, stale CreateTime
	seedStaleStudyExperiment(ctx, t, essPool, 104, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, true, staleTime, nil)

	// Excluded experiments:
	// 201: ACTIVE, never ticked, CreateTime == cutoff (exact 30s boundary excluded)
	seedStaleStudyExperiment(ctx, t, essPool, 201, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, exactCutoff, nil)
	// 202: ACTIVE, ticked, LastReconcileTime == cutoff (exact 30s boundary excluded)
	seedStaleStudyExperiment(ctx, t, essPool, 202, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &exactCutoff)
	// 203: ACTIVE, old CreateTime but fresh LastReconcileTime (> cutoff)
	seedStaleStudyExperiment(ctx, t, essPool, 203, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_ACTIVE, false, oldCreate, &freshTime)
	// 204: INACTIVE + study_finalization_pending = false, stale
	seedStaleStudyExperiment(ctx, t, essPool, 204, essmsgpb.Experiment_STUDY, essmsgpb.ExperimentStatus_INACTIVE, false, oldCreate, &staleTime)
	// 205: STANDARD experiment, ACTIVE, stale
	seedStaleStudyExperiment(ctx, t, essPool, 205, essmsgpb.Experiment_STANDARD, essmsgpb.ExperimentStatus_ACTIVE, false, staleTime, nil)

	t.Run("filtering_and_boundary_semantics", func(t *testing.T) {
		got, nextToken, err := repo.ListStaleStudies(ctx, cutoff, 20, "")
		if err != nil {
			t.Fatalf("ListStaleStudies() failed: %v", err)
		}
		if nextToken != "" {
			t.Errorf("nextToken = %q, want empty", nextToken)
		}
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
			page, next, err := repo.ListStaleStudies(ctx, cutoff, 2, pageToken)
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
		want := []int64{101, 102, 103, 104}
		if diff := cmp.Diff(want, collected); diff != "" {
			t.Errorf("paginated ListStaleStudies() mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestStudyResult_RoundTrip(t *testing.T) {
	ctx := context.Background()
	_, essPool := postgrestest.Setup(ctx, t)
	repo := NewRepository(essPool)

	exp := prototest.Modify(baseExperiment, func(e *essmsgpb.Experiment) {
		e.Name = "experiments/501"
		e.ExperimentType = essmsgpb.Experiment_STUDY
		e.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
		e.Status.StudyFinalizationPending = true
	})
	seedExperiment(ctx, t, essPool, exp)

	fetched, err := repo.FetchExperiment(ctx, 501)
	if err != nil {
		t.Fatalf("FetchExperiment(501) failed: %v", err)
	}
	if fetched.GetStudyResult() != nil {
		t.Errorf("initial StudyResult = %v, want nil", fetched.GetStudyResult())
	}

	wantResult := &essmsgpb.StudyResult{
		Outcome: essmsgpb.StudyResult_BEST_TRIAL_FOUND,
		BestTrial: &essmsgpb.StudyResult_BestTrial{
			WorkUnit: "experiments/501/workUnits/2", TrialId: "2", ObjectiveValue: 0.91, Step: 7,
		},
	}
	fetched.Status.StudyFinalizationPending = false
	fetched.StudyResult = wantResult
	if err := pgdb.RunInTx(ctx, essPool, func(ctx context.Context, tx pgx.Tx) error {
		return repo.WithTx(tx).UpdateExperimentStatus(ctx, fetched)
	}); err != nil {
		t.Fatalf("UpdateExperimentStatus() failed: %v", err)
	}
	after, err := repo.FetchExperiment(ctx, 501)
	if err != nil {
		t.Fatalf("FetchExperiment(501) after update failed: %v", err)
	}
	if diff := cmp.Diff(wantResult, after.GetStudyResult(), protocmp.Transform()); diff != "" {
		t.Errorf("FetchExperiment(501).StudyResult mismatch (-want +got):\n%s", diff)
	}
	listed, _, err := repo.ListExperiments(ctx, 10, "", "", "xid", 0)
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListExperiments() = (%d items, %v), want 1 item", len(listed), err)
	}
	if diff := cmp.Diff(wantResult, listed[0].GetStudyResult(), protocmp.Transform()); diff != "" {
		t.Errorf("ListExperiments()[0].StudyResult mismatch (-want +got):\n%s", diff)
	}
}
