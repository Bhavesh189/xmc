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

package artifact

import (
	"context"
	"fmt"
	"time"

	"cloud.google.com/go/spanner"
	"google.golang.org/protobuf/proto"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/storage/spanner/data"
	"xmanager_cloud/internal/validator"
)

// InsertArtifact buffers a mutation to insert a new artifact using the bound read-write transaction.
// Callers must buffer this after InsertExperiment because Artifacts is interleaved in Experiments.
func (r *TxRepository) InsertArtifact(ctx context.Context, artifact *essmsgpb.Artifact) error {
	if r == nil || r.tx == nil {
		return fmt.Errorf("spanner transaction must not be nil: %w", grpcerr.ErrFailedPrecondition)
	}
	if artifact == nil {
		return fmt.Errorf("artifact must not be nil: %w", grpcerr.ErrInvalidArgument)
	}
	toInsert := artifact
	if artifact.GetCreateTime() == nil || artifact.GetUpdateTime() == nil {
		now := timestamppb.New(time.Now())
		toInsert = proto.Clone(artifact).(*essmsgpb.Artifact)
		toInsert.CreateTime, toInsert.UpdateTime = now, now
	}
	mut, err := spannerdata.ArtifactProtoToInsertMutation(toInsert)
	if err != nil {
		return err
	}
	return r.tx.BufferWrite([]*spanner.Mutation{mut})
}

// CreateArtifact creates a new artifact in Spanner. It returns the artifact proto with
// the timestamps set to the initial commit timestamps.
func (r *Repository) CreateArtifact(ctx context.Context, artifact *essmsgpb.Artifact) (*essmsgpb.Artifact, error) {
	if artifact == nil {
		return nil, fmt.Errorf("artifact must not be nil")
	}
	ctx = logging.WithArtifactName(ctx, artifact.GetName())
	logging.Info(ctx, "Write artifact to storage", "artifact", artifact)

	// 1. Validate the artifact name and extract the ID.
	if _, err := validator.ValidateArtifactName(artifact.Name); err != nil {
		return nil, err
	}

	_, err := r.client.ReadWriteTransaction(ctx, func(ctx context.Context, tx *spanner.ReadWriteTransaction) error {
		now := timestamppb.New(time.Now())
		artifact.CreateTime = now
		artifact.UpdateTime = now
		return r.WithTx(tx).InsertArtifact(ctx, artifact)
	})
	if err != nil {
		logging.Error(ctx, "Failed to create artifact", "error", err)
		return nil, err
	}

	logging.Info(ctx, "Written artifact to storage")

	return artifact, nil
}
