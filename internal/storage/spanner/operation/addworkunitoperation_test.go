// Copyright 2025 Google LLC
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
package operation_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	longrunningpb "cloud.google.com/go/longrunning/autogen/longrunningpb"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
	"xmanager_cloud/internal/storage/spanner"
	"xmanager_cloud/internal/storage/spanner/emulator"
	"xmanager_cloud/internal/storage/spanner/operation"
	"xmanager_cloud/internal/validator"
)

func TestAddWorkUnitOperation(t *testing.T) {
	ctx := context.Background()
	_, essClient := emulator.Setup(ctx, t)
	storage, err := spanner.NewStorage(essClient)
	if err != nil {
		t.Fatalf("spanner.NewStorage failed: %v", err)
	}

	spanner.CreateBlankExperiment(ctx, t, storage, 123)
	wu := spanner.CreateBlankWorkUnit(ctx, t, storage, 123, 1)

	xid, wid, err := validator.ValidateWorkUnitName(wu.GetName())
	if err != nil {
		t.Fatalf("ValidateWorkUnitName failed: %v", err)
	}

	opMetadata := &essmsgpb.OperationMetadata{
		ActionType: essmsgpb.OperationMetadata_CREATE,
		Target:     wu.GetName(),
	}

	op, err := storage.AddWorkUnitOperation(ctx, xid, wid, opMetadata)
	if err != nil {
		t.Fatalf("AddWorkUnitOperation failed: %v", err)
	}

	if op == nil {
		t.Fatalf("AddWorkUnitOperation returned nil operation")
	}

	if op.GetDone() {
		t.Errorf("AddWorkUnitOperation returned done operation, want not done")
	}

	if !strings.HasPrefix(op.GetName(), "experiments/123/workUnits/1/operations/") {
		t.Errorf("AddWorkUnitOperation returned operation with wrong name prefix: got %q, want prefix %q", op.GetName(), "experiments/123/workUnits/1/operations/")
	}

	gotMetadata := &essmsgpb.OperationMetadata{}
	if err := op.GetMetadata().UnmarshalTo(gotMetadata); err != nil {
		t.Fatalf("Failed to unmarshal operation metadata: %v", err)
	}

	if gotMetadata.GetActionType() != opMetadata.GetActionType() {
		t.Errorf("AddWorkUnitOperation returned operation with wrong action type: got %v, want %v", gotMetadata.GetActionType(), opMetadata.GetActionType())
	}

	if gotMetadata.GetTarget() != opMetadata.GetTarget() {
		t.Errorf("AddWorkUnitOperation returned operation with wrong target: got %q, want %q", gotMetadata.GetTarget(), opMetadata.GetTarget())
	}

	if gotMetadata.GetCreateTime() == nil || opMetadata.GetCreateTime() != nil {
		t.Errorf("CreateTime got=%v caller=%v, want non-nil got and nil caller", gotMetadata.GetCreateTime(), opMetadata.GetCreateTime())
	}
}

func TestTxRepository_AddWorkUnitOperations(t *testing.T) {
	ctx := context.Background()
	_, essClient := emulator.Setup(ctx, t)
	st, err := spanner.NewStorage(essClient)
	if err != nil {
		t.Fatalf("spanner.NewStorage failed: %v", err)
	}
	spanner.CreateBlankExperiment(ctx, t, st, 123)

	var nilTxRepo operation.TxRepository
	if ops, err := nilTxRepo.AddWorkUnitOperations(ctx, nil); err != nil || ops != nil {
		t.Errorf("AddWorkUnitOperations(nil) = (%v, %v), want (nil, nil)", ops, err)
	}
	if _, err := nilTxRepo.AddWorkUnitOperation(ctx, 123, 1, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("AddWorkUnitOperation(nil metadata) = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}
	if _, err := nilTxRepo.AddWorkUnitOperation(ctx, 123, 1, &essmsgpb.OperationMetadata{}); !errors.Is(err, grpcerr.ErrFailedPrecondition) {
		t.Errorf("AddWorkUnitOperation(nil tx) = %v, want %v", err, grpcerr.ErrFailedPrecondition)
	}
	if _, err := st.AddWorkUnitOperation(ctx, 123, 1, nil); !errors.Is(err, grpcerr.ErrInvalidArgument) {
		t.Errorf("Repository.AddWorkUnitOperation(nil metadata) = %v, want %v", err, grpcerr.ErrInvalidArgument)
	}

	wus := []*essmsgpb.WorkUnit{spanner.BlankWorkUnitProto(123, 1), spanner.BlankWorkUnitProto(123, 2)}
	var ops []*longrunningpb.Operation
	err = st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		ops = nil
		if err := tx.WorkUnits.InsertWorkUnits(ctx, wus); err != nil {
			return err
		}
		var err error
		ops, err = tx.Operations.AddWorkUnitOperations(ctx, []storage.WorkUnitOperationInput{
			{XID: 123, WID: 1, Metadata: &essmsgpb.OperationMetadata{ActionType: essmsgpb.OperationMetadata_CREATE, Target: wus[0].GetName()}},
			{XID: 123, WID: 2, Metadata: &essmsgpb.OperationMetadata{ActionType: essmsgpb.OperationMetadata_CREATE, Target: wus[1].GetName()}},
		})
		return err
	})
	if err != nil || len(ops) != 2 {
		t.Fatalf("commit tx = (%d ops, %v), want 2 ops, nil", len(ops), err)
	}
	for i, op := range ops {
		xid, wid, oid, err := validator.ValidateOperationName(op.GetName())
		if err != nil {
			t.Fatalf("ops[%d].Name = %q invalid: %v", i, op.GetName(), err)
		}
		got, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid)
		if err != nil {
			t.Fatalf("FetchWorkUnitOperation() failed: %v", err)
		}
		if diff := cmp.Diff(op, got, protocmp.Transform()); diff != "" {
			t.Errorf("stored ops[%d] mismatch (-want +got):\n%s", i, diff)
		}
	}

	rollbackErr := errors.New("abort tx")
	var abortedOp *longrunningpb.Operation
	err = st.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		wu := spanner.BlankWorkUnitProto(123, 99)
		if err := tx.WorkUnits.InsertWorkUnit(ctx, wu); err != nil {
			return err
		}
		abortedOp, err = tx.Operations.AddWorkUnitOperation(ctx, 123, 99, &essmsgpb.OperationMetadata{ActionType: essmsgpb.OperationMetadata_CREATE, Target: wu.GetName()})
		if err != nil {
			return err
		}
		return rollbackErr
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("rollback tx error = %v, want %v", err, rollbackErr)
	}
	_, _, oid, err := validator.ValidateOperationName(abortedOp.GetName())
	if err != nil {
		t.Fatalf("ValidateOperationName(%q) failed: %v", abortedOp.GetName(), err)
	}
	if _, err := st.FetchWorkUnit(ctx, 123, 99); !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("FetchWorkUnit(99) after rollback = %v, want NotFound", err)
	}
	if _, err := st.FetchWorkUnitOperation(ctx, 123, 99, oid); !errors.Is(err, grpcerr.ErrNotFound) {
		t.Errorf("FetchWorkUnitOperation(99) after rollback = %v, want NotFound", err)
	}
}
