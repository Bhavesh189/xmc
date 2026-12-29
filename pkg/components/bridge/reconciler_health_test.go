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
	"log/slog"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/pkg/components/bridge/helm"
	"xmanager_cloud/pkg/components/bridge/statusdetector"
	"xmanager_cloud/pkg/components/store"
)

func TestPreserveHealthConditions_ReplacesExistingEntries(t *testing.T) {
	ready := Condition{Type: ConditionTypeReady, Status: ConditionStatusFalse, ObservedGeneration: 3, Reason: ReasonHelmReleaseNotReady}
	reconciling := Condition{Type: ConditionTypeReconciling, Status: ConditionStatusTrue, ObservedGeneration: 3, Reason: ReasonProgressing}
	in := ReconcileComponentInput{Generation: 3, ExistingConditions: []Condition{ready, reconciling}}
	res := &ReconcileResult{Conditions: []Condition{{Type: ConditionTypeReady, Status: ConditionStatusFalse, Reason: "Stale"}}}

	if !preserveHealthConditions(in, res) {
		t.Fatal("preserveHealthConditions() = false, want true")
	}
	if diff := cmp.Diff([]Condition{ready, reconciling}, res.Conditions); diff != "" {
		t.Errorf("preserveHealthConditions() conditions mismatch (-want +got):\n%s", diff)
	}
}

func TestReconcileComponent_CMSOutageRefreshesLocalHealth(t *testing.T) {
	ctx := context.Background()
	cmsDown := status.Error(codes.Unavailable, "cms down")
	spec3P := &componentspb.ComponentSpec{
		Type:       componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_3P_WRAPPER,
		WrapperRef: &componentspb.WrapperRef{CrdGroup: "clickhouse.altinity.com", CrdVersion: "v1", CrdKind: "ClickHouseInstallation", TargetName: "ch"},
	}
	spec1P := &componentspb.ComponentSpec{Type: componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT}
	prevAccess := &AccessStatus{EnvVars: map[string]string{"ENDPOINT": "http://ch.xmc:8123"}}
	prevReady := []Condition{
		{Type: ConditionTypeReady, Status: ConditionStatusTrue, ObservedGeneration: 1, Reason: ReasonComponentHealthy, Message: "Ready"},
	}

	tests := []struct {
		name         string
		prober       *mockProber
		helm         *mockHelm
		in           ReconcileComponentInput
		wantState    componentspb.ComponentState
		wantReady    string
		wantReadyRsn string
		wantReadyGen int64
		wantAccess   *AccessStatus
	}{
		{
			name:         "actuated 3P wrapper that became unready surfaces the local failure",
			prober:       &mockProber{status: &statusdetector.ResourceStatus{Found: true, Ready: false, Message: "pods crashing"}},
			in:           ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec3P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantReady:    ConditionStatusFalse,
			wantReadyRsn: "ResourceNotReady",
			wantReadyGen: 1,
		},
		{
			name:         "actuated 1P release that failed surfaces the local failure without a Helm upgrade",
			helm:         &mockHelm{active: true, unhealthyReason: ReasonHelmUpgradeFailed},
			in:           ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec1P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantReady:    ConditionStatusFalse,
			wantReadyRsn: ReasonHelmUpgradeFailed,
			wantReadyGen: 1,
			wantAccess:   prevAccess,
		},
		{
			name:         "healthy actuated 1P release keeps Ready=True and status.access",
			helm:         &mockHelm{active: true},
			in:           ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 1, Spec: spec1P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantReady:    ConditionStatusTrue,
			wantReadyRsn: ReasonComponentHealthy,
			wantReadyGen: 1,
			wantAccess:   prevAccess,
		},
		{
			name:         "disabled component does not keep Ready=True",
			prober:       &mockProber{status: &statusdetector.ResourceStatus{Found: true, Ready: true}},
			in:           ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec3P, Enabled: false, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantReady:    ConditionStatusUnknown,
			wantReadyRsn: ReasonCMSSyncFailed,
			wantReadyGen: 2,
			wantAccess:   prevAccess,
		},
		{
			name:   "actuated 3P wrapper without dependencies that became unready on outage pass 1 recovers to Ready=True on outage pass 2",
			prober: &mockProber{status: &statusdetector.ResourceStatus{Found: true, Ready: true, Endpoint: "http://ch.xmc:8123"}},
			in: ReconcileComponentInput{
				Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec3P, Enabled: true,
				ExistingConditions: []Condition{
					{Type: ConditionTypeReady, Status: ConditionStatusFalse, ObservedGeneration: 1, Reason: "ResourceNotReady", Message: "pods crashing"},
					{Type: ConditionTypeSynced, Status: ConditionStatusFalse, ObservedGeneration: 2, Reason: ReasonCMSSyncFailed, Message: "cms down"},
				},
			},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantReady:    ConditionStatusTrue,
			wantReadyRsn: ReasonComponentHealthy,
			wantReadyGen: 1,
		},
		{
			name:   "never-actuated 3P wrapper gated on DependenciesNotReady is not probed during CMS outage",
			prober: &mockProber{status: &statusdetector.ResourceStatus{Found: true, Ready: true, Endpoint: "http://ch.xmc:8123"}},
			in: ReconcileComponentInput{
				Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec3P, Enabled: true,
				ExistingConditions: []Condition{
					{Type: ConditionTypeReady, Status: ConditionStatusFalse, ObservedGeneration: 1, Reason: ReasonDependenciesNotReady, Message: "waiting on db"},
				},
			},
			wantState:    componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantReady:    ConditionStatusFalse,
			wantReadyRsn: ReasonDependenciesNotReady,
			wantReadyGen: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var helmMgr helm.HelmManager
			if tt.helm != nil {
				helmMgr = tt.helm
			}
			cms := &mockCMS{setErr: cmsDown}
			r, _ := NewReconciler(cms, tt.prober, helmMgr)
			res, err := r.ReconcileComponent(ctx, tt.in)
			if status.Code(errors.Unwrap(err)) != codes.Unavailable {
				t.Fatalf("ReconcileComponent() error = %v, want the wrapped CMS Unavailable error", err)
			}
			if res.State != tt.wantState {
				t.Errorf("State = %v, want %v", res.State, tt.wantState)
			}
			ready := findCondition(res.Conditions, ConditionTypeReady)
			if ready == nil || ready.Status != tt.wantReady || ready.Reason != tt.wantReadyRsn || ready.ObservedGeneration != tt.wantReadyGen {
				t.Errorf("Ready condition = %+v, want %s/%s at generation %d", ready, tt.wantReady, tt.wantReadyRsn, tt.wantReadyGen)
			}
			synced := findCondition(res.Conditions, ConditionTypeSynced)
			if synced == nil || synced.Status != ConditionStatusFalse || synced.Reason != ReasonCMSSyncFailed {
				t.Errorf("Synced condition = %+v, want False/%s", synced, ReasonCMSSyncFailed)
			}
			if tt.wantAccess != nil {
				if diff := cmp.Diff(tt.wantAccess, res.Access); diff != "" {
					t.Errorf("Access mismatch (-want +got):\n%s", diff)
				}
			}
			if cms.lastObsReq != nil {
				t.Errorf("UpdateObservedGeneration called during a CMS outage: %v", cms.lastObsReq)
			}
			if tt.helm != nil && tt.helm.ensureCalls != 0 {
				t.Errorf("Ensure1PComponent calls = %d, want 0", tt.helm.ensureCalls)
			}
		})
	}
}

