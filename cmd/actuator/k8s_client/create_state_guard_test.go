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

package k8sclient

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientgotesting "k8s.io/client-go/testing"
	esspb "xmanager_cloud/api/protos/experiment"
	actuatortaskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/actuator/actuationerrors"
	"xmanager_cloud/internal/prototest"
	"xmanager_cloud/internal/storage"
	spanner_lib "xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
	"xmanager_cloud/internal/validator"
)

type sequencedFetchStorage struct {
	*storage.MockStorage
	fetchFn func(ctx context.Context, xid, wid int64, call int) (*esspb.WorkUnitExecution, error)
	calls   int
}

func (s *sequencedFetchStorage) FetchCurrentWorkUnitExecution(ctx context.Context, xid, wid int64) (*esspb.WorkUnitExecution, error) {
	s.calls++
	return s.fetchFn(ctx, xid, wid, s.calls)
}

func newCreateGuardPayload(target, opName string) *actuatortaskpb.ActuatorPayload {
	return &actuatortaskpb.ActuatorPayload{
		Target:     proto.String(target),
		CreateTime: timestamppb.New(testTime),
		WorkUnit:   testWorkUnitWithJob,
		Metadata:   &actuatortaskpb.Metadata{OperationName: proto.String(opName)},
		Action: &actuatortaskpb.Action{
			Action: &actuatortaskpb.Action_Create{Create: &actuatortaskpb.CreateAction{}},
		},
	}
}

type spannerGuardFixture struct {
	ctx           context.Context
	client        *Client
	dynamicClient *dynamicfake.FakeDynamicClient
	storage       *spanner_lib.Storage
	opName        string
}

func setupSpannerGuardClient(t *testing.T, state esspb.WorkUnitStatus_WorkUnitState, execName string) spannerGuardFixture {
	t.Helper()
	ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
	_, spannerClient := emulator.Setup(ctx, t)
	st, err := spanner_lib.NewStorage(spannerClient)
	if err != nil {
		t.Fatalf("spanner_lib.NewStorage failed: %v", err)
	}
	client.storage = st

	spanner_lib.CreateAndStoreExperiment(ctx, t, st, experimentForOperationTest)
	wu := prototest.Modify(workUnitForOperationTest, func(w *esspb.WorkUnit) {
		w.CurrentWorkUnitExecution.Name = execName
		w.CurrentWorkUnitExecution.Status.State = state
	})
	spanner_lib.CreateAndStoreWorkUnit(ctx, t, st, wu)
	lro, err := st.AddWorkUnitOperation(ctx, testExperimentID, testWorkUnitID, &esspb.OperationMetadata{})
	if err != nil {
		t.Fatalf("AddWorkUnitOperation failed: %v", err)
	}
	return spannerGuardFixture{ctx: ctx, client: client, dynamicClient: dynamicClient, storage: st, opName: lro.GetName()}
}

func updateExecutionState(ctx context.Context, t *testing.T, st storage.Storage, eid int64, execName string, state esspb.WorkUnitStatus_WorkUnitState) {
	t.Helper()
	err := st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		return tx.WorkUnits.UpdateCurrentWorkUnitExecution(ctx, testExperimentID, testWorkUnitID, eid, &esspb.WorkUnitExecution{
			Name:     execName,
			Status:   &esspb.WorkUnitStatus{State: state},
			Metadata: &esspb.WorkUnitExecutionMetadata{},
		})
	})
	if err != nil {
		t.Fatalf("UpdateCurrentWorkUnitExecution failed: %v", err)
	}
}

func assertJobSetCount(ctx context.Context, t *testing.T, dynamicClient *dynamicfake.FakeDynamicClient, want int) {
	t.Helper()
	list, err := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("List JobSets failed: %v", err)
	}
	if len(list.Items) != want {
		t.Errorf("JobSet count = %d, want %d", len(list.Items), want)
	}
}

