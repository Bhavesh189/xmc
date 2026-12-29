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
	"strings"
	"testing"

	longrunningpb "cloud.google.com/go/longrunning/autogen/longrunningpb"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clientgotesting "k8s.io/client-go/testing"
	esspb "xmanager_cloud/api/protos/experiment"
	actuatortaskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/actuator/actuationerrors"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	spanner_lib "xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
	"xmanager_cloud/internal/validator"
)

type fetchExecResponse struct {
	exec *esspb.WorkUnitExecution
	err  error
}

// scriptedWorkUnitStorage replays scripted FetchCurrentWorkUnitExecution responses and records
// UpdateWorkUnitOperation writes so tests can verify operation open/closed transitions.
type scriptedWorkUnitStorage struct {
	storage.MockStorage
	responses  []fetchExecResponse
	fetchCalls int
	opUpdates  []*storage.OperationUpdate
}

func (s *scriptedWorkUnitStorage) FetchCurrentWorkUnitExecution(ctx context.Context, xid, wid int64) (*esspb.WorkUnitExecution, error) {
	idx := s.fetchCalls
	s.fetchCalls++
	if len(s.responses) == 0 {
		return s.MockStorage.FetchCurrentWorkUnitExecution(ctx, xid, wid)
	}
	if idx >= len(s.responses) {
		idx = len(s.responses) - 1
	}
	return s.responses[idx].exec, s.responses[idx].err
}

func (s *scriptedWorkUnitStorage) UpdateWorkUnitOperation(ctx context.Context, update *storage.OperationUpdate) (*longrunningpb.Operation, error) {
	s.opUpdates = append(s.opUpdates, update)
	if s.UpdateWorkUnitOperationErr != nil {
		return nil, s.UpdateWorkUnitOperationErr
	}
	return update.Operation, nil
}

func makeExec(name string, st esspb.WorkUnitStatus_WorkUnitState) *esspb.WorkUnitExecution {
	return &esspb.WorkUnitExecution{Name: name, Status: &esspb.WorkUnitStatus{State: st}}
}

func createPayloadWithOp(opName string) *actuatortaskpb.ActuatorPayload {
	p := proto.Clone(createPayload).(*actuatortaskpb.ActuatorPayload)
	p.Metadata = &actuatortaskpb.Metadata{OperationName: proto.String(opName)}
	return p
}

func attachCreateUIDReactor(dynamicClient *dynamicfake.FakeDynamicClient, uid types.UID) {
	dynamicClient.PrependReactor("create", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
		createAct := action.(clientgotesting.CreateAction)
		obj := createAct.GetObject().(*unstructured.Unstructured)
		obj.SetUID(uid)
		return false, obj, nil
	})
}

