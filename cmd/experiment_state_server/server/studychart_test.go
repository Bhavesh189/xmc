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

package server

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	dashboard_apipb "xmanager_cloud/api/protos/dashboard"
	msgpb "xmanager_cloud/api/protos/experiment"
	xidmsgpb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/cmd/experiment_state_server/config"
	"xmanager_cloud/cmd/experiment_state_server/toollibs"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/storage"
	storagetest "xmanager_cloud/internal/storage/testing"
	"xmanager_cloud/internal/task_queue_redis/redisclient"
	"xmanager_cloud/internal/validator"
	"xmanager_cloud/pkg/components/store"
)

func studyCreateExperimentReq() *msgpb.CreateExperimentRequest {
	return &msgpb.CreateExperimentRequest{Experiment: &msgpb.Experiment{
		Title: "hpo study", ExperimentType: msgpb.Experiment_STUDY,
		TypeConfig: &msgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()},
	}}
}

func studyChartFailureCount(stage string) float64 {
	return testutil.ToFloat64(studyChartProvisioningFailuresTotal.WithLabelValues(stage))
}

func newStudyChartTestServer(t *testing.T, st storage.Storage, xidClient *mockXidClient, mockDash *mockDashboardClient, withObserver bool, extraOpts ...testServerOpt) *Server {
	t.Helper()
	var bgTaskWG sync.WaitGroup
	opts := append([]testServerOpt{withXidClient(xidClient), withStorage(st)}, extraOpts...)
	if withObserver {
		opts = append(opts, func(p *Params) {
			p.ArtifactObservers = []ArtifactObserver{NewDashboardObserver(toollibs.NewDashboardToolClient(mockDash), st, &bgTaskWG)}
		})
	}
	return newTestServer(t, opts...)
}

func TestCreateExperiment_ProvisionsStudyChartAtomicallyEndToEnd(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer user-token-123", "x-goog-iap-jwt-assertion", "iap-jwt-123", "x-goog-user-email", "test@example.com"))
	mockDash := &mockDashboardClient{}
	var bgTaskWG sync.WaitGroup
	srv, _ := createExperimentStateServer(ctx, t, func(p *Params) {
		if err := storagetest.SeedComponentCatalog(ctx, p.Storage, experimenttest.OrderedHPOCatalog(nil)...); err != nil {
			t.Fatalf("SeedComponentCatalog() failed: %v", err)
		}
		p.ArtifactObservers = []ArtifactObserver{NewDashboardObserver(toollibs.NewDashboardToolClient(mockDash), p.Storage, &bgTaskWG)}
	})
	t.Run("standard_and_unspecified_unchanged", func(t *testing.T) {
		for _, expType := range []msgpb.Experiment_ExperimentType{msgpb.Experiment_STANDARD, msgpb.Experiment_EXPERIMENT_TYPE_UNSPECIFIED} {
			exp, err := srv.CreateExperiment(ctx, &msgpb.CreateExperimentRequest{Experiment: &msgpb.Experiment{Title: "standard", ExperimentType: expType}})
			if err != nil {
				t.Fatalf("CreateExperiment(%v) failed: %v", expType, err)
			}
			if listed, listErr := srv.ListArtifacts(ctx, &msgpb.ListArtifactsRequest{Parent: exp.GetName()}); listErr != nil || len(listed.GetArtifacts()) != 0 || len(mockDash.reqs) != 0 {
				t.Errorf("CreateExperiment(%v) dashReqs=%d listed=(%v, %v)", expType, len(mockDash.reqs), listed.GetArtifacts(), listErr)
			}
		}
	})
	t.Run("study_writes_chart_and_success_artifact_without_dashboard_rpc", func(t *testing.T) {
		beforeArt := studyChartFailureCount(studyChartStageArtifact)
		exp, err := srv.CreateExperiment(ctx, studyCreateExperimentReq())
		if err != nil {
			t.Fatalf("CreateExperiment(STUDY) failed: %v", err)
		}
		bgTaskWG.Wait()
		if len(mockDash.reqs) != 0 {
			t.Fatalf("DashboardService.CreateChart calls = %d, want 0", len(mockDash.reqs))
		}
		xid, _ := validator.ValidateExperimentName(exp.GetName())
		wantChart := experiment.BuildStudyChart(xid)
		gotChart, err := srv.ExperimentHandler.storage.GetChart(ctx, validator.StudyChartID(xid))
		if err != nil {
			t.Fatalf("GetChart() failed: %v", err)
		}
		if diff := cmp.Diff(wantChart, gotChart, protocmp.Transform(), protocmp.IgnoreFields(&dashboard_apipb.Chart{}, "create_time", "update_time")); diff != "" {
			t.Errorf("Chart diff (-want +got):\n%s", diff)
		}
		listed, err := srv.ListArtifacts(ctx, &msgpb.ListArtifactsRequest{Parent: exp.GetName()})
		if err != nil || len(listed.GetArtifacts()) != 1 {
			t.Fatalf("ListArtifacts() = (%v, %v), want 1 artifact", listed, err)
		}
		wantArt := &msgpb.Artifact{
			Parent: exp.GetName(), Acls: &xidmsgpb.XidAcls{},
			Url:  &msgpb.Url{Url: "/v1/" + validator.ConstructExperimentChartName(xid, validator.StudyChartID(xid)), DisplayName: "Parallel Coordinates"},
			Tags: []string{"study", "parallel-coordinates"}, LifecyclePhase: msgpb.Artifact_OUTPUT,
			Payload: &msgpb.ArtifactPayload{Type: &msgpb.ArtifactPayload_Chart{Chart: &msgpb.ChartArtifact{
				Title: "Parallel Coordinates", MetricNames: []string{"accuracy"}, Status: msgpb.ChartArtifact_SUCCESS, Chart: wantChart,
			}}},
		}
		if diff := cmp.Diff(wantArt, listed.GetArtifacts()[0], protocmp.Transform(), protocmp.IgnoreFields(&msgpb.Artifact{}, "name", "create_time", "update_time")); diff != "" {
			t.Errorf("ChartArtifact diff (-want +got):\n%s", diff)
		}
		if delta := studyChartFailureCount(studyChartStageArtifact) - beforeArt; delta != 0 {
			t.Errorf("failure counter delta = %v, want 0", delta)
		}
	})
}

