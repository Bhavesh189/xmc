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

// Package bridge implements the GitOps Bridge Controller reconciliation loop.
package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/internal/logging"
	"xmanager_cloud/pkg/components/bridge/healthprobe"
	"xmanager_cloud/pkg/components/bridge/helm"
	"xmanager_cloud/pkg/components/bridge/statusdetector"
	"xmanager_cloud/pkg/components/naming"
)

func componentKey(namespace, componentName string) string {
	return namespace + "/" + componentName
}

// AccessStatus encapsulates network and access metadata (such as environment variables) for a component.
type AccessStatus struct {
	// EnvVars maps configuration and coordinate keys to their resolved values.
	EnvVars map[string]string
}

// ReconcileResult encapsulates the outcome of a single component reconciliation pass.
type ReconcileResult struct {
	// ObservedGeneration is the custom resource metadata.generation evaluated.
	ObservedGeneration int64
	// ComponentGeneration is the CMS component generation committed for this resource, or 0 if unknown.
	ComponentGeneration int64
	// ComponentID is the CMS ComponentId of the record, in decimal, or "" if unknown.
	ComponentID string
	// State is the resulting lifecycle state in CMS.
	State componentspb.ComponentState
	// Conditions is the updated list of Kubernetes status conditions.
	Conditions []Condition
	// Access contains resolved network access coordinates and environment variables.
	Access *AccessStatus
	// RemoveFinalizer indicates that cleanup finished and the CMS cleanup finalizer may be released.
	RemoveFinalizer bool
	// StaleIncarnation indicates that the evaluated custom resource snapshot is stale, either because
	// its UID was superseded by a newer custom resource at the same namespace/name or because CMS
	// already applied a newer generation of it (STALE_GENERATION), so status and finalizer
	// persistence must be skipped.
	StaleIncarnation bool
	// ConflictReason and ConflictMessage record a source or cluster ownership conflict encountered
	// during deletion when CMS deletion is skipped and only the local CR is cleaned up.
	ConflictReason  string
	ConflictMessage string
	// WarningEvent, when set, is recorded as a Kubernetes Warning Event on the Component before the
	// finalizer is released or status is applied, so it is never lost with the object.
	WarningEvent *WarningEvent
	// RequeueAfter optionally overrides ProbeInterval as the delay before the next pass. It is always
	// honored, whether shorter or longer than ProbeInterval.
	RequeueAfter time.Duration
}

// Reconciler executes reconciliation cycles for XMC Component custom resources.
type Reconciler struct {
	cmsClient     CMSClient
	prober        healthprobe.StatusDetectorHealthProber
	helmManager   helm.HelmManager
	fence         *ClusterFence
	liveUIDReader LiveUIDReader
	syncTracker   cmsSyncTracker
}

// ReconcilerOption configures optional Reconciler dependencies.
type ReconcilerOption func(*Reconciler)

// WithClusterFence configures the Reconciler to gate active reconciliations on fence.
func WithClusterFence(fence *ClusterFence) ReconcilerOption {
	return func(r *Reconciler) { r.fence = fence }
}

// WithLiveUIDReader configures the Reconciler with an uncached UID reader used to verify
// same-cluster custom resource recreation before taking over CMS ownership via expected_owner_uid.
func WithLiveUIDReader(reader LiveUIDReader) ReconcilerOption {
	return func(r *Reconciler) {
		r.liveUIDReader = reader
	}
}

// NewReconciler constructs a new Reconciler instance.
// cms is the required gRPC client for CMS communication.
// prober is an optional health prober for component health checks.
// helmMgr is an optional HelmManager for provisioning 1P component workloads via Helm releases.
// opts configure optional dependencies such as WithClusterFence.
func NewReconciler(cms CMSClient, prober healthprobe.StatusDetectorHealthProber, helmMgr helm.HelmManager, opts ...ReconcilerOption) (*Reconciler, error) {
	if cms == nil {
		return nil, errors.New("cms client must not be nil")
	}
	r := &Reconciler{cmsClient: cms, prober: prober, helmManager: helmMgr}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r, nil
}

// ClusterFence returns the ClusterFence configured on r, or nil if none.
func (r *Reconciler) ClusterFence() *ClusterFence {
	if r == nil {
		return nil
	}
	return r.fence
}

// componentStateForgetter is implemented by HelmManagers that track per-incarnation release state in memory.
type componentStateForgetter interface {
	// ForgetComponent evicts the in-memory state of every incarnation of the namespace/name component.
	ForgetComponent(namespace, name string)
}