func TestCreateWorkUnit_StateGuardByState(t *testing.T) {
	const opName = "experiments/123/workUnits/456/operations/op-1"
	tests := []struct {
		name          string
		state         esspb.WorkUnitStatus_WorkUnitState
		wantSkipped   bool
		wantJobSetCnt int
		wantOpErrCode codes.Code
		preseedJobSet bool
	}{
		{name: "unspecified_allows", state: esspb.WorkUnitStatus_WORK_UNIT_STATE_UNSPECIFIED, wantJobSetCnt: 1},
		{name: "initializing_allows", state: esspb.WorkUnitStatus_INITIALIZING, wantJobSetCnt: 1},
		{name: "scheduling_allows", state: esspb.WorkUnitStatus_SCHEDULING, wantJobSetCnt: 1},
		{name: "starting_allows", state: esspb.WorkUnitStatus_STARTING, wantJobSetCnt: 1},
		{name: "running_allows", state: esspb.WorkUnitStatus_RUNNING, wantJobSetCnt: 1},
		{name: "partially_failed_allows", state: esspb.WorkUnitStatus_PARTIALLY_FAILED, wantJobSetCnt: 1},
		{name: "restarting_same_eid_allows", state: esspb.WorkUnitStatus_RESTARTING, wantJobSetCnt: 1},
		{name: "descheduling_allows", state: esspb.WorkUnitStatus_DESCHEDULING, wantJobSetCnt: 1},
		{name: "scheduling_paused_allows", state: esspb.WorkUnitStatus_SCHEDULING_PAUSED, wantJobSetCnt: 1},
		{name: "stopping_skips", state: esspb.WorkUnitStatus_STOPPING, wantSkipped: true, wantOpErrCode: codes.FailedPrecondition},
		{name: "stopped_skips", state: esspb.WorkUnitStatus_STOPPED, wantSkipped: true, wantOpErrCode: codes.FailedPrecondition},
		{name: "completed_skips_and_preserves_jobset", state: esspb.WorkUnitStatus_COMPLETED, wantSkipped: true, wantOpErrCode: codes.FailedPrecondition, preseedJobSet: true, wantJobSetCnt: 1},
		{name: "failed_skips_and_preserves_jobset", state: esspb.WorkUnitStatus_FAILED, wantSkipped: true, wantOpErrCode: codes.FailedPrecondition, preseedJobSet: true, wantJobSetCnt: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
			st := &scriptedWorkUnitStorage{responses: []fetchExecResponse{{exec: makeExec(testTarget, tt.state)}}}
			client.storage = st
			if tt.preseedJobSet {
				createTestJobSet(ctx, t, client, testNamespace, testTarget, nil)
			}

			err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
			if tt.wantSkipped {
				if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
					t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
				}
				if actuationerrors.IsRetryable(err) {
					t.Errorf("IsRetryable(%v) = true, want false", err)
				}
			} else if err != nil {
				t.Fatalf("CreateWorkUnit() unexpected error = %v", err)
			}

			jobsets, listErr := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
			if listErr != nil {
				t.Fatalf("List(JobSets) failed: %v", listErr)
			}
			if len(jobsets.Items) != tt.wantJobSetCnt {
				t.Errorf("JobSet count = %d, want %d", len(jobsets.Items), tt.wantJobSetCnt)
			}
			if len(st.opUpdates) != 1 || !st.opUpdates[0].Operation.GetDone() {
				t.Fatalf("expected 1 Done operation update, got %v", st.opUpdates)
			}
			if tt.wantSkipped {
				gotErr := st.opUpdates[0].Operation.GetError()
				if gotErr == nil || codes.Code(gotErr.GetCode()) != tt.wantOpErrCode {
					t.Errorf("Operation.Error = %v, want code %v", gotErr, tt.wantOpErrCode)
				}
			}
		})
	}
}

func TestCreateWorkUnit_ExecutionMismatchAndMissingWU(t *testing.T) {
	const opName = "experiments/123/workUnits/456/operations/op-1"
	tests := []struct {
		name          string
		resp          fetchExecResponse
		updateOpErr   error
		wantCode      codes.Code
		wantErrSubstr string
	}{
		{
			name:          "execution_id_mismatch",
			resp:          fetchExecResponse{exec: makeExec("experiments/123/workUnits/456/executions/2", esspb.WorkUnitStatus_INITIALIZING)},
			wantCode:      codes.FailedPrecondition,
			wantErrSubstr: "current execution ID 2 differs from task execution ID 1",
		},
		{
			name:          "missing_work_unit_with_existing_operation",
			resp:          fetchExecResponse{err: fmt.Errorf("not found: %w", grpcerr.ErrNotFound)},
			wantCode:      codes.NotFound,
			wantErrSubstr: "not found in storage",
		},
		{
			name:          "missing_work_unit_and_missing_operation",
			resp:          fetchExecResponse{err: fmt.Errorf("not found: %w", grpcerr.ErrNotFound)},
			updateOpErr:   fmt.Errorf("op not found: %w", grpcerr.ErrNotFound),
			wantCode:      codes.NotFound,
			wantErrSubstr: "not found in storage",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
			st := &scriptedWorkUnitStorage{
				MockStorage: storage.MockStorage{UpdateWorkUnitOperationErr: tt.updateOpErr},
				responses:   []fetchExecResponse{tt.resp},
			}
			client.storage = st

			err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
			if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
				t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
			}
			if !strings.Contains(err.Error(), tt.wantErrSubstr) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.wantErrSubstr)
			}
			jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
			if len(jobsets.Items) != 0 {
				t.Errorf("JobSet count = %d, want 0", len(jobsets.Items))
			}
			if len(st.opUpdates) != 1 || !st.opUpdates[0].Operation.GetDone() {
				t.Fatalf("expected 1 Done operation update, got %v", st.opUpdates)
			}
			if gotCode := codes.Code(st.opUpdates[0].Operation.GetError().GetCode()); gotCode != tt.wantCode {
				t.Errorf("Operation.Error.Code = %v, want %v", gotCode, tt.wantCode)
			}
		})
	}
}