func TestCreateExperiment_StudyChartChildXIDFailureAndUnconfiguredDashboard(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer token-xyz", "x-goog-iap-jwt-assertion", "iap-xyz", "x-goog-user-email", "creator@example.com"))
	for _, tc := range []struct {
		name               string
		withObserver       bool
		xidResps           []*xidmsgpb.XidEntry
		xidErrs            []error
		wantCode           codes.Code
		wantXidCalls       int
		wantInsertedCharts int
		wantInsertedArts   int
		wantReconcileTicks int
		wantArtifactDelta  float64
	}{
		{"dashboard_configured_distinct_xids", true, []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}, {Name: proto.String("xids/456")}}, nil, codes.OK, 2, 1, 1, 1, 0},
		{"dashboard_unconfigured_skips_chart", false, []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}}, nil, codes.OK, 1, 0, 0, 1, 0},
		{"child_xid_unavailable_fails_pre_commit", true, []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}}, []error{nil, status.Error(codes.Unavailable, "xid down")}, codes.Unavailable, 2, 0, 0, 0, 1},
		{"child_xid_non_status_error_internal", true, []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}}, []error{nil, errors.New("boom")}, codes.Internal, 2, 0, 0, 0, 1},
		{"child_xid_invalid_name_internal", true, []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}, {Name: proto.String("bad-xid")}}, nil, codes.Internal, 2, 0, 0, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			xidClient := &mockXidClient{createXidEntryResps: tc.xidResps, createXidEntryErrs: tc.xidErrs}
			st := &storage.MockStorage{ComponentRepository: &storage.MockComponentRepository{Records: readyHPOCatalog()}}
			mockDash, pub := &mockDashboardClient{}, redisclient.NewFakeClient()
			srv := newStudyChartTestServer(t, st, xidClient, mockDash, tc.withObserver,
				withConfig(&config.Config{DefaultExecutionEnvironment: "gke", EndpointURL: "https://ess.local"}),
				withStudyReconcilePublisher(pub),
			)
			beforeArt := studyChartFailureCount(studyChartStageArtifact)
			_, err := srv.CreateExperiment(ctx, studyCreateExperimentReq())
			if status.Code(err) != tc.wantCode {
				t.Fatalf("CreateExperiment() code = %v (err=%v), want %v", status.Code(err), err, tc.wantCode)
			}
			if xidClient.createXidEntryCalls != tc.wantXidCalls || len(mockDash.reqs) != 0 || len(st.InsertedCharts) != tc.wantInsertedCharts || len(st.InsertedArtifacts) != tc.wantInsertedArts || len(pub.Messages) != tc.wantReconcileTicks {
				t.Errorf("got (xid=%d, dash=%d, charts=%d, arts=%d, ticks=%d), want (%d, 0, %d, %d, %d)",
					xidClient.createXidEntryCalls, len(mockDash.reqs), len(st.InsertedCharts), len(st.InsertedArtifacts), len(pub.Messages),
					tc.wantXidCalls, tc.wantInsertedCharts, tc.wantInsertedArts, tc.wantReconcileTicks)
			}
			if tc.wantCode != codes.OK && st.Experiment != nil {
				t.Errorf("experiment persisted on pre-commit failure: %v", st.Experiment)
			}
			if tc.wantXidCalls == 2 {
				childReq := xidClient.createXidEntryReqs[1].GetXidEntry()
				if childReq.GetParentXid() != "xids/123" || childReq.GetCreator() != "test@example.com" {
					t.Errorf("child XID req = (parent=%q, creator=%q), want (xids/123, test@example.com)", childReq.GetParentXid(), childReq.GetCreator())
				}
				childMD := xidClient.createXidEntryMD[1]
				for _, kv := range [][2]string{{"authorization", "Bearer token-xyz"}, {"x-goog-iap-jwt-assertion", "iap-xyz"}, {"x-goog-user-email", "creator@example.com"}} {
					if got := childMD.Get(kv[0]); len(got) != 1 || got[0] != kv[1] {
						t.Errorf("child XID outgoing[%q] = %v, want [%q]", kv[0], got, kv[1])
					}
				}
			}
			if delta := studyChartFailureCount(studyChartStageArtifact) - beforeArt; delta != tc.wantArtifactDelta {
				t.Errorf("failure counter delta = %v, want %v", delta, tc.wantArtifactDelta)
			}
		})
	}
}

