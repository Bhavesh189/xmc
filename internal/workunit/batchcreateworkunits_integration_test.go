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

package workunit_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	longrunningpb "cloud.google.com/go/longrunning/autogen/longrunningpb"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/experiment"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
	"xmanager_cloud/internal/storage"
	storagetest "xmanager_cloud/internal/storage/testing"
	"xmanager_cloud/internal/validator"
	"xmanager_cloud/internal/workunit"
	dbstoretest "xmanager_cloud/pkg/components/store/dbstore/testing"
)

// seedStudyController writes a ready hpo component, without dependencies, whose
// studyControllerServiceAccount parameter is studyControllerGSA.
func seedStudyController(ctx context.Context, t *testing.T, st storage.Storage) {
	t.Helper()
	hpo := experimenttest.HPOCatalog(map[string]string{"studyControllerServiceAccount": studyControllerGSA})["hpo"]
	hpo.Dependencies = nil
	hpo.Spec.Dependencies = nil
	if err := storagetest.SeedComponentCatalog(ctx, st, hpo); err != nil {
		t.Fatalf("seeding the hpo component failed: %v", err)
	}
}

// createStudy creates the STUDY experiment xid with LAUNCHING launch state and optional mutations.
func createStudy(ctx context.Context, t *testing.T, st storage.Storage, xid int64, mutate ...func(*essmsgpb.Experiment)) {
	t.Helper()
	study := &essmsgpb.Experiment{
		Name: fmt.Sprintf("experiments/%d", xid), Title: "study", Creator: "test@example.com",
		Tags: []string{}, Urls: []*essmsgpb.Url{}, Resources: []*essmsgpb.ResourceSet{},
		Status: &essmsgpb.ExperimentStatus{
			ActiveState: essmsgpb.ExperimentStatus_ACTIVE,
			LaunchState: essmsgpb.ExperimentStatus_LAUNCHING,
		},
		ExperimentType: essmsgpb.Experiment_STUDY,
		TypeConfig: &essmsgpb.Experiment_StudyConfig{StudyConfig: prototest.Modify(experimenttest.StudyConfig(), func(cfg *essmsgpb.StudyConfig) {
			cfg.MaxTrialBudget = 20
			cfg.MaxParallelTrials = 20
		})},
	}
	for _, fn := range mutate {
		fn(study)
	}
	if _, err := experiment.CreateExperiment(ctx, st, study); err != nil {
		t.Fatalf("CreateExperiment(STUDY) failed: %v", err)
	}
}