func TestCreateWorkUnit_ReadErrorsAreRetryableAndKeepOperationOpen(t *testing.T) {
	const opName = "experiments/123/workUnits/456/operations/op-1"
	readErrors := []struct {
		name string
		err  error
	}{
		{name: "spanner_unavailable", err: fmt.Errorf("read: %w", grpcerr.ErrUnavailable)},
		{name: "postgres_connection_exception", err: fmt.Errorf("pg: %w", &pgconn.PgError{Code: "08006"})},
		{name: "generic_db_error", err: errors.New("storage timeout")},
	}

	for _, tt := range readErrors {
		t.Run("first_read_"+tt.name, func(t *testing.T) {
			ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
			st := &scriptedWorkUnitStorage{responses: []fetchExecResponse{{err: tt.err}}}
			client.storage = st

			err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
			if err == nil || !actuationerrors.IsRetryable(err) {
				t.Fatalf("CreateWorkUnit() error = %v, want retryable error", err)
			}
			jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
			if len(jobsets.Items) != 0 {
				t.Errorf("JobSet count = %d, want 0 (must never create without first read)", len(jobsets.Items))
			}
			if len(st.opUpdates) != 0 {
				t.Errorf("operation updated %d times, want 0 (operation must stay open)", len(st.opUpdates))
			}
		})
	}

	t.Run("second_read_error_retry_succeeds_when_active", func(t *testing.T) {
		ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		attachCreateUIDReactor(dynamicClient, "uid-create-1")
		st := &scriptedWorkUnitStorage{
			responses: []fetchExecResponse{
				{exec: makeExec(testTarget, esspb.WorkUnitStatus_INITIALIZING)},
				{err: fmt.Errorf("read 2: %w", grpcerr.ErrUnavailable)},
				{exec: makeExec(testTarget, esspb.WorkUnitStatus_INITIALIZING)},
				{exec: makeExec(testTarget, esspb.WorkUnitStatus_INITIALIZING)},
			},
		}
		client.storage = st

		err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
		if err == nil || !actuationerrors.IsRetryable(err) {
			t.Fatalf("attempt 1 error = %v, want retryable error", err)
		}
		if len(st.opUpdates) != 0 {
			t.Fatalf("attempt 1 updated operation %d times, want 0", len(st.opUpdates))
		}

		// Retry hits AlreadyExists, matches existing JobSet, passes second read, and closes op.
		if err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName)); err != nil {
			t.Fatalf("attempt 2 unexpected error: %v", err)
		}
		if len(st.opUpdates) != 1 || !st.opUpdates[0].Operation.GetDone() || st.opUpdates[0].Operation.GetError() != nil {
			t.Errorf("expected 1 successful Done operation update, got %v", st.opUpdates)
		}
	})

	t.Run("second_read_error_retry_cleans_up_if_stopped_in_between", func(t *testing.T) {
		ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		attachCreateUIDReactor(dynamicClient, "uid-orphan-1")
		st := &scriptedWorkUnitStorage{
			responses: []fetchExecResponse{
				{exec: makeExec(testTarget, esspb.WorkUnitStatus_INITIALIZING)},
				{err: errors.New("transient second read error")},
				{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPING)},
			},
		}
		client.storage = st

		err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
		if err == nil || !actuationerrors.IsRetryable(err) {
			t.Fatalf("attempt 1 error = %v, want retryable error", err)
		}

		// Retry observes STOPPING on pre-check and deletes the JobSet created during attempt 1.
		err = client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
		if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Fatalf("attempt 2 error = %v, want ErrCreateSkipped", err)
		}
		jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
		if len(jobsets.Items) != 0 {
			t.Errorf("JobSet count after retry = %d, want 0", len(jobsets.Items))
		}
	})
}

