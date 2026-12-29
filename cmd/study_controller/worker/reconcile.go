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

//revive:disable:file-length-limit -- study worker reconciliation loop; to be split by phase

package worker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	spb "xmanager_cloud/api/protos/experiment"
	taskpb "xmanager_cloud/api/protos/task_queue"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/internal/storage/state"
	"xmanager_cloud/internal/validator"
	"xmanager_cloud/pkg/metricsquery"
	"xmanager_cloud/pkg/study"
)

const (
	defaultReconcileTickDelay  = 10 * time.Second
	fallbackReconcileTickDelay = 30 * time.Second
	scheduleTimeout            = 2 * time.Second
	heartbeatTimeout           = 5 * time.Second
	maxBatchCreateWorkUnits    = 500
	defaultAlgorithmBatchSize  = 1
	objectiveSettleWindow      = 15 * time.Second
	objectiveMissingDeadline   = 5 * time.Minute
	infeasibleReasonNoMetric   = "objective metric not reported"
)

var objectiveQueryErrorsTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "xmc_study_controller_objective_query_errors_total",
	Help: "Total number of ClickHouse trial objective metric query failures in the Study Controller.",
})

// ExperimentReader fetches experiments, lists or creates work units, and updates study lifecycle
// state in the Experiment State Server.
type ExperimentReader interface {
	GetExperiment(ctx context.Context, name string) (*spb.Experiment, error)
	ListWorkUnits(ctx context.Context, experimentName string) ([]*spb.WorkUnit, error)
	BatchCreateWorkUnits(ctx context.Context, req *spb.BatchCreateWorkUnitsRequest) (*spb.BatchCreateWorkUnitsResponse, error)
	UpdateExperimentLaunchState(ctx context.Context, name string, launchState spb.ExperimentStatus_LaunchState) (*spb.Experiment, error)
	CompleteStudyFinalization(ctx context.Context, name string, result *spb.StudyResult) (*spb.Experiment, error)
	RecordStudyReconcileHeartbeat(ctx context.Context, name string) error
}

// StudyReconcileScheduler schedules, postpones, and cancels delayed study reconcile ticks.
type StudyReconcileScheduler interface {
	AddDelayedMessage(ctx context.Context, data string, delay time.Duration, dedupKey string) (scheduled bool, err error)
	PostponeDelayedMessage(ctx context.Context, data string, minDelay time.Duration, dedupKey string) (scheduled bool, err error)
	CancelDelayedMessage(ctx context.Context, dedupKey string) (cancelled bool, err error)
}

// ObjectiveMetricsReader reads each work unit's latest finite objective metric for a study.
type ObjectiveMetricsReader interface {
	QueryLatestByWorkUnit(ctx context.Context, xid int64, metricName string) ([]metricsquery.WorkUnitMetricValue, error)
}

// ReconcilerOption configures optional study reconciler dependencies.
type ReconcilerOption func(*studyReconciler)

// WithClock overrides the clock used for objective settle windows and missing-metric deadlines.
func WithClock(now func() time.Time) ReconcilerOption {
	return func(r *studyReconciler) {
		if now != nil {
			r.now = now
		}
	}
}

type studyReconciler struct {
	reader    ExperimentReader
	engine    study.StudyEngine
	scheduler StudyReconcileScheduler
	metrics   ObjectiveMetricsReader
	now       func() time.Time
}

// NewESSReconciler returns a ReconcileFunc that re-reads each ticked experiment from ESS using
// reader, gates reconciliation on experiment_type == STUDY and active or pending-finalization
// state, schedules the next periodic reconcile tick, registers studies in engine, reports newly
// terminal trial work units, dispatches suggested trials up to effective budget, closes launching
// on budget or search-space exhaustion, and durably finalizes inactive studies.
func NewESSReconciler(reader ExperimentReader, engine study.StudyEngine, scheduler StudyReconcileScheduler, metrics ObjectiveMetricsReader, opts ...ReconcilerOption) (ReconcileFunc, error) {
	if reader == nil {
		return nil, errors.New("experiment reader must not be nil")
	}
	if engine == nil {
		return nil, errors.New("study engine must not be nil")
	}
	if scheduler == nil {
		return nil, errors.New("study reconcile scheduler must not be nil")
	}
	if metrics == nil {
		return nil, errors.New("objective metrics reader must not be nil")
	}
	r := &studyReconciler{reader: reader, engine: engine, scheduler: scheduler, metrics: metrics, now: time.Now}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r.reconcile, nil
}