func TestBatchCreateWorkUnits_OnEveryBackend(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)
			createStudy(ctx, t, st, batchXID)

			for _, batch := range [][]string{{"t1", "t2"}, {"t3", "t4", "t5"}} {
				wus := make([]*essmsgpb.WorkUnit, len(batch))
				for i, trialID := range batch {
					wus[i] = newTrialRequest(trialID)
				}
				created, ops, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, wus)
				if err != nil {
					t.Fatalf("BatchCreateWorkUnits(%v) failed: %v", batch, err)
				}
				assertCommittedCreateOps(ctx, t, st, created, ops, studyControllerGSA)
			}
			_, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, "alice@example.com", []*essmsgpb.WorkUnit{newTrialRequest("t6")})
			if status.Code(err) != codes.PermissionDenied {
				t.Errorf("BatchCreateWorkUnits(other caller) = %v, want PermissionDenied", err)
			}

			listed, _, err := st.ListWorkUnits(ctx, fmt.Sprintf("experiments/%d", batchXID), 10, "", "", "", 0)
			if err != nil {
				t.Fatalf("ListWorkUnits() failed: %v", err)
			}
			var got []*essmsgpb.WorkUnit
			for _, wu := range listed {
				got = append(got, &essmsgpb.WorkUnit{Name: wu.GetName(), Parameters: wu.GetParameters(), TrialId: wu.GetTrialId()})
			}
			var want []*essmsgpb.WorkUnit
			for wid := int64(1); wid <= 5; wid++ {
				want = append(want, &essmsgpb.WorkUnit{Name: fmt.Sprintf("experiments/%d/workUnits/%d", batchXID, wid), Parameters: experimenttest.TrialParameters(), TrialId: fmt.Sprintf("t%d", wid)})
			}
			if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
				t.Errorf("stored trials mismatch (-want +got):\n%s", diff)
			}
			exp, err := st.FetchExperiment(ctx, batchXID)
			if err != nil {
				t.Fatalf("FetchExperiment() failed: %v", err)
			}
			wantCounts := []*essmsgpb.ExperimentStatus_StateCount{{State: essmsgpb.WorkUnitStatus_INITIALIZING, Count: 5}}
			if diff := cmp.Diff(wantCounts, exp.GetStatus().GetChildStateCounts(), protocmp.Transform()); diff != "" {
				t.Errorf("experiment child state counts mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// widOf returns the work unit ID of the work unit named name.
func widOf(t *testing.T, name string) int64 {
	t.Helper()
	_, wid, err := validator.ValidateWorkUnitName(name)
	if err != nil {
		t.Fatalf("ValidateWorkUnitName(%q) failed: %v", name, err)
	}
	return wid
}

func TestBatchCreateWorkUnits_ConcurrentBatchesGetDisjointContiguousIDs(t *testing.T) {
	const batches, perBatch = 4, 3
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)
			createStudy(ctx, t, st, batchXID)

			created := make([][]*essmsgpb.WorkUnit, batches)
			errs := make([]error, batches)
			var wg sync.WaitGroup
			for b := range batches {
				wg.Add(1)
				go func() {
					defer wg.Done()
					wus := make([]*essmsgpb.WorkUnit, perBatch)
					for i := range wus {
						wus[i] = newTrialRequest(fmt.Sprintf("b%d-t%d", b, i))
					}
					created[b], _, errs[b] = workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, wus)
				}()
			}
			wg.Wait()

			var all []int64
			for b := range batches {
				if errs[b] != nil {
					t.Fatalf("batch %d failed: %v", b, errs[b])
				}
				first := widOf(t, created[b][0].GetName())
				for i, wu := range created[b] {
					wid := widOf(t, wu.GetName())
					if wid != first+int64(i) {
						t.Errorf("batch %d work unit %d has ID %d, want contiguous ID %d", b, i, wid, first+int64(i))
					}
					all = append(all, wid)
				}
			}
			slices.Sort(all)
			want := make([]int64, batches*perBatch)
			for i := range want {
				want[i] = int64(i + 1)
			}
			if diff := cmp.Diff(want, all); diff != "" {
				t.Errorf("union of work unit IDs mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBatchCreateWorkUnits_DuplicateTrialIDAndAmbiguousRetry(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)
			createStudy(ctx, t, st, batchXID)

			initial := []*essmsgpb.WorkUnit{newTrialRequest("t1"), newTrialRequest("t2")}
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, initial); err != nil {
				t.Fatalf("initial BatchCreateWorkUnits() failed: %v", err)
			}

			// Ambiguous commit retry: replaying the exact same committed batch must fail with AlreadyExists.
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, initial); !errors.Is(err, grpcerr.ErrAlreadyExists) || status.Code(err) != codes.AlreadyExists {
				t.Errorf("ambiguous commit retry error = %v (code %v), want AlreadyExists", err, status.Code(err))
			}

			// Cross-batch partial overlap: t3 must not be persisted when t2 collides.
			overlapping := []*essmsgpb.WorkUnit{newTrialRequest("t3"), newTrialRequest("t2")}
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, overlapping); !errors.Is(err, grpcerr.ErrAlreadyExists) || status.Code(err) != codes.AlreadyExists {
				t.Errorf("overlapping cross-batch error = %v (code %v), want AlreadyExists", err, status.Code(err))
			}

			listed, _, err := st.ListWorkUnits(ctx, fmt.Sprintf("experiments/%d", batchXID), 10, "", "", "", 0)
			if err != nil {
				t.Fatalf("ListWorkUnits() failed: %v", err)
			}
			var gotTrialIDs []string
			for _, wu := range listed {
				gotTrialIDs = append(gotTrialIDs, wu.GetTrialId())
			}
			if diff := cmp.Diff([]string{"t1", "t2"}, gotTrialIDs); diff != "" {
				t.Errorf("persisted trial IDs mismatch (-want +got):\n%s", diff)
			}
			exp, err := st.FetchExperiment(ctx, batchXID)
			if err != nil {
				t.Fatalf("FetchExperiment() failed: %v", err)
			}
			wantCounts := []*essmsgpb.ExperimentStatus_StateCount{{State: essmsgpb.WorkUnitStatus_INITIALIZING, Count: 2}}
			if diff := cmp.Diff(wantCounts, exp.GetStatus().GetChildStateCounts(), protocmp.Transform()); diff != "" {
				t.Errorf("experiment child state counts mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBatchCreateWorkUnits_ConcurrentStaleHoldersDuplicateTrialID(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)
			createStudy(ctx, t, st, batchXID)

			batches := [][]*essmsgpb.WorkUnit{
				{newTrialRequest("t1"), newTrialRequest("t2")},
				{newTrialRequest("t2"), newTrialRequest("t3")},
			}
			errs := make([]error, len(batches))
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range batches {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, _, errs[i] = workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, batches[i])
				}()
			}
			close(start)
			wg.Wait()

			var succeeded, alreadyExists int
			for i, err := range errs {
				switch {
				case err == nil:
					succeeded++
				case errors.Is(err, grpcerr.ErrAlreadyExists) && status.Code(err) == codes.AlreadyExists:
					alreadyExists++
				default:
					t.Errorf("holder %d unexpected error = %v (code %v)", i, err, status.Code(err))
				}
			}
			if succeeded != 1 || alreadyExists != 1 {
				t.Fatalf("concurrent overlapping holders: succeeded=%d, alreadyExists=%d, want 1 and 1 (errs=%v)", succeeded, alreadyExists, errs)
			}
			listed, _, err := st.ListWorkUnits(ctx, fmt.Sprintf("experiments/%d", batchXID), 10, "", "", "", 0)
			if err != nil {
				t.Fatalf("ListWorkUnits() failed: %v", err)
			}
			if len(listed) != 2 {
				t.Errorf("persisted work unit count = %d, want 2", len(listed))
			}
		})
	}
}