func TestCreateWorkUnit_PostCreateRecheckDeletesByUID(t *testing.T) {
	const opName = "experiments/123/workUnits/456/operations/op-1"
	const createdUID = types.UID("uid-race-123")

	tests := []struct {
		name           string
		preseedDup     bool
		postExec       fetchExecResponse
		deleteReactor  func(clientgotesting.Action) (bool, runtime.Object, error)
		wantSkipped    bool
		wantRetryable  bool
		wantJobSetCnt  int
		wantDeletedUID types.UID
	}{
		{
			name:           "stop_landing_between_create_and_recheck",
			postExec:       fetchExecResponse{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPING)},
			wantSkipped:    true,
			wantJobSetCnt:  0,
			wantDeletedUID: createdUID,
		},
		{
			name:           "stopped_landing_between_create_and_recheck",
			postExec:       fetchExecResponse{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPED)},
			wantSkipped:    true,
			wantJobSetCnt:  0,
			wantDeletedUID: createdUID,
		},
		{
			name:           "new_execution_landing_between_create_and_recheck",
			postExec:       fetchExecResponse{exec: makeExec("experiments/123/workUnits/456/executions/2", esspb.WorkUnitStatus_INITIALIZING)},
			wantSkipped:    true,
			wantJobSetCnt:  0,
			wantDeletedUID: createdUID,
		},
		{
			name:           "stop_landing_between_duplicate_find_and_recheck",
			preseedDup:     true,
			postExec:       fetchExecResponse{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPING)},
			wantSkipped:    true,
			wantJobSetCnt:  0,
			wantDeletedUID: "test-uid",
		},
		{
			name:     "uid_precondition_conflict_means_already_replaced",
			postExec: fetchExecResponse{exec: makeExec("experiments/123/workUnits/456/executions/2", esspb.WorkUnitStatus_INITIALIZING)},
			deleteReactor: func(clientgotesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewConflict(schema.GroupResource{Group: "jobset.x-k8s.io", Resource: "jobsets"}, testJobSetName, errors.New("uid mismatch"))
			},
			wantSkipped:    true,
			wantJobSetCnt:  1,
			wantDeletedUID: createdUID,
		},
		{
			name:     "transient_delete_error_is_retryable_and_keeps_op_open",
			postExec: fetchExecResponse{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPING)},
			deleteReactor: func(clientgotesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewServiceUnavailable("apiserver unavailable")
			},
			wantRetryable:  true,
			wantJobSetCnt:  1,
			wantDeletedUID: createdUID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
			if tt.preseedDup {
				createTestJobSet(ctx, t, client, testNamespace, testTarget, nil)
			} else {
				attachCreateUIDReactor(dynamicClient, createdUID)
			}
			var gotDeleteUID types.UID
			dynamicClient.PrependReactor("delete", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
				delAct := action.(clientgotesting.DeleteAction)
				if opts := delAct.GetDeleteOptions(); opts.Preconditions != nil && opts.Preconditions.UID != nil {
					gotDeleteUID = *opts.Preconditions.UID
				}
				if tt.deleteReactor != nil {
					return tt.deleteReactor(action)
				}
				return false, nil, nil
			})

			st := &scriptedWorkUnitStorage{
				responses: []fetchExecResponse{
					{exec: makeExec(testTarget, esspb.WorkUnitStatus_INITIALIZING)},
					tt.postExec,
				},
			}
			client.storage = st

			err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
			if tt.wantSkipped && !errors.Is(err, actuationerrors.ErrCreateSkipped) {
				t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
			}
			if tt.wantRetryable && (err == nil || !actuationerrors.IsRetryable(err)) {
				t.Fatalf("CreateWorkUnit() error = %v, want retryable error", err)
			}
			if gotDeleteUID != tt.wantDeletedUID {
				t.Errorf("Delete Preconditions.UID = %q, want %q", gotDeleteUID, tt.wantDeletedUID)
			}
			jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
			if len(jobsets.Items) != tt.wantJobSetCnt {
				t.Errorf("JobSet count = %d, want %d", len(jobsets.Items), tt.wantJobSetCnt)
			}
			if tt.wantRetryable && len(st.opUpdates) != 0 {
				t.Errorf("operation updated %d times on retryable delete error, want 0", len(st.opUpdates))
			}
			if tt.wantSkipped && (len(st.opUpdates) != 1 || !st.opUpdates[0].Operation.GetDone()) {
				t.Errorf("expected 1 Done operation update on skip, got %v", st.opUpdates)
			}
		})
	}
}

func TestCreateWorkUnit_RetriedBehindDelete(t *testing.T) {
	const opName = "experiments/123/workUnits/456/operations/op-create"
	ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
	st := &scriptedWorkUnitStorage{
		responses: []fetchExecResponse{{exec: makeExec(testTarget, esspb.WorkUnitStatus_STOPPED)}},
	}
	client.storage = st

	// 1. DELETE runs first while no JobSet exists and succeeds.
	if err := client.DeleteWorkUnit(ctx, deletePayload); err != nil {
		t.Fatalf("DeleteWorkUnit() unexpected error: %v", err)
	}

	// 2. Retried CREATE arrives later; stored WU is STOPPED, so CREATE skips and leaves 0 JobSets.
	err := client.CreateWorkUnit(ctx, createPayloadWithOp(opName))
	if !errors.Is(err, actuationerrors.ErrCreateSkipped) {
		t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
	}
	jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
	if len(jobsets.Items) != 0 {
		t.Errorf("JobSet count = %d, want 0", len(jobsets.Items))
	}
	if len(st.opUpdates) != 1 || !st.opUpdates[0].Operation.GetDone() || st.opUpdates[0].Operation.GetError() == nil {
		t.Errorf("expected 1 Done operation update with error, got %v", st.opUpdates)
	}
}

