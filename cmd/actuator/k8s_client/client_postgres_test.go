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
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgotesting "k8s.io/client-go/testing"
	esspb "xmanager_cloud/api/protos/experiment"
	actuatortaskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/actuator/actuationerrors"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/postgres"
	postgrestest "xmanager_cloud/internal/storage/postgres/testing"
	"xmanager_cloud/internal/validator"
)

func seedPostgresWorkUnitAndOp(ctx context.Context, t *testing.T, st storage.Storage, xid, wid int64, stVal esspb.WorkUnitStatus_WorkUnitState) (*esspb.WorkUnit, string) {
	t.Helper()
	now := timestamppb.New(time.Now().UTC().Truncate(time.Microsecond))
	wu := &esspb.WorkUnit{
		Name:       validator.ConstructWorkUnitName(xid, wid),
		CreateTime: now,
		UpdateTime: now,
		Executable: &esspb.Executable{
			SchedulingConstraints: &esspb.SchedulingConstraints{QueueName: "pg-queue"},
			Type: &esspb.Executable_Jobset{
				Jobset: &esspb.JobSetExecutable{
					Jobs: []*esspb.KubernetesJob{
						{
							Name: "job1",
							Spec: &esspb.ExecutableSpec{
								Resources: &esspb.ResourceSet{
									Resources: &esspb.ResourceSet_CpuResources{
										CpuResources: &esspb.CpuResources{CpuMillicores: 100, MemoryBytes: 1024},
									},
								},
								DockerImage: "foo/bar",
							},
							Replicas: 1,
						},
					},
				},
			},
		},
		CurrentWorkUnitExecution: &esspb.WorkUnitExecution{
			Name:       validator.ConstructWorkUnitExecutionName(xid, wid, 1),
			CreateTime: now,
			UpdateTime: now,
			Status:     &esspb.WorkUnitStatus{State: stVal, UpdateTime: now, StateUpdateTime: now},
			Metadata:   &esspb.WorkUnitExecutionMetadata{},
		},
	}
	if err := st.RunInTransaction(ctx, func(txCtx context.Context, tx *storage.Transaction) error {
		return tx.WorkUnits.InsertWorkUnit(txCtx, wu)
	}); err != nil {
		t.Fatalf("InsertWorkUnit() failed: %v", err)
	}
	op, err := st.AddWorkUnitOperation(ctx, xid, wid, &esspb.OperationMetadata{})
	if err != nil {
		t.Fatalf("AddWorkUnitOperation() failed: %v", err)
	}
	return wu, op.GetName()
}