func TestBatchCreateWorkUnits_LaunchStateAndCapacityLimits(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)

			// 1. Non-LAUNCHING study is rejected with FailedPrecondition.
			const completedXID = batchXID + 1
			createStudy(ctx, t, st, completedXID, func(exp *essmsgpb.Experiment) {
				exp.Status.LaunchState = essmsgpb.ExperimentStatus_COMPLETED
			})
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, completedXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t1")}); !errors.Is(err, workunit.ErrStudyNotLaunching) || status.Code(err) != codes.FailedPrecondition {
				t.Errorf("non-LAUNCHING study error = %v (code %v), want ErrStudyNotLaunching (FailedPrecondition)", err, status.Code(err))
			}

			// 2. Budget, parallel cap, and exact-fit capacity checks on a LAUNCHING study.
			createStudy(ctx, t, st, batchXID, func(exp *essmsgpb.Experiment) {
				exp.GetStudyConfig().MaxTrialBudget = 4
				exp.GetStudyConfig().MaxParallelTrials = 2
			})

			// Exceeding max_parallel_trials (3 > 2) is rejected.
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t1"), newTrialRequest("t2"), newTrialRequest("t3")}); !errors.Is(err, workunit.ErrStudyParallelTrialsExceeded) || status.Code(err) != codes.ResourceExhausted {
				t.Errorf("parallel overshoot error = %v (code %v), want ErrStudyParallelTrialsExceeded (ResourceExhausted)", err, status.Code(err))
			}

			// Exact-fit batch of 2 is accepted.
			created, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t1"), newTrialRequest("t2")})
			if err != nil {
				t.Fatalf("exact-fit initial batch failed: %v", err)
			}

			// Next batch of 1 exceeds max_parallel_trials (2 + 1 > 2) while both are active.
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t3")}); !errors.Is(err, workunit.ErrStudyParallelTrialsExceeded) || status.Code(err) != codes.ResourceExhausted {
				t.Errorf("active parallel cap error = %v (code %v), want ErrStudyParallelTrialsExceeded (ResourceExhausted)", err, status.Code(err))
			}

			// Mark both work units terminal (COMPLETED and FAILED) to free parallel slots.
			terminalTime := timestamppb.New(time.Now().Add(time.Second))
			updates := []*storage.WorkUnitExecutionUpdate{
				{
					WID: widOf(t, created[0].GetName()),
					EID: 1,
					WorkUnitExecution: &essmsgpb.WorkUnitExecution{
						Name: created[0].GetCurrentWorkUnitExecution().GetName(),
						Status: &essmsgpb.WorkUnitStatus{
							State:           essmsgpb.WorkUnitStatus_COMPLETED,
							StateUpdateTime: terminalTime,
						},
					},
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
				},
				{
					WID: widOf(t, created[1].GetName()),
					EID: 1,
					WorkUnitExecution: &essmsgpb.WorkUnitExecution{
						Name: created[1].GetCurrentWorkUnitExecution().GetName(),
						Status: &essmsgpb.WorkUnitStatus{
							State:           essmsgpb.WorkUnitStatus_FAILED,
							StateUpdateTime: terminalTime,
						},
					},
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
				},
			}
			if _, err := workunit.NewUpdater(st).UpdateWorkUnitExecutions(ctx, batchXID, updates); err != nil {
				t.Fatalf("UpdateWorkUnitExecutions(terminal) failed: %v", err)
			}

			// Batch of 3 exceeds remaining max_trial_budget (2 + 3 > 4).
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t3"), newTrialRequest("t4"), newTrialRequest("t5")}); !errors.Is(err, workunit.ErrStudyTrialBudgetExceeded) || status.Code(err) != codes.ResourceExhausted {
				t.Errorf("budget overshoot error = %v (code %v), want ErrStudyTrialBudgetExceeded (ResourceExhausted)", err, status.Code(err))
			}

			// Exact-fit batch of 2 (total 2+2 == 4, active 0+2 == 2) is accepted.
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t3"), newTrialRequest("t4")}); err != nil {
				t.Fatalf("exact-fit final batch failed: %v", err)
			}

			// Budget is now exhausted (4 + 1 > 4).
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("t5")}); !errors.Is(err, workunit.ErrStudyTrialBudgetExceeded) || status.Code(err) != codes.ResourceExhausted {
				t.Errorf("exhausted budget error = %v (code %v), want ErrStudyTrialBudgetExceeded (ResourceExhausted)", err, status.Code(err))
			}
		})
	}
}