func (r *studyReconciler) reconcile(ctx context.Context, xid int64) (time.Duration, error) {
	name := validator.ConstructExperimentName(xid)
	exp, err := r.reader.GetExperiment(ctx, name)
	if s, ok := status.FromError(err); ok && s.Code() == codes.NotFound {
		logging.Info(ctx, "Skipping study reconcile tick: experiment not found")
		return 0, nil
	}
	if err != nil {
		return fallbackReconcileTickDelay, fmt.Errorf("get experiment %s: %w", name, err)
	}
	if exp == nil {
		return fallbackReconcileTickDelay, fmt.Errorf("get experiment %s: received nil experiment", name)
	}
	if exp.GetExperimentType() != spb.Experiment_STUDY {
		logging.Info(ctx, "Skipping study reconcile tick: experiment is not a STUDY",
			"experiment_type", exp.GetExperimentType().String())
		return 0, nil
	}
	st := exp.GetStatus()
	isActive := st.GetActiveState() == spb.ExperimentStatus_ACTIVE
	if !isActive && !st.GetStudyFinalizationPending() {
		logging.Info(ctx, "Skipping study reconcile tick: study is not active",
			"active_state", st.GetActiveState().String(),
			"launch_state", st.GetLaunchState().String())
		return 0, nil
	}
	if err := scheduleReconcileTick(ctx, r.scheduler, name, xid, defaultReconcileTickDelay); err != nil {
		return defaultReconcileTickDelay, err
	}
	studyName, err := r.engine.CreateStudy(ctx, xid, exp.GetStudyConfig())
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	if !isActive {
		logging.Info(ctx, "Finalizing inactive study in Vizier",
			"vizier_study", studyName,
			"active_state", st.GetActiveState().String(),
			"launch_state", st.GetLaunchState().String())
		return r.finalize(ctx, name, studyName, xid, exp.GetStudyConfig())
	}
	logging.Info(ctx, "Registered active study in Vizier",
		"vizier_study", studyName,
		"launch_state", st.GetLaunchState().String(),
		"max_trial_budget", exp.GetStudyConfig().GetMaxTrialBudget())
	nextTick, err := r.reconcileActive(ctx, name, studyName, xid, st.GetLaunchState(), exp.GetStudyConfig())
	if err != nil {
		return nextTick, err
	}
	if nextTick > 0 {
		r.recordHeartbeat(ctx, name)
	}
	return nextTick, nil
}

func (r *studyReconciler) recordHeartbeat(ctx context.Context, name string) {
	hbCtx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	if err := r.reader.RecordStudyReconcileHeartbeat(hbCtx, name); err != nil {
		logging.Warn(ctx, "Failed to record study reconcile heartbeat", "error", err)
	}
}

func (r *studyReconciler) reconcileActive(
	ctx context.Context,
	name, studyName string,
	xid int64,
	launchState spb.ExperimentStatus_LaunchState,
	cfg *spb.StudyConfig,
) (time.Duration, error) {
	workUnits, err := r.reader.ListWorkUnits(ctx, name)
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	report, err := r.reportTerminalTrials(ctx, xid, studyName, cfg, workUnits)
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	if report.skipDispatch || launchState != spb.ExperimentStatus_LAUNCHING {
		return defaultReconcileTickDelay, nil
	}
	return r.dispatchTrials(ctx, name, studyName, xid, cfg, workUnits, report.awaiting)
}

