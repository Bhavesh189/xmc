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

//revive:disable:file-length-limit -- study controller reconciliation test suite; TODO: split by scenario

package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	spb "xmanager_cloud/api/protos/experiment"
	taskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/cmd/study_controller/essclient"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/kubernetes/common/constants"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/redislock"
	"xmanager_cloud/internal/task_queue_redis/redisclient"
	"xmanager_cloud/pkg/metricsquery"
	"xmanager_cloud/pkg/study"
	"xmanager_cloud/pkg/study/vizier"
	"xmanager_cloud/pkg/study/vizierpb"
)

type hookLease struct{ onRelease func() }

func (l *hookLease) Release(context.Context) error { l.onRelease(); return nil }

type recordingScheduler struct {
	inner StudyReconcileScheduler
	onAdd func()
}

func (s *recordingScheduler) AddDelayedMessage(ctx context.Context, data string, delay time.Duration, dedupKey string) (bool, error) {
	s.onAdd()
	return s.inner.AddDelayedMessage(ctx, data, delay, dedupKey)
}

func (s *recordingScheduler) PostponeDelayedMessage(ctx context.Context, data string, minDelay time.Duration, dedupKey string) (bool, error) {
	s.onAdd()
	return s.inner.PostponeDelayedMessage(ctx, data, minDelay, dedupKey)
}

func (s *recordingScheduler) CancelDelayedMessage(ctx context.Context, dedupKey string) (bool, error) {
	return s.inner.CancelDelayedMessage(ctx, dedupKey)
}

type fakeExperimentReader struct {
	exp                  *spb.Experiment
	err                  error
	gotName              string
	workUnits            []*spb.WorkUnit
	listErr              error
	listCalls            int
	listFn               func(context.Context, string) ([]*spb.WorkUnit, error)
	batchReqs            []*spb.BatchCreateWorkUnitsRequest
	batchErr             error
	batchFn              func(context.Context, *spb.BatchCreateWorkUnitsRequest) (*spb.BatchCreateWorkUnitsResponse, error)
	updateLaunchCalls    []spb.ExperimentStatus_LaunchState
	updateLaunchResp     *spb.Experiment
	updateLaunchErr      error
	updateLaunchFn       func(context.Context, string, spb.ExperimentStatus_LaunchState) (*spb.Experiment, error)
	completeFinalCalls   []string
	completeFinalResults []*spb.StudyResult
	completeFinalResp    *spb.Experiment
	completeFinalErr     error
	completeFinalFn      func(context.Context, string, *spb.StudyResult) (*spb.Experiment, error)
	heartbeatCalls       []string
	heartbeatErr         error
	heartbeatFn          func(context.Context, string) error
}

func (f *fakeExperimentReader) GetExperiment(_ context.Context, name string) (*spb.Experiment, error) {
	f.gotName = name
	if f.err != nil {
		return nil, f.err
	}
	return f.exp, nil
}