func TestWorkUnitsUniqueTrialIDIndex_AllowsMultipleNullTrialIDsOnStandard(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			const stdXID = batchXID + 10
			createStandardExperiment(ctx, t, st, stdXID)
			for wid := int64(1); wid <= 2; wid++ {
				created, op, err := workunit.CreateWorkUnit(ctx, st, newStandardWorkUnitRequest(stdXID, wid), "test@example.com")
				if err != nil {
					t.Fatalf("CreateWorkUnit(wid=%d, empty TrialId) failed: %v", wid, err)
				}
				assertCommittedCreateOps(ctx, t, st, []*essmsgpb.WorkUnit{created}, []*longrunningpb.Operation{op}, "test@example.com")
			}
		})
	}
}

func createStandardExperiment(ctx context.Context, t *testing.T, st storage.Storage, xid int64) {
	t.Helper()
	stdExp := &essmsgpb.Experiment{
		Name: fmt.Sprintf("experiments/%d", xid), Title: "standard", Creator: "test@example.com",
		Tags: []string{}, Urls: []*essmsgpb.Url{}, Resources: []*essmsgpb.ResourceSet{},
		Status:         &essmsgpb.ExperimentStatus{ActiveState: essmsgpb.ExperimentStatus_ACTIVE, LaunchState: essmsgpb.ExperimentStatus_LAUNCHING},
		ExperimentType: essmsgpb.Experiment_STANDARD,
	}
	if _, err := experiment.CreateExperiment(ctx, st, stdExp); err != nil {
		t.Fatalf("CreateExperiment(STANDARD) failed: %v", err)
	}
}