func assertOperationState(ctx context.Context, t *testing.T, st storage.Storage, opName string, wantDone, wantErr bool) {
	t.Helper()
	xid, wid, oid, err := validator.ValidateOperationName(opName)
	if err != nil {
		t.Fatalf("ValidateOperationName(%q) failed: %v", opName, err)
	}
	op, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid)
	if err != nil {
		t.Fatalf("FetchWorkUnitOperation failed: %v", err)
	}
	if op.GetDone() != wantDone {
		t.Errorf("Operation.Done = %v, want %v", op.GetDone(), wantDone)
	}
	if (op.GetError() != nil) != wantErr {
		t.Errorf("Operation.Error = %v, wantErr = %v", op.GetError(), wantErr)
	}
}

func TestCreateWorkUnit_StateGuard_FailClosedAndParseErrors(t *testing.T) {
	t.Run("nil_storage_fails_closed", func(t *testing.T) {
		ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		client.storage = nil

		err := client.CreateWorkUnit(ctx, createPayload)
		if err == nil {
			t.Fatal("CreateWorkUnit with nil storage succeeded, want error")
		}
		if errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Errorf("nil storage error should not be ErrCreateSkipped, got %v", err)
		}
		assertJobSetCount(ctx, t, dynamicClient, 0)
	})

	t.Run("invalid_target_not_retryable", func(t *testing.T) {
		ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		payload := newCreateGuardPayload("bad-target-name", "experiments/123/workUnits/456/operations/1")

		err := client.CreateWorkUnit(ctx, payload)
		if err == nil {
			t.Fatal("CreateWorkUnit with invalid target succeeded, want error")
		}
		if actuationerrors.IsRetryable(err) {
			t.Errorf("IsRetryable(parse error) = true, want false (err=%v)", err)
		}
		if errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Errorf("parse error should not be ErrCreateSkipped, got %v", err)
		}
		assertJobSetCount(ctx, t, dynamicClient, 0)
	})

	t.Run("nil_jobset_returned_by_create", func(t *testing.T) {
		ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		dynamicClient.PrependReactor("create", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
			return true, nil, nil
		})
		if err := client.CreateWorkUnit(ctx, createPayload); err == nil {
			t.Fatal("CreateWorkUnit succeeded when create returned nil JobSet, want error")
		}
	})
}

func TestCreateWorkUnit_StateGuard_SpannerSkippedCases(t *testing.T) {
	tests := []struct {
		name      string
		state     esspb.WorkUnitStatus_WorkUnitState
		execName  string
		target    string
		missingWU bool
	}{
		{name: "STOPPING", state: esspb.WorkUnitStatus_STOPPING, execName: testTarget, target: testTarget},
		{name: "STOPPED", state: esspb.WorkUnitStatus_STOPPED, execName: testTarget, target: testTarget},
		{name: "COMPLETED", state: esspb.WorkUnitStatus_COMPLETED, execName: testTarget, target: testTarget},
		{name: "FAILED", state: esspb.WorkUnitStatus_FAILED, execName: testTarget, target: testTarget},
		{name: "execution_mismatch", state: esspb.WorkUnitStatus_INITIALIZING, execName: "experiments/123/workUnits/456/executions/2", target: testTarget},
		{name: "missing_work_unit", state: esspb.WorkUnitStatus_INITIALIZING, execName: testTarget, target: "experiments/123/workUnits/999/executions/1", missingWU: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSpannerGuardClient(t, tc.state, tc.execName)
			payload := newCreateGuardPayload(tc.target, f.opName)

			err := f.client.CreateWorkUnit(f.ctx, payload)
			if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
				t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
			}
			if actuationerrors.IsRetryable(err) {
				t.Errorf("IsRetryable(ErrCreateSkipped) = true, want false")
			}
			if got := status.Code(err); got != codes.Unknown && got != codes.FailedPrecondition {
				t.Errorf("unexpected status code %v", got)
			}
			assertJobSetCount(f.ctx, t, f.dynamicClient, 0)
			assertOperationState(f.ctx, t, f.storage, f.opName, true, true)
		})
	}
}

