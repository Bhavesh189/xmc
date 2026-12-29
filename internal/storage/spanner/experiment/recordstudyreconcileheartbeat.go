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

package experiment

import (
	"context"
	"fmt"
	"time"

	"cloud.google.com/go/spanner"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/storage/spanner/schema/experimentschema"
	spannerutils "xmanager_cloud/internal/storage/spanner/utils"
	"xmanager_cloud/internal/validator"
)

var studyReconcileHeartbeatColumns = []string{"BitReversedXid", "LastReconcileTime"}

// RecordStudyReconcileHeartbeat monotonically advances LastReconcileTime for xid without
// modifying UpdateTime or Status. It returns ErrNotFound if the experiment does not exist.
func (r *Repository) RecordStudyReconcileHeartbeat(ctx context.Context, xid int64, reconcileTime time.Time) error {
	if r == nil || r.client == nil {
		return fmt.Errorf("spanner client must not be nil: %w", grpcerr.ErrFailedPrecondition)
	}
	if xid <= 0 {
		return fmt.Errorf("experiment ID must be positive: %w", grpcerr.ErrInvalidArgument)
	}
	if reconcileTime.IsZero() {
		return fmt.Errorf("reconcile time must not be zero: %w", grpcerr.ErrInvalidArgument)
	}

	ts := reconcileTime.UTC()
	bitReversedXid := spannerutils.ReverseBits(xid)
	ctx = logging.WithExperimentName(ctx, validator.ConstructExperimentName(xid))

	_, err := r.client.ReadWriteTransaction(ctx, func(ctx context.Context, txn *spanner.ReadWriteTransaction) error {
		row, err := txn.ReadRow(ctx, experimentschema.ExperimentTableName, spanner.Key{bitReversedXid}, []string{"LastReconcileTime"})
		if err != nil {
			if status.Code(err) == codes.NotFound {
				return fmt.Errorf("experiment %d not found: %w", xid, grpcerr.ErrNotFound)
			}
			return fmt.Errorf("failed to read LastReconcileTime for experiment %d: %w", xid, err)
		}

		var current spanner.NullTime
		if err := row.ColumnByName("LastReconcileTime", &current); err != nil {
			return fmt.Errorf("failed to read column LastReconcileTime: %w", err)
		}
		if current.Valid && !ts.After(current.Time) {
			return nil
		}

		return txn.BufferWrite([]*spanner.Mutation{
			spanner.Update(experimentschema.ExperimentTableName, studyReconcileHeartbeatColumns, []any{bitReversedXid, ts}),
		})
	})
	return err
}