func newStandardWorkUnitRequest(xid, wid int64) *essmsgpb.WorkUnit {
	return &essmsgpb.WorkUnit{
		Name: fmt.Sprintf("experiments/%d/workUnits/%d", xid, wid), WorkUnitType: essmsgpb.WorkUnit_STANDARD,
		Tags: []string{}, Urls: []*essmsgpb.Url{},
		Executable: experimenttest.StudyConfig().GetTrialTemplate().GetExecutable(),
		CurrentWorkUnitExecution: &essmsgpb.WorkUnitExecution{
			Name:     fmt.Sprintf("experiments/%d/workUnits/%d/executions/1", xid, wid),
			Metadata: &essmsgpb.WorkUnitExecutionMetadata{},
			Status:   &essmsgpb.WorkUnitStatus{State: essmsgpb.WorkUnitStatus_INITIALIZING},
		},
	}
}

func assertCommittedCreateOps(ctx context.Context, t *testing.T, st storage.Storage, created []*essmsgpb.WorkUnit, ops []*longrunningpb.Operation, requester string) {
	t.Helper()
	if len(ops) != len(created) {
		t.Fatalf("len(ops) = %d, want %d", len(ops), len(created))
	}
	for i, op := range ops {
		xid, wid, oid, err := validator.ValidateOperationName(op.GetName())
		if err != nil {
			t.Fatalf("ops[%d].Name = %q invalid: %v", i, op.GetName(), err)
		}
		storedOp, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid)
		if err != nil {
			t.Fatalf("FetchWorkUnitOperation(%d, %d, %s) failed: %v", xid, wid, oid, err)
		}
		if diff := cmp.Diff(op, storedOp, protocmp.Transform()); diff != "" {
			t.Errorf("stored ops[%d] mismatch (-want +got):\n%s", i, diff)
		}
		meta := &essmsgpb.OperationMetadata{}
		if err := storedOp.GetMetadata().UnmarshalTo(meta); err != nil {
			t.Fatalf("ops[%d] metadata unmarshal failed: %v", i, err)
		}
		wantMeta := &essmsgpb.OperationMetadata{Target: created[i].GetName(), ActionType: essmsgpb.OperationMetadata_CREATE, OriginalRequester: requester}
		if diff := cmp.Diff(wantMeta, meta, protocmp.Transform(), protocmp.IgnoreFields(&essmsgpb.OperationMetadata{}, "create_time")); diff != "" {
			t.Errorf("ops[%d] metadata mismatch (-want +got):\n%s", i, diff)
		}
		if meta.GetCreateTime() == nil || storedOp.GetDone() {
			t.Errorf("ops[%d] CreateTime=%v Done=%v, want non-nil and false", i, meta.GetCreateTime(), storedOp.GetDone())
		}
	}
}

type recordingOpsTx struct {
	storage.OperationTxRepository
	recorded *[]*longrunningpb.Operation
}

func (r *recordingOpsTx) AddWorkUnitOperation(ctx context.Context, xid, wid int64, md *essmsgpb.OperationMetadata) (*longrunningpb.Operation, error) {
	op, err := r.OperationTxRepository.AddWorkUnitOperation(ctx, xid, wid, md)
	if err == nil {
		*r.recorded = append(*r.recorded, op)
	}
	return op, err
}