// ForgetComponent evicts any in-memory CMS sync, deactivation-block or Helm release state tracked for the component
// once its custom resource is gone.
func (r *Reconciler) ForgetComponent(namespace, name string) {
	if r == nil {
		return
	}
	r.syncTracker.forget(componentKey(namespace, naming.CanonicalComponentName(name)))
	if f, ok := r.helmManager.(componentStateForgetter); ok {
		f.ForgetComponent(namespace, name)
	}
}

// ReconcileComponentInput bundles parameters for a component reconciliation pass.
type ReconcileComponentInput struct {
	// Namespace is the Kubernetes namespace of the Component custom resource.
	Namespace string
	// Name is the custom resource name.
	Name string
	// Generation is the metadata.generation of the custom resource.
	Generation int64
	// UID is the metadata.uid of the custom resource. When non-empty alongside a cluster identity,
	// CMS requests carry RequestSource so CMS enforces single-writer ownership.
	UID string
	// Cluster optionally overrides the cluster identity sent in RequestSource (defaults to r.fence.Identity()).
	Cluster *componentspb.ClusterIdentity
	// ComponentGeneration is the status.componentGeneration previously reported on the custom resource.
	ComponentGeneration int64
	// ComponentID is the status.componentId (in decimal) previously reported on the custom resource.
	ComponentID string
	// Spec is the parsed protobuf ComponentSpec.
	Spec *componentspb.ComponentSpec
	// IsDeleting indicates whether the custom resource has a non-nil deletionTimestamp.
	IsDeleting bool
	// Enabled indicates whether the component should be active.
	Enabled bool
	// ExistingObservedGeneration is the status.observedGeneration previously reported on the custom resource.
	ExistingObservedGeneration int64
	// ExistingState is the status.state previously reported on the custom resource.
	ExistingState componentspb.ComponentState
	// ExistingConditions contains conditions previously reported on the custom resource.
	ExistingConditions []Condition
	// ExistingAccess contains status.access previously reported on the custom resource.
	ExistingAccess *AccessStatus
	HelmOpts       helm.HelmComponentOptions
	WrapperOpts    statusdetector.WrapperRef
	// Dependencies optionally resolves readiness of Spec.Dependencies. When nil, activation
	// is not gated on dependency readiness.
	Dependencies DependencyReadiness
	// skipCMSSync limits a pass to local health evaluation: syncReadyToCMS does not call CMS.
	skipCMSSync bool
}

// ReconcileComponent executes a single reconciliation pass for a Component.
// The flow executes the following steps:
// 1. Validates input name and spec.
// 2. If IsDeleting, delegates to reconcileDeletion.
// 3. If !Enabled, synchronizes intent via applyDisabledIntent (tolerating a dependency that is not
// registered in CMS) and handles deactivation via reconcileDisabled (gated by CMS deactivation safety).
// 4. Otherwise delegates to reconcileEnabled (dependency gating, intent, actuation, health).
//
// Callers must persist FinalizerCMSCleanup on the Component before the first pass, so that every
// CMS or workload side effect is cleaned up on deletion; ComponentController does.
func (r *Reconciler) ReconcileComponent(ctx context.Context, in ReconcileComponentInput) (*ReconcileResult, error) {
	if in.Name == "" || in.Spec == nil {
		return nil, errors.New("component name and spec must not be empty/nil")
	}
	logging.Debug(ctx, "Reconciling Component custom resource", "name", in.Name, "generation", in.Generation, "enabled", in.Enabled, "isDeleting", in.IsDeleting)
	in.Spec.Generation = in.Generation
	canonicalName := naming.CanonicalComponentName(in.Name)
	in.Spec.Dependencies = dropSelfDependency(ctx, in.Spec.GetDependencies(), canonicalName)
	res := &ReconcileResult{
		ObservedGeneration:  in.ExistingObservedGeneration,
		ComponentGeneration: in.ComponentGeneration,
		ComponentID:         in.ComponentID,
		State:               componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
	}
	res, err := r.reconcilePass(ctx, in, canonicalName, res)
	if generationEvaluated(res, in.Generation, err) && !res.StaleIncarnation {
		res.ObservedGeneration = in.Generation
	}
	return res, err
}

// generationEvaluated reports whether a pass evaluated generation, so that status.observedGeneration
// may be stamped as kstatus expects: the pass completed without error, or it ended Stalled at this
// generation with CMS synced (e.g. a CMS-reported dependency cycle or a broken wrapper contract).
// Transient errors leave no Stalled condition at this generation or report Synced=False, so
// status.observedGeneration keeps its previous value.
func generationEvaluated(res *ReconcileResult, generation int64, err error) bool {
	if res == nil {
		return false
	}
	if err == nil {
		return true
	}
	stalled := findCondition(res.Conditions, ConditionTypeStalled)
	synced := findCondition(res.Conditions, ConditionTypeSynced)
	return stalled != nil && stalled.Status == ConditionStatusTrue && stalled.ObservedGeneration == generation &&
		synced != nil && synced.Status == ConditionStatusTrue
}