func updatePostgresExecutionState(ctx context.Context, t *testing.T, st storage.Storage, xid, wid int64, newState esspb.WorkUnitStatus_WorkUnitState) {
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

func TestCreateWorkUnit_Postgres_StateGuardAndOperationLifecycle(t *testing.T) {
	ctx := t.Context()
	_, essPool := postgrestest.Setup(ctx, t)
	st, err := postgres.NewStorage(essPool)
	if err != nil {
		t.Fatalf("postgres.NewStorage() failed: %v", err)
	}

	const xid = int64(501)
	postgrestest.SeedExperiment(ctx, t, essPool, xid)

	t.Run("retryable_error_leaves_op_open_then_stopped_skips_and_closes_op", func(t *testing.T) {
		const wid = int64(1)
		wu, opName := seedPostgresWorkUnitAndOp(ctx, t, st, xid, wid, esspb.WorkUnitStatus_INITIALIZING)
		_, _, oid, err := validator.ValidateOperationName(opName)
		if err != nil {
			t.Fatalf("ValidateOperationName(%q) failed: %v", opName, err)
		}

		_, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		client.storage = st
		dynamicClient.PrependReactor("create", "jobsets", func(clientgotesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewServiceUnavailable("transient apiserver outage")
		})
		payload := &actuatortaskpb.ActuatorPayload{
			WorkUnit:   wu,
			Target:     proto.String(wu.GetCurrentWorkUnitExecution().GetName()),
			CreateTime: timestamppb.New(testTime),
			Metadata:   &actuatortaskpb.Metadata{OperationName: proto.String(opName)},
			Action:     &actuatortaskpb.Action{Action: &actuatortaskpb.Action_Create{Create: &actuatortaskpb.CreateAction{}}},
		}

		if err := client.CreateWorkUnit(ctx, payload); err == nil || !actuationerrors.IsRetryable(err) {
			t.Fatalf("CreateWorkUnit() error = %v, want retryable error", err)
		}
		op, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid)
		if err != nil {
			t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
		}
		if op.GetDone() {
			t.Errorf("Operation.Done = true on retryable failure, want false")
		}

		updatePostgresExecutionState(ctx, t, st, xid, wid, esspb.WorkUnitStatus_STOPPED)
		if err := client.CreateWorkUnit(ctx, payload); !errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Fatalf("CreateWorkUnit() on STOPPED WU error = %v, want ErrCreateSkipped", err)
		}
		op, err = st.FetchWorkUnitOperation(ctx, xid, wid, oid)
		if err != nil {
			t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
		}
		if !op.GetDone() || op.GetError() == nil {
			t.Errorf("Operation Done=%v Error=%v, want Done=true with skip error", op.GetDone(), op.GetError())
		}
	})

	t.Run("stop_landing_between_create_and_recheck_deletes_jobset_by_uid", func(t *testing.T) {
		const wid = int64(2)
		const createdUID = types.UID("pg-created-uid-2")
		wu, opName := seedPostgresWorkUnitAndOp(ctx, t, st, xid, wid, esspb.WorkUnitStatus_INITIALIZING)
		_, _, oid, err := validator.ValidateOperationName(opName)
		if err != nil {
			t.Fatalf("ValidateOperationName(%q) failed: %v", opName, err)
		}

		_, client, dynamicClient := setupTestClient(true, &alwaysPassingPreconditionsValidator{})
		client.storage = st

		// Simulate StopWorkUnit landing in PostgreSQL immediately after JobSet creation.
		dynamicClient.PrependReactor("create", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
			obj := action.(clientgotesting.CreateAction).GetObject().(*unstructured.Unstructured)
			obj.SetUID(createdUID)
			updatePostgresExecutionState(ctx, t, st, xid, wid, esspb.WorkUnitStatus_STOPPING)
			return false, obj, nil
		})
		var deletedUID types.UID
		dynamicClient.PrependReactor("delete", "jobsets", func(action clientgotesting.Action) (bool, runtime.Object, error) {
			if opts := action.(clientgotesting.DeleteAction).GetDeleteOptions(); opts.Preconditions != nil && opts.Preconditions.UID != nil {
				deletedUID = *opts.Preconditions.UID
			}
			return false, nil, nil
		})

		payload := &actuatortaskpb.ActuatorPayload{
			WorkUnit:   wu,
			Target:     proto.String(wu.GetCurrentWorkUnitExecution().GetName()),
			CreateTime: timestamppb.New(testTime),
			Metadata:   &actuatortaskpb.Metadata{OperationName: proto.String(opName)},
			Action:     &actuatortaskpb.Action{Action: &actuatortaskpb.Action_Create{Create: &actuatortaskpb.CreateAction{}}},
		}
		if err := client.CreateWorkUnit(ctx, payload); !errors.Is(err, actuationerrors.ErrCreateSkipped) {
			t.Fatalf("CreateWorkUnit() error = %v, want ErrCreateSkipped", err)
		}
		if deletedUID != createdUID {
			t.Errorf("deleted UID = %q, want %q", deletedUID, createdUID)
		}
		jobsets, listErr := dynamicClient.Resource(JobSetGVR).Namespace("pg-queue").List(ctx, metav1.ListOptions{})
		if listErr != nil {
			t.Fatalf("List(JobSets) failed: %v", listErr)
		}
		if len(jobsets.Items) != 0 {
			t.Errorf("JobSet count = %d, want 0", len(jobsets.Items))
		}
		op, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid)
		if err != nil {
			t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
		}
		if !op.GetDone() || op.GetError() == nil {
			t.Errorf("Operation Done=%v Error=%v, want Done=true with skip error", op.GetDone(), op.GetError())
		}
	})
}