func (r *recordingOpsTx) AddWorkUnitOperations(ctx context.Context, inputs []storage.WorkUnitOperationInput) ([]*longrunningpb.Operation, error) {
	ops, err := r.OperationTxRepository.AddWorkUnitOperations(ctx, inputs)
	if err == nil {
		*r.recorded = append(*r.recorded, ops...)
	}
	return ops, err
}

var errForcedRollback = errors.New("forced rollback")

type rollbackOrRetryRunner struct {
	storage.TransactionRunner
	failAll    bool
	abortedOps []*longrunningpb.Operation
}

func (r *rollbackOrRetryRunner) RunInTransaction(ctx context.Context, fn func(ctx context.Context, tx *storage.Transaction) error) error {
	err := r.TransactionRunner.RunInTransaction(ctx, func(ctx context.Context, tx *storage.Transaction) error {
		wrapped := *tx
		wrapped.Operations = &recordingOpsTx{OperationTxRepository: tx.Operations, recorded: &r.abortedOps}
		if err := fn(ctx, &wrapped); err != nil {
			return err
		}
		return errForcedRollback
	})
	if r.failAll || !errors.Is(err, errForcedRollback) {
		return err
	}
	return r.TransactionRunner.RunInTransaction(ctx, fn)
}

func TestCreateWorkUnit_RollbackAndRetryAtomicity_OnEveryBackend(t *testing.T) {
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			seedStudyController(ctx, t, st)
			const stdXID = batchXID + 20
			createStandardExperiment(ctx, t, st, stdXID)
			createStudy(ctx, t, st, batchXID)

			// Unary rollback writes neither work unit nor operation.
			rbUnary := &rollbackOrRetryRunner{TransactionRunner: st, failAll: true}
			if _, _, err := workunit.CreateWorkUnit(ctx, rbUnary, newStandardWorkUnitRequest(stdXID, 1), "user@example.com"); !errors.Is(err, errForcedRollback) {
				t.Fatalf("unary rollback err = %v, want %v", err, errForcedRollback)
			}
			if _, err := st.FetchWorkUnit(ctx, stdXID, 1); !errors.Is(err, grpcerr.ErrNotFound) {
				t.Errorf("FetchWorkUnit() after rollback = %v, want NotFound", err)
			}
			assertOpsNotFound(ctx, t, st, rbUnary.abortedOps, 1)

			// Batch rollback writes neither work units nor operations.
			rbBatch := &rollbackOrRetryRunner{TransactionRunner: st, failAll: true}
			if _, _, err := workunit.BatchCreateWorkUnits(ctx, rbBatch, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("rb1"), newTrialRequest("rb2")}); !errors.Is(err, errForcedRollback) {
				t.Fatalf("batch rollback err = %v, want %v", err, errForcedRollback)
			}
			if listed, _, err := st.ListWorkUnits(ctx, fmt.Sprintf("experiments/%d", batchXID), 10, "", "", "", 0); err != nil || len(listed) != 0 {
				t.Errorf("ListWorkUnits() after rollback = (%d, %v), want 0", len(listed), err)
			}
			assertOpsNotFound(ctx, t, st, rbBatch.abortedOps, 2)

			// Retried unary and batch transactions return one committed operation per work unit.
			rtUnary := &rollbackOrRetryRunner{TransactionRunner: st}
			createdWU, op, err := workunit.CreateWorkUnit(ctx, rtUnary, newStandardWorkUnitRequest(stdXID, 0), "user@example.com")
			if err != nil {
				t.Fatalf("retried CreateWorkUnit() failed: %v", err)
			}
			assertCommittedCreateOps(ctx, t, st, []*essmsgpb.WorkUnit{createdWU}, []*longrunningpb.Operation{op}, "user@example.com")
			assertOpsNotFound(ctx, t, st, rtUnary.abortedOps, 1)

			rtBatch := &rollbackOrRetryRunner{TransactionRunner: st}
			createdWUs, ops, err := workunit.BatchCreateWorkUnits(ctx, rtBatch, batchXID, studyControllerGSA, []*essmsgpb.WorkUnit{newTrialRequest("rt1"), newTrialRequest("rt2")})
			if err != nil {
				t.Fatalf("retried BatchCreateWorkUnits() failed: %v", err)
			}
			assertCommittedCreateOps(ctx, t, st, createdWUs, ops, studyControllerGSA)
			assertOpsNotFound(ctx, t, st, rtBatch.abortedOps, 2)
		})
	}
}