func TestReconcileComponent_HealthLogLevel(t *testing.T) {
	in := ReconcileComponentInput{
		Namespace:  "xmc",
		Name:       "redpanda",
		Generation: 7,
		UID:        "uid-a",
		Enabled:    true,
		Spec:       &componentspb.ComponentSpec{Type: componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT},
	}
	steady := healthyConditions(t, in)
	tests := []struct {
		name       string
		existing   []Condition
		obsErr     error
		wantLevel  slog.Level
		wantReason string
	}{
		{name: "first evaluation", wantLevel: slog.LevelInfo, wantReason: ReasonComponentHealthy},
		{name: "unchanged health", existing: steady, wantLevel: slog.LevelDebug, wantReason: ReasonComponentHealthy},
		{
			name:       "Ready message only changed",
			existing:   withCondition(steady, ConditionTypeReady, func(c *Condition) { c.Message = "previous message" }),
			wantLevel:  slog.LevelDebug,
			wantReason: ReasonComponentHealthy,
		},
		{
			name:       "Ready reason changed",
			existing:   withCondition(steady, ConditionTypeReady, func(c *Condition) { c.Reason = ReasonHelmStatusUnavailable }),
			wantLevel:  slog.LevelInfo,
			wantReason: ReasonComponentHealthy,
		},
		{
			name:       "Ready status changed",
			existing:   withCondition(steady, ConditionTypeReady, func(c *Condition) { c.Status = ConditionStatusFalse }),
			wantLevel:  slog.LevelInfo,
			wantReason: ReasonComponentHealthy,
		},
		{
			name:       "first evaluation of a new generation",
			existing:   withCondition(steady, ConditionTypeReady, func(c *Condition) { c.ObservedGeneration = in.Generation - 1 }),
			wantLevel:  slog.LevelInfo,
			wantReason: ReasonComponentHealthy,
		},
		{
			name:       "source conflict on observed-state report",
			existing:   steady,
			obsErr:     sourceConflictTestErr(t, store.ReasonSourceIncarnationMismatch),
			wantLevel:  slog.LevelInfo,
			wantReason: ReasonSourceConflict,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := NewReconciler(&mockCMS{obsErr: tt.obsErr}, nil, nil)
			if err != nil {
				t.Fatalf("NewReconciler() error = %v", err)
			}
			ctx, logs := recordLogs()
			pass := in
			pass.ExistingConditions = tt.existing
			if _, err := r.ReconcileComponent(ctx, pass); err != nil {
				t.Fatalf("ReconcileComponent() error = %v", err)
			}
			got := logs.singleRecord(t, evaluatedHealthMessage)
			if got.level != tt.wantLevel {
				t.Errorf("%q level = %v, want %v", evaluatedHealthMessage, got.level, tt.wantLevel)
			}
			if got.attrs["reason"] != tt.wantReason {
				t.Errorf("%q reason = %v, want %q", evaluatedHealthMessage, got.attrs["reason"], tt.wantReason)
			}
		})
	}
}