func (r *Reconciler) reconcilePass(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) (*ReconcileResult, error) {
	// Deletion runs before the fence check on purpose: cold standby holds only non-deleting CRs. A
	// fenced cluster's deletion skips CMS (the local fence check, or CLUSTER_FENCED on the sourced
	// ExecuteDeletion), so CMS keeps the active owner's record while reconcileDeletion reports
	// StaleDeletion, tears down only the local release and releases the finalizer.
	if in.IsDeleting {
		return r.reconcileDeletion(ctx, in, canonicalName, res)
	}
	if fenced, err := r.reconcileClusterFence(ctx, in, res); fenced || err != nil {
		return res, err
	}
	if !in.Enabled {
		if err := r.applyDisabledIntent(ctx, in, canonicalName, res); err != nil || shouldStopReconcile(res) {
			return res, err
		}
		return r.reconcileDisabled(ctx, in, canonicalName, res)
	}
	return r.reconcileEnabled(ctx, in, canonicalName, res)
}

// reconcileEnabled rejects dependency cycles, registers intent (so CMS knows the dependency edges
// that guard deactivation even while this component waits), then gates actuation: a not-yet-actuated
// component (see isActuated) is held with DependenciesNotReady; an actuated one keeps its running
// workload with DependenciesReady=False, and a held Helm upgrade reports HelmUpgradePending.
func (r *Reconciler) reconcileEnabled(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult) (*ReconcileResult, error) {
	if in.Dependencies != nil {
		if cycle := in.Dependencies.DependencyCycle(ctx, canonicalName); cycle != "" {
			return r.reportGated(ctx, in, canonicalName, res, ReasonDependencyCycle, "dependency cycle detected: "+cycle)
		}
	}
	waitMsg, err := r.registerIntent(ctx, in, canonicalName, res)
	if err != nil {
		preserveDependenciesReady(res, in.ExistingConditions)
		return res, err
	}
	if shouldStopReconcile(res) {
		return res, nil
	}
	if expMsg := unacknowledgedExperimentalMessage(in, canonicalName); expMsg != "" {
		preserveDependenciesReady(res, in.ExistingConditions)
		return r.reportGated(ctx, in, canonicalName, res, ReasonExperimentalNotAcknowledged, expMsg)
	}
	if waitMsg != "" && !r.isActuated(in) {
		return r.reportGated(ctx, in, canonicalName, res, ReasonDependenciesNotReady, waitMsg)
	}
	res, err = r.actuateAndEvaluate(ctx, in, canonicalName, res, waitMsg != "")
	if err != nil {
		preserveDependenciesReady(res, in.ExistingConditions)
		return res, err
	}
	if len(in.Spec.GetDependencies()) > 0 && (in.Dependencies != nil || waitMsg != "") {
		setDependenciesReadyCondition(res, in, waitMsg)
	}
	return res, nil
}

func unacknowledgedExperimentalMessage(in ReconcileComponentInput, canonicalName string) string {
	if in.Spec.GetStability() != componentspb.ComponentStability_COMPONENT_STABILITY_EXPERIMENTAL || in.Spec.GetAcknowledgeExperimental() {
		return ""
	}
	return fmt.Sprintf("EXPERIMENTAL component %q requires spec.acknowledgeExperimental: true when enabled", canonicalName)
}

// actuateAndEvaluate reconciles the workload (3P observation or 1P Helm release, with Helm upgrades
// skipped when holdUpgrade is true) and evaluates health.
func (r *Reconciler) actuateAndEvaluate(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult, holdUpgrade bool) (*ReconcileResult, error) {
	if in.Spec.GetType() == componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_3P_WRAPPER {
		return r.reconcile3PWrapper(ctx, in, canonicalName, res)
	}
	held, err := r.ensure1PComponent(ctx, in, res, holdUpgrade)
	if err != nil {
		if cmsErr := r.syncReadyToCMS(ctx, in, canonicalName, res, ConditionStatusFalse); cmsErr != nil {
			return res, fmt.Errorf("%w (CMS update failed: %w)", err, cmsErr)
		}
		return res, err
	}
	if held {
		msg := fmt.Sprintf("Helm upgrade to generation %d is held until dependencies are ready", in.Generation)
		return r.reportGated(ctx, in, canonicalName, res, ReasonHelmUpgradePending, msg)
	}
	return r.evaluateHealth(ctx, in, canonicalName, res)
}

