// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package bridge

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/protobuf/proto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/pkg/components/store"
)

var errStaleLocalIncarnation = errors.New("stale component incarnation superseded by a newer UID")

// errStaleSnapshot reports that CMS rejected an intent with STALE_GENERATION because it already
// applied a newer generation of the same custom resource than the reconciled informer snapshot.
var errStaleSnapshot = errors.New("stale component snapshot older than the generation CMS already applied")

// LiveUIDReader reads the current metadata.uid of a Component custom resource directly from the
// Kubernetes API server (bypassing informer caches). It returns ("", nil) when the resource does
// not exist.
type LiveUIDReader func(ctx context.Context, namespace, name string) (string, error)

// NewAPIReaderLiveUID returns a LiveUIDReader backed by an uncached controller-runtime client.Reader
// (such as mgr.GetAPIReader()).
func NewAPIReaderLiveUID(reader client.Reader) LiveUIDReader {
	if reader == nil {
		return nil
	}
	return func(ctx context.Context, namespace, name string) (string, error) {
		u := newComponentObject()
		err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, u)
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return string(u.GetUID()), nil
	}
}

func (r *Reconciler) reconcileClusterFence(ctx context.Context, in ReconcileComponentInput, res *ReconcileResult) (bool, error) {
	if r.fence == nil {
		return false, nil
	}
	reason, msg, err := r.fence.Check(ctx)
	if err != nil {
		recordCMSSyncFailure(res, in, err)
		return false, err
	}
	if reason == "" {
		return false, nil
	}
	recordSourceConflict(res, in, reason, msg)
	return true, nil
}

// callWithOwnership invokes fn with r.requestSource(in), re-declaring the cluster epoch on
// CLUSTER_NOT_DECLARED and retrying with expected_owner_uid after an uncached GET proves a
// same-cluster custom resource recreation on SOURCE_INCARNATION_MISMATCH (including when the
// retry after re-declaring returns it). If the recorded owner was deleted before that retry, the
// call is retried once more without expected_owner_uid (see retrySameClusterTakeover).
// STALE_GENERATION, from the first call or any retry, becomes a stale-snapshot error (see
// classifyOwnershipError), never a source conflict.
func callWithOwnership[T any](
	ctx context.Context,
	r *Reconciler,
	in ReconcileComponentInput,
	fn func(context.Context, *componentspb.RequestSource) (T, error),
) (T, error) {
	src := r.requestSource(in)
	resp, err := fn(ctx, src)
	if err == nil || src == nil {
		return resp, err
	}
	r.fence.RecordConflict(err)
	info, _ := extractErrorInfo(err)
	if info != nil && info.GetReason() == store.ReasonClusterNotDeclared && r.fence != nil {
		if declErr := r.fence.Declare(ctx); declErr != nil {
			var zero T
			return zero, fmt.Errorf("failed to redeclare cluster epoch: %w", declErr)
		}
		src = r.requestSource(in)
		resp, err = fn(ctx, src)
		r.fence.RecordConflict(err)
		info, _ = extractErrorInfo(err)
	}
	if info != nil && info.GetReason() == store.ReasonSourceIncarnationMismatch {
		return retrySameClusterTakeover(ctx, r, in, src, info, err, fn)
	}
	return resp, classifyOwnershipError(ctx, r, in, err)
}

// classifyOwnershipError maps a sourced CMS error to its reconcile outcome: STALE_GENERATION becomes
// a stale-snapshot error (see staleSnapshotError); other errors, including nil, are returned as is.
// The fence rejections are recorded by RecordConflict at each call.
func classifyOwnershipError(ctx context.Context, r *Reconciler, in ReconcileComponentInput, err error) error {
	if info, _ := extractErrorInfo(err); info != nil && info.GetReason() == store.ReasonStaleGeneration {
		return staleSnapshotError(ctx, r, in)
	}
	return err
}

// staleSnapshotError handles STALE_GENERATION: CMS already applied a newer generation of this
// custom resource, so the reconciled informer snapshot is stale. It reads the live UID with an
// uncached GET and returns errStaleLocalIncarnation if the custom resource was replaced,
// errStaleSnapshot otherwise, or the read error. Both sentinels skip status writes and requeue
// after staleComponentRetryDelay so the cache can catch up.
func staleSnapshotError(ctx context.Context, r *Reconciler, in ReconcileComponentInput) error {
	if r.liveUIDReader == nil {
		return errStaleSnapshot
	}
	liveUID, err := r.liveUIDReader(ctx, in.Namespace, in.Name)
	if err != nil {
		return fmt.Errorf("failed to read live component UID after a stale generation: %w", err)
	}
	if liveUID != in.UID {
		return errStaleLocalIncarnation
	}
	return errStaleSnapshot
}

func retrySameClusterTakeover[T any](
	ctx context.Context,
	r *Reconciler,
	in ReconcileComponentInput,
	src *componentspb.RequestSource,
	info *errdetails.ErrorInfo,
	origErr error,
	fn func(context.Context, *componentspb.RequestSource) (T, error),
) (T, error) {
	var zero T
	meta := info.GetMetadata()
	ownerUID := meta[store.MetadataKeyOwnerUID]
	clusterUID := src.GetCluster().GetUid()
	if r.liveUIDReader == nil || ownerUID == "" || clusterUID == "" || meta[store.MetadataKeyOwnerClusterUID] != clusterUID || meta[store.MetadataKeyOwnerNamespace] != in.Namespace {
		return zero, origErr
	}
	liveUID, err := r.liveUIDReader(ctx, in.Namespace, in.Name)
	if err != nil {
		return zero, fmt.Errorf("failed to read live component UID: %w", err)
	}
	if liveUID != in.UID {
		return zero, errStaleLocalIncarnation
	}
	retrySrc := proto.Clone(src).(*componentspb.RequestSource)
	retrySrc.ExpectedOwnerUid = ownerUID
	resp, err := fn(ctx, retrySrc)
	r.fence.RecordConflict(err)
	if !isOwnerGoneRejection(err) {
		return resp, classifyOwnershipError(ctx, r, in, err)
	}
	// R1: the recorded owner was deleted between the rejection and the CAS retry, so no active
	// record exists. A plain sourced call creates a fresh record for this live incarnation.
	resp, err = fn(ctx, src)
	r.fence.RecordConflict(err)
	return resp, classifyOwnershipError(ctx, r, in, err)
}

// isOwnerGoneRejection reports whether err is the SOURCE_INCARNATION_MISMATCH that CMS returns
// for expected_owner_uid when no active record exists: it carries no owner metadata.
func isOwnerGoneRejection(err error) bool {
	info, _ := extractErrorInfo(err)
	return info != nil && info.GetReason() == store.ReasonSourceIncarnationMismatch && info.GetMetadata()[store.MetadataKeyOwnerUID] == ""
}

func (r *Reconciler) requestSource(in ReconcileComponentInput) *componentspb.RequestSource {
	cluster := in.Cluster
	if cluster == nil && r.fence != nil {
		cluster = r.fence.Identity()
	}
	if in.UID == "" || cluster == nil {
		return nil
	}
	return &componentspb.RequestSource{
		Uid:        in.UID,
		Generation: max(in.Generation, 1),
		Namespace:  in.Namespace,
		Cluster:    cluster,
	}
}
