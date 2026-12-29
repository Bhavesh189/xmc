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
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	msgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
)

func TestRecordStudyReconcileHeartbeat_Handler(t *testing.T) {
	ctx := context.Background()
	studyExp := &msgpb.Experiment{Name: "experiments/123", Title: "study", ExperimentType: msgpb.Experiment_STUDY}
	stdExp := &msgpb.Experiment{Name: "experiments/123", ExperimentType: msgpb.Experiment_STANDARD}
	validReq := &msgpb.RecordStudyReconcileHeartbeatRequest{Name: "experiments/123"}

	t.Run("study_controller_records_utc_heartbeat_without_xid_acl_check", func(t *testing.T) {
		xidClient := &mockXidClient{checkUserAuthorizationErr: errors.New("should not check XID ACLs")}
		st := &storage.MockStorage{ComponentRepository: newHPOComponentRepo(testStudyControllerSA), Experiment: studyExp}
		srv := newTestServer(t,
			withAuthorizer(&mockAuthenticator{email: testStudyControllerSA}),
			withXidClient(xidClient),
			withStorage(st),
		)

		before := time.Now().UTC()
		resp, err := srv.RecordStudyReconcileHeartbeat(ctx, validReq)
		after := time.Now().UTC()
		if err != nil || resp == nil {
			t.Fatalf("RecordStudyReconcileHeartbeat() = (%v, %v), want non-nil resp and nil err", resp, err)
		}
		if st.RecordStudyReconcileHeartbeatCalls != 1 {
			t.Fatalf("RecordStudyReconcileHeartbeatCalls = %d, want 1", st.RecordStudyReconcileHeartbeatCalls)
		}
		recorded := st.StudyLastReconcileTimes[123]
		if recorded.Before(before) || recorded.After(after) || recorded.Location() != time.UTC {
			t.Errorf("recorded heartbeat = %v (%v), want UTC in [%v, %v]", recorded, recorded.Location(), before, after)
		}
		if xidClient.getXidEntryCalls != 0 {
			t.Errorf("getXidEntryCalls = %d, want 0", xidClient.getXidEntryCalls)
		}
	})

	t.Run("error_cases", func(t *testing.T) {
		hpoRepo := func() storage.ComponentRepository { return newHPOComponentRepo(testStudyControllerSA) }
		ctrlAuth := &mockAuthenticator{email: testStudyControllerSA}
		tests := []struct {
			name    string
			auth    *mockAuthenticator
			req     *msgpb.RecordStudyReconcileHeartbeatRequest
			storage *storage.MockStorage
			wantErr error
		}{
			{"unauthenticated", &mockAuthenticator{err: grpcerr.ErrUnauthenticated}, validReq, &storage.MockStorage{ComponentRepository: hpoRepo()}, grpcerr.ErrUnauthenticated},
			{"invalid_name", ctrlAuth, &msgpb.RecordStudyReconcileHeartbeatRequest{Name: "invalid"}, &storage.MockStorage{ComponentRepository: hpoRepo()}, grpcerr.ErrInvalidArgument},
			{"non_controller_caller_denied", &mockAuthenticator{email: "alice@example.com"}, validReq, &storage.MockStorage{ComponentRepository: hpoRepo()}, grpcerr.ErrPermissionDenied},
			{"hpo_component_disabled_fails_closed", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: &storage.MockComponentRepository{}}, grpcerr.ErrPermissionDenied},
			{"unset_study_controller_sa_denied", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: newHPOComponentRepo("")}, grpcerr.ErrPermissionDenied},
			{"component_catalog_error_fails_closed_internal", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: &storage.MockComponentRepository{GetActiveComponentErr: errors.New("catalog unavailable")}}, grpcerr.ErrInternal},
			{"experiment_not_found_on_fetch", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo(), FetchExperimentErr: status.Error(codes.NotFound, "missing")}, grpcerr.ErrNotFound},
			{"nil_experiment_on_fetch", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo()}, grpcerr.ErrNotFound},
			{"fetch_storage_internal_error", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo(), FetchExperimentErr: errors.New("db down")}, grpcerr.ErrInternal},
			{"non_study_experiment_denied", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo(), Experiment: stdExp}, grpcerr.ErrPermissionDenied},
			{"record_heartbeat_not_found", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo(), Experiment: studyExp, RecordStudyReconcileHeartbeatErr: grpcerr.ErrNotFound}, grpcerr.ErrNotFound},
			{"record_heartbeat_internal_error", ctrlAuth, validReq, &storage.MockStorage{ComponentRepository: hpoRepo(), Experiment: studyExp, RecordStudyReconcileHeartbeatErr: errors.New("write failed")}, grpcerr.ErrInternal},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				srv := newTestServer(t, withAuthorizer(tc.auth), withStorage(tc.storage))
				if _, err := srv.RecordStudyReconcileHeartbeat(ctx, tc.req); !errors.Is(err, tc.wantErr) {
					t.Errorf("RecordStudyReconcileHeartbeat() error = %v, want %v", err, tc.wantErr)
				}
			})
		}
	})
}
