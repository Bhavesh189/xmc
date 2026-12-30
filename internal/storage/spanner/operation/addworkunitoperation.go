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

package operation

import (
	"context"
	"fmt"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	"cloud.google.com/go/spanner"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/storage"
	spannerdata "xmanager_cloud/internal/storage/spanner/data"
	"xmanager_cloud/internal/validator"
)

// AddWorkUnitOperation adds an operation to a work unit in its own read-write transaction.
func (r *Repository) AddWorkUnitOperation(ctx context.Context, xid int64, wid int64, operationMetadata *essmsgpb.OperationMetadata) (*longrunningpb.Operation, error) {
	if operationMetadata == nil {
		return nil, fmt.Errorf("operationMetadata must not be nil: %w", grpcerr.ErrInvalidArgument)
	}
	ctx = logging.WithWorkUnitName(ctx, validator.ConstructWorkUnitName(xid, wid))
	logging.Info(ctx, "Add work unit operation to storage", "operationMetadata", operationMetadata)

	var operation *longrunningpb.Operation
	_, err := r.client.ReadWriteTransaction(ctx, func(ctx context.Context, tx *spanner.ReadWriteTransaction) error {
		operation = nil
		var err error
		operation, err = r.WithTx(tx).AddWorkUnitOperation(ctx, xid, wid, operationMetadata)
		return err
	})
	if err != nil {
		logging.Error(ctx, "Failed to add work unit operation", "error", err)
		return nil, fmt.Errorf("failed to add work unit operation: %w", err)
	}
	logging.Info(ctx, "Added work unit operation to storage", "operation", operation)
	return operation, nil
}

// AddWorkUnitOperation buffers a mutation to insert a new pending operation within the transaction.
func (r *TxRepository) AddWorkUnitOperation(ctx context.Context, xid int64, wid int64, operationMetadata *essmsgpb.OperationMetadata) (*longrunningpb.Operation, error) {
	ops, err := r.AddWorkUnitOperations(ctx, []storage.WorkUnitOperationInput{{XID: xid, WID: wid, Metadata: operationMetadata}})
	if err != nil {
		return nil, err
	}
	return ops[0], nil
}

// AddWorkUnitOperations buffers insert mutations for new pending operations in a single write
// within the bound read-write transaction. An empty inputs slice buffers nothing.
func (r *TxRepository) AddWorkUnitOperations(ctx context.Context, inputs []storage.WorkUnitOperationInput) ([]*longrunningpb.Operation, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	for i, input := range inputs {
		if input.Metadata == nil {
			return nil, fmt.Errorf("operationMetadata at index %d must not be nil: %w", i, grpcerr.ErrInvalidArgument)
		}
	}
	if r.tx == nil {
		return nil, fmt.Errorf("transaction must not be nil: %w", grpcerr.ErrFailedPrecondition)
	}
	now := time.Now()
	ops := make([]*longrunningpb.Operation, len(inputs))
	mutations := make([]*spanner.Mutation, len(inputs))
	for i, input := range inputs {
		op, mutation, err := buildNewOperationMutation(input.XID, input.WID, input.Metadata, now)
		if err != nil {
			return nil, err
		}
		ops[i], mutations[i] = op, mutation
	}
	if err := r.tx.BufferWrite(mutations); err != nil {
		logging.Error(ctx, "Failed to buffer write mutation for add work unit operation", "error", err)
		return nil, fmt.Errorf("failed to buffer write for add work unit operation: %w", err)
	}
	return ops, nil
}

func buildNewOperationMutation(xid, wid int64, metadata *essmsgpb.OperationMetadata, now time.Time) (*longrunningpb.Operation, *spanner.Mutation, error) {
	clonedMetadata := proto.Clone(metadata).(*essmsgpb.OperationMetadata)
	clonedMetadata.CreateTime = timestamppb.New(now)
	anyMetadata, err := anypb.New(clonedMetadata)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal operation metadata to Any: %w", err)
	}
	operation := &longrunningpb.Operation{
		Name:     validator.ConstructOperationName(xid, wid, uuid.NewString()),
		Metadata: anyMetadata,
		Done:     false,
	}
	mutation, err := spannerdata.OperationProtoToInsertMutation(operation, now)
	if err != nil {
		return nil, nil, err
	}
	return operation, mutation, nil
}
