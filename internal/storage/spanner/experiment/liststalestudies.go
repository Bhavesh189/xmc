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
	"strconv"
	"time"

	"cloud.google.com/go/spanner"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/storage"
)

const (
	listExperimentsForTypeAndStateBeforeCutoffBaseSQL = `
SELECT Xid, BitReversedXid
FROM Experiments
WHERE ExperimentType = @studyType
  AND (ActiveState = @activeState OR IFNULL(StudyFinalizationPending, FALSE) = TRUE)
  AND (LastReconcileTime < @cutoff OR (LastReconcileTime IS NULL AND CreateTime < @cutoff))`

	listExperimentsForTypeAndStateBeforeCutoffFirstPageSQL = listExperimentsForTypeAndStateBeforeCutoffBaseSQL + `
ORDER BY BitReversedXid ASC
LIMIT @limit`

	listExperimentsForTypeAndStateBeforeCutoffNextPageSQL = listExperimentsForTypeAndStateBeforeCutoffBaseSQL + `
  AND BitReversedXid > @cursor
ORDER BY BitReversedXid ASC
LIMIT @limit`
)

type staleStudyRow struct {
	xid            int64
	bitReversedXid int64
}

// ListStaleStudies returns up to pageSize XIDs of STUDY experiments that are ACTIVE or awaiting
// study finalization and whose COALESCE(LastReconcileTime, CreateTime) is strictly before cutoff.
// Results are ordered deterministically by BitReversedXid ASC with keyset pagination.
func (r *Repository) ListStaleStudies(ctx context.Context, cutoff time.Time, pageSize int, pageToken string) ([]int64, string, error) {
	if r == nil || r.client == nil {
		return nil, "", fmt.Errorf("spanner client must not be nil: %w", grpcerr.ErrFailedPrecondition)
	}
	if cutoff.IsZero() {
		return nil, "", fmt.Errorf("cutoff must not be zero: %w", grpcerr.ErrInvalidArgument)
	}
	if pageSize <= 0 {
		return nil, "", fmt.Errorf("page size must be positive: %w", grpcerr.ErrInvalidArgument)
	}

	stmt, err := buildListStaleStudiesStatement(cutoff.UTC(), pageSize, pageToken)
	if err != nil {
		return nil, "", err
	}

	rows, err := queryStaleStudyRows(ctx, r.client, stmt)
	if err != nil {
		return nil, "", err
	}

	var nextToken string
	if len(rows) > pageSize {
		rows = rows[:pageSize]
		nextToken = strconv.FormatInt(rows[pageSize-1].bitReversedXid, 10)
	}
	xids := make([]int64, len(rows))
	for i, row := range rows {
		xids[i] = row.xid
	}
	return xids, nextToken, nil
}

func buildListStaleStudiesStatement(cutoff time.Time, pageSize int, pageToken string) (spanner.Statement, error) {
	params := map[string]any{
		"studyType":   int64(essmsgpb.Experiment_STUDY),
		"activeState": int64(essmsgpb.ExperimentStatus_ACTIVE),
		"cutoff":      cutoff,
		"limit":       int64(pageSize) + 1,
	}
	if pageToken == "" {
		return spanner.Statement{SQL: listExperimentsForTypeAndStateBeforeCutoffFirstPageSQL, Params: params}, nil
	}
	cursor, err := strconv.ParseInt(pageToken, 10, 64)
	if err != nil {
		return spanner.Statement{}, fmt.Errorf("parse stale studies page token %q: %w", pageToken, storage.ErrInvalidPageToken)
	}
	params["cursor"] = cursor
	return spanner.Statement{SQL: listExperimentsForTypeAndStateBeforeCutoffNextPageSQL, Params: params}, nil
}

func queryStaleStudyRows(ctx context.Context, client *spanner.Client, stmt spanner.Statement) ([]staleStudyRow, error) {
	iter := client.Single().Query(ctx, stmt)
	defer iter.Stop()

	var rows []staleStudyRow
	if err := iter.Do(func(row *spanner.Row) error {
		var r staleStudyRow
		if err := row.Columns(&r.xid, &r.bitReversedXid); err != nil {
			return fmt.Errorf("failed to scan stale study row: %w", err)
		}
		rows = append(rows, r)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to query stale studies: %w", err)
	}
	return rows, nil
}