// resolveComponentRef returns the ComponentRef from HelmOpts with fallback to input Name, Namespace, and UID.
func resolveComponentRef(in ReconcileComponentInput) helm.ComponentRef {
	ref := in.HelmOpts.Ref
	if ref.Name == "" {
		ref.Name = in.Name
	}
	if ref.Namespace == "" {
		ref.Namespace = in.Namespace
	}
	if ref.UID == "" {
		ref.UID = in.UID
	}
	return ref
}

// isActuated reports whether an enabled component already passed dependency gating: its 1P release
// is active, it reports DependenciesReady (set only after passing the gate), or its last Ready
// condition reflects an actuated workload (wasComponentPreviouslyActive).
func (r *Reconciler) isActuated(in ReconcileComponentInput) bool {
	if r.helmManager != nil && in.Spec.GetType() == componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT && r.helmManager.IsComponentActive(resolveComponentRef(in)) {
		return true
	}
	if findCondition(in.ExistingConditions, ConditionTypeDependenciesReady) != nil {
		return true
	}
	if in.ExistingAccess != nil && len(in.ExistingAccess.EnvVars) > 0 {
		return true
	}
	return wasComponentPreviouslyActive(in.ExistingConditions)
}

const runningWorkloadHeldSuffix = "; running workload is left in place"

// setDependenciesReadyCondition records the informational DependenciesReady condition for an actuated
// component; waitMsg is empty when every dependency is ready.
func setDependenciesReadyCondition(res *ReconcileResult, in ReconcileComponentInput, waitMsg string) {
	if waitMsg == "" {
		setCondition(&res.Conditions, in.ExistingConditions, ConditionTypeDependenciesReady, ConditionStatusTrue, in.Generation, "AllDependenciesReady", "All dependencies are ready")
		return
	}
	held := runningWorkloadHeldSuffix
	if in.Spec.GetType() == componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT {
		held = "; Helm upgrades are held, running workload is left in place"
	}
	setCondition(&res.Conditions, in.ExistingConditions, ConditionTypeDependenciesReady, ConditionStatusFalse, in.Generation, ReasonDependenciesNotReady, waitMsg+held)
}

// reportGated holds the component in PENDING_RECONCILIATION with Ready=False without touching workloads.
// CMS gets the coarse "Ready=False" message like other unready paths (it is only re-synced on Ready or
// generation changes, so details would go stale). NotFound is tolerated: it may not be registered yet.
func (r *Reconciler) reportGated(ctx context.Context, in ReconcileComponentInput, canonicalName string, res *ReconcileResult, reason, msg string) (*ReconcileResult, error) {
	res.State = componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION
	actuated := r.isActuated(in)
	if actuated || reason == ReasonHelmUpgradePending {
		preserveExistingAccess(res, in.ExistingAccess)
	}
	if actuated && (reason == ReasonExperimentalNotAcknowledged || reason == ReasonStabilityInversion) && !strings.HasSuffix(msg, runningWorkloadHeldSuffix) {
		msg += runningWorkloadHeldSuffix
	}
	setReadiness(res, in, ConditionStatusFalse, reason, msg)
	// Compared before syncObservedToCMS, which rewrites Ready on a source conflict.
	changed := healthConditionsChanged(in.ExistingConditions, res.Conditions, in.Generation)
	if err := r.syncObservedToCMS(ctx, in, canonicalName, res, ConditionStatusFalse, true); err != nil {
		return res, err
	}
	if changed {
		logging.Info(ctx, "Component reconciliation gated", "name", canonicalName, "generation", in.Generation, "reason", reason, "detail", msg)
	} else {
		logging.Debug(ctx, "Component reconciliation gated", "name", canonicalName, "generation", in.Generation, "reason", reason, "detail", msg)
	}
	return res, nil
}