func TestCreateWorkUnit_NilStorageFailsClosed(t *testing.T) {
	ctx, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
	client.storage = nil

	err := client.CreateWorkUnit(ctx, createPayload)
	if err == nil || !strings.Contains(err.Error(), "storage client is not initialized") {
		t.Fatalf("CreateWorkUnit() error = %v, want storage-not-initialized error", err)
	}
	jobsets, _ := dynamicClient.Resource(JobSetGVR).Namespace(testNamespace).List(ctx, v1.ListOptions{})
	if len(jobsets.Items) != 0 {
		t.Errorf("JobSet count = %d, want 0", len(jobsets.Items))
	}
}

func transitionStoredExecutionState(ctx context.Context, t *testing.T, st storage.Storage, xid, wid int64, newState esspb.WorkUnitStatus_WorkUnitState) {
	t.Helper()
	exec, err := st.FetchCurrentWorkUnitExecution(ctx, xid, wid)
	if err != nil {
		t.Fatalf("FetchCurrentWorkUnitExecution(%d, %d) failed: %v", xid, wid, err)
	}
	updated := proto.Clone(exec).(*esspb.WorkUnitExecution)
	if updated.Status == nil {
		updated.Status = &esspb.WorkUnitStatus{}
	}
	updated.Status.State = newState
	if err := st.RunInTransaction(ctx, func(txCtx context.Context, tx *storage.Transaction) error {
		return tx.WorkUnits.UpdateCurrentWorkUnitExecution(txCtx, xid, wid, 1, updated)
	}); err != nil {
		t.Fatalf("UpdateCurrentWorkUnitExecution(%s) failed: %v", newState, err)
	}
}

func TestCreateWorkUnit_Spanner_OperationOpenOnRetryableAndClosedOnSkip(t *testing.T) {
	ctx, actuatorClient, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
	_, spannerClient := emulator.Setup(ctx, t)
	storageClient, err := spanner_lib.NewStorage(spannerClient)
	if err != nil {
		t.Fatalf("spanner_lib.NewStorage failed: %v", err)
	}
	actuatorClient.storage = storageClient
	opName := addTestResourcesToStorage(ctx, t, storageClient)
	xid, wid, oid, err := validator.ValidateOperationName(opName)
	if err != nil {
		t.Fatalf("ValidateOperationName(%q) failed: %v", opName, err)
	}

	// 1. Retryable K8s 503 failure leaves Operation open (Done=false).
	dynamicClient.PrependReactor("create", "jobsets", func(clientgotesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("transient k8s outage")
	})
	payload := &actuatortaskpb.ActuatorPayload{
		WorkUnit:   testWorkUnitWithJob,
		Target:     proto.String(testTarget),
		CreateTime: timestamppb.New(testTime),
		Metadata:   &actuatortaskpb.Metadata{OperationName: proto.String(opName)},
		Action:     &actuatortaskpb.Action{Action: &actuatortaskpb.Action_Create{Create: &actuatortaskpb.CreateAction{}}},
	}
	if err := actuatorClient.CreateWorkUnit(ctx, payload); err == nil || !actuationerrors.IsRetryable(err) {
		t.Fatalf("CreateWorkUnit() error = %v, want retryable error", err)
	}
	op, err := storageClient.FetchWorkUnitOperation(ctx, xid, wid, oid)
	if err != nil {
		t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
	}
	if op.GetDone() {
		t.Errorf("Operation.Done = true on retryable failure, want false")
	}

	// 2. WU transitions to STOPPED in Spanner; retry skips creation and closes Operation with error.
	transitionStoredExecutionState(ctx, t, storageClient, testExperimentID, testWorkUnitID, esspb.WorkUnitStatus_STOPPED)
	if err := actuatorClient.CreateWorkUnit(ctx, payload); !errors.Is(err, actuationerrors.ErrCreateSkipped) {
		t.Fatalf("CreateWorkUnit() on STOPPED WU error = %v, want ErrCreateSkipped", err)
	}
	op, err = storageClient.FetchWorkUnitOperation(ctx, xid, wid, oid)
	if err != nil {
		t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
	}
	if !op.GetDone() || op.GetError() == nil {
		t.Errorf("Operation Done=%v Error=%v, want Done=true with skip error", op.GetDone(), op.GetError())
	}
}