func TestCreateWorkUnit_StateGuard_ReadErrorsAreRetryable(t *testing.T) {
	tests := []struct {
		name        string
		failOnCall  int
		wantJobSets int
	}{
		{name: "first_read_error", failOnCall: 1, wantJobSets: 0},
		{name: "second_read_error", failOnCall: 2, wantJobSets: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
			mockSt := &storage.MockStorage{}
			client.storage = &sequencedFetchStorage{
				MockStorage: mockSt,
				fetchFn: func(ctx context.Context, xid, wid int64, call int) (*esspb.WorkUnitExecution, error) {
					if call == tc.failOnCall {
						return nil, errors.New("transient read failure")
					}
					return &esspb.WorkUnitExecution{
						Name:   testTarget,
						Status: &esspb.WorkUnitStatus{State: esspb.WorkUnitStatus_INITIALIZING},
					}, nil
				},
			}

			err := client.CreateWorkUnit(ctx, createPayload)
			if err == nil {
				t.Fatal("CreateWorkUnit() succeeded, want retryable error")
			}
			if !actuationerrors.IsRetryable(err) {
				t.Errorf("IsRetryable(err) = false, want true (err=%v)", err)
			}
			if mockSt.UpdateWorkUnitOperationCalls != 0 {
				t.Errorf("UpdateWorkUnitOperationCalls = %d, want 0 (operation stays open)", mockSt.UpdateWorkUnitOperationCalls)
			}
			assertJobSetCount(ctx, t, dynamicClient, tc.wantJobSets)
		})
	}
}

func TestCreateWorkUnit_StateGuard_PostCreateRaceDeletesByUID(t *testing.T) {
	tests := []struct {
		name       string
		newEID     int64
		newExec    string
		newState   esspb.WorkUnitStatus_WorkUnitState
		deleteErr  error
		wantSkip   bool
		wantRetry  bool
		wantOpDone bool
	}{
		{
			name:       "stop_between_create_and_recheck",
			newEID:     testExecutionID,
			newExec:    testTarget,
			newState:   esspb.WorkUnitStatus_STOPPED,
			wantSkip:   true,
			wantOpDone: true,
		},
		{
			name:       "superseded_between_create_and_recheck",
			newEID:     2,
			newExec:    "experiments/123/workUnits/456/executions/2",
			newState:   esspb.WorkUnitStatus_INITIALIZING,
			wantSkip:   true,
			wantOpDone: true,
		},
		{
			name:       "cleanup_conflict_treated_as_already_replaced",
			newEID:     testExecutionID,
			newExec:    testTarget,
			newState:   esspb.WorkUnitStatus_STOPPING,
			deleteErr:  apierrors.NewConflict(schema.GroupResource{Group: "jobset.x-k8s.io", Resource: "jobsets"}, testJobSetName, errors.New("uid mismatch")),
			wantSkip:   true,
			wantOpDone: true,
		},
		{
			name:       "cleanup_delete_error_is_retryable",
			newEID:     testExecutionID,
			newExec:    testTarget,
			newState:   esspb.WorkUnitStatus_STOPPED,
			deleteErr:  errors.New("apiserver write error"),
			wantRetry:  true,
			wantOpDone: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSpannerGuardClient(t, esspb.WorkUnitStatus_INITIALIZING, testTarget)
			const wantUID types.UID = "race-jobset-uid-42"

			f.dynamicClient.PrependReactor("create", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
				obj := action.(clientgotesting.CreateAction).GetObject().(*unstructured.Unstructured)
				obj.SetUID(wantUID)
				// Simulate a stop or restart landing right after JobSet creation.
				updateExecutionState(f.ctx, t, f.storage, tc.newEID, tc.newExec, tc.newState)
				return false, nil, nil
			})

			var gotDeleteUID types.UID
			f.dynamicClient.PrependReactor("delete", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
				delAction := action.(clientgotesting.DeleteAction)
				if opts := delAction.GetDeleteOptions(); opts.Preconditions != nil && opts.Preconditions.UID != nil {
					gotDeleteUID = *opts.Preconditions.UID
				}
				if tc.deleteErr != nil {
					return true, nil, tc.deleteErr
				}
				return false, nil, nil
			})

			err := f.client.CreateWorkUnit(f.ctx, newCreateGuardPayload(testTarget, f.opName))
			if gotDeleteUID != wantUID {
				t.Errorf("delete Preconditions.UID = %q, want %q", gotDeleteUID, wantUID)
			}
			if errors.Is(err, actuationerrors.ErrCreateSkipped) != tc.wantSkip {
				t.Errorf("errors.Is(err, ErrCreateSkipped) = %v, want %v (err=%v)", errors.Is(err, actuationerrors.ErrCreateSkipped), tc.wantSkip, err)
			}
			if actuationerrors.IsRetryable(err) != tc.wantRetry {
				t.Errorf("IsRetryable(err) = %v, want %v (err=%v)", actuationerrors.IsRetryable(err), tc.wantRetry, err)
			}
			if tc.deleteErr == nil {
				assertJobSetCount(f.ctx, t, f.dynamicClient, 0)
			}
			assertOperationState(f.ctx, t, f.storage, f.opName, tc.wantOpDone, tc.wantOpDone)
		})
	}
}