func TestCreateExperiment_StudyChartTransactionRetryAllocatesChildXIDOnce(t *testing.T) {
	const attempts = 3
	xidClient := &mockXidClient{createXidEntryResps: []*xidmsgpb.XidEntry{{Name: proto.String("xids/123")}, {Name: proto.String("xids/456")}}}
	st := &storage.MockStorage{ComponentRepository: &storage.MockComponentRepository{Records: readyHPOCatalog()}, RunInTransactionAttempts: attempts}
	st.Transaction = &storage.Transaction{Components: &nonDedupComponentTx{ComponentTxRepository: st.ComponentRepository.(storage.ComponentTxRepository)}}
	mockDash := &mockDashboardClient{}
	srv := newStudyChartTestServer(t, st, xidClient, mockDash, true, withConfig(&config.Config{DefaultExecutionEnvironment: "gke", EndpointURL: "https://ess.local"}))
	if _, err := srv.CreateExperiment(context.Background(), studyCreateExperimentReq()); err != nil {
		t.Fatalf("CreateExperiment() failed: %v", err)
	}
	if xidClient.createXidEntryCalls != 2 || xidClient.createXidEntryReqs[1].GetXidEntry().GetParentXid() != "xids/123" || len(mockDash.reqs) != 0 {
		t.Fatalf("got (xidCalls=%d, parent=%q, dash=%d), want (2, xids/123, 0)", xidClient.createXidEntryCalls, xidClient.createXidEntryReqs[1].GetXidEntry().GetParentXid(), len(mockDash.reqs))
	}
	if len(st.InsertedCharts) != attempts || len(st.InsertedArtifacts) != attempts || st.InsertedArtifacts[0].GetName() != "artifacts/456" {
		t.Fatalf("inserted (charts=%d, arts=%d, name=%q), want (%d, %d, artifacts/456)", len(st.InsertedCharts), len(st.InsertedArtifacts), st.InsertedArtifacts[0].GetName(), attempts, attempts)
	}
	for i := 1; i < attempts; i++ {
		if diff := cmp.Diff(st.InsertedCharts[0], st.InsertedCharts[i], protocmp.Transform()); diff != "" {
			t.Errorf("attempt %d chart diff:\n%s", i, diff)
		}
		if diff := cmp.Diff(st.InsertedArtifacts[0], st.InsertedArtifacts[i], protocmp.Transform()); diff != "" {
			t.Errorf("attempt %d artifact diff:\n%s", i, diff)
		}
	}
}

type nonDedupComponentTx struct{ storage.ComponentTxRepository }

func (*nonDedupComponentTx) InsertExperimentComponentSnapshot(context.Context, int64, *store.ComponentRecord) error {
	return nil
}