// ensure1PComponent sets component enablement and parameter values in the Helm release. When
// holdUpgrade is true (dependencies unready), a pending install/upgrade is skipped and held is true;
// a repair of the already-actuated generation is not held, since it re-applies an approved spec.
func (r *Reconciler) ensure1PComponent(ctx context.Context, in ReconcileComponentInput, res *ReconcileResult, holdUpgrade bool) (held bool, err error) {
	if in.Spec.GetType() != componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT {
		return false, nil
	}
	if r.helmManager == nil {
		logging.Warn(ctx, "HelmManager is nil; skipping 1P Helm component reconciliation", "name", in.Name, "namespace", in.Namespace)
		return false, nil
	}
	ref := resolveComponentRef(in)
	readyAtGen := isReadyAtGeneration(in.ExistingConditions, in.Generation)
	if err := r.helmManager.HydrateComponentState(ctx, ref, in.Generation, readyAtGen); err != nil {
		logging.Warn(ctx, "Failed to hydrate Helm state from cluster; continuing with CR status fallback", "name", in.Name, "namespace", in.Namespace, "err", err)
	}
	repair := r.helmManager.NeedsRepair(ref, in.Generation)
	// Profile label edits and embedded chart updates in new bridge images do not bump metadata.generation.
	if !repair && r.helmManager.IsComponentActuated(ref, in.Generation) && !r.helmManager.ProfileDrifted(ctx, ref, in.HelmOpts.Profile) && !r.helmManager.ChartDrifted(ctx, ref, in.HelmOpts.Profile) {
		logging.Debug(ctx, "1P component already actuated at current generation, skipping Helm upgrade", "name", in.Name, "generation", in.Generation)
		return false, nil
	}
	if holdUpgrade && !repair {
		logging.Debug(ctx, "Holding 1P Helm upgrade until dependencies are ready", "name", in.Name, "generation", in.Generation)
		return true, nil
	}
	in.HelmOpts.Ref = ref
	in.HelmOpts.Enabled = in.Enabled
	if err := r.helmManager.Ensure1PComponent(ctx, ref, in.HelmOpts); err != nil {
		res.State = componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION
		preserveExistingAccess(res, in.ExistingAccess)
		setReadiness(res, in, ConditionStatusFalse, ReasonHelmUpgradeFailed, err.Error())
		return false, fmt.Errorf("failed to ensure 1P Helm component: %w", err)
	}
	r.helmManager.RecordActuation(ref, in.Generation)
	logging.Debug(ctx, "Ensured 1P Helm component", "name", in.Name, "namespace", in.Namespace, "generation", in.Generation)
	return false, nil
}

// Reconcile is the top-level reconciler entrypoint for an unstructured Kubernetes Component custom resource.
// It parses the spec, generation, and status conditions into ReconcileComponentInput and calls ReconcileComponent.
// Activation is not gated on dependency readiness; see ReconcileWithDependencies.
func (r *Reconciler) Reconcile(ctx context.Context, obj *unstructured.Unstructured) (*ReconcileResult, error) {
	return r.ReconcileWithDependencies(ctx, obj, nil)
}

// ReconcileWithDependencies is Reconcile with activation gated on deps (nil disables gating).
func (r *Reconciler) ReconcileWithDependencies(ctx context.Context, obj *unstructured.Unstructured, deps DependencyReadiness) (*ReconcileResult, error) {
	if obj == nil {
		return nil, errors.New("unstructured object must not be nil")
	}
	spec, _, enabled := ParseSpecFromUnstructured(obj.Object["spec"])
	opts := helm.ParseHelmComponentOptions(obj.GetName(), obj.GetNamespace(), obj.Object["spec"], spec)
	opts.Profile = obj.GetLabels()[helm.ProfileLabel]
	wopts := ParseWrapperRef(obj.Object["spec"], obj.GetNamespace())
	return r.ReconcileComponent(ctx, ReconcileComponentInput{
		Namespace:                  obj.GetNamespace(),
		Name:                       obj.GetName(),
		Generation:                 obj.GetGeneration(),
		UID:                        string(obj.GetUID()),
		ComponentGeneration:        ParseComponentGenerationFromUnstructured(obj.Object["status"]),
		ComponentID:                ParseComponentIDFromUnstructured(obj.Object["status"]),
		Spec:                       spec,
		IsDeleting:                 obj.GetDeletionTimestamp() != nil,
		Enabled:                    enabled,
		ExistingObservedGeneration: ParseObservedGenerationFromUnstructured(obj.Object["status"]),
		ExistingState:              ParseStateFromUnstructured(obj.Object["status"]),
		ExistingConditions:         ParseConditionsFromUnstructured(obj.Object["status"]),
		ExistingAccess:             ParseAccessFromUnstructured(obj.Object["status"]),
		HelmOpts:                   opts,
		WrapperOpts:                wopts,
		Dependencies:               deps,
	})
}

// dropSelfDependency removes references to canonicalName from deps, logging a warning when found,
// because a component that depends on itself could never become ready. deps must already be
// canonical (parseDependencies is the bridge's single canonicalization point).
func dropSelfDependency(ctx context.Context, deps []string, canonicalName string) []string {
	var res []string
	for _, dep := range deps {
		if dep == canonicalName {
			logging.Warn(ctx, "Ignoring self-dependency in component spec", "name", canonicalName)
			continue
		}
		res = append(res, dep)
	}
	return res
}