func TestCreateWorkUnit_StateGuard_CreateBehindDeleteAndDuplicateCreate(t *testing.T) {
	t.Run("create_retried_behind_delete", func(t *testing.T) {
		f := setupSpannerGuardClient(t, esspb.WorkUnitStatus_INITIALIZING, testTarget)

		// Stop/DELETE runs before the delayed CREATE retry arrives.
		updateExecutionState(f.ctx, t, f.storage, testExecutionID, testTarget, esspb.WorkUnitStatus_STOPPING)
		delPayload := proto.Clone(deletePayload).(*actuatortaskpb.ActuatorPayload)
		delPayload.Metadata = &actuatortaskpb.Metadata{OperationName: proto.String(f.opName)}
		if err := f.client.DeleteWorkUnit(f.ctx, delPayload); err != nil {
			t.Fatalf("DeleteWorkUnit() failed: %v", err)
		}

		createOp, err := f.storage.AddWorkUnitOperation(f.ctx, testExperimentID, testWorkUnitID, &esspb.OperationMetadata{})
		if err != nil {
			t.Fatalf("AddWorkUnitOperation failed: %v", err)
		}
		err = f.client.CreateWorkUnit(f.ctx, newCreateGuardPayload(testTarget, createOp.GetName()))
		if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Fatalf("CreateWorkUnit() behind DELETE error = %v, want ErrCreateSkipped", err)
		}
		assertJobSetCount(f.ctx, t, f.dynamicClient, 0)
		assertOperationState(f.ctx, t, f.storage, createOp.GetName(), true, true)
	})

	t.Run("duplicate_create_still_succeeds", func(t *testing.T) {
		f := setupSpannerGuardClient(t, esspb.WorkUnitStatus_INITIALIZING, testTarget)
		payload := newCreateGuardPayload(testTarget, f.opName)

		if err := f.client.CreateWorkUnit(f.ctx, payload); err != nil {
			t.Fatalf("first CreateWorkUnit() failed: %v", err)
		}
		if err := f.client.CreateWorkUnit(f.ctx, payload); err != nil {
			t.Fatalf("duplicate CreateWorkUnit() failed: %v", err)
		}
		assertJobSetCount(f.ctx, t, f.dynamicClient, 1)
		assertOperationState(f.ctx, t, f.storage, f.opName, true, false)
	})

	t.Run("deleteJobSetByUID_not_found_succeeds", func(t *testing.T) {
		ctx, client, _ := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		if err := client.deleteJobSetByUID(ctx, testNamespace, testJobSetName, "missing-uid"); err != nil {
			t.Errorf("deleteJobSetByUID(NotFound) = %v, want nil", err)
		}
	})

	t.Run("nil_stored_execution_skipped", func(t *testing.T) {
		ctx, client, _ := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		client.storage = &storage.MockStorage{}
		if err := client.CreateWorkUnit(ctx, createPayload); !errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Errorf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
		}
	})

	t.Run("invalid_stored_execution_name_not_retryable", func(t *testing.T) {
		ctx, client, _ := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		client.storage = &storage.MockStorage{
			WorkUnitExecution: &esspb.WorkUnitExecution{
				Name:   "malformed-stored-name",
				Status: &esspb.WorkUnitStatus{State: esspb.WorkUnitStatus_INITIALIZING},
			},
		}
		err := client.CreateWorkUnit(ctx, createPayload)
		if err == nil {
			t.Fatal("CreateWorkUnit() succeeded with malformed stored execution name, want error")
		}
		if actuationerrors.IsRetryable(err) {
			t.Errorf("IsRetryable(malformed stored name) = true, want false: %v", fmt.Sprint(err))
		}
	})
}