func (f *fakeExperimentReader) ListWorkUnits(ctx context.Context, name string) ([]*spb.WorkUnit, error) {
	f.listCalls++
	if f.listFn != nil {
		return f.listFn(ctx, name)
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.workUnits, nil
}

func (f *fakeExperimentReader) BatchCreateWorkUnits(ctx context.Context, req *spb.BatchCreateWorkUnitsRequest) (*spb.BatchCreateWorkUnitsResponse, error) {
	f.batchReqs = append(f.batchReqs, req)
	if f.batchFn != nil {
		return f.batchFn(ctx, req)
	}
	if f.batchErr != nil {
		return nil, f.batchErr
	}
	return &spb.BatchCreateWorkUnitsResponse{}, nil
}

func (f *fakeExperimentReader) UpdateExperimentLaunchState(ctx context.Context, name string, launchState spb.ExperimentStatus_LaunchState) (*spb.Experiment, error) {
	f.updateLaunchCalls = append(f.updateLaunchCalls, launchState)
	if f.updateLaunchFn != nil {
		return f.updateLaunchFn(ctx, name, launchState)
	}
	if f.updateLaunchErr != nil {
		return nil, f.updateLaunchErr
	}
	if f.updateLaunchResp != nil {
		return f.updateLaunchResp, nil
	}
	return &spb.Experiment{
		Name:           name,
		ExperimentType: spb.Experiment_STUDY,
		Status: &spb.ExperimentStatus{
			ActiveState:              spb.ExperimentStatus_ACTIVE,
			LaunchState:              launchState,
			StudyFinalizationPending: launchState == spb.ExperimentStatus_COMPLETED,
		},
	}, nil
}

func (f *fakeExperimentReader) CompleteStudyFinalization(ctx context.Context, name string, result *spb.StudyResult) (*spb.Experiment, error) {
	f.completeFinalCalls = append(f.completeFinalCalls, name)
	f.completeFinalResults = append(f.completeFinalResults, result)
	if f.completeFinalFn != nil {
		return f.completeFinalFn(ctx, name, result)
	}
	if f.completeFinalErr != nil {
		return nil, f.completeFinalErr
	}
	if f.completeFinalResp != nil {
		return f.completeFinalResp, nil
	}
	return &spb.Experiment{
		Name:           name,
		ExperimentType: spb.Experiment_STUDY,
		Status: &spb.ExperimentStatus{
			ActiveState:              spb.ExperimentStatus_INACTIVE,
			LaunchState:              spb.ExperimentStatus_COMPLETED,
			StudyFinalizationPending: false,
		},
	}, nil
}

func (f *fakeExperimentReader) RecordStudyReconcileHeartbeat(ctx context.Context, name string) error {
	f.heartbeatCalls = append(f.heartbeatCalls, name)
	if f.heartbeatFn != nil {
		return f.heartbeatFn(ctx, name)
	}
	return f.heartbeatErr
}

type fakeStudyEngine struct {
	calls               int
	xid                 int64
	cfg                 *spb.StudyConfig
	err                 error
	onCreate            func()
	suggestCalls        []suggestCall
	suggestions         []study.TrialSuggestion
	suggestErr          error
	suggestFn           func(context.Context, string, int32, string) ([]study.TrialSuggestion, error)
	listTerminalCalls   []string
	terminalTrialIDs    map[string]bool
	terminalTrialStates map[string]study.TrialState
	listTerminalErr     error
	completeCalls       []study.CompleteTrialParams
	completeErr         error
	completeFn          func(context.Context, study.CompleteTrialParams) error
	rpcOrder            []string
}

type suggestCall struct {
	studyName string
	count     int32
	clientID  string
}

func (f *fakeStudyEngine) CreateStudy(_ context.Context, xid int64, cfg *spb.StudyConfig) (string, error) {
	if f.onCreate != nil {
		f.onCreate()
	}
	f.calls++
	f.xid = xid
	f.cfg = cfg
	if f.err != nil {
		return "", f.err
	}
	return fmt.Sprintf("owners/xmc/studies/study-%d", xid), nil
}

func (f *fakeStudyEngine) SuggestTrials(ctx context.Context, studyName string, count int32, clientID string) ([]study.TrialSuggestion, error) {
	f.rpcOrder = append(f.rpcOrder, "suggest")
	f.suggestCalls = append(f.suggestCalls, suggestCall{studyName: studyName, count: count, clientID: clientID})
	if f.suggestFn != nil {
		return f.suggestFn(ctx, studyName, count, clientID)
	}
	if f.suggestErr != nil {
		return nil, f.suggestErr
	}
	return f.suggestions, nil
}

func (f *fakeStudyEngine) ListTerminalTrialStates(_ context.Context, studyName string) (map[string]study.TrialState, error) {
	f.rpcOrder = append(f.rpcOrder, "list")
	f.listTerminalCalls = append(f.listTerminalCalls, studyName)
	if f.listTerminalErr != nil {
		return nil, f.listTerminalErr
	}
	if f.terminalTrialIDs == nil && f.terminalTrialStates == nil {
		return nil, nil
	}
	cloned := make(map[string]study.TrialState, len(f.terminalTrialIDs)+len(f.terminalTrialStates))
	for k, v := range f.terminalTrialIDs {
		if v {
			cloned[k] = study.TrialStateSucceeded
		}
	}
	for k, v := range f.terminalTrialStates {
		cloned[k] = v
	}
	return cloned, nil
}

func (f *fakeStudyEngine) CompleteTrial(ctx context.Context, params study.CompleteTrialParams) error {
	f.rpcOrder = append(f.rpcOrder, "complete:"+params.TrialID)
	f.completeCalls = append(f.completeCalls, params)
	if f.completeFn != nil {
		return f.completeFn(ctx, params)
	}
	return f.completeErr
}

type fakeObjectiveMetricsReader struct {
	mu     sync.Mutex
	values []metricsquery.WorkUnitMetricValue
	err    error
	calls  int
}

func (f *fakeObjectiveMetricsReader) QueryLatestByWorkUnit(context.Context, int64, string) ([]metricsquery.WorkUnitMetricValue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.values, f.err
}

func defaultTestMetrics() *fakeObjectiveMetricsReader {
	vals := make([]metricsquery.WorkUnitMetricValue, 20)
	for i := range vals {
		vals[i] = metricsquery.WorkUnitMetricValue{WorkUnitID: int64(i + 1), Value: 0.75, Step: 10}
	}
	return &fakeObjectiveMetricsReader{values: vals}
}

func TestNewESSReconciler_RejectsNilDependencies(t *testing.T) {
	t.Parallel()
	sched := redisclient.NewFakeClient()
	metrics := defaultTestMetrics()
	if _, err := NewESSReconciler(nil, &fakeStudyEngine{}, sched, metrics); err == nil {
		t.Fatal("NewESSReconciler(nil, engine, sched, metrics) error = nil, want error")
	}
	if _, err := NewESSReconciler(&fakeExperimentReader{}, nil, sched, metrics); err == nil {
		t.Fatal("NewESSReconciler(reader, nil, sched, metrics) error = nil, want error")
	}
	if _, err := NewESSReconciler(&fakeExperimentReader{}, &fakeStudyEngine{}, nil, metrics); err == nil {
		t.Fatal("NewESSReconciler(reader, engine, nil, metrics) error = nil, want error")
	}
	if _, err := NewESSReconciler(&fakeExperimentReader{}, &fakeStudyEngine{}, sched, nil); err == nil {
		t.Fatal("NewESSReconciler(reader, engine, sched, nil) error = nil, want error")
	}
}

func TestESSReconciler_GateMatrix(t *testing.T) {
	activeStudy := &spb.Experiment{
		Name:           "experiments/42",
		ExperimentType: spb.Experiment_STUDY,
		Status: &spb.ExperimentStatus{
			ActiveState: spb.ExperimentStatus_ACTIVE,
			LaunchState: spb.ExperimentStatus_LAUNCHING,
		},
		TypeConfig: &spb.Experiment_StudyConfig{
			StudyConfig: experimenttest.StudyConfig(),
		},
	}

	tests := []struct {
		name              string
		exp               *spb.Experiment
		err               error
		engineErr         error
		scheduleErr       error
		cancelErr         error
		preScheduled      bool
		wantSuccess       bool
		wantRetry         bool
		wantErrCode       codes.Code
		wantErrIs         []error
		wantEngineCalls   int
		wantScheduleCalls int
		wantCancelCalls   int
		wantDelay         time.Duration
		wantLogs          []string
		wantNoSecret      string
	}{
		{
			name:              "active STUDY schedules then registers in Vizier and ACKs",
			exp:               activeStudy,
			wantSuccess:       true,
			wantEngineCalls:   1,
			wantScheduleCalls: 2,
			wantDelay:         10 * time.Second,
			wantLogs:          []string{"Registered active study in Vizier", "vizier_study=owners/xmc/studies/study-42", "launch_state=LAUNCHING", "max_trial_budget=10"},
		},
		{
			name:              "active STUDY continues when scheduled=false (already pending)",
			exp:               activeStudy,
			preScheduled:      true,
			wantSuccess:       true,
			wantEngineCalls:   1,
			wantScheduleCalls: 2,
			wantDelay:         10 * time.Second,
		},
		{
			name:              "schedule error retries without calling CreateStudy",
			exp:               activeStudy,
			scheduleErr:       errors.New("redis unavailable"),
			wantRetry:         true,
			wantEngineCalls:   0,
			wantScheduleCalls: 2,
			wantDelay:         10 * time.Second,
		},
		{
			name:              "active STUDY transient engine error acknowledges onto scheduled tick",
			exp:               activeStudy,
			engineErr:         status.Error(codes.Unavailable, "vizier down"),
			wantSuccess:       true,
			wantErrCode:       codes.Unavailable,
			wantEngineCalls:   1,
			wantScheduleCalls: 2,
			wantDelay:         10 * time.Second,
		},
		{
			name:              "active STUDY invalid config cancels pending tick and dead-letters once",
			exp:               activeStudy,
			engineErr:         fmt.Errorf("%w: bad param", study.ErrInvalidStudyConfig),
			wantErrIs:         []error{study.ErrInvalidStudyConfig},
			wantEngineCalls:   1,
			wantScheduleCalls: 1,
			wantCancelCalls:   1,
			wantLogs:          []string{"Dropping invalid study config tick"},
		},
		{
			name:              "active STUDY invalid config with cancel error returns original error and logs no secret",
			exp:               activeStudy,
			engineErr:         fmt.Errorf("%w: SECRET_STUDY_CONFIG", study.ErrInvalidStudyConfig),
			cancelErr:         errors.New("redis cancel failed"),
			wantErrIs:         []error{study.ErrInvalidStudyConfig},
			wantEngineCalls:   1,
			wantScheduleCalls: 1,
			wantCancelCalls:   1,
			wantLogs:          []string{"Failed to cancel pending study reconcile tick", "Dropping invalid study config tick"},
			wantNoSecret:      "SECRET_STUDY_CONFIG",
		},
		{
			name:        "STANDARD active experiment is skipped and ACKed",
			exp:         &spb.Experiment{Name: "experiments/42", ExperimentType: spb.Experiment_STANDARD, Status: &spb.ExperimentStatus{ActiveState: spb.ExperimentStatus_ACTIVE}},
			wantSuccess: true,
			wantLogs:    []string{"Skipping study reconcile tick: experiment is not a STUDY", "experiment_type=STANDARD"},
		},
		{
			name:        "UNSPECIFIED experiment type is skipped and ACKed",
			exp:         &spb.Experiment{Name: "experiments/42", Status: &spb.ExperimentStatus{ActiveState: spb.ExperimentStatus_ACTIVE}},
			wantSuccess: true,
			wantLogs:    []string{"Skipping study reconcile tick: experiment is not a STUDY", "experiment_type=EXPERIMENT_TYPE_UNSPECIFIED"},
		},
		{
			name:        "inactive STUDY is skipped and ACKed",
			exp:         &spb.Experiment{Name: "experiments/42", ExperimentType: spb.Experiment_STUDY, Status: &spb.ExperimentStatus{ActiveState: spb.ExperimentStatus_INACTIVE, LaunchState: spb.ExperimentStatus_COMPLETED}},
			wantSuccess: true,
			wantLogs:    []string{"Skipping study reconcile tick: study is not active", "active_state=INACTIVE", "launch_state=COMPLETED"},
		},
		{
			name:        "STUDY with unspecified active state is skipped and ACKed",
			exp:         &spb.Experiment{Name: "experiments/42", ExperimentType: spb.Experiment_STUDY, Status: &spb.ExperimentStatus{ActiveState: spb.ExperimentStatus_ACTIVE_STATE_UNSPECIFIED}},
			wantSuccess: true,
			wantLogs:    []string{"Skipping study reconcile tick: study is not active", "active_state=ACTIVE_STATE_UNSPECIFIED"},
		},
		{
			name:        "STUDY with nil status is skipped and ACKed",
			exp:         &spb.Experiment{Name: "experiments/42", ExperimentType: spb.Experiment_STUDY},
			wantSuccess: true,
			wantLogs:    []string{"Skipping study reconcile tick: study is not active", "active_state=ACTIVE_STATE_UNSPECIFIED"},
		},
		{name: "NotFound is skipped and ACKed without scheduling", err: status.Error(codes.NotFound, "not found"), wantSuccess: true, wantLogs: []string{"Skipping study reconcile tick: experiment not found"}},
		{name: "wrapped NotFound is skipped and ACKed without scheduling", err: fmt.Errorf("wrap: %w", status.Error(codes.NotFound, "not found")), wantSuccess: true, wantLogs: []string{"Skipping study reconcile tick: experiment not found"}},
		{name: "nil experiment schedules 30s fallback tick and acknowledges", exp: nil, wantSuccess: true, wantScheduleCalls: 1, wantDelay: 30 * time.Second},
		{
			name:              "Unavailable schedules 30s fallback tick and acknowledges",
			err:               status.Error(codes.Unavailable, "ess restarting"),
			wantSuccess:       true,
			wantErrCode:       codes.Unavailable,
			wantScheduleCalls: 1,
			wantDelay:         30 * time.Second,
		},
		{
			name:              "Internal schedules 30s fallback tick and acknowledges",
			err:               status.Error(codes.Internal, "db error"),
			wantSuccess:       true,
			wantErrCode:       codes.Internal,
			wantScheduleCalls: 1,
			wantDelay:         30 * time.Second,
		},
		{
			name:              "PermissionDenied schedules 30s fallback tick and acknowledges",
			err:               status.Error(codes.PermissionDenied, "not authorized"),
			wantSuccess:       true,
			wantErrCode:       codes.PermissionDenied,
			wantScheduleCalls: 1,
			wantDelay:         30 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reader := &fakeExperimentReader{exp: tc.exp, err: tc.err}
			sched := redisclient.NewFakeClient()
			sched.AddDelayedMessageError = tc.scheduleErr
			sched.CancelDelayedMessageError = tc.cancelErr
			if tc.preScheduled {
				sched.DelayedMessages["42"] = redisclient.FakeDelayedMessage{Data: `{"experiment":"experiments/42"}`, Delay: 10 * time.Second, DedupKey: "42"}
			}
			var scheduledBeforeCreate bool
			engine := &fakeStudyEngine{
				err: tc.engineErr,
				onCreate: func() {
					scheduledBeforeCreate = sched.AddDelayedMessageCalls > 0
				},
			}
			reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
			if err != nil {
				t.Fatalf("NewESSReconciler() error = %v", err)
			}
			h, err := NewHandler(HandlerParams{
				Locker:    &fakeLocker{lease: &fakeLease{}},
				Reconcile: reconcile,
				Scheduler: sched,
			})
			if err != nil {
				t.Fatalf("NewHandler() error = %v", err)
			}

			var logs bytes.Buffer
			res := h.HandleTask(newLogContext(&logs), "worker-1", `{"experiment":"experiments/42"}`)

			if reader.gotName != "experiments/42" {
				t.Errorf("GetExperiment name = %q, want %q", reader.gotName, "experiments/42")
			}
			if sched.AddDelayedMessageCalls != tc.wantScheduleCalls {
				t.Errorf("AddDelayedMessageCalls = %d, want %d", sched.AddDelayedMessageCalls, tc.wantScheduleCalls)
			}
			if sched.CancelDelayedMessageCalls != tc.wantCancelCalls {
				t.Errorf("CancelDelayedMessageCalls = %d, want %d", sched.CancelDelayedMessageCalls, tc.wantCancelCalls)
			}
			if tc.wantCancelCalls > 0 && tc.cancelErr == nil {
				if _, exists := sched.DelayedMessages["42"]; exists {
					t.Errorf("DelayedMessages[42] still exists after cancel, want removed")
				}
			}
			if tc.wantScheduleCalls > 0 && tc.scheduleErr == nil && tc.wantCancelCalls == 0 {
				stored, ok := sched.DelayedMessages["42"]
				if !ok || stored.DedupKey != "42" || stored.Delay != tc.wantDelay {
					t.Errorf("DelayedMessages[42] = (%+v, ok=%v), want DedupKey=42 Delay=%v", stored, ok, tc.wantDelay)
				}
				var gotPayload taskpb.StudyReconcilePayload
				if err := protojson.Unmarshal([]byte(stored.Data), &gotPayload); err != nil {
					t.Errorf("unmarshal scheduled payload %q: %v", stored.Data, err)
				} else if gotPayload.GetExperiment() != "experiments/42" {
					t.Errorf("scheduled payload experiment = %q, want %q", gotPayload.GetExperiment(), "experiments/42")
				}
			}
			if engine.calls != tc.wantEngineCalls {
				t.Errorf("CreateStudy calls = %d, want %d", engine.calls, tc.wantEngineCalls)
			}
			if tc.wantEngineCalls > 0 {
				if !scheduledBeforeCreate {
					t.Errorf("AddDelayedMessage was not called before CreateStudy")
				}
				if engine.xid != 42 {
					t.Errorf("CreateStudy xid = %d, want 42", engine.xid)
				}
				if diff := cmp.Diff(tc.exp.GetStudyConfig(), engine.cfg, protocmp.Transform()); diff != "" {
					t.Errorf("CreateStudy cfg mismatch (-want +got):\n%s", diff)
				}
			}
			if res.ShouldBeRetried != tc.wantRetry || res.WasRunSuccessful != tc.wantSuccess {
				t.Errorf("HandleTask() = %+v, want retry=%v success=%v", res, tc.wantRetry, tc.wantSuccess)
			}
			if tc.wantErrCode != codes.OK && status.Code(res.Error) != tc.wantErrCode {
				t.Errorf("HandleTask() error code = %v, want %v (err=%v)", status.Code(res.Error), tc.wantErrCode, res.Error)
			}
			for _, wantErr := range tc.wantErrIs {
				if !errors.Is(res.Error, wantErr) {
					t.Errorf("HandleTask() error = %v, want errors.Is(%v)", res.Error, wantErr)
				}
			}
			for _, wantLog := range tc.wantLogs {
				if !strings.Contains(logs.String(), wantLog) {
					t.Errorf("logs = %q, want %q", logs.String(), wantLog)
				}
			}
			if tc.wantNoSecret != "" && strings.Contains(logs.String(), tc.wantNoSecret) {
				t.Errorf("logs leaked secret %q: %s", tc.wantNoSecret, logs.String())
			}
		})
	}

	t.Run("ESS error with fallback schedule error joins both errors and retries", func(t *testing.T) {
		essErr := status.Error(codes.Unavailable, "ess down")
		schedErr := errors.New("redis down")
		reader := &fakeExperimentReader{err: essErr}
		sched := redisclient.NewFakeClient()
		sched.AddDelayedMessageError = schedErr
		reconcile, err := NewESSReconciler(reader, &fakeStudyEngine{}, sched, defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() error = %v", err)
		}
		h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: &fakeLease{}}, Reconcile: reconcile, Scheduler: sched})
		res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
		if !res.ShouldBeRetried {
			t.Fatalf("HandleTask() = %+v, want retry", res)
		}
		if !errors.Is(res.Error, essErr) || !errors.Is(res.Error, schedErr) {
			t.Fatalf("HandleTask() error = %v, want both %v and %v", res.Error, essErr, schedErr)
		}
	})

	t.Run("ESS error and nil experiment schedule 30s fallback after Release", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			exp  *spb.Experiment
			err  error
		}{
			{name: "Unavailable", err: status.Error(codes.Unavailable, "ess down")},
			{name: "nil experiment", exp: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reader := &fakeExperimentReader{exp: tc.exp, err: tc.err}
				sched := redisclient.NewFakeClient()
				var events []string
				recSched := &recordingScheduler{inner: sched, onAdd: func() { events = append(events, "schedule") }}
				lease := &hookLease{onRelease: func() { events = append(events, "release") }}
				reconcile, err := NewESSReconciler(reader, &fakeStudyEngine{}, recSched, defaultTestMetrics())
				if err != nil {
					t.Fatalf("NewESSReconciler() error = %v", err)
				}
				h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: lease}, Reconcile: reconcile, Scheduler: recSched})
				expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				res := h.HandleTask(expiredCtx, "worker-1", `{"experiment":"experiments/42"}`)
				if !res.ShouldBeRetried {
					t.Fatalf("HandleTask() = %+v, want retry", res)
				}
				if diff := cmp.Diff([]string{"release", "schedule"}, events); diff != "" {
					t.Fatalf("event order mismatch (-want +got):\n%s", diff)
				}
				if sched.DelayedMessages["42"].Delay != 30*time.Second {
					t.Fatalf("fallback delay = %v, want 30s", sched.DelayedMessages["42"].Delay)
				}
			})
		}
	})

	t.Run("release failure postpones pending tick past leaseTTL and ErrLeaseLost keeps normal delay", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			exp        *spb.Experiment
			essErr     error
			prePending bool
			releaseErr error
			wantDelay  time.Duration
			wantOK     bool
		}{
			{name: "release ok keeps 10s", exp: activeStudy, releaseErr: nil, wantDelay: 10 * time.Second, wantOK: true},
			{name: "ErrLeaseLost keeps 10s", exp: activeStudy, releaseErr: redislock.ErrLeaseLost, wantDelay: 10 * time.Second, wantOK: true},
			{name: "active STUDY with pending 10s tick plus transport error postpones to 75s", exp: activeStudy, releaseErr: errors.New("redis connection reset"), wantDelay: defaultLeaseTTL + 5*time.Second, wantOK: true},
			{name: "ESS error with pending 10s tick plus transport error postpones to 75s", essErr: status.Error(codes.Unavailable, "ess down"), prePending: true, releaseErr: errors.New("redis connection reset"), wantDelay: defaultLeaseTTL + 5*time.Second, wantOK: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				reader := &fakeExperimentReader{exp: tc.exp, err: tc.essErr}
				sched := redisclient.NewFakeClient()
				if tc.prePending {
					sched.DelayedMessages["42"] = redisclient.FakeDelayedMessage{Data: `{"experiment":"experiments/42"}`, Delay: 10 * time.Second, DedupKey: "42"}
				}
				reconcile, err := NewESSReconciler(reader, &fakeStudyEngine{}, sched, defaultTestMetrics())
				if err != nil {
					t.Fatalf("NewESSReconciler() error = %v", err)
				}
				lease := &fakeLease{releaseFn: func(context.Context) error { return tc.releaseErr }}
				h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: lease}, Reconcile: reconcile, Scheduler: sched})
				res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
				if res.WasRunSuccessful != tc.wantOK {
					t.Fatalf("HandleTask() = %+v, want WasRunSuccessful=%v", res, tc.wantOK)
				}
				if got := sched.DelayedMessages["42"].Delay; got != tc.wantDelay {
					t.Fatalf("stored DelayedMessages[42].Delay = %v, want %v", got, tc.wantDelay)
				}
			})
		}
	})

	t.Run("pre-arm fails and release fails postpones to >= leaseTTL", func(t *testing.T) {
		reader := &fakeExperimentReader{exp: activeStudy}
		sched := redisclient.NewFakeClient()
		sched.AddDelayedMessageError = errors.New("transient pre-arm error")
		engine := &fakeStudyEngine{}
		reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() error = %v", err)
		}
		lease := &fakeLease{releaseFn: func(context.Context) error {
			sched.AddDelayedMessageError = nil
			return errors.New("redis connection reset")
		}}
		h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: lease}, Reconcile: reconcile, Scheduler: sched})
		res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
		if !res.WasRunSuccessful || res.ShouldBeRetried || engine.calls != 0 {
			t.Fatalf("HandleTask() = %+v (engineCalls=%d), want ACK onto postponed tick without CreateStudy", res, engine.calls)
		}
		if got := sched.DelayedMessages["42"].Delay; got < defaultLeaseTTL || got != defaultLeaseTTL+5*time.Second {
			t.Fatalf("stored DelayedMessages[42].Delay = %v, want %v (>= %v)", got, defaultLeaseTTL+5*time.Second, defaultLeaseTTL)
		}
	})

	t.Run("post-release re-arm runs after lease Release and survives contended race", func(t *testing.T) {
		for _, createErr := range []error{nil, status.Error(codes.Unavailable, "vizier down")} {
			reader := &fakeExperimentReader{exp: activeStudy}
			sched := redisclient.NewFakeClient()
			var released bool
			var events []string
			recSched := &recordingScheduler{
				inner: sched,
				onAdd: func() {
					if released {
						events = append(events, "rearm")
					} else {
						events = append(events, "pre-arm")
					}
				},
			}
			lease := &hookLease{onRelease: func() {
				released = true
				events = append(events, "release")
			}}
			var contendedRes redisclient.TaskResult
			engine := &fakeStudyEngine{
				err: createErr,
				onCreate: func() {
					events = append(events, "create")
					// Simulate promoter firing while lease is held, then another replica hitting contended.
					delete(sched.DelayedMessages, "42")
					contendedH, _ := NewHandler(HandlerParams{
						Locker:    &fakeLocker{err: redislock.ErrNotAcquired},
						Scheduler: recSched,
					})
					contendedRes = contendedH.HandleTask(context.Background(), "worker-2", `{"experiment":"experiments/42"}`)
				},
			}
			reconcile, err := NewESSReconciler(reader, engine, recSched, defaultTestMetrics())
			if err != nil {
				t.Fatalf("NewESSReconciler() error = %v", err)
			}
			h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: lease}, Reconcile: reconcile, Scheduler: recSched})
			res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
			if createErr == nil && (!res.WasRunSuccessful || res.ShouldBeRetried) {
				t.Fatalf("HandleTask() = %+v, want success", res)
			}
			if createErr != nil && !errors.Is(res.Error, createErr) {
				t.Fatalf("HandleTask() error = %v, want %v", res.Error, createErr)
			}
			if !contendedRes.WasRunSuccessful || contendedRes.ShouldBeRetried {
				t.Fatalf("contended HandleTask() = %+v, want ACKed without retry", contendedRes)
			}
			if diff := cmp.Diff([]string{"pre-arm", "create", "release", "rearm"}, events); diff != "" {
				t.Fatalf("event order mismatch (-want +got):\n%s", diff)
			}
			if len(sched.DelayedMessages) != 1 || sched.DelayedMessages["42"].DedupKey != "42" {
				t.Fatalf("DelayedMessages = %+v, want single pending tick for 42", sched.DelayedMessages)
			}
		}
	})

	t.Run("re-arm failure after CreateStudy", func(t *testing.T) {
		rearmErr := errors.New("redis re-arm failed")
		transientErr := status.Error(codes.Unavailable, "vizier down")
		tests := []struct {
			name      string
			createErr error
			wantRetry bool
			wantErrIs []error
		}{
			{name: "CreateStudy succeeds and re-arm fails retries", createErr: nil, wantRetry: true, wantErrIs: []error{rearmErr}},
			{name: "CreateStudy transient error and re-arm fails joins both", createErr: transientErr, wantRetry: true, wantErrIs: []error{transientErr, rearmErr}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				reader := &fakeExperimentReader{exp: activeStudy}
				sched := redisclient.NewFakeClient()
				engine := &fakeStudyEngine{
					err:      tc.createErr,
					onCreate: func() { sched.AddDelayedMessageError = rearmErr },
				}
				reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
				if err != nil {
					t.Fatalf("NewESSReconciler() error = %v", err)
				}
				h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: &fakeLease{}}, Reconcile: reconcile, Scheduler: sched})
				res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
				if res.ShouldBeRetried != tc.wantRetry || res.WasRunSuccessful {
					t.Fatalf("HandleTask() = %+v, want retry=%v success=false", res, tc.wantRetry)
				}
				for _, wantErr := range tc.wantErrIs {
					if !errors.Is(res.Error, wantErr) {
						t.Fatalf("HandleTask() error = %v, want errors.Is(%v)", res.Error, wantErr)
					}
				}
			})
		}
	})

	t.Run("cancelled parent ctx on ErrInvalidStudyConfig preserves delayed tick and retries", func(t *testing.T) {
		parentCtx, cancel := context.WithCancel(context.Background())
		reader := &fakeExperimentReader{exp: activeStudy}
		sched := redisclient.NewFakeClient()
		engine := &fakeStudyEngine{
			err:      fmt.Errorf("%w: SECRET_PAYLOAD", study.ErrInvalidStudyConfig),
			onCreate: cancel,
		}
		reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() error = %v", err)
		}
		h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: &fakeLease{}}, Reconcile: reconcile, Scheduler: sched})
		var logs bytes.Buffer
		res := h.HandleTask(logging.WithLogger(parentCtx, slog.New(slog.NewTextHandler(&logs, nil))), "worker-1", `{"experiment":"experiments/42"}`)
		if !res.ShouldBeRetried || res.WasRunSuccessful || !errors.Is(res.Error, study.ErrInvalidStudyConfig) {
			t.Fatalf("HandleTask() = %+v, want retry=true with ErrInvalidStudyConfig", res)
		}
		if sched.CancelDelayedMessageCalls != 0 {
			t.Errorf("CancelDelayedMessageCalls = %d, want 0", sched.CancelDelayedMessageCalls)
		}
		if stored, ok := sched.DelayedMessages["42"]; !ok || stored.Delay != 10*time.Second {
			t.Errorf("DelayedMessages[42] = (%+v, ok=%v), want pending 10s tick", stored, ok)
		}
		if strings.Contains(logs.String(), "SECRET_PAYLOAD") {
			t.Errorf("logs leaked secret payload: %s", logs.String())
		}
	})

	t.Run("repeated ticks for active STUDY succeed idempotently", func(t *testing.T) {
		reader := &fakeExperimentReader{exp: activeStudy}
		engine := &fakeStudyEngine{}
		sched := redisclient.NewFakeClient()
		reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() error = %v", err)
		}
		h, _ := NewHandler(HandlerParams{Locker: &fakeLocker{lease: &fakeLease{}}, Reconcile: reconcile, Scheduler: sched})
		for i := range 2 {
			res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`)
			if !res.WasRunSuccessful || res.ShouldBeRetried {
				t.Fatalf("tick %d HandleTask() = %+v, want success", i+1, res)
			}
		}
		if engine.calls != 2 {
			t.Errorf("CreateStudy calls = %d, want 2", engine.calls)
		}
	})
}

func makeWorkUnitsWithStates(states ...spb.WorkUnitStatus_WorkUnitState) []*spb.WorkUnit {
	wus := make([]*spb.WorkUnit, 0, len(states))
	completedAt := timestamppb.New(time.Now().Add(-time.Minute))
	for i, st := range states {
		exec := &spb.WorkUnitExecution{Status: &spb.WorkUnitStatus{State: st}}
		if st == spb.WorkUnitStatus_COMPLETED {
			exec.CompleteTime = completedAt
		}
		wus = append(wus, &spb.WorkUnit{
			Name:                     fmt.Sprintf("experiments/42/workUnits/%d", i+1),
			TrialId:                  fmt.Sprintf("existing-%d", i+1),
			CurrentWorkUnitExecution: exec,
		})
	}
	return wus
}

func TestESSReconciler_TrialDispatch(t *testing.T) {
	t.Parallel()

	tmpl := &spb.TrialTemplate{
		Priority:   7,
		Executable: &spb.Executable{Type: &spb.Executable_Jobset{Jobset: &spb.JobSetExecutable{}}},
	}
	makeActiveStudy := func(maxParallel, maxBudget int32) *spb.Experiment {
		cfg := experimenttest.StudyConfig()
		cfg.MaxParallelTrials = maxParallel
		cfg.MaxTrialBudget = maxBudget
		cfg.TrialTemplate = tmpl
		return &spb.Experiment{
			Name:           "experiments/42",
			ExperimentType: spb.Experiment_STUDY,
			Status: &spb.ExperimentStatus{
				ActiveState: spb.ExperimentStatus_ACTIVE,
				LaunchState: spb.ExperimentStatus_LAUNCHING,
			},
			TypeConfig: &spb.Experiment_StudyConfig{StudyConfig: cfg},
		}
	}

	makeActiveStudyWithAlgorithm := func(algorithm string, maxParallel, maxBudget int32) *spb.Experiment {
		exp := makeActiveStudy(maxParallel, maxBudget)
		exp.GetStudyConfig().Algorithm = algorithm
		return exp
	}

	t.Run("DEFAULT requests at most one suggestion per tick while other algorithms keep full batch size", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name            string
			exp             *spb.Experiment
			workUnits       []*spb.WorkUnit
			wantCount       int32
			wantClient      string
			wantCloseLaunch bool
		}{
			{
				name:       "DEFAULT caps multiple open parallel slots to one suggestion",
				exp:        makeActiveStudyWithAlgorithm("DEFAULT", 5, 10),
				wantCount:  1,
				wantClient: "study-42-trial-0",
			},
			{
				name:       "DEFAULT fills remaining parallel slots one per tick",
				exp:        makeActiveStudyWithAlgorithm("DEFAULT", 5, 10),
				workUnits:  makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING),
				wantCount:  1,
				wantClient: "study-42-trial-1",
			},
			{
				name:      "DEFAULT is a no-op when parallel slots are full",
				exp:       makeActiveStudyWithAlgorithm("DEFAULT", 2, 10),
				workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_SCHEDULING),
			},
			{
				name:            "DEFAULT closes launching after final single-trial batch reaches budget",
				exp:             makeActiveStudyWithAlgorithm("DEFAULT", 5, 2),
				workUnits:       makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING),
				wantCount:       1,
				wantClient:      "study-42-trial-1",
				wantCloseLaunch: true,
			},
			{
				name:       "RANDOM_SEARCH keeps full batch size",
				exp:        makeActiveStudyWithAlgorithm("RANDOM_SEARCH", 5, 10),
				wantCount:  5,
				wantClient: "study-42-trial-0",
			},
			{
				name:       "QUASI_RANDOM_SEARCH keeps full batch size",
				exp:        makeActiveStudyWithAlgorithm("QUASI_RANDOM_SEARCH", 4, 10),
				wantCount:  4,
				wantClient: "study-42-trial-0",
			},
			{
				name:       "GRID_SEARCH keeps full batch size",
				exp:        makeActiveStudyWithAlgorithm("GRID_SEARCH", 3, 10),
				wantCount:  3,
				wantClient: "study-42-trial-0",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reader := &fakeExperimentReader{exp: tc.exp, workUnits: tc.workUnits}
				engine := &fakeStudyEngine{
					suggestions: []study.TrialSuggestion{{TrialID: "suggested-1"}},
				}
				reconcile, err := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
				if err != nil {
					t.Fatalf("NewESSReconciler() = %v", err)
				}
				delay, err := reconcile(context.Background(), 42)
				if err != nil || delay != defaultReconcileTickDelay {
					t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
				}
				if tc.wantCount == 0 {
					if len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 {
						t.Fatalf("expected no-op, got suggest=%v batch=%v", engine.suggestCalls, reader.batchReqs)
					}
					return
				}
				if len(engine.suggestCalls) != 1 || engine.suggestCalls[0].count != tc.wantCount || engine.suggestCalls[0].clientID != tc.wantClient {
					t.Fatalf("suggestCalls = %+v, want count=%d clientID=%q", engine.suggestCalls, tc.wantCount, tc.wantClient)
				}
				wantLaunchCalls := []spb.ExperimentStatus_LaunchState(nil)
				if tc.wantCloseLaunch {
					wantLaunchCalls = []spb.ExperimentStatus_LaunchState{spb.ExperimentStatus_COMPLETED}
				}
				if diff := cmp.Diff(wantLaunchCalls, reader.updateLaunchCalls); diff != "" {
					t.Fatalf("updateLaunchCalls mismatch (-want +got):\n%s", diff)
				}
			})
		}
	})

	t.Run("slot math, terminal states, and 500 batch cap", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name            string
			exp             *spb.Experiment
			workUnits       []*spb.WorkUnit
			wantCount       int32
			wantClient      string
			wantCloseLaunch bool
		}{
			{name: "parallelism cap minus active excludes terminal states", exp: makeActiveStudy(3, 10), workUnits: append(makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_FAILED, spb.WorkUnitStatus_STOPPED), nil), wantCount: 2, wantClient: "study-42-trial-4"},
			{name: "budget cap smaller than parallelism cap", exp: makeActiveStudy(5, 6), workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_RUNNING), wantCount: 2, wantClient: "study-42-trial-4"},
			{name: "500 batch cap clamps large budget and parallelism", exp: makeActiveStudy(1000, 1000), wantCount: 500, wantClient: "study-42-trial-0"},
			{name: "no-op when active equals max parallel", exp: makeActiveStudy(2, 10), workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_SCHEDULING, spb.WorkUnitStatus_RUNNING)},
			{name: "closes launching without SuggestTrials when total equals max trial budget", exp: makeActiveStudy(5, 3), workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_FAILED, spb.WorkUnitStatus_STOPPED), wantCloseLaunch: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reader := &fakeExperimentReader{exp: tc.exp, workUnits: tc.workUnits}
				engine := &fakeStudyEngine{
					suggestions: []study.TrialSuggestion{{TrialID: "suggested-1"}},
				}
				reconcile, err := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
				if err != nil {
					t.Fatalf("NewESSReconciler() = %v", err)
				}
				delay, err := reconcile(context.Background(), 42)
				if err != nil || delay != defaultReconcileTickDelay {
					t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
				}
				if tc.wantCloseLaunch {
					if len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 {
						t.Fatalf("expected no SuggestTrials/BatchCreate at budget cap, got suggest=%v batch=%v", engine.suggestCalls, reader.batchReqs)
					}
					if diff := cmp.Diff([]spb.ExperimentStatus_LaunchState{spb.ExperimentStatus_COMPLETED}, reader.updateLaunchCalls); diff != "" {
						t.Fatalf("updateLaunchCalls mismatch (-want +got):\n%s", diff)
					}
					return
				}
				if len(reader.updateLaunchCalls) != 0 {
					t.Fatalf("updateLaunchCalls = %v, want none", reader.updateLaunchCalls)
				}
				if tc.wantCount == 0 {
					if len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 {
						t.Fatalf("expected no-op, got suggest=%v batch=%v", engine.suggestCalls, reader.batchReqs)
					}
					return
				}
				if len(engine.suggestCalls) != 1 || engine.suggestCalls[0].count != tc.wantCount || engine.suggestCalls[0].clientID != tc.wantClient {
					t.Fatalf("suggestCalls = %+v, want count=%d clientID=%q", engine.suggestCalls, tc.wantCount, tc.wantClient)
				}
			})
		}
	})

	t.Run("defensive dedup, cloned template fields, and unset work_unit_id", func(t *testing.T) {
		t.Parallel()
		reader := &fakeExperimentReader{
			exp:       makeActiveStudy(5, 10),
			workUnits: []*spb.WorkUnit{{TrialId: "t-1"}},
		}
		srcParams := &structpb.Struct{Fields: map[string]*structpb.Value{"lr": structpb.NewNumberValue(0.01)}}
		engine := &fakeStudyEngine{
			suggestions: []study.TrialSuggestion{
				{TrialID: "t-1", Parameters: srcParams},
				{TrialID: "t-2", Parameters: srcParams},
				{TrialID: "t-2", Parameters: srcParams},
			},
		}
		reconcile, err := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() = %v", err)
		}
		if _, err := reconcile(context.Background(), 42); err != nil {
			t.Fatalf("reconcile() = %v", err)
		}
		if len(reader.batchReqs) != 1 || len(reader.batchReqs[0].GetRequests()) != 1 {
			t.Fatalf("batchReqs = %+v, want 1 batch with 1 deduped request", reader.batchReqs)
		}
		req := reader.batchReqs[0].GetRequests()[0]
		wu := req.GetWorkUnit()
		if req.GetParent() != "experiments/42" || req.GetWorkUnitId() != 0 || wu.GetTrialId() != "t-2" ||
			wu.GetWorkUnitType() != spb.WorkUnit_STANDARD || wu.GetPriority() != 7 {
			t.Fatalf("unexpected CreateWorkUnitRequest: %+v", req)
		}
		if diff := cmp.Diff(tmpl.GetExecutable(), wu.GetExecutable(), protocmp.Transform()); diff != "" {
			t.Fatalf("Executable mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff(srcParams, wu.GetParameters(), protocmp.Transform()); diff != "" {
			t.Fatalf("Parameters mismatch (-want +got):\n%s", diff)
		}
		if wu.GetExecutable() == tmpl.GetExecutable() || wu.GetParameters() == srcParams {
			t.Fatal("Executable and Parameters must be deep-cloned")
		}

		// All-existing suggestions -> no BatchCreateWorkUnits call.
		reader.batchReqs = nil
		engine.suggestions = []study.TrialSuggestion{{TrialID: "t-1", Parameters: srcParams}}
		if _, err := reconcile(context.Background(), 42); err != nil {
			t.Fatalf("reconcile(all existing) = %v", err)
		}
		if len(reader.batchReqs) != 0 {
			t.Fatalf("batchReqs = %d, want 0 when all suggestions exist", len(reader.batchReqs))
		}
	})

	t.Run("deterministic client_id across crash retry before BatchCreateWorkUnits", func(t *testing.T) {
		t.Parallel()
		reader := &fakeExperimentReader{exp: makeActiveStudy(2, 10)}
		reader.batchErr = status.Error(codes.Unavailable, "ess transient")
		engine := &fakeStudyEngine{
			suggestions: []study.TrialSuggestion{{TrialID: "t-1", Parameters: &structpb.Struct{}}},
		}
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())

		if delay, err := reconcile(context.Background(), 42); err == nil || delay != defaultReconcileTickDelay {
			t.Fatalf("first reconcile() = (%v, %v), want (%v, err)", delay, err, defaultReconcileTickDelay)
		}
		reader.batchErr = nil
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay {
			t.Fatalf("second reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
		}
		if len(engine.suggestCalls) != 2 || engine.suggestCalls[0].clientID != "study-42-trial-0" || engine.suggestCalls[1].clientID != "study-42-trial-0" {
			t.Fatalf("suggestCalls = %+v, want identical client_id study-42-trial-0 on retry", engine.suggestCalls)
		}
	})

	t.Run("ListWorkUnits, ListTerminalTrialIDs, CompleteTrial, and SuggestTrials errors are retryable", func(t *testing.T) {
		t.Parallel()
		terminalWUs := makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_FAILED)
		for _, tc := range []struct {
			name            string
			workUnits       []*spb.WorkUnit
			listErr         error
			listTerminalErr error
			completeFn      func(context.Context, study.CompleteTrialParams) error
			suggestErr      error
			wantCompletes   int
		}{
			{name: "ListWorkUnits error", listErr: status.Error(codes.Unavailable, "ess down")},
			{name: "ListTerminalTrialIDs error", workUnits: terminalWUs, listTerminalErr: status.Error(codes.Unavailable, "vizier list down")},
			{
				name:          "CompleteTrial partial error still completes remaining terminal trials",
				workUnits:     terminalWUs,
				wantCompletes: 2,
				completeFn: func(_ context.Context, p study.CompleteTrialParams) error {
					if p.TrialID == "existing-1" {
						return status.Error(codes.DeadlineExceeded, "vizier complete timeout")
					}
					return nil
				},
			},
			{name: "SuggestTrials error", suggestErr: status.Error(codes.DeadlineExceeded, "vizier timeout")},
		} {
			reader := &fakeExperimentReader{exp: makeActiveStudy(2, 10), workUnits: tc.workUnits, listErr: tc.listErr}
			engine := &fakeStudyEngine{
				listTerminalErr: tc.listTerminalErr,
				completeFn:      tc.completeFn,
				suggestErr:      tc.suggestErr,
			}
			reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
			delay, err := reconcile(context.Background(), 42)
			if err == nil || delay != defaultReconcileTickDelay || errors.Is(err, study.ErrInvalidStudyConfig) {
				t.Fatalf("%s: reconcile() = (%v, %v), want retryable non-ErrInvalidStudyConfig", tc.name, delay, err)
			}
			if len(engine.completeCalls) != tc.wantCompletes {
				t.Fatalf("%s: completeCalls = %d, want %d", tc.name, len(engine.completeCalls), tc.wantCompletes)
			}
			if (tc.listTerminalErr != nil || tc.completeFn != nil) && len(engine.suggestCalls) != 0 {
				t.Fatalf("%s: suggestCalls = %d, want 0 when terminal reporting fails", tc.name, len(engine.suggestCalls))
			}
		}
	})

	t.Run("reports newly terminal trials before SuggestTrials and skips non-terminal or already-reported WUs", func(t *testing.T) {
		t.Parallel()
		const studyName = "owners/xmc/studies/study-42"
		completedAt := timestamppb.New(time.Now().Add(-time.Minute))
		wuWithState := func(wid int64, trialID string, st spb.WorkUnitStatus_WorkUnitState) *spb.WorkUnit {
			exec := &spb.WorkUnitExecution{Status: &spb.WorkUnitStatus{State: st}}
			if st == spb.WorkUnitStatus_COMPLETED {
				exec.CompleteTime = completedAt
			}
			return &spb.WorkUnit{
				Name:                     fmt.Sprintf("experiments/42/workUnits/%d", wid),
				TrialId:                  trialID,
				CurrentWorkUnitExecution: exec,
			}
		}
		reader := &fakeExperimentReader{
			exp: makeActiveStudy(6, 20),
			workUnits: []*spb.WorkUnit{
				nil,
				wuWithState(1, "", spb.WorkUnitStatus_COMPLETED),
				wuWithState(2, "t-unspec", spb.WorkUnitStatus_WORK_UNIT_STATE_UNSPECIFIED),
				wuWithState(3, "t-sched", spb.WorkUnitStatus_SCHEDULING),
				wuWithState(4, "t-run", spb.WorkUnitStatus_RUNNING),
				wuWithState(5, "t-stopping", spb.WorkUnitStatus_STOPPING),
				wuWithState(6, "t-already", spb.WorkUnitStatus_COMPLETED),
				wuWithState(7, "t-comp", spb.WorkUnitStatus_COMPLETED),
				wuWithState(8, "t-comp", spb.WorkUnitStatus_COMPLETED),
				wuWithState(9, "t-fail", spb.WorkUnitStatus_FAILED),
				wuWithState(10, "t-stop", spb.WorkUnitStatus_STOPPED),
			},
		}
		engine := &fakeStudyEngine{
			terminalTrialIDs: map[string]bool{"t-already": true},
		}
		metrics := &fakeObjectiveMetricsReader{
			values: []metricsquery.WorkUnitMetricValue{{WorkUnitID: 7, Value: 0.91, Step: 25}},
		}
		reconcile, err := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), metrics)
		if err != nil {
			t.Fatalf("NewESSReconciler() = %v", err)
		}
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay {
			t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
		}
		wantCompletes := []study.CompleteTrialParams{
			{StudyName: studyName, TrialID: "t-comp", MetricID: "accuracy", Value: 0.91, Step: 25},
			{StudyName: studyName, TrialID: "t-fail", Infeasible: true, InfeasibleReason: "work unit failed"},
			{StudyName: studyName, TrialID: "t-stop", Infeasible: true, InfeasibleReason: "work unit stopped"},
		}
		if diff := cmp.Diff(wantCompletes, engine.completeCalls); diff != "" {
			t.Fatalf("completeCalls mismatch (-want +got):\n%s", diff)
		}
		wantOrder := []string{"list", "complete:t-comp", "complete:t-fail", "complete:t-stop", "suggest"}
		if diff := cmp.Diff(wantOrder, engine.rpcOrder); diff != "" {
			t.Fatalf("rpcOrder mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("reports terminal trials even when budget is exhausted and handles empty metrics slice", func(t *testing.T) {
		t.Parallel()
		exp := makeActiveStudy(2, 2)
		exp.GetStudyConfig().Metrics = nil
		reader := &fakeExperimentReader{
			exp:       exp,
			workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_FAILED),
		}
		engine := &fakeStudyEngine{}
		reconcile, err := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
		if err != nil {
			t.Fatalf("NewESSReconciler() = %v", err)
		}
		if _, err := reconcile(context.Background(), 42); err != nil {
			t.Fatalf("reconcile() = %v", err)
		}
		wantOrder := []string{"list", "complete:existing-1", "complete:existing-2"}
		if diff := cmp.Diff(wantOrder, engine.rpcOrder); diff != "" {
			t.Fatalf("rpcOrder at budget cap mismatch (-want +got):\n%s", diff)
		}
		if engine.completeCalls[0].MetricID != "" {
			t.Fatalf("MetricID with empty cfg.Metrics = %q, want empty", engine.completeCalls[0].MetricID)
		}
	})
}

func studyExperiment(active spb.ExperimentStatus_ActiveState, launch spb.ExperimentStatus_LaunchState, pending bool, cfg *spb.StudyConfig) *spb.Experiment {
	if cfg == nil {
		cfg = experimenttest.StudyConfig()
	}
	return &spb.Experiment{
		Name: "experiments/42", ExperimentType: spb.Experiment_STUDY,
		Status:     &spb.ExperimentStatus{ActiveState: active, LaunchState: launch, StudyFinalizationPending: pending},
		TypeConfig: &spb.Experiment_StudyConfig{StudyConfig: cfg},
	}
}

func makeTrialWU(trialID string, st spb.WorkUnitStatus_WorkUnitState) *spb.WorkUnit {
	wid := int64(1)
	if n, err := strconv.ParseInt(strings.TrimPrefix(trialID, "t-"), 10, 64); err == nil && n > 0 {
		wid = n
	}
	exec := &spb.WorkUnitExecution{Status: &spb.WorkUnitStatus{State: st}}
	if st == spb.WorkUnitStatus_COMPLETED {
		exec.CompleteTime = timestamppb.New(time.Now().Add(-time.Minute))
	}
	return &spb.WorkUnit{
		Name:                     fmt.Sprintf("experiments/42/workUnits/%d", wid),
		TrialId:                  trialID,
		CurrentWorkUnitExecution: exec,
	}
}

func mustReconcileHandler(t *testing.T, reader ExperimentReader, engine study.StudyEngine, sched StudyReconcileScheduler, lease Lease) *Handler {
	t.Helper()
	reconcile, err := NewESSReconciler(reader, engine, sched, defaultTestMetrics())
	if err != nil {
		t.Fatalf("NewESSReconciler() = %v", err)
	}
	if lease == nil {
		lease = &fakeLease{}
	}
	h, err := NewHandler(HandlerParams{Locker: &fakeLocker{lease: lease}, Reconcile: reconcile, Scheduler: sched})
	if err != nil {
		t.Fatalf("NewHandler() = %v", err)
	}
	return h
}

func startGRPCServer(t *testing.T, register func(*grpc.Server)) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() = %v", err)
	}
	srv := grpc.NewServer()
	register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

type flakyVizierServer struct {
	vizierpb.UnimplementedVizierServiceServer
	mu            sync.Mutex
	ambiguousOnce bool
	trials        map[string]vizierpb.Trial_State
	getTrialCalls []string
	completeCalls int
	suggestCalls  int
}

func (s *flakyVizierServer) CreateStudy(_ context.Context, req *vizierpb.CreateStudyRequest) (*vizierpb.Study, error) {
	return &vizierpb.Study{Name: req.GetParent() + "/studies/" + req.GetStudy().GetDisplayName()}, nil
}

func (s *flakyVizierServer) ListTrials(context.Context, *vizierpb.ListTrialsRequest) (*vizierpb.ListTrialsResponse, error) {
	return &vizierpb.ListTrialsResponse{}, nil
}

func (s *flakyVizierServer) CompleteTrial(_ context.Context, req *vizierpb.CompleteTrialRequest) (*vizierpb.Trial, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completeCalls++
	id := req.GetName()[strings.LastIndex(req.GetName(), "/")+1:]
	if _, already := s.trials[id]; already {
		return nil, status.Error(codes.FailedPrecondition, "trial already terminal")
	}
	st := vizierpb.Trial_SUCCEEDED
	if req.GetTrialInfeasible() {
		st = vizierpb.Trial_INFEASIBLE
	}
	s.trials[id] = st
	if s.ambiguousOnce {
		return nil, status.Error(codes.DeadlineExceeded, "ambiguous ack timeout")
	}
	return &vizierpb.Trial{Name: req.GetName(), Id: id, State: st}, nil
}

func (s *flakyVizierServer) GetTrial(_ context.Context, req *vizierpb.GetTrialRequest) (*vizierpb.Trial, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getTrialCalls = append(s.getTrialCalls, req.GetName())
	id := req.GetName()[strings.LastIndex(req.GetName(), "/")+1:]
	st, ok := s.trials[id]
	if !ok {
		st = vizierpb.Trial_ACTIVE
	}
	return &vizierpb.Trial{Name: req.GetName(), Id: id, State: st}, nil
}

func (s *flakyVizierServer) SuggestTrials(context.Context, *vizierpb.SuggestTrialsRequest) (*longrunningpb.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suggestCalls++
	return nil, status.Error(codes.FailedPrecondition, "unexpected SuggestTrials")
}

type paginatedESSServer struct {
	spb.UnimplementedExperimentStateServiceServer
	exp              *spb.Experiment
	workUnits        []*spb.WorkUnit
	listPageCalls    int
	batchCreateReqs  []*spb.BatchCreateWorkUnitsRequest
	updateLaunchReqs []*spb.UpdateExperimentLaunchStateRequest
	heartbeatReqs    []*spb.RecordStudyReconcileHeartbeatRequest
}

func (s *paginatedESSServer) GetExperiment(context.Context, *spb.GetExperimentRequest) (*spb.Experiment, error) {
	return s.exp, nil
}

func (s *paginatedESSServer) ListWorkUnits(_ context.Context, req *spb.ListWorkUnitsRequest) (*spb.ListWorkUnitsResponse, error) {
	s.listPageCalls++
	start, _ := strconv.Atoi(req.GetPageToken())
	end := min(start+int(req.GetPageSize()), len(s.workUnits))
	next := ""
	if end < len(s.workUnits) {
		next = strconv.Itoa(end)
	}
	return &spb.ListWorkUnitsResponse{WorkUnits: s.workUnits[start:end], NextPageToken: next}, nil
}

func (s *paginatedESSServer) BatchCreateWorkUnits(_ context.Context, req *spb.BatchCreateWorkUnitsRequest) (*spb.BatchCreateWorkUnitsResponse, error) {
	s.batchCreateReqs = append(s.batchCreateReqs, req)
	return &spb.BatchCreateWorkUnitsResponse{}, nil
}

func (s *paginatedESSServer) UpdateExperimentLaunchState(_ context.Context, req *spb.UpdateExperimentLaunchStateRequest) (*spb.Experiment, error) {
	s.updateLaunchReqs = append(s.updateLaunchReqs, req)
	updated := proto.Clone(s.exp).(*spb.Experiment)
	updated.Status.LaunchState = req.GetLaunchState()
	updated.Status.StudyFinalizationPending = true
	return updated, nil
}

func (s *paginatedESSServer) RecordStudyReconcileHeartbeat(_ context.Context, req *spb.RecordStudyReconcileHeartbeatRequest) (*emptypb.Empty, error) {
	s.heartbeatReqs = append(s.heartbeatReqs, req)
	return &emptypb.Empty{}, nil
}

func TestESSReconciler_LastTrialDelivery(t *testing.T) {
	t.Parallel()

	t.Run("scenario (a): last WU finishes between drain ticks, finalizes once, and stops ticks", func(t *testing.T) {
		t.Parallel()
		sched := redisclient.NewFakeClient()
		reader := &fakeExperimentReader{
			exp:       studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_COMPLETED, true, nil),
			workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED), makeTrialWU("t-2", spb.WorkUnitStatus_RUNNING)},
		}
		engine := &fakeStudyEngine{}
		h := mustReconcileHandler(t, reader, engine, sched, nil)

		// Tick 1: drain phase (ACTIVE + COMPLETED) reports t-1, skips dispatch, schedules 10s tick.
		if res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("drain tick HandleTask() = %+v, want success", res)
		}
		if len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 || len(reader.updateLaunchCalls) != 0 || len(reader.completeFinalCalls) != 0 {
			t.Fatalf("drain tick unexpected mutations: suggest=%d batch=%d updateLaunch=%d finalize=%d",
				len(engine.suggestCalls), len(reader.batchReqs), len(reader.updateLaunchCalls), len(reader.completeFinalCalls))
		}
		if stored, ok := sched.DelayedMessages["42"]; !ok || stored.Delay != defaultReconcileTickDelay {
			t.Fatalf("drain tick DelayedMessages[42] = (%+v, ok=%v), want 10s", stored, ok)
		}

		// Tick 2: INACTIVE + StudyFinalizationPending=true -> reports final trial, calls CompleteStudyFinalization, cancels tick.
		reader.exp = studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, nil)
		reader.workUnits = []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED), makeTrialWU("t-2", spb.WorkUnitStatus_COMPLETED)}
		engine.terminalTrialIDs = map[string]bool{"t-1": true}
		engine.completeCalls = nil
		if res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("finalization tick HandleTask() = %+v, want success", res)
		}
		wantCompletes := []study.CompleteTrialParams{{StudyName: "owners/xmc/studies/study-42", TrialID: "t-2", MetricID: "accuracy", Value: 0.75, Step: 10}}
		if diff := cmp.Diff(wantCompletes, engine.completeCalls); diff != "" {
			t.Fatalf("finalization completeCalls mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{"experiments/42"}, reader.completeFinalCalls); diff != "" {
			t.Fatalf("completeFinalCalls mismatch (-want +got):\n%s", diff)
		}
		if _, exists := sched.DelayedMessages["42"]; exists || len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 {
			t.Fatalf("post-finalization state invalid: pendingTick=%v suggest=%d batch=%d", sched.DelayedMessages["42"], len(engine.suggestCalls), len(reader.batchReqs))
		}

		// Tick 3: INACTIVE + StudyFinalizationPending=false exits immediately without listing WUs.
		reader.exp = studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, false, nil)
		listBefore, createBefore := reader.listCalls, engine.calls
		if res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("post-finalization tick HandleTask() = %+v, want success", res)
		}
		if reader.listCalls != listBefore || engine.calls != createBefore || len(sched.DelayedMessages) != 0 {
			t.Fatalf("post-finalization tick should skip: list=%d->%d create=%d->%d delayed=%v", listBefore, reader.listCalls, createBefore, engine.calls, sched.DelayedMessages)
		}
	})

	t.Run("scenario (b): last WU finishes between ListWorkUnits and UpdateExperimentLaunchState(COMPLETED)", func(t *testing.T) {
		t.Parallel()
		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget, cfg.MaxParallelTrials = 2, 2
		sched := redisclient.NewFakeClient()
		var listCalls int
		reader := &fakeExperimentReader{
			exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg),
			listFn: func(context.Context, string) ([]*spb.WorkUnit, error) {
				listCalls++
				t2State := spb.WorkUnitStatus_RUNNING
				if listCalls > 1 {
					t2State = spb.WorkUnitStatus_COMPLETED
				}
				return []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED), makeTrialWU("t-2", t2State)}, nil
			},
			updateLaunchResp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg),
		}
		engine := &fakeStudyEngine{terminalTrialIDs: map[string]bool{}}
		engine.completeFn = func(_ context.Context, p study.CompleteTrialParams) error {
			engine.terminalTrialIDs[p.TrialID] = true
			return nil
		}
		h := mustReconcileHandler(t, reader, engine, sched, nil)

		if res := h.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("HandleTask() = %+v, want success", res)
		}
		wantCompletes := []study.CompleteTrialParams{
			{StudyName: "owners/xmc/studies/study-42", TrialID: "t-1", MetricID: "accuracy", Value: 0.75, Step: 10},
			{StudyName: "owners/xmc/studies/study-42", TrialID: "t-2", MetricID: "accuracy", Value: 0.75, Step: 10},
		}
		if listCalls != 2 || len(sched.DelayedMessages) != 0 {
			t.Fatalf("listCalls=%d delayed=%v, want 2 and empty", listCalls, sched.DelayedMessages)
		}
		if diff := cmp.Diff(wantCompletes, engine.completeCalls); diff != "" {
			t.Fatalf("completeCalls mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{"experiments/42"}, reader.completeFinalCalls); diff != "" {
			t.Fatalf("completeFinalCalls mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("scenario (c): crash/restart with ambiguous Vizier delivery converges via FailedPrecondition -> GetTrial and preserves HPO-18", func(t *testing.T) {
		t.Parallel()
		flakyViz := &flakyVizierServer{ambiguousOnce: true, trials: map[string]vizierpb.Trial_State{}}
		addr := startGRPCServer(t, func(s *grpc.Server) { vizierpb.RegisterVizierServiceServer(s, flakyViz) })
		vc, err := vizier.Dial(addr)
		if err != nil {
			t.Fatalf("vizier.Dial() = %v", err)
		}
		t.Cleanup(func() { _ = vc.Close() })
		engine, err := vizier.NewEngine(vc)
		if err != nil {
			t.Fatalf("vizier.NewEngine() = %v", err)
		}

		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget = 2
		sched := redisclient.NewFakeClient()
		reader := &fakeExperimentReader{
			exp:       studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg),
			workUnits: []*spb.WorkUnit{makeTrialWU("1", spb.WorkUnitStatus_COMPLETED), makeTrialWU("2", spb.WorkUnitStatus_FAILED)},
		}
		reader.completeFinalFn = func(context.Context, string, *spb.StudyResult) (*spb.Experiment, error) {
			reader.exp = studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, false, cfg)
			return reader.exp, nil
		}

		// Tick 1: ambiguous Vizier commit + lease release error -> acknowledges onto 75s postpone, does not finalize.
		h1 := mustReconcileHandler(t, reader, engine, sched, &fakeLease{releaseFn: func(context.Context) error { return errors.New("redis release reset") }})
		if res := h1.HandleTask(context.Background(), "worker-1", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("tick 1 HandleTask() = %+v, want ACK onto postponed tick", res)
		}
		if len(reader.completeFinalCalls) != 0 || sched.DelayedMessages["42"].Delay != defaultLeaseTTL+5*time.Second {
			t.Fatalf("tick 1 completeFinal=%v delay=%v, want none and %v", reader.completeFinalCalls, sched.DelayedMessages["42"].Delay, defaultLeaseTTL+5*time.Second)
		}

		// Tick 2: retry checks GetTrial first, sees SUCCEEDED/INFEASIBLE without calling CompleteTrial again -> CompleteStudyFinalization + cancel tick.
		flakyViz.ambiguousOnce = false
		h2 := mustReconcileHandler(t, reader, engine, sched, nil)
		if res := h2.HandleTask(context.Background(), "worker-2", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried {
			t.Fatalf("tick 2 HandleTask() = %+v, want success", res)
		}
		if diff := cmp.Diff([]string{"experiments/42"}, reader.completeFinalCalls); diff != "" {
			t.Fatalf("tick 2 completeFinalCalls mismatch (-want +got):\n%s", diff)
		}
		if len(flakyViz.getTrialCalls) != 4 || flakyViz.completeCalls != 2 || flakyViz.suggestCalls != 0 || len(reader.batchReqs) != 0 || len(sched.DelayedMessages) != 0 {
			t.Fatalf("tick 2 getTrials=%v completeCalls=%d suggest=%d batch=%d delayed=%v", flakyViz.getTrialCalls, flakyViz.completeCalls, flakyViz.suggestCalls, len(reader.batchReqs), sched.DelayedMessages)
		}

		// Tick 3: stray tick sees StudyFinalizationPending=false -> immediate skip, zero periodic inactive ticks.
		listBefore := reader.listCalls
		if res := h2.HandleTask(context.Background(), "worker-2", `{"experiment":"experiments/42"}`); !res.WasRunSuccessful || res.ShouldBeRetried || reader.listCalls != listBefore || len(sched.DelayedMessages) != 0 {
			t.Fatalf("tick 3 HandleTask() = %+v list=%d->%d delayed=%v, want immediate skip", res, listBefore, reader.listCalls, sched.DelayedMessages)
		}
	})

	t.Run("retryable errors during closeLaunch and finalize preserve delayed tick", func(t *testing.T) {
		t.Parallel()
		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget = 1
		wu := []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED)}
		tests := []struct {
			name   string
			reader *fakeExperimentReader
		}{
			{name: "UpdateExperimentLaunchState error", reader: &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg), workUnits: wu, updateLaunchErr: status.Error(codes.Unavailable, "ess down")}},
			{name: "UpdateExperimentLaunchState nil resp", reader: &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg), workUnits: wu, updateLaunchFn: func(context.Context, string, spb.ExperimentStatus_LaunchState) (*spb.Experiment, error) {
				return nil, nil
			}}},
			{name: "CompleteStudyFinalization error", reader: &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg), workUnits: wu, completeFinalErr: status.Error(codes.Unavailable, "ess down")}},
			{name: "ListWorkUnits error during finalize", reader: &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg), listErr: status.Error(codes.Unavailable, "ess down")}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sched := redisclient.NewFakeClient()
				reconcile, _ := NewESSReconciler(tc.reader, &fakeStudyEngine{}, sched, defaultTestMetrics())
				if delay, err := reconcile(context.Background(), 42); err == nil || delay != defaultReconcileTickDelay || sched.CancelDelayedMessageCalls != 0 {
					t.Fatalf("reconcile() = (%v, %v) cancels=%d, want (10s, err, 0)", delay, err, sched.CancelDelayedMessageCalls)
				}
			})
		}
	})
}

func TestESSReconciler_ExhaustionMatrix(t *testing.T) {
	t.Parallel()

	t.Run("raw zero closes launching; no capacity, RPC error, and all-duplicate suggestions do not", func(t *testing.T) {
		t.Parallel()
		makeCfg := func(maxParallel, maxBudget int32) *spb.StudyConfig {
			cfg := experimenttest.StudyConfig()
			cfg.MaxParallelTrials, cfg.MaxTrialBudget = maxParallel, maxBudget
			return cfg
		}
		tests := []struct {
			name            string
			cfg             *spb.StudyConfig
			workUnits       []*spb.WorkUnit
			suggestions     []study.TrialSuggestion
			suggestErr      error
			wantErr         bool
			wantSuggests    int
			wantBatch       int
			wantCloseLaunch bool
		}{
			{name: "clean raw zero closes launching", cfg: makeCfg(3, 10), workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_RUNNING)}, wantSuggests: 1, wantCloseLaunch: true},
			{name: "no parallel capacity does not close launching", cfg: makeCfg(2, 10), workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_SCHEDULING)},
			{name: "SuggestTrials Unavailable retries without closing", cfg: makeCfg(3, 10), suggestErr: status.Error(codes.Unavailable, "down"), wantErr: true, wantSuggests: 1},
			{name: "SuggestTrials Internal retries without closing", cfg: makeCfg(3, 10), suggestErr: status.Error(codes.Internal, "err"), wantErr: true, wantSuggests: 1},
			{name: "all-duplicate suggestions skip batch without closing", cfg: makeCfg(3, 10), workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_RUNNING)}, suggestions: []study.TrialSuggestion{{TrialID: "t-1"}, {TrialID: ""}}, wantSuggests: 1},
			{name: "batch reaching budget closes launching immediately", cfg: makeCfg(3, 3), workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED)}, suggestions: []study.TrialSuggestion{{TrialID: "t-2"}, {TrialID: "t-3"}}, wantSuggests: 1, wantBatch: 1, wantCloseLaunch: true},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reader := &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, tc.cfg), workUnits: tc.workUnits}
				engine := &fakeStudyEngine{suggestions: tc.suggestions, suggestErr: tc.suggestErr}
				reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
				delay, err := reconcile(context.Background(), 42)
				if (err != nil) != tc.wantErr || delay != defaultReconcileTickDelay {
					t.Fatalf("reconcile() = (%v, %v), wantErr=%v delay=%v", delay, err, tc.wantErr, defaultReconcileTickDelay)
				}
				wantClosed := 0
				if tc.wantCloseLaunch {
					wantClosed = 1
				}
				if len(engine.suggestCalls) != tc.wantSuggests || len(reader.batchReqs) != tc.wantBatch || len(reader.updateLaunchCalls) != wantClosed {
					t.Fatalf("suggest=%d batch=%d close=%d, want %d/%d/%d", len(engine.suggestCalls), len(reader.batchReqs), len(reader.updateLaunchCalls), tc.wantSuggests, tc.wantBatch, wantClosed)
				}
			})
		}
	})

	t.Run("paginated counts (>100 WUs through essclient.Client) sum accurately against persisted clamped max_trial_budget", func(t *testing.T) {
		t.Parallel()
		const existingCount = 125
		wus := make([]*spb.WorkUnit, existingCount)
		terminal := make(map[string]bool, existingCount)
		for i := range existingCount {
			st := spb.WorkUnitStatus_COMPLETED
			if i == existingCount-1 {
				st = spb.WorkUnitStatus_RUNNING
			} else {
				terminal[fmt.Sprintf("t-%d", i+1)] = true
			}
			wus[i] = makeTrialWU(fmt.Sprintf("t-%d", i+1), st)
		}
		cfg := experimenttest.StudyConfig()
		cfg.MaxParallelTrials, cfg.MaxTrialBudget = 10, 127

		essSrv := &paginatedESSServer{exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg), workUnits: wus}
		addr := startGRPCServer(t, func(s *grpc.Server) { spb.RegisterExperimentStateServiceServer(s, essSrv) })
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatalf("grpc.NewClient() = %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		client, err := essclient.NewWithClient(spb.NewExperimentStateServiceClient(conn))
		if err != nil {
			t.Fatalf("essclient.NewWithClient() = %v", err)
		}

		engine := &fakeStudyEngine{terminalTrialIDs: terminal, suggestions: []study.TrialSuggestion{{TrialID: "t-126"}, {TrialID: "t-127"}}}
		reconcile, _ := NewESSReconciler(client, engine, redisclient.NewFakeClient(), defaultTestMetrics())
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay {
			t.Fatalf("reconcile() = (%v, %v), want (10s, nil)", delay, err)
		}
		if essSrv.listPageCalls != 2 || len(engine.suggestCalls) != 1 || engine.suggestCalls[0].count != 2 || engine.suggestCalls[0].clientID != "study-42-trial-125" {
			t.Fatalf("pages=%d suggestCalls=%+v, want 2 pages and count=2 clientID=study-42-trial-125", essSrv.listPageCalls, engine.suggestCalls)
		}
		if len(essSrv.batchCreateReqs) != 1 || len(essSrv.batchCreateReqs[0].GetRequests()) != 2 || len(essSrv.updateLaunchReqs) != 1 || essSrv.updateLaunchReqs[0].GetLaunchState() != spb.ExperimentStatus_COMPLETED {
			t.Fatalf("batch=%d updateLaunch=%+v, want 1 batch of 2 and single COMPLETED", len(essSrv.batchCreateReqs), essSrv.updateLaunchReqs)
		}
	})

	t.Run("decision B1a: effectiveTrialBudget caps finite discrete GRID_SEARCH safely and leaves DOUBLE/large ranges at budget", func(t *testing.T) {
		t.Parallel()
		cat := func(vals ...string) *spb.ParameterSpec {
			return &spb.ParameterSpec{ParameterId: "cat", ParameterValueSpec: &spb.ParameterSpec_CategoricalValueSpec{CategoricalValueSpec: &spb.CategoricalValueSpec{Values: vals}}}
		}
		disc := func(vals ...float64) *spb.ParameterSpec {
			return &spb.ParameterSpec{ParameterId: "disc", ParameterValueSpec: &spb.ParameterSpec_DiscreteValueSpec{DiscreteValueSpec: &spb.DiscreteValueSpec{Values: vals}}}
		}
		intRange := func(minVal, maxVal int64) *spb.ParameterSpec {
			return &spb.ParameterSpec{ParameterId: "intp", ParameterValueSpec: &spb.ParameterSpec_IntegerValueSpec{IntegerValueSpec: &spb.IntegerValueSpec{MinValue: minVal, MaxValue: maxVal}}}
		}
		dblRange := func(minVal, maxVal float64) *spb.ParameterSpec {
			return &spb.ParameterSpec{ParameterId: "dblp", ParameterValueSpec: &spb.ParameterSpec_DoubleValueSpec{DoubleValueSpec: &spb.DoubleValueSpec{MinValue: minVal, MaxValue: maxVal}}}
		}

		tests := []struct {
			name   string
			alg    string
			budget int32
			params []*spb.ParameterSpec
			want   int
		}{
			{name: "discrete finite grid smaller than budget", alg: "GRID_SEARCH", budget: 50, params: []*spb.ParameterSpec{cat("a", "b"), disc(0.1, 0.5), intRange(-1, 0)}, want: 8},
			{name: "discrete finite grid equal to budget", alg: "GRID_SEARCH", budget: 6, params: []*spb.ParameterSpec{cat("a", "b"), intRange(1, 3)}, want: 6},
			{name: "discrete finite grid larger than budget", alg: "GRID_SEARCH", budget: 5, params: []*spb.ParameterSpec{cat("a", "b", "c"), intRange(1, 3)}, want: 5},
			{name: "fixed integer parameter has cardinality 1", alg: "GRID_SEARCH", budget: 10, params: []*spb.ParameterSpec{cat("a", "b", "c"), intRange(5, 5)}, want: 3},
			{name: "GRID_SEARCH with DOUBLE uses max_trial_budget", alg: "GRID_SEARCH", budget: 50, params: []*spb.ParameterSpec{cat("a", "b"), dblRange(0, 1)}, want: 50},
			{name: "overflow-safe full int64 range clamps to budget", alg: "GRID_SEARCH", budget: 100, params: []*spb.ParameterSpec{intRange(math.MinInt64, math.MaxInt64)}, want: 100},
			{name: "overflow-safe multi-param product clamps to budget", alg: "GRID_SEARCH", budget: 1_000_000, params: []*spb.ParameterSpec{intRange(0, 1<<30), intRange(0, 1<<30)}, want: 1_000_000},
			{name: "RANDOM_SEARCH ignores discrete grid size", alg: "RANDOM_SEARCH", budget: 50, params: []*spb.ParameterSpec{cat("a", "b"), intRange(0, 1)}, want: 50},
			{name: "non-positive budget returns 0", alg: "GRID_SEARCH", budget: 0, params: []*spb.ParameterSpec{cat("a")}, want: 0},
			{name: "nil parameter falls back to budget", alg: "GRID_SEARCH", budget: 20, params: []*spb.ParameterSpec{nil}, want: 20},
			{name: "inverted integer range falls back to budget", alg: "GRID_SEARCH", budget: 20, params: []*spb.ParameterSpec{intRange(5, 1)}, want: 20},
			{name: "empty parameters falls back to budget", alg: "GRID_SEARCH", budget: 20, want: 20},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := effectiveTrialBudget(&spb.StudyConfig{Algorithm: tc.alg, MaxTrialBudget: tc.budget, Parameters: tc.params}); got != tc.want {
					t.Errorf("effectiveTrialBudget() = %d, want %d", got, tc.want)
				}
			})
		}

		// End-to-end reconciler check: 8-point finite discrete GRID_SEARCH with budget=50 and 5 existing WUs
		// requests exact partial final batch of 3 and closes launching immediately upon creating 3 WUs.
		gridCfg := experimenttest.StudyConfig()
		gridCfg.Algorithm, gridCfg.MaxTrialBudget, gridCfg.MaxParallelTrials = "GRID_SEARCH", 50, 5
		gridCfg.Parameters = []*spb.ParameterSpec{cat("a", "b"), disc(0.1, 0.5), intRange(0, 1)}
		reader := &fakeExperimentReader{
			exp:       studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, gridCfg),
			workUnits: makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_RUNNING),
		}
		engine := &fakeStudyEngine{
			terminalTrialIDs: map[string]bool{"existing-1": true, "existing-2": true, "existing-3": true, "existing-4": true},
			suggestions:      []study.TrialSuggestion{{TrialID: "t-6"}, {TrialID: "t-7"}, {TrialID: "t-8"}},
		}
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay {
			t.Fatalf("reconcile(finite grid) = (%v, %v), want (10s, nil)", delay, err)
		}
		if len(engine.suggestCalls) != 1 || engine.suggestCalls[0].count != 3 || len(reader.updateLaunchCalls) != 1 || reader.updateLaunchCalls[0] != spb.ExperimentStatus_COMPLETED {
			t.Fatalf("suggest=%+v updateLaunch=%+v, want count=3 and single COMPLETED", engine.suggestCalls, reader.updateLaunchCalls)
		}
	})
}

func TestESSReconciler_RecordStudyReconcileHeartbeat(t *testing.T) {
	t.Run("invoked after trial dispatch in strict order", func(t *testing.T) {
		var order []string
		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget, cfg.MaxParallelTrials = 5, 2
		reader := &fakeExperimentReader{
			exp: studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg),
			batchFn: func(context.Context, *spb.BatchCreateWorkUnitsRequest) (*spb.BatchCreateWorkUnitsResponse, error) {
				order = append(order, "batch_create")
				return &spb.BatchCreateWorkUnitsResponse{}, nil
			},
			heartbeatFn: func(ctx context.Context, name string) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Errorf("heartbeat ctx missing deadline")
				}
				order = append(order, "heartbeat:"+name)
				return nil
			},
		}
		engine := &fakeStudyEngine{
			suggestions: []study.TrialSuggestion{{TrialID: "t-1"}},
		}
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())

		delay, err := reconcile(context.Background(), 42)
		if err != nil || delay != defaultReconcileTickDelay {
			t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
		}
		wantOrder := []string{"batch_create", "heartbeat:experiments/42"}
		if diff := cmp.Diff(wantOrder, order); diff != "" {
			t.Errorf("call order mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("invoked on healthy no-op and drain ticks", func(t *testing.T) {
		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget, cfg.MaxParallelTrials = 5, 1
		tests := []struct {
			name        string
			exp         *spb.Experiment
			workUnits   []*spb.WorkUnit
			suggestions []study.TrialSuggestion
		}{
			{
				name:      "count <= 0 at max parallel trials",
				exp:       studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg),
				workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_RUNNING)},
			},
			{
				name:      "drain phase ACTIVE with COMPLETED launch",
				exp:       studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg),
				workUnits: []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_RUNNING)},
			},
			{
				name:        "all suggestions already materialized (len(reqs)==0)",
				exp:         studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg),
				workUnits:   []*spb.WorkUnit{makeTrialWU("t-1", spb.WorkUnitStatus_COMPLETED)},
				suggestions: []study.TrialSuggestion{{TrialID: "t-1"}},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				reader := &fakeExperimentReader{exp: tc.exp, workUnits: tc.workUnits}
				engine := &fakeStudyEngine{
					terminalTrialIDs: map[string]bool{"t-1": true},
					suggestions:      tc.suggestions,
				}
				reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())

				delay, err := reconcile(context.Background(), 42)
				if err != nil || delay != defaultReconcileTickDelay {
					t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
				}
				if diff := cmp.Diff([]string{"experiments/42"}, reader.heartbeatCalls); diff != "" {
					t.Errorf("heartbeatCalls mismatch (-want +got):\n%s", diff)
				}
			})
		}
	})

	t.Run("skipped on errors invalid config not found non-study and terminal ticks", func(t *testing.T) {
		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget, cfg.MaxParallelTrials = 5, 2
		activeStudy := studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg)
		fiveRunning := makeWorkUnitsWithStates(spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_RUNNING, spb.WorkUnitStatus_RUNNING)
		fiveCompleted := makeWorkUnitsWithStates(spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED, spb.WorkUnitStatus_COMPLETED)
		inactiveFinalizing := &spb.Experiment{
			Name: "experiments/42", ExperimentType: spb.Experiment_STUDY,
			Status: &spb.ExperimentStatus{ActiveState: spb.ExperimentStatus_INACTIVE, LaunchState: spb.ExperimentStatus_COMPLETED, StudyFinalizationPending: true},
		}
		essDown := status.Error(codes.Unavailable, "ess down")
		vizDown := status.Error(codes.Unavailable, "vizier down")
		tests := []struct {
			name   string
			reader *fakeExperimentReader
			engine *fakeStudyEngine
		}{
			{"NotFound", &fakeExperimentReader{err: status.Error(codes.NotFound, "missing")}, &fakeStudyEngine{}},
			{"GetExperiment error", &fakeExperimentReader{err: essDown}, &fakeStudyEngine{}},
			{"non-STUDY", &fakeExperimentReader{exp: &spb.Experiment{Name: "experiments/42", ExperimentType: spb.Experiment_STANDARD}}, &fakeStudyEngine{}},
			{"terminal finalized", &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, false, cfg)}, &fakeStudyEngine{}},
			{"inactive completes finalization", &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfg)}, &fakeStudyEngine{}},
			{"ErrInvalidStudyConfig", &fakeExperimentReader{exp: activeStudy}, &fakeStudyEngine{err: fmt.Errorf("%w: bad param", study.ErrInvalidStudyConfig)}},
			{"CreateStudy error", &fakeExperimentReader{exp: activeStudy}, &fakeStudyEngine{err: vizDown}},
			{"ListWorkUnits error", &fakeExperimentReader{exp: activeStudy, listErr: essDown}, &fakeStudyEngine{}},
			{"SuggestTrials error", &fakeExperimentReader{exp: activeStudy}, &fakeStudyEngine{suggestErr: vizDown}},
			{"BatchCreateWorkUnits error", &fakeExperimentReader{exp: activeStudy, batchErr: essDown}, &fakeStudyEngine{suggestions: []study.TrialSuggestion{{TrialID: "t-1"}}}},
			{"UpdateExperimentLaunchState error", &fakeExperimentReader{exp: activeStudy, workUnits: fiveRunning, updateLaunchErr: essDown}, &fakeStudyEngine{}},
			{"closeLaunch immediately finalizes", &fakeExperimentReader{exp: activeStudy, workUnits: fiveCompleted, updateLaunchResp: inactiveFinalizing}, &fakeStudyEngine{terminalTrialIDs: map[string]bool{"existing-1": true, "existing-2": true, "existing-3": true, "existing-4": true, "existing-5": true}}},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				reconcile, _ := NewESSReconciler(tc.reader, tc.engine, redisclient.NewFakeClient(), defaultTestMetrics())
				_, _ = reconcile(context.Background(), 42)
				if len(tc.reader.heartbeatCalls) != 0 {
					t.Errorf("heartbeatCalls = %v, want empty", tc.reader.heartbeatCalls)
				}
			})
		}
	})

	t.Run("heartbeat failure logs WARN and still returns scheduled nextTick", func(t *testing.T) {
		var logBuf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prev) })

		cfg := experimenttest.StudyConfig()
		cfg.MaxTrialBudget, cfg.MaxParallelTrials = 5, 2
		reader := &fakeExperimentReader{
			exp:          studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg),
			heartbeatErr: status.Error(codes.Unavailable, "ess transient"),
		}
		engine := &fakeStudyEngine{
			suggestions: []study.TrialSuggestion{{TrialID: "t-1"}},
		}
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), defaultTestMetrics())

		delay, err := reconcile(context.Background(), 42)
		if err != nil {
			t.Fatalf("reconcile() error = %v, want nil despite heartbeat error", err)
		}
		if delay != defaultReconcileTickDelay {
			t.Errorf("reconcile() delay = %v, want %v", delay, defaultReconcileTickDelay)
		}
		if len(reader.batchReqs) != 1 {
			t.Errorf("batchReqs = %d, want 1", len(reader.batchReqs))
		}
		if diff := cmp.Diff([]string{"experiments/42"}, reader.heartbeatCalls); diff != "" {
			t.Errorf("heartbeatCalls mismatch (-want +got):\n%s", diff)
		}
		logs := logBuf.String()
		if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "Failed to record study reconcile heartbeat") {
			t.Errorf("expected WARN log for heartbeat failure, got:\n%s", logs)
		}
	})
}

func TestESSReconciler_ObjectiveReporting(t *testing.T) {
	baseTime := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	const studyName = "owners/xmc/studies/study-42"

	completedWU := func(wid int64, trialID string, ct, sut *time.Time) *spb.WorkUnit {
		st := &spb.WorkUnitStatus{State: spb.WorkUnitStatus_COMPLETED}
		if sut != nil {
			st.StateUpdateTime = timestamppb.New(*sut)
		}
		exec := &spb.WorkUnitExecution{Status: st}
		if ct != nil {
			exec.CompleteTime = timestamppb.New(*ct)
		}
		return &spb.WorkUnit{Name: fmt.Sprintf("experiments/42/workUnits/%d", wid), TrialId: trialID, CurrentWorkUnitExecution: exec}
	}
	activeStudyCfg := func(maxP, maxB int32, goal spb.MetricSpec_GoalType, metricID string) *spb.Experiment {
		cfg := experimenttest.StudyConfig()
		cfg.MaxParallelTrials, cfg.MaxTrialBudget = maxP, maxB
		cfg.Metrics = []*spb.MetricSpec{{MetricId: metricID, Goal: goal}}
		return studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, cfg)
	}

	t.Run("boundaries, fallback timestamp, real zero, and goals", func(t *testing.T) {
		tests := []struct {
			name, metricID string
			goal           spb.MetricSpec_GoalType
			tsMode         int
			elapsed        time.Duration
			values         []metricsquery.WorkUnitMetricValue
			wantQ          int
			wantC          []study.CompleteTrialParams
			wantS          int32
		}{
			{"before 15s settle skips query and holds slot", "acc", spb.MetricSpec_MAXIMIZE, 0, objectiveSettleWindow - time.Nanosecond, []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.9, Step: 10}}, 0, nil, 0},
			{"exact 15s settle reports maximize objective", "acc", spb.MetricSpec_MAXIMIZE, 0, objectiveSettleWindow, []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.9, Step: 10}}, 1, []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", MetricID: "acc", Value: 0.9, Step: 10}}, 1},
			{"minimize goal reports real 0.0 distinct from missing", "loss", spb.MetricSpec_MINIMIZE, 0, 30 * time.Second, []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.0, Step: 5}}, 1, []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", MetricID: "loss", Value: 0.0, Step: 5}}, 1},
			{"missing metric before 5m stays awaiting", "acc", spb.MetricSpec_MAXIMIZE, 0, objectiveMissingDeadline - time.Nanosecond, nil, 1, nil, 0},
			{"missing metric at exact 5m reports infeasible", "acc", spb.MetricSpec_MAXIMIZE, 0, objectiveMissingDeadline, nil, 1, []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", Infeasible: true, InfeasibleReason: infeasibleReasonNoMetric}}, 1},
			{"missing complete_time falls back to state_update_time", "loss", spb.MetricSpec_MINIMIZE, 1, objectiveMissingDeadline, nil, 1, []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", Infeasible: true, InfeasibleReason: infeasibleReasonNoMetric}}, 1},
			{"missing both timestamps reports infeasible when metric absent", "acc", spb.MetricSpec_MAXIMIZE, 2, 0, nil, 1, []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", Infeasible: true, InfeasibleReason: infeasibleReasonNoMetric}}, 1},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var ct, sut *time.Time
				if tc.tsMode == 0 {
					ct = &baseTime
				} else if tc.tsMode == 1 {
					sut = &baseTime
				}
				reader := &fakeExperimentReader{exp: activeStudyCfg(1, 5, tc.goal, tc.metricID), workUnits: []*spb.WorkUnit{completedWU(1, "t-1", ct, sut)}}
				engine := &fakeStudyEngine{suggestions: []study.TrialSuggestion{{TrialID: "t-2"}}}
				metrics := &fakeObjectiveMetricsReader{values: tc.values}
				reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), metrics, WithClock(func() time.Time { return baseTime.Add(tc.elapsed) }))
				if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay {
					t.Fatalf("reconcile() = (%v, %v), want (%v, nil)", delay, err, defaultReconcileTickDelay)
				}
				var gotS int32
				if len(engine.suggestCalls) > 0 {
					gotS = engine.suggestCalls[0].count
				}
				if metrics.calls != tc.wantQ || gotS != tc.wantS || cmp.Diff(tc.wantC, engine.completeCalls) != "" {
					t.Errorf("calls=%d/%d suggest=%d/%d completes=%v want=%v", metrics.calls, tc.wantQ, gotS, tc.wantS, engine.completeCalls, tc.wantC)
				}
			})
		}
	})
	recordTerminal := func(e *fakeStudyEngine) {
		e.terminalTrialIDs = map[string]bool{}
		e.completeFn = func(_ context.Context, p study.CompleteTrialParams) error {
			e.terminalTrialIDs[p.TrialID] = true
			return nil
		}
	}
	t.Run("late arrival, single batched query, and parallelism cap while awaiting", func(t *testing.T) {
		now := baseTime.Add(30 * time.Second)
		reader := &fakeExperimentReader{exp: activeStudyCfg(2, 5, spb.MetricSpec_MAXIMIZE, "acc"), workUnits: []*spb.WorkUnit{completedWU(1, "t-1", &baseTime, nil), completedWU(2, "t-2", &baseTime, nil)}}
		engine, metrics := &fakeStudyEngine{suggestions: []study.TrialSuggestion{{TrialID: "t-3"}}}, &fakeObjectiveMetricsReader{}
		recordTerminal(engine)
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), metrics, WithClock(func() time.Time { return now }))
		if _, err := reconcile(context.Background(), 42); err != nil || metrics.calls != 1 || len(engine.completeCalls) != 0 || len(engine.suggestCalls) != 0 {
			t.Fatalf("tick 1: err=%v calls=%d completes=%v suggests=%v", err, metrics.calls, engine.completeCalls, engine.suggestCalls)
		}
		now, metrics.values = baseTime.Add(2*time.Minute), []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.82, Step: 12}}
		if _, err := reconcile(context.Background(), 42); err != nil || metrics.calls != 2 || len(engine.suggestCalls) != 1 || engine.suggestCalls[0].count != 1 {
			t.Fatalf("tick 2: err=%v calls=%d suggests=%+v", err, metrics.calls, engine.suggestCalls)
		}
		if diff := cmp.Diff([]study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-1", MetricID: "acc", Value: 0.82, Step: 12}}, engine.completeCalls); diff != "" {
			t.Fatalf("tick 2 completeCalls mismatch (-want +got):\n%s", diff)
		}
	})
	t.Run("ClickHouse outage and recovery", func(t *testing.T) {
		beforeErrs := testutil.ToFloat64(objectiveQueryErrorsTotal)
		reader := &fakeExperimentReader{exp: activeStudyCfg(4, 10, spb.MetricSpec_MAXIMIZE, "acc"), workUnits: []*spb.WorkUnit{completedWU(1, "t-comp", &baseTime, nil), makeTrialWU("t-fail", spb.WorkUnitStatus_FAILED), makeTrialWU("t-stop", spb.WorkUnitStatus_STOPPED)}}
		engine, metrics := &fakeStudyEngine{suggestions: []study.TrialSuggestion{{TrialID: "t-next"}}}, &fakeObjectiveMetricsReader{err: errors.New("clickhouse unreachable")}
		recordTerminal(engine)
		reconcile, _ := NewESSReconciler(reader, engine, redisclient.NewFakeClient(), metrics, WithClock(func() time.Time { return baseTime.Add(10 * time.Minute) }))
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay || testutil.ToFloat64(objectiveQueryErrorsTotal)-beforeErrs != 1 {
			t.Fatalf("outage tick = (%v, %v), counter delta = %v", delay, err, testutil.ToFloat64(objectiveQueryErrorsTotal)-beforeErrs)
		}
		wantOutage := []study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-fail", Infeasible: true, InfeasibleReason: "work unit failed"}, {StudyName: studyName, TrialID: "t-stop", Infeasible: true, InfeasibleReason: "work unit stopped"}}
		if diff := cmp.Diff(wantOutage, engine.completeCalls); diff != "" || len(engine.suggestCalls) != 0 || len(reader.batchReqs) != 0 {
			t.Fatalf("outage mismatch diff=%s suggest=%v batch=%v", diff, engine.suggestCalls, reader.batchReqs)
		}
		metrics.err, metrics.values, engine.completeCalls = nil, []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.94, Step: 30}}, nil
		if _, err := reconcile(context.Background(), 42); err != nil || len(engine.suggestCalls) != 1 || len(reader.batchReqs) != 1 {
			t.Fatalf("recovery err=%v suggest=%d batch=%d", err, len(engine.suggestCalls), len(reader.batchReqs))
		}
		if diff := cmp.Diff([]study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-comp", MetricID: "acc", Value: 0.94, Step: 30}}, engine.completeCalls); diff != "" {
			t.Fatalf("recovery mismatch (-want +got):\n%s", diff)
		}
	})
	t.Run("finalize waits while last trial awaits objective after INACTIVE", func(t *testing.T) {
		now, sched := baseTime.Add(5*time.Second), redisclient.NewFakeClient()
		reader := &fakeExperimentReader{exp: studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, nil), workUnits: []*spb.WorkUnit{completedWU(1, "t-last", &baseTime, nil)}}
		engine, metrics := &fakeStudyEngine{}, &fakeObjectiveMetricsReader{}
		reconcile, _ := NewESSReconciler(reader, engine, sched, metrics, WithClock(func() time.Time { return now }))
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay || metrics.calls != 0 || len(reader.completeFinalCalls) != 0 {
			t.Fatalf("tick 1: delay=%v err=%v calls=%d fin=%v", delay, err, metrics.calls, reader.completeFinalCalls)
		}
		now = baseTime.Add(30 * time.Second)
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != defaultReconcileTickDelay || metrics.calls != 1 || len(reader.completeFinalCalls) != 0 {
			t.Fatalf("tick 2: delay=%v err=%v calls=%d fin=%v", delay, err, metrics.calls, reader.completeFinalCalls)
		}
		now, metrics.values = baseTime.Add(45*time.Second), []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.77, Step: 8}}
		if delay, err := reconcile(context.Background(), 42); err != nil || delay != 0 || sched.DelayedMessages["42"].Data != "" {
			t.Fatalf("tick 3: delay=%v err=%v delayed=%v", delay, err, sched.DelayedMessages)
		}
		if diff := cmp.Diff([]study.CompleteTrialParams{{StudyName: studyName, TrialID: "t-last", MetricID: "accuracy", Value: 0.77, Step: 8}}, engine.completeCalls); diff != "" || cmp.Diff([]string{"experiments/42"}, reader.completeFinalCalls) != "" {
			t.Fatalf("tick 3 mismatch completes=%v fin=%v", engine.completeCalls, reader.completeFinalCalls)
		}
	})
}

type simStreamMessage struct {
	data           string
	failedAttempts int
}

type simDelayedEntry struct {
	data string
	due  time.Time
}

// simTickQueue models Redis stream waiting entries, delayed ZSET with first-wins dedup,
// promoteDelayedScript (deleting the dedup key on promotion), and ConsumerClient.handleResult.
type simTickQueue struct {
	now     time.Time
	stream  []simStreamMessage
	delayed map[string]simDelayedEntry
	dlq     []simStreamMessage
}

func newSimTickQueue(start time.Time, initialPayload string) *simTickQueue {
	return &simTickQueue{
		now:     start,
		stream:  []simStreamMessage{{data: initialPayload}},
		delayed: make(map[string]simDelayedEntry),
	}
}

func (q *simTickQueue) AddDelayedMessage(_ context.Context, data string, delay time.Duration, dedupKey string) (bool, error) {
	if _, exists := q.delayed[dedupKey]; exists {
		return false, nil
	}
	q.delayed[dedupKey] = simDelayedEntry{data: data, due: q.now.Add(delay)}
	return true, nil
}

func (q *simTickQueue) PostponeDelayedMessage(_ context.Context, data string, minDelay time.Duration, dedupKey string) (bool, error) {
	due := q.now.Add(minDelay)
	cur, exists := q.delayed[dedupKey]
	if !exists {
		q.delayed[dedupKey] = simDelayedEntry{data: data, due: due}
		return true, nil
	}
	if cur.due.Before(due) {
		cur.due = due
		q.delayed[dedupKey] = cur
		return true, nil
	}
	return false, nil
}

func (q *simTickQueue) CancelDelayedMessage(_ context.Context, dedupKey string) (bool, error) {
	if _, exists := q.delayed[dedupKey]; !exists {
		return false, nil
	}
	delete(q.delayed, dedupKey)
	return true, nil
}

func (q *simTickQueue) promoteDue() {
	for k, entry := range q.delayed {
		if !entry.due.After(q.now) {
			q.stream = append(q.stream, simStreamMessage{data: entry.data})
			delete(q.delayed, k)
		}
	}
}

func (q *simTickQueue) advance(d time.Duration) {
	q.now = q.now.Add(d)
	q.promoteDue()
}

func (q *simTickQueue) advanceToNextDue() bool {
	var earliest time.Time
	for _, entry := range q.delayed {
		if earliest.IsZero() || entry.due.Before(earliest) {
			earliest = entry.due
		}
	}
	if earliest.IsZero() {
		return false
	}
	if earliest.After(q.now) {
		q.now = earliest
	}
	q.promoteDue()
	return true
}

func (q *simTickQueue) pop() (simStreamMessage, bool) {
	if len(q.stream) == 0 {
		return simStreamMessage{}, false
	}
	msg := q.stream[0]
	q.stream = q.stream[1:]
	return msg, true
}

func (q *simTickQueue) settle(msg simStreamMessage, res redisclient.TaskResult) {
	if res.WasRunSuccessful {
		return
	}
	msg.failedAttempts++
	if res.ShouldBeRetried && msg.failedAttempts <= constants.RedisMaxRetries {
		q.stream = append(q.stream, msg)
		return
	}
	q.dlq = append(q.dlq, msg)
}

func TestHandleTask_AlwaysFailingStudyBoundsWaitingTicks(t *testing.T) {
	activeStudy := studyExperiment(spb.ExperimentStatus_ACTIVE, spb.ExperimentStatus_LAUNCHING, false, experimenttest.StudyConfig())

	tests := []struct {
		name         string
		essErr       error
		engineErr    error
		tickDuration time.Duration
	}{
		{
			name:         "fast failing ticks under 10s",
			engineErr:    status.Error(codes.Unavailable, "vizier unavailable"),
			tickDuration: time.Second,
		},
		{
			name:         "slow failing ticks longer than 10s promote mid-reconcile",
			engineErr:    context.DeadlineExceeded,
			tickDuration: 60 * time.Second,
		},
		{
			name:         "GetExperiment always failing uses 30s fallback",
			essErr:       status.Error(codes.Unavailable, "ess unavailable"),
			tickDuration: 2 * time.Second,
		},
	}

	const cycles = 20
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			q := newSimTickQueue(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), `{"experiment":"experiments/42"}`)
			reader := &fakeExperimentReader{exp: activeStudy, err: tc.essErr}
			engine := &fakeStudyEngine{
				err: tc.engineErr,
				onCreate: func() {
					// Simulate elapsed time while holding the lease (including promoter firing past 10s).
					q.advance(tc.tickDuration)
				},
			}
			reconcile, err := NewESSReconciler(reader, engine, q, defaultTestMetrics())
			if err != nil {
				t.Fatalf("NewESSReconciler() error = %v", err)
			}
			h, err := NewHandler(HandlerParams{
				Locker:    &fakeLocker{lease: &fakeLease{}},
				Reconcile: reconcile,
				Scheduler: q,
			})
			if err != nil {
				t.Fatalf("NewHandler() error = %v", err)
			}

			before := snapshotOutcomes()
			maxWaiting := len(q.stream)
			for i := range cycles {
				if len(q.stream) == 0 && !q.advanceToNextDue() {
					t.Fatalf("cycle %d: study stalled with no stream or delayed tick", i+1)
				}
				if len(q.stream) > maxWaiting {
					maxWaiting = len(q.stream)
				}
				msg, ok := q.pop()
				if !ok {
					t.Fatalf("cycle %d: expected waiting tick in stream", i+1)
				}
				if tc.essErr != nil {
					q.advance(tc.tickDuration)
				}
				res := h.HandleTask(context.Background(), "worker-1", msg.data)
				q.settle(msg, res)
				if len(q.stream) > maxWaiting {
					maxWaiting = len(q.stream)
				}
				if len(q.delayed) > 1 {
					t.Fatalf("cycle %d: delayed queue len = %d, want <= 1", i+1, len(q.delayed))
				}
			}

			if maxWaiting > 1 {
				t.Errorf("max waiting ticks in stream over %d cycles = %d, want <= 1", cycles, maxWaiting)
			}
			if len(q.dlq) != 0 {
				t.Errorf("DLQ len = %d, want 0", len(q.dlq))
			}
			if diff := cmp.Diff(map[string]float64{outcomeRetryError: cycles}, diffOutcomes(before)); diff != "" {
				t.Errorf("metric deltas mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFinalizeStudyResult(t *testing.T) {
	baseTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	settledAt := baseTime.Add(-time.Minute)
	wu := func(wid int64, trialID string, st spb.WorkUnitStatus_WorkUnitState) *spb.WorkUnit {
		return &spb.WorkUnit{
			Name:    fmt.Sprintf("experiments/42/workUnits/%d", wid),
			TrialId: trialID,
			CurrentWorkUnitExecution: &spb.WorkUnitExecution{
				Status:       &spb.WorkUnitStatus{State: st, StateUpdateTime: timestamppb.New(settledAt)},
				CompleteTime: timestamppb.New(settledAt),
			},
		}
	}
	cfgForGoal := func(goal spb.MetricSpec_GoalType) *spb.StudyConfig {
		return &spb.StudyConfig{Metrics: []*spb.MetricSpec{{MetricId: "obj", Goal: goal}}}
	}

	tests := []struct {
		name           string
		goal           spb.MetricSpec_GoalType
		workUnits      []*spb.WorkUnit
		terminalStates map[string]study.TrialState
		values         []metricsquery.WorkUnitMetricValue
		want           *spb.StudyResult
	}{
		{
			name:           "maximize picks highest objective",
			goal:           spb.MetricSpec_MAXIMIZE,
			workUnits:      []*spb.WorkUnit{wu(1, "t1", spb.WorkUnitStatus_COMPLETED), wu(2, "t2", spb.WorkUnitStatus_COMPLETED)},
			terminalStates: map[string]study.TrialState{"t1": study.TrialStateSucceeded, "t2": study.TrialStateSucceeded},
			values:         []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.4, Step: 2}, {WorkUnitID: 2, Value: 0.9, Step: 5}},
			want:           &spb.StudyResult{Outcome: spb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &spb.StudyResult_BestTrial{WorkUnit: "experiments/42/workUnits/2", TrialId: "t2", ObjectiveValue: 0.9, Step: 5}},
		},
		{
			name:           "minimize picks lowest including real zero",
			goal:           spb.MetricSpec_MINIMIZE,
			workUnits:      []*spb.WorkUnit{wu(1, "t1", spb.WorkUnitStatus_COMPLETED), wu(2, "t2", spb.WorkUnitStatus_COMPLETED)},
			terminalStates: map[string]study.TrialState{"t1": study.TrialStateSucceeded, "t2": study.TrialStateSucceeded},
			values:         []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.25, Step: 1}, {WorkUnitID: 2, Value: 0.0, Step: 3}},
			want:           &spb.StudyResult{Outcome: spb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &spb.StudyResult_BestTrial{WorkUnit: "experiments/42/workUnits/2", TrialId: "t2", ObjectiveValue: 0.0, Step: 3}},
		},
		{
			name:           "tie breaks to lowest work unit ID regardless of list order",
			goal:           spb.MetricSpec_MAXIMIZE,
			workUnits:      []*spb.WorkUnit{wu(5, "t5", spb.WorkUnitStatus_COMPLETED), wu(2, "t2", spb.WorkUnitStatus_COMPLETED)},
			terminalStates: map[string]study.TrialState{"t5": study.TrialStateSucceeded, "t2": study.TrialStateSucceeded},
			values:         []metricsquery.WorkUnitMetricValue{{WorkUnitID: 5, Value: 0.8, Step: 9}, {WorkUnitID: 2, Value: 0.8, Step: 4}},
			want:           &spb.StudyResult{Outcome: spb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &spb.StudyResult_BestTrial{WorkUnit: "experiments/42/workUnits/2", TrialId: "t2", ObjectiveValue: 0.8, Step: 4}},
		},
		{
			name:           "infeasible trial with late ClickHouse data and missing-metric trial cannot win",
			goal:           spb.MetricSpec_MAXIMIZE,
			workUnits:      []*spb.WorkUnit{wu(1, "t-infeas", spb.WorkUnitStatus_COMPLETED), wu(2, "t-nometer", spb.WorkUnitStatus_COMPLETED), wu(3, "t-ok", spb.WorkUnitStatus_COMPLETED)},
			terminalStates: map[string]study.TrialState{"t-infeas": study.TrialStateInfeasible, "t-nometer": study.TrialStateSucceeded, "t-ok": study.TrialStateSucceeded},
			values:         []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 99.0, Step: 1}, {WorkUnitID: 3, Value: 0.5, Step: 2}},
			want:           &spb.StudyResult{Outcome: spb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &spb.StudyResult_BestTrial{WorkUnit: "experiments/42/workUnits/3", TrialId: "t-ok", ObjectiveValue: 0.5, Step: 2}},
		},
		{
			name:           "no eligible trial when all infeasible or unmeasured",
			goal:           spb.MetricSpec_MAXIMIZE,
			workUnits:      []*spb.WorkUnit{wu(1, "t-fail", spb.WorkUnitStatus_FAILED), wu(2, "t-infeas", spb.WorkUnitStatus_COMPLETED), wu(3, "t-synth", spb.WorkUnitStatus_COMPLETED)},
			terminalStates: map[string]study.TrialState{"t-fail": study.TrialStateInfeasible, "t-infeas": study.TrialStateInfeasible, "t-synth": study.TrialStateSucceeded},
			values:         []metricsquery.WorkUnitMetricValue{{WorkUnitID: 2, Value: 10.0, Step: 1}},
			want:           &spb.StudyResult{Outcome: spb.StudyResult_NO_ELIGIBLE_TRIAL},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sched := redisclient.NewFakeClient()
			reader := &fakeExperimentReader{
				exp:       studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfgForGoal(tc.goal)),
				workUnits: tc.workUnits,
			}
			engine := &fakeStudyEngine{terminalTrialStates: tc.terminalStates}
			metrics := &fakeObjectiveMetricsReader{values: tc.values}
			reconcile, _ := NewESSReconciler(reader, engine, sched, metrics, WithClock(func() time.Time { return baseTime }))

			delay, err := reconcile(context.Background(), 42)
			if err != nil || delay != 0 {
				t.Fatalf("reconcile() = (%v, %v), want (0, nil)", delay, err)
			}
			if len(reader.completeFinalResults) != 1 {
				t.Fatalf("completeFinalResults = %v, want 1 call", reader.completeFinalResults)
			}
			if diff := cmp.Diff(tc.want, reader.completeFinalResults[0], protocmp.Transform()); diff != "" {
				t.Errorf("StudyResult mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("ClickHouse outage during finalize leaves pending true and retries", func(t *testing.T) {
		sched := redisclient.NewFakeClient()
		reader := &fakeExperimentReader{
			exp:       studyExperiment(spb.ExperimentStatus_INACTIVE, spb.ExperimentStatus_COMPLETED, true, cfgForGoal(spb.MetricSpec_MAXIMIZE)),
			workUnits: []*spb.WorkUnit{wu(1, "t1", spb.WorkUnitStatus_COMPLETED)},
		}
		engine := &fakeStudyEngine{terminalTrialStates: map[string]study.TrialState{"t1": study.TrialStateSucceeded}}
		metrics := &fakeObjectiveMetricsReader{err: errors.New("clickhouse unavailable")}
		reconcile, _ := NewESSReconciler(reader, engine, sched, metrics, WithClock(func() time.Time { return baseTime }))

		delay, err := reconcile(context.Background(), 42)
		if err != nil || delay != defaultReconcileTickDelay || len(reader.completeFinalCalls) != 0 {
			t.Fatalf("outage tick: delay=%v err=%v finalCalls=%v, want retry without finalizing", delay, err, reader.completeFinalCalls)
		}
		metrics.err, metrics.values = nil, []metricsquery.WorkUnitMetricValue{{WorkUnitID: 1, Value: 0.75, Step: 6}}
		delay, err = reconcile(context.Background(), 42)
		if err != nil || delay != 0 || len(reader.completeFinalResults) != 1 {
			t.Fatalf("recovery tick: delay=%v err=%v results=%v", delay, err, reader.completeFinalResults)
		}
		want := &spb.StudyResult{Outcome: spb.StudyResult_BEST_TRIAL_FOUND, BestTrial: &spb.StudyResult_BestTrial{WorkUnit: "experiments/42/workUnits/1", TrialId: "t1", ObjectiveValue: 0.75, Step: 6}}
		if diff := cmp.Diff(want, reader.completeFinalResults[0], protocmp.Transform()); diff != "" {
			t.Errorf("recovery StudyResult mismatch (-want +got):\n%s", diff)
		}
	})
}