func assertOpsNotFound(ctx context.Context, t *testing.T, st storage.Storage, aborted []*longrunningpb.Operation, wantCount int) {
	t.Helper()
	if len(aborted) != wantCount {
		t.Fatalf("recorded %d aborted operations, want %d", len(aborted), wantCount)
	}
	for _, op := range aborted {
		xid, wid, oid, err := validator.ValidateOperationName(op.GetName())
		if err != nil {
			t.Fatalf("ValidateOperationName(%q) failed: %v", op.GetName(), err)
		}
		if _, err := st.FetchWorkUnitOperation(ctx, xid, wid, oid); !errors.Is(err, grpcerr.ErrNotFound) {
			t.Errorf("FetchWorkUnitOperation(%q) after rollback = %v, want NotFound", op.GetName(), err)
		}
	}
}

func TestBatchCreateWorkUnits_500ItemBatchCommits_OnEveryBackend(t *testing.T) {
	const batchSize = 500
	for _, backend := range dbstoretest.Backends() {
		t.Run(backend.Name, func(t *testing.T) {
			ctx := t.Context()
			st, _ := backend.Open(ctx, t)
			hpo := experimenttest.HPOCatalog(map[string]string{
				"studyControllerServiceAccount": studyControllerGSA,
				"maxTrialBudget":                "500",
				"maxParallelTrials":             "500",
			})["hpo"]
			hpo.Dependencies, hpo.Spec.Dependencies = nil, nil
			if err := storagetest.SeedComponentCatalog(ctx, st, hpo); err != nil {
				t.Fatalf("seeding hpo component failed: %v", err)
			}
			createStudy(ctx, t, st, batchXID, func(exp *essmsgpb.Experiment) {
				exp.GetStudyConfig().MaxTrialBudget = batchSize
				exp.GetStudyConfig().MaxParallelTrials = batchSize
			})

			wus := make([]*essmsgpb.WorkUnit, batchSize)
			for i := range batchSize {
				wus[i] = newTrialRequest(fmt.Sprintf("t%d", i+1))
			}
			created, ops, err := workunit.BatchCreateWorkUnits(ctx, st, batchXID, studyControllerGSA, wus)
			if err != nil || len(created) != batchSize || len(ops) != batchSize {
				t.Fatalf("BatchCreateWorkUnits(500) = (%d WUs, %d ops, %v), want 500 each", len(created), len(ops), err)
			}
			for _, idx := range []int{0, batchSize / 2, batchSize - 1} {
				assertCommittedCreateOps(ctx, t, st, []*essmsgpb.WorkUnit{created[idx]}, []*longrunningpb.Operation{ops[idx]}, studyControllerGSA)
				if _, err := st.FetchWorkUnit(ctx, batchXID, int64(idx+1)); err != nil {
					t.Errorf("FetchWorkUnit(%d) failed: %v", idx+1, err)
				}
			}
			exp, err := st.FetchExperiment(ctx, batchXID)
			if err != nil {
				t.Fatalf("FetchExperiment() failed: %v", err)
			}
			wantCounts := []*essmsgpb.ExperimentStatus_StateCount{{State: essmsgpb.WorkUnitStatus_INITIALIZING, Count: batchSize}}
			if diff := cmp.Diff(wantCounts, exp.GetStatus().GetChildStateCounts(), protocmp.Transform()); diff != "" {
				t.Errorf("experiment child state counts mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