func (r *studyReconciler) dispatchTrials(
	ctx context.Context,
	name, studyName string,
	xid int64,
	cfg *spb.StudyConfig,
	workUnits []*spb.WorkUnit,
	awaitingTrials int,
) (time.Duration, error) {
	totalTrials, activeTrials, existingTrialIDs := summarizeWorkUnits(workUnits)
	activeTrials += awaitingTrials
	effectiveBudget := effectiveTrialBudget(cfg)
	if totalTrials >= effectiveBudget {
		return r.closeLaunch(ctx, name, studyName, xid, cfg, awaitingTrials)
	}
	count := suggestionBatchSize(cfg, activeTrials, totalTrials, effectiveBudget)
	if count <= 0 {
		return defaultReconcileTickDelay, nil
	}
	clientID := fmt.Sprintf("study-%d-trial-%d", xid, totalTrials)
	suggestions, err := r.engine.SuggestTrials(ctx, studyName, int32(count), clientID)
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	if len(suggestions) == 0 {
		return r.closeLaunch(ctx, name, studyName, xid, cfg, awaitingTrials)
	}
	reqs := buildBatchWorkUnitRequests(name, cfg.GetTrialTemplate(), suggestions, existingTrialIDs)
	if len(reqs) == 0 {
		return defaultReconcileTickDelay, nil
	}
	if _, err := r.reader.BatchCreateWorkUnits(ctx, &spb.BatchCreateWorkUnitsRequest{
		Parent:   name,
		Requests: reqs,
	}); err != nil {
		return defaultReconcileTickDelay, err
	}
	if totalTrials+len(reqs) >= effectiveBudget {
		return r.closeLaunch(ctx, name, studyName, xid, cfg, awaitingTrials)
	}
	return defaultReconcileTickDelay, nil
}

func suggestionBatchSize(cfg *spb.StudyConfig, activeTrials, totalTrials, effectiveBudget int) int {
	maxBatch := maxBatchCreateWorkUnits
	if cfg.GetAlgorithm() == "DEFAULT" {
		maxBatch = defaultAlgorithmBatchSize
	}
	return min(int(cfg.GetMaxParallelTrials())-activeTrials, effectiveBudget-totalTrials, maxBatch)
}

func (r *studyReconciler) closeLaunch(
	ctx context.Context,
	name, studyName string,
	xid int64,
	cfg *spb.StudyConfig,
	awaitingTrials int,
) (time.Duration, error) {
	updatedExp, err := r.reader.UpdateExperimentLaunchState(ctx, name, spb.ExperimentStatus_COMPLETED)
	if err != nil {
		return defaultReconcileTickDelay, fmt.Errorf("update experiment launch state %s: %w", name, err)
	}
	if updatedExp == nil {
		return defaultReconcileTickDelay, fmt.Errorf("update experiment launch state %s: received nil experiment", name)
	}
	if updatedExp.GetStatus().GetActiveState() != spb.ExperimentStatus_ACTIVE && awaitingTrials == 0 {
		return r.finalize(ctx, name, studyName, xid, cfg)
	}
	return defaultReconcileTickDelay, nil
}

func (r *studyReconciler) finalize(
	ctx context.Context,
	name, studyName string,
	xid int64,
	cfg *spb.StudyConfig,
) (time.Duration, error) {
	workUnits, err := r.reader.ListWorkUnits(ctx, name)
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	report, err := r.reportTerminalTrials(ctx, xid, studyName, cfg, workUnits)
	if err != nil {
		return defaultReconcileTickDelay, err
	}
	if report.awaiting > 0 || report.skipDispatch {
		return defaultReconcileTickDelay, nil
	}
	objectives := report.objectives
	if objectives == nil && hasSucceededCompletedTrial(workUnits, report.terminalStates) {
		var failed bool
		if objectives, failed = r.queryTrialObjectives(ctx, xid, primaryMetricID(cfg)); failed {
			return defaultReconcileTickDelay, nil
		}
	}
	result := selectStudyResult(cfg, workUnits, report.terminalStates, objectives)
	if _, err := r.reader.CompleteStudyFinalization(ctx, name, result); err != nil {
		return defaultReconcileTickDelay, fmt.Errorf("complete study finalization %s: %w", name, err)
	}
	cancelReconcileTick(ctx, r.scheduler, xid)
	return 0, nil
}

func effectiveTrialBudget(cfg *spb.StudyConfig) int {
	budget := int(cfg.GetMaxTrialBudget())
	if budget <= 0 || cfg.GetAlgorithm() != "GRID_SEARCH" {
		return max(budget, 0)
	}
	params := cfg.GetParameters()
	if len(params) == 0 {
		return budget
	}
	limit := uint64(budget)
	gridSize := uint64(1)
	for _, p := range params {
		card, finite := finiteParamCardinality(p, limit)
		if !finite || card >= limit || gridSize > limit/card {
			return budget
		}
		gridSize *= card
		if gridSize >= limit {
			return budget
		}
	}
	return int(gridSize)
}

