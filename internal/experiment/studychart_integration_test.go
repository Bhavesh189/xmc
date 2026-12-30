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
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/testing/protocmp"
	dpb "xmanager_cloud/api/protos/dashboard"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/validator"
	dbstoretest "xmanager_cloud/pkg/components/store/dbstore/testing"
)

func newStudyWithConfig(xid int64) *essmsgpb.Experiment {
	study := newStudy(xid)
	study.Status.LaunchState = essmsgpb.ExperimentStatus_LAUNCHING
	study.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
	return study
}

func TestCreateExperiment_StudyChartAtomicAcrossBackends(t *testing.T) {
	ignoreChartTimes := protocmp.IgnoreFields(&dpb.Chart{}, "create_time", "update_time")
	ignoreArtTimes := protocmp.IgnoreFields(&essmsgpb.Artifact{}, "create_time", "update_time")
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedHPOCatalog(ctx, t, st)

			t.Run("atomic_create_readable_via_chart_and_artifact_reads", func(t *testing.T) {
				const xid, aid = 601, 6001
				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(xid), experiment.WithStudyChartArtifactID(aid)); err != nil {
					t.Fatalf("CreateExperiment(STUDY) failed: %v", err)
				}
				if _, err := st.FetchExperiment(ctx, xid); err != nil {
					t.Fatalf("FetchExperiment(%d) failed: %v", xid, err)
				}
				wantChart := experiment.BuildStudyChart(xid)
				gotChart, err := st.GetChart(ctx, validator.StudyChartID(xid))
				if err != nil {
					t.Fatalf("GetChart() failed: %v", err)
				}
				if diff := cmp.Diff(wantChart, gotChart, protocmp.Transform(), ignoreChartTimes); diff != "" {
					t.Errorf("GetChart() diff (-want +got):\n%s", diff)
				}
				listedCharts, _, err := st.ListCharts(ctx, validator.ConstructExperimentName(xid), 10, "", "", "", 0)
				if err != nil || len(listedCharts) != 1 || cmp.Diff(wantChart, listedCharts[0], protocmp.Transform(), ignoreChartTimes) != "" {
					t.Fatalf("ListCharts() = (%v, %v), want [%v]", listedCharts, err, wantChart)
				}
				gotArt, err := st.FetchArtifact(ctx, aid)
				if err != nil {
					t.Fatalf("FetchArtifact(%d) failed: %v", aid, err)
				}
				wantArt := experiment.BuildStudyChartArtifact(newStudyWithConfig(xid), xid, aid, wantChart, gotArt.GetCreateTime().AsTime())
				if diff := cmp.Diff(wantArt, gotArt, protocmp.Transform(), ignoreArtTimes); diff != "" {
					t.Errorf("FetchArtifact() diff (-want +got):\n%s", diff)
				}
				if listedArts, _, err := st.ListArtifacts(ctx, validator.ConstructExperimentName(xid), 10, "", "", "", 0); err != nil || len(listedArts) != 1 {
					t.Fatalf("ListArtifacts() = (%v, %v), want 1 artifact", listedArts, err)
				}
			})

			t.Run("chart_id_collision_rolls_back_and_preserves_existing_chart", func(t *testing.T) {
				const xid, aid = 602, 6002
				chartID := validator.StudyChartID(xid)
				preExisting := &dpb.Chart{
					Name: validator.ConstructCanonicalChartName(chartID, xid, 0), Title: "Pre-existing Chart", Xid: xid,
					Plots:      []*dpb.PlotSpec{{PlotId: "parallel_coordinates", Title: "Pre-existing Plot", Type: dpb.PlotType_PARALLEL_COORDINATES}},
					PlotLayout: &dpb.LayoutSpec{Type: dpb.LayoutSpec_GRID, Columns: 1},
				}
				if err := st.CreateChart(ctx, preExisting); err != nil {
					t.Fatalf("CreateChart() failed: %v", err)
				}
				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(xid), experiment.WithStudyChartArtifactID(aid)); status.Code(err) != codes.AlreadyExists {
					t.Fatalf("CreateExperiment() = %v, want AlreadyExists", err)
				}
				if _, err := st.FetchExperiment(ctx, xid); status.Code(err) != codes.NotFound {
					t.Errorf("FetchExperiment(%d) = %v, want NotFound", xid, err)
				}
				if _, err := st.FetchArtifact(ctx, aid); status.Code(err) != codes.NotFound {
					t.Errorf("FetchArtifact(%d) = %v, want NotFound", aid, err)
				}
				if got, err := st.GetChart(ctx, chartID); err != nil || cmp.Diff(preExisting, got, protocmp.Transform(), ignoreChartTimes) != "" {
					t.Errorf("pre-existing chart altered: (%v, %v)", got, err)
				}
			})

			t.Run("artifact_collision_rolls_back_experiment_chart_plot_and_artifact", func(t *testing.T) {
				const seedXID, xid, aid = 603, 604, 6004
				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(seedXID)); err != nil {
					t.Fatalf("CreateExperiment(seed) failed: %v", err)
				}
				if _, err := st.CreateArtifact(ctx, validator.FillArtifactNullValues(&essmsgpb.Artifact{
					Name: validator.ConstructArtifactName(aid), Parent: validator.ConstructExperimentName(seedXID), Url: &essmsgpb.Url{Url: "https://example.com/existing"},
				})); err != nil {
					t.Fatalf("CreateArtifact(existing) failed: %v", err)
				}
				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(xid), experiment.WithStudyChartArtifactID(aid)); status.Code(err) != codes.AlreadyExists {
					t.Fatalf("CreateExperiment() = %v, want AlreadyExists", err)
				}
				if _, err := st.FetchExperiment(ctx, xid); status.Code(err) != codes.NotFound {
					t.Errorf("FetchExperiment(%d) = %v, want NotFound", xid, err)
				}
				if _, err := st.GetChart(ctx, validator.StudyChartID(xid)); status.Code(err) != codes.NotFound {
					t.Errorf("GetChart() = %v, want NotFound", err)
				}
				if got, err := st.FetchArtifact(ctx, aid); err != nil || got.GetParent() != validator.ConstructExperimentName(seedXID) {
					t.Errorf("FetchArtifact(%d) = (%v, %v), want parent experiments/%d", aid, got, err, seedXID)
				}
			})

			t.Run("deliberate_deletions_stay_deleted_through_terminal_state", func(t *testing.T) {
				const xidChart, aidChart, xidArt, aidArt = 611, 6111, 612, 6112
				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(xidChart), experiment.WithStudyChartArtifactID(aidChart)); err != nil {
					t.Fatalf("CreateExperiment(chart) failed: %v", err)
				}
				if err := st.DeleteChart(ctx, validator.StudyChartID(xidChart)); err != nil {
					t.Fatalf("DeleteChart() failed: %v", err)
				}
				advanceStudyToTerminal(ctx, t, st, xidChart)
				if _, err := st.GetChart(ctx, validator.StudyChartID(xidChart)); status.Code(err) != codes.NotFound {
					t.Errorf("deleted chart reappeared: %v", err)
				}

				if _, err := experiment.CreateExperiment(ctx, st, newStudyWithConfig(xidArt), experiment.WithStudyChartArtifactID(aidArt)); err != nil {
					t.Fatalf("CreateExperiment(artifact) failed: %v", err)
				}
				if err := st.DeleteArtifact(ctx, aidArt); err != nil {
					t.Fatalf("DeleteArtifact() failed: %v", err)
				}
				advanceStudyToTerminal(ctx, t, st, xidArt)
				if _, err := st.FetchArtifact(ctx, aidArt); status.Code(err) != codes.NotFound {
					t.Errorf("deleted artifact reappeared: %v", err)
				}
			})
		})
	}
}

func advanceStudyToTerminal(ctx context.Context, t *testing.T, st storage.Storage, xid int64) {
	t.Helper()
	if _, err := experiment.UpdateExperimentLaunchStateForStudyController(ctx, st, xid, essmsgpb.ExperimentStatus_COMPLETED); err != nil {
		t.Fatalf("UpdateExperimentLaunchStateForStudyController(COMPLETED) failed: %v", err)
	}
	if err := st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		exp, err := tx.Experiments.FetchExperiment(ctx, xid)
		if err != nil {
			return err
		}
		exp.Status.ActiveState = essmsgpb.ExperimentStatus_INACTIVE
		return tx.Experiments.UpdateExperimentStatus(ctx, exp)
	}); err != nil {
		t.Fatalf("UpdateExperimentStatus(INACTIVE) failed: %v", err)
	}
	if _, err := experiment.CompleteStudyFinalization(ctx, st, xid, nil); err != nil {
		t.Fatalf("CompleteStudyFinalization() failed: %v", err)
	}
}
