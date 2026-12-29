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
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	dpb "xmanager_cloud/api/protos/dashboard"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/validator"
)

func TestBuildStudyChartAndArtifact(t *testing.T) {
	const xid, aid = 42, 900
	now := time.Date(2026, time.May, 1, 12, 0, 0, 123456789, time.UTC)
	chart := experiment.BuildStudyChart(xid)
	if err := validator.ValidateCreateChartRequest(&dpb.CreateChartRequest{
		Parent: validator.ConstructExperimentName(xid), ChartId: validator.StudyChartID(xid), Chart: chart,
	}); err != nil {
		t.Fatalf("ValidateCreateChartRequest() failed: %v", err)
	}
	wantChart := &dpb.Chart{
		Name: "experiments/42/charts/study-42-parallel-coordinates", Title: "Parallel Coordinates", Xid: xid,
		Plots:      []*dpb.PlotSpec{{PlotId: "parallel_coordinates", Title: "Parallel Coordinates", Type: dpb.PlotType_PARALLEL_COORDINATES}},
		PlotLayout: &dpb.LayoutSpec{Type: dpb.LayoutSpec_GRID, Columns: 1},
	}
	if diff := cmp.Diff(wantChart, chart, protocmp.Transform()); diff != "" {
		t.Errorf("BuildStudyChart() mismatch (-want +got):\n%s", diff)
	}
	wantTS := timestamppb.New(now.Truncate(time.Microsecond))
	exp := &essmsgpb.Experiment{Name: "experiments/42", ExperimentType: essmsgpb.Experiment_STUDY, TypeConfig: &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}}
	gotArt := experiment.BuildStudyChartArtifact(exp, xid, aid, chart, now)
	wantArt := validator.FillArtifactNullValues(&essmsgpb.Artifact{
		Name: "artifacts/900", Parent: "experiments/42",
		Url:  &essmsgpb.Url{Url: "/v1/experiments/42/charts/study-42-parallel-coordinates", DisplayName: "Parallel Coordinates"},
		Tags: []string{"study", "parallel-coordinates"}, LifecyclePhase: essmsgpb.Artifact_OUTPUT,
		CreateTime: wantTS, UpdateTime: wantTS,
		Payload: &essmsgpb.ArtifactPayload{Type: &essmsgpb.ArtifactPayload_Chart{Chart: &essmsgpb.ChartArtifact{
			Title: "Parallel Coordinates", MetricNames: []string{"accuracy"}, Status: essmsgpb.ChartArtifact_SUCCESS, Chart: wantChart,
		}}},
	})
	if diff := cmp.Diff(wantArt, gotArt, protocmp.Transform()); diff != "" {
		t.Errorf("BuildStudyChartArtifact() mismatch (-want +got):\n%s", diff)
	}
}

func TestCreateExperiment_StudyChartOptionsAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		exp     *essmsgpb.Experiment
		opts    []experiment.CreateOption
		st      *storage.MockStorage
		wantErr error
	}{
		{"non-positive artifact ID", studyRequest(5, 2), []experiment.CreateOption{experiment.WithStudyChartArtifactID(0)}, &storage.MockStorage{ComponentRepository: catalogWithStudyLimits(nil)}, grpcerr.ErrInvalidArgument},
		{"non-study experiment", &essmsgpb.Experiment{Name: "experiments/7", ExperimentType: essmsgpb.Experiment_STANDARD}, []experiment.CreateOption{experiment.WithStudyChartArtifactID(99)}, &storage.MockStorage{}, grpcerr.ErrInvalidArgument},
		{"chart insert error", studyRequest(5, 2), []experiment.CreateOption{experiment.WithStudyChartArtifactID(99)}, &storage.MockStorage{ComponentRepository: catalogWithStudyLimits(nil), InsertChartErr: grpcerr.ErrAlreadyExists}, grpcerr.ErrAlreadyExists},
		{"artifact insert error", studyRequest(5, 2), []experiment.CreateOption{experiment.WithStudyChartArtifactID(99)}, &storage.MockStorage{ComponentRepository: catalogWithStudyLimits(nil), InsertArtifactErr: grpcerr.ErrAborted}, grpcerr.ErrAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := experiment.CreateExperiment(context.Background(), tc.st, tc.exp, tc.opts...); !errors.Is(err, tc.wantErr) {
				t.Fatalf("CreateExperiment() error = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("retried transaction writes identical chart and artifact rows", func(t *testing.T) {
		st := &storage.MockStorage{ComponentRepository: catalogWithStudyLimits(nil), RunInTransactionAttempts: 1}
		runner := &retryingRunner{
			MockStorage: st,
			catalogs:    []*storage.MockComponentRepository{catalogWithStudyLimits(nil), catalogWithStudyLimits(nil), catalogWithStudyLimits(nil)},
		}
		if _, err := experiment.CreateExperiment(context.Background(), runner, studyRequest(5, 2), experiment.WithStudyChartArtifactID(901)); err != nil {
			t.Fatalf("CreateExperiment() failed: %v", err)
		}
		if len(st.InsertedCharts) != 3 || len(st.InsertedArtifacts) != 3 {
			t.Fatalf("inserted (charts, artifacts) = (%d, %d), want (3, 3)", len(st.InsertedCharts), len(st.InsertedArtifacts))
		}
		for i := 1; i < 3; i++ {
			if diff := cmp.Diff(st.InsertedCharts[0], st.InsertedCharts[i], protocmp.Transform()); diff != "" {
				t.Errorf("attempt %d chart diff:\n%s", i, diff)
			}
			if diff := cmp.Diff(st.InsertedArtifacts[0], st.InsertedArtifacts[i], protocmp.Transform()); diff != "" {
				t.Errorf("attempt %d artifact diff:\n%s", i, diff)
			}
		}
	})
}