func finiteParamCardinality(p *spb.ParameterSpec, limit uint64) (uint64, bool) {
	if p == nil {
		return 0, false
	}
	switch v := p.GetParameterValueSpec().(type) {
	case *spb.ParameterSpec_CategoricalValueSpec:
		n := uint64(len(v.CategoricalValueSpec.GetValues()))
		return n, n > 0
	case *spb.ParameterSpec_DiscreteValueSpec:
		n := uint64(len(v.DiscreteValueSpec.GetValues()))
		return n, n > 0
	case *spb.ParameterSpec_IntegerValueSpec:
		spec := v.IntegerValueSpec
		if spec == nil || spec.GetMinValue() > spec.GetMaxValue() {
			return 0, false
		}
		diff := uint64(spec.GetMaxValue()) - uint64(spec.GetMinValue())
		if diff >= limit {
			return limit, true
		}
		return diff + 1, true
	default:
		return 0, false
	}
}

type trialReportAction uint8

const (
	trialActionSkip trialReportAction = iota
	trialActionAwaiting
	trialActionReport
)

type trialReportOutcome struct {
	awaiting       int
	skipDispatch   bool
	terminalStates map[string]study.TrialState
	objectives     map[int64]metricsquery.WorkUnitMetricValue
}

func (r *studyReconciler) reportTerminalTrials(ctx context.Context, xid int64, studyName string, cfg *spb.StudyConfig, workUnits []*spb.WorkUnit) (trialReportOutcome, error) {
	terminalInVizier, err := r.engine.ListTerminalTrialStates(ctx, studyName)
	if err != nil {
		return trialReportOutcome{}, err
	}
	if terminalInVizier == nil {
		terminalInVizier = make(map[string]study.TrialState)
	}
	now, metricID := r.now(), primaryMetricID(cfg)
	var objectives map[int64]metricsquery.WorkUnitMetricValue
	var skipDispatch bool
	if hasSettledCompletedTrial(workUnits, terminalInVizier, now) {
		objectives, skipDispatch = r.queryTrialObjectives(ctx, xid, metricID)
	}
	seenTrials := make(map[string]bool, len(workUnits))
	var awaiting int
	var errs []error
	for _, wu := range workUnits {
		trialID := wu.GetTrialId()
		if trialID == "" || terminalInVizier[trialID] != study.TrialStateUnspecified || seenTrials[trialID] {
			continue
		}
		seenTrials[trialID] = true
		params, action, resErr := resolveTrialCompletion(studyName, metricID, wu, now, objectives, skipDispatch)
		if resErr != nil {
			errs = append(errs, resErr)
		}
		if action == trialActionAwaiting {
			awaiting++
			continue
		}
		if action != trialActionReport {
			continue
		}
		if err := r.engine.CompleteTrial(ctx, params); err != nil {
			errs = append(errs, fmt.Errorf("complete trial %s: %w", params.TrialID, err))
			if wu.GetCurrentWorkUnitExecution().GetStatus().GetState() == spb.WorkUnitStatus_COMPLETED {
				awaiting++
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		terminalInVizier[params.TrialID] = reportedTrialState(params.Infeasible)
	}
	return trialReportOutcome{awaiting: awaiting, skipDispatch: skipDispatch, terminalStates: terminalInVizier, objectives: objectives}, errors.Join(errs...)
}

func reportedTrialState(infeasible bool) study.TrialState {
	if infeasible {
		return study.TrialStateInfeasible
	}
	return study.TrialStateSucceeded
}

func (r *studyReconciler) queryTrialObjectives(ctx context.Context, xid int64, metricID string) (map[int64]metricsquery.WorkUnitMetricValue, bool) {
	values, err := r.metrics.QueryLatestByWorkUnit(ctx, xid, metricID)
	if err != nil {
		objectiveQueryErrorsTotal.Inc()
		logging.Warn(ctx, "Failed to query trial objective metrics; skipping dispatch for this tick", "metric_id", metricID, "error", err)
		return nil, true
	}
	byWID := make(map[int64]metricsquery.WorkUnitMetricValue, len(values))
	for _, v := range values {
		byWID[v.WorkUnitID] = v
	}
	return byWID, false
}

func hasSettledCompletedTrial(workUnits []*spb.WorkUnit, terminalInVizier map[string]study.TrialState, now time.Time) bool {
	for _, wu := range workUnits {
		if wu == nil || wu.GetTrialId() == "" || wu.GetCurrentWorkUnitExecution().GetStatus().GetState() != spb.WorkUnitStatus_COMPLETED {
			continue
		}
		if _, terminal := terminalInVizier[wu.GetTrialId()]; terminal {
			continue
		}
		if completedAt, ok := workUnitCompletedAt(wu); !ok || now.Sub(completedAt) >= objectiveSettleWindow {
			return true
		}
	}
	return false
}

func hasSucceededCompletedTrial(workUnits []*spb.WorkUnit, terminalStates map[string]study.TrialState) bool {
	for _, wu := range workUnits {
		if wu != nil && wu.GetCurrentWorkUnitExecution().GetStatus().GetState() == spb.WorkUnitStatus_COMPLETED && terminalStates[wu.GetTrialId()] == study.TrialStateSucceeded {
			return true
		}
	}
	return false
}

func selectStudyResult(cfg *spb.StudyConfig, workUnits []*spb.WorkUnit, terminalStates map[string]study.TrialState, objectives map[int64]metricsquery.WorkUnitMetricValue) *spb.StudyResult {
	minimize := len(cfg.GetMetrics()) > 0 && cfg.GetMetrics()[0].GetGoal() == spb.MetricSpec_MINIMIZE
	var bestWID int64
	var bestWU *spb.WorkUnit
	var bestVal metricsquery.WorkUnitMetricValue
	for _, wu := range workUnits {
		if wu.GetCurrentWorkUnitExecution().GetStatus().GetState() != spb.WorkUnitStatus_COMPLETED || terminalStates[wu.GetTrialId()] != study.TrialStateSucceeded {
			continue
		}
		_, wid, err := validator.ValidateWorkUnitName(wu.GetName())
		if err != nil {
			continue
		}
		val, ok := objectives[wid]
		if !ok || math.IsNaN(val.Value) || math.IsInf(val.Value, 0) {
			continue
		}
		if bestWU == nil || isBetterObjective(minimize, val.Value, wid, bestVal.Value, bestWID) {
			bestWID, bestWU, bestVal = wid, wu, val
		}
	}
	if bestWU == nil {
		return &spb.StudyResult{Outcome: spb.StudyResult_NO_ELIGIBLE_TRIAL}
	}
	return &spb.StudyResult{
		Outcome: spb.StudyResult_BEST_TRIAL_FOUND,
		BestTrial: &spb.StudyResult_BestTrial{
			WorkUnit: bestWU.GetName(), TrialId: bestWU.GetTrialId(), ObjectiveValue: bestVal.Value, Step: bestVal.Step,
		},
	}
}

func isBetterObjective(minimize bool, val float64, wid int64, bestVal float64, bestWID int64) bool {
	if val == bestVal {
		return wid < bestWID
	}
	return (minimize && val < bestVal) || (!minimize && val > bestVal)
}

func resolveTrialCompletion(studyName, metricID string, wu *spb.WorkUnit, now time.Time, objectives map[int64]metricsquery.WorkUnitMetricValue, metricsFailed bool) (study.CompleteTrialParams, trialReportAction, error) {
	trialID := wu.GetTrialId()
	switch wu.GetCurrentWorkUnitExecution().GetStatus().GetState() {
	case spb.WorkUnitStatus_COMPLETED:
		completedAt, ok := workUnitCompletedAt(wu)
		if (ok && now.Sub(completedAt) < objectiveSettleWindow) || metricsFailed {
			return study.CompleteTrialParams{}, trialActionAwaiting, nil
		}
		_, wid, err := validator.ValidateWorkUnitName(wu.GetName())
		if err != nil {
			return study.CompleteTrialParams{}, trialActionAwaiting, fmt.Errorf("parse work unit name for trial %s: %w", trialID, err)
		}
		if val, found := objectives[wid]; found {
			return study.CompleteTrialParams{StudyName: studyName, TrialID: trialID, MetricID: metricID, Value: val.Value, Step: val.Step}, trialActionReport, nil
		}
		if !ok || now.Sub(completedAt) >= objectiveMissingDeadline {
			return study.CompleteTrialParams{StudyName: studyName, TrialID: trialID, Infeasible: true, InfeasibleReason: infeasibleReasonNoMetric}, trialActionReport, nil
		}
		return study.CompleteTrialParams{}, trialActionAwaiting, nil
	case spb.WorkUnitStatus_FAILED:
		return study.CompleteTrialParams{StudyName: studyName, TrialID: trialID, Infeasible: true, InfeasibleReason: "work unit failed"}, trialActionReport, nil
	case spb.WorkUnitStatus_STOPPED:
		return study.CompleteTrialParams{StudyName: studyName, TrialID: trialID, Infeasible: true, InfeasibleReason: "work unit stopped"}, trialActionReport, nil
	default:
		return study.CompleteTrialParams{}, trialActionSkip, nil
	}
}

func workUnitCompletedAt(wu *spb.WorkUnit) (time.Time, bool) {
	exec := wu.GetCurrentWorkUnitExecution()
	if ts := exec.GetCompleteTime(); ts != nil && ts.IsValid() {
		return ts.AsTime(), true
	}
	if ts := exec.GetStatus().GetStateUpdateTime(); ts != nil && ts.IsValid() {
		return ts.AsTime(), true
	}
	return time.Time{}, false
}

func primaryMetricID(cfg *spb.StudyConfig) string {
	if metrics := cfg.GetMetrics(); len(metrics) > 0 {
		return metrics[0].GetMetricId()
	}
	return ""
}

func summarizeWorkUnits(workUnits []*spb.WorkUnit) (totalTrials, activeTrials int, existing map[string]struct{}) {
	existing = make(map[string]struct{}, len(workUnits))
	for _, wu := range workUnits {
		if wu == nil {
			continue
		}
		totalTrials++
		if id := wu.GetTrialId(); id != "" {
			existing[id] = struct{}{}
		}
		if !slices.Contains(state.WorkUnitTerminalStates, wu.GetCurrentWorkUnitExecution().GetStatus().GetState()) {
			activeTrials++
		}
	}
	return totalTrials, activeTrials, existing
}

func buildBatchWorkUnitRequests(
	experimentName string,
	tmpl *spb.TrialTemplate,
	suggestions []study.TrialSuggestion,
	existingTrialIDs map[string]struct{},
) []*spb.CreateWorkUnitRequest {
	seen := make(map[string]struct{}, len(suggestions))
	reqs := make([]*spb.CreateWorkUnitRequest, 0, len(suggestions))
	for _, s := range suggestions {
		if s.TrialID == "" {
			continue
		}
		if _, exists := existingTrialIDs[s.TrialID]; exists {
			continue
		}
		if _, dup := seen[s.TrialID]; dup {
			continue
		}
		seen[s.TrialID] = struct{}{}
		var exec *spb.Executable
		if tmpl.GetExecutable() != nil {
			exec = proto.Clone(tmpl.GetExecutable()).(*spb.Executable)
		}
		var params *structpb.Struct
		if s.Parameters != nil {
			params = proto.Clone(s.Parameters).(*structpb.Struct)
		}
		reqs = append(reqs, &spb.CreateWorkUnitRequest{
			Parent: experimentName,
			WorkUnit: &spb.WorkUnit{
				WorkUnitType: spb.WorkUnit_STANDARD,
				Executable:   exec,
				Priority:     tmpl.GetPriority(),
				Parameters:   params,
				TrialId:      s.TrialID,
			},
		})
	}
	return reqs
}

func cancelReconcileTick(ctx context.Context, scheduler StudyReconcileScheduler, xid int64) {
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleTimeout)
	defer cancel()
	if _, err := scheduler.CancelDelayedMessage(cancelCtx, strconv.FormatInt(xid, 10)); err != nil {
		// Log only the Redis cancellation error; never log study config or payload contents.
		logging.Warn(ctx, "Failed to cancel pending study reconcile tick", "error", err)
	}
}

func scheduleReconcileTick(ctx context.Context, scheduler StudyReconcileScheduler, name string, xid int64, delay time.Duration) error {
	return scheduleReconcileTickWith(ctx, scheduler.AddDelayedMessage, name, xid, delay)
}

func scheduleReconcileTickWith(
	ctx context.Context,
	scheduleFn func(context.Context, string, time.Duration, string) (bool, error),
	name string,
	xid int64,
	delay time.Duration,
) error {
	payload, err := protojson.Marshal(&taskpb.StudyReconcilePayload{Experiment: proto.String(name)})
	if err != nil {
		return fmt.Errorf("encode study reconcile payload: %w", err)
	}
	schedCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleTimeout)
	defer cancel()
	if _, err := scheduleFn(schedCtx, string(payload), delay, strconv.FormatInt(xid, 10)); err != nil {
		return fmt.Errorf("schedule study reconcile tick: %w", err)
	}
	return nil
}
