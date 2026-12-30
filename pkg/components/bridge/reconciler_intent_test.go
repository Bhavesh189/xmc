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
	"log/slog"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	componentspb "xmanager_cloud/api/protos/components/v1alpha1"
	"xmanager_cloud/pkg/components/bridge/helm"
	"xmanager_cloud/pkg/components/bridge/statusdetector"
	"xmanager_cloud/pkg/components/store"
)

func TestDependencyNotRegisteredMessage(t *testing.T) {
	const msg = `component "a" depends on "b", which is not registered`
	notRegistered := errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyNotRegistered, store.ErrorInfoDomain, msg)
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "unregistered dependency", err: notRegistered, want: msg},
		{name: "wrapped unregistered dependency", err: fmt.Errorf("failed to apply component intent to CMS: %w", notRegistered), want: msg},
		{name: "legacy message prefix without ErrorInfo", err: status.Error(codes.FailedPrecondition, "dependency not found: "+msg), want: ""},
		{name: "other reason", err: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonStaleGeneration, store.ErrorInfoDomain, msg), want: ""},
		{name: "other domain", err: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyNotRegistered, "example.com", msg), want: ""},
		{name: "other code with the reason", err: errorInfoStatus(t, codes.Unavailable, store.ReasonDependencyNotRegistered, store.ErrorInfoDomain, msg), want: ""},
		{name: "non-status error", err: errors.New(msg), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dependencyNotRegisteredMessage(tt.err); got != tt.want {
				t.Errorf("dependencyNotRegisteredMessage() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDependencyCycleMessage(t *testing.T) {
	const msg = "dependency cycle detected: a -> b -> a"
	cycle := errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyCycle, store.ErrorInfoDomain, msg)
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "dependency cycle", err: cycle, want: msg},
		{name: "wrapped dependency cycle", err: fmt.Errorf("failed to apply component intent to CMS: %w", cycle), want: msg},
		{name: "message text without ErrorInfo", err: status.Error(codes.FailedPrecondition, msg), want: ""},
		{name: "other reason", err: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyNotRegistered, store.ErrorInfoDomain, msg), want: ""},
		{name: "other domain", err: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyCycle, "example.com", msg), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dependencyCycleMessage(tt.err); got != tt.want {
				t.Errorf("dependencyCycleMessage() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReconcileComponent_CMSSyncCondition(t *testing.T) {
	ctx := context.Background()
	spec3P := &componentspb.ComponentSpec{
		Type:       componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_3P_WRAPPER,
		WrapperRef: &componentspb.WrapperRef{CrdGroup: "clickhouse.altinity.com", CrdVersion: "v1", CrdKind: "ClickHouseInstallation", TargetName: "ch"},
	}
	spec1P := &componentspb.ComponentSpec{Type: componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT}
	prober := &mockProber{status: &statusdetector.ResourceStatus{Found: true, Ready: true, Endpoint: "http://ch.xmc:8123", ConnectionSecret: "ch-sec"}}
	prevAccess := &AccessStatus{EnvVars: map[string]string{"ENDPOINT": "http://ch.xmc:8123", "HOST": "ch.xmc", "PORT": "8123", "SCHEME": "http", "SECRET_NAME": "ch-sec"}}
	prevReady := []Condition{
		{Type: ConditionTypeReady, Status: ConditionStatusTrue, ObservedGeneration: 1, Reason: ReasonComponentHealthy, Message: "Ready"},
	}

	tests := []struct {
		name           string
		cms            *mockCMS
		helm           *mockHelm
		in             ReconcileComponentInput
		wantErr        bool
		wantState      componentspb.ComponentState
		wantObsGen     int64
		wantReady      string
		wantReadyRsn   string
		wantSynced     string
		wantSyncedRsn  string
		wantStalledGen int64
		wantAccessKept bool
		wantObsCall    bool
	}{
		{
			name:          "initial reconcile CMS failure sets Ready=Unknown/InitialSyncPending and Synced=False/CMSSyncFailed",
			cms:           &mockCMS{setErr: status.Error(codes.Unavailable, "cms down")},
			in:            ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 1, Spec: spec3P, Enabled: true},
			wantErr:       true,
			wantState:     componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:    0,
			wantReady:     ConditionStatusUnknown,
			wantReadyRsn:  ReasonInitialSyncPending,
			wantSynced:    ConditionStatusFalse,
			wantSyncedRsn: ReasonCMSSyncFailed,
		},
		{
			name:           "transient SetComponentIntent failure preserves Ready=True, ENABLED state, and status.access without advancing observedGeneration",
			cms:            &mockCMS{setErr: status.Error(codes.Unavailable, "cms down")},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantObsGen:     1,
			wantReady:      ConditionStatusTrue,
			wantReadyRsn:   ReasonComponentHealthy,
			wantSynced:     ConditionStatusFalse,
			wantSyncedRsn:  ReasonCMSSyncFailed,
			wantAccessKept: true,
		},
		{
			name:           "transient UpdateObservedGeneration failure keeps newly evaluated Ready=True and status.access with Synced=False",
			cms:            &mockCMS{obsErr: status.Error(codes.Unavailable, "cms down")},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantObsGen:     1,
			wantReady:      ConditionStatusTrue,
			wantReadyRsn:   ReasonComponentHealthy,
			wantSynced:     ConditionStatusFalse,
			wantSyncedRsn:  ReasonCMSSyncFailed,
			wantAccessKept: true,
		},
		{
			name:           "successful CMS sync sets Synced=True/CMSSynced and advances observedGeneration",
			cms:            &mockCMS{},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true},
			wantState:      componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantObsGen:     2,
			wantReady:      ConditionStatusTrue,
			wantReadyRsn:   ReasonComponentHealthy,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantAccessKept: true,
		},
		{
			name:           "CMS-detected dependency cycle in SetComponentIntent reports DependencyCycle and Synced=True, preserving access and stamping observedGeneration",
			cms:            &mockCMS{setErr: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonDependencyCycle, store.ErrorInfoDomain, "dependency cycle detected: ch -> b -> ch")},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:     2,
			wantReady:      ConditionStatusFalse,
			wantReadyRsn:   ReasonDependencyCycle,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantAccessKept: true,
		},
		{
			name:           "CMS-detected stability inversion in SetComponentIntent reports StabilityInversion and Synced=True, preserving access and stamping observedGeneration",
			cms:            &mockCMS{setErr: errorInfoStatus(t, codes.FailedPrecondition, store.ReasonStabilityInversion, store.ErrorInfoDomain, `stability inversion: STABLE component "ch" cannot depend on EXPERIMENTAL component "exp-dep"`)},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:     2,
			wantReady:      ConditionStatusFalse,
			wantReadyRsn:   ReasonStabilityInversion,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantStalledGen: 2,
			wantAccessKept: true,
		},
		{
			name: "transient CMS failure on a previously stalled component keeps observedGeneration",
			cms:  &mockCMS{setErr: status.Error(codes.Unavailable, "cms down")},
			in: ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true, ExistingConditions: []Condition{
				{Type: ConditionTypeReady, Status: ConditionStatusFalse, ObservedGeneration: 1, Reason: ReasonDependencyCycle},
				{Type: ConditionTypeStalled, Status: ConditionStatusTrue, ObservedGeneration: 1, Reason: ReasonDependencyCycle},
			}},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:     1,
			wantReady:      ConditionStatusFalse,
			wantReadyRsn:   ReasonDependencyCycle,
			wantSynced:     ConditionStatusFalse,
			wantSyncedRsn:  ReasonCMSSyncFailed,
			wantStalledGen: 1,
		},
		{
			name:          "CMS unregistered dependency rejection finishes with err == nil and advances observedGeneration",
			cms:           &mockCMS{setErr: dependencyNotRegisteredErr(t, "ch", "redpanda")},
			in:            ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 3, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: true},
			wantState:     componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:    3,
			wantReady:     ConditionStatusFalse,
			wantReadyRsn:  ReasonDependenciesNotReady,
			wantSynced:    ConditionStatusTrue,
			wantSyncedRsn: ReasonCMSSynced,
		},
		{
			name:           "blocked deactivation keeps Ready=True and status.access while workload remains active",
			cms:            &mockCMS{prepareErr: status.Error(codes.FailedPrecondition, "active dependents")},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec3P, Enabled: false, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantState:      componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:     2,
			wantReady:      ConditionStatusTrue,
			wantReadyRsn:   ReasonComponentHealthy,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantAccessKept: true,
		},
		{
			name:           "1P Helm upgrade failure preserves status.access",
			cms:            &mockCMS{},
			helm:           &mockHelm{active: true, ensureErr: errors.New("helm upgrade failed")},
			in:             ReconcileComponentInput{Namespace: "xmc", Name: "ch", Generation: 2, ExistingObservedGeneration: 1, Spec: spec1P, Enabled: true, ExistingConditions: prevReady, ExistingAccess: prevAccess},
			wantErr:        true,
			wantState:      componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION,
			wantObsGen:     2,
			wantReady:      ConditionStatusFalse,
			wantReadyRsn:   ReasonHelmUpgradeFailed,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantStalledGen: 2,
			wantAccessKept: true,
		},
		{
			name: "recovery pass after Synced=False executes UpdateObservedGeneration even when Ready at current generation is recent",
			cms:  &mockCMS{},
			in: ReconcileComponentInput{
				Namespace: "xmc", Name: "ch", Generation: 2, Spec: spec3P, Enabled: true,
				ExistingConditions: []Condition{
					{Type: ConditionTypeReady, Status: ConditionStatusTrue, ObservedGeneration: 2, Reason: ReasonComponentHealthy, Message: "Ready", LastTransitionTime: time.Now().UTC()},
					{Type: ConditionTypeSynced, Status: ConditionStatusFalse, ObservedGeneration: 2, Reason: ReasonCMSSyncFailed, Message: "cms down", LastTransitionTime: time.Now().UTC()},
				},
			},
			wantState:      componentspb.ComponentState_COMPONENT_STATE_ENABLED,
			wantObsGen:     2,
			wantReady:      ConditionStatusTrue,
			wantReadyRsn:   ReasonComponentHealthy,
			wantSynced:     ConditionStatusTrue,
			wantSyncedRsn:  ReasonCMSSynced,
			wantAccessKept: true,
			wantObsCall:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var helmMgr helm.HelmManager
			if tt.helm != nil {
				helmMgr = tt.helm
			}
			r, _ := NewReconciler(tt.cms, prober, helmMgr)
			res, err := r.ReconcileComponent(ctx, tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ReconcileComponent() error = %v, wantErr %v", err, tt.wantErr)
			}
			if res.State != tt.wantState {
				t.Errorf("State = %v, want %v", res.State, tt.wantState)
			}
			if res.ObservedGeneration != tt.wantObsGen {
				t.Errorf("ObservedGeneration = %d, want %d", res.ObservedGeneration, tt.wantObsGen)
			}
			ready := findCondition(res.Conditions, ConditionTypeReady)
			if ready == nil || ready.Status != tt.wantReady || ready.Reason != tt.wantReadyRsn {
				t.Errorf("Ready condition = %+v, want %s/%s", ready, tt.wantReady, tt.wantReadyRsn)
			}
			synced := findCondition(res.Conditions, ConditionTypeSynced)
			if synced == nil || synced.Status != tt.wantSynced || synced.Reason != tt.wantSyncedRsn {
				t.Errorf("Synced condition = %+v, want %s/%s", synced, tt.wantSynced, tt.wantSyncedRsn)
			}
			if tt.wantStalledGen != 0 {
				stalled := findCondition(res.Conditions, ConditionTypeStalled)
				if stalled == nil || stalled.Status != ConditionStatusTrue || stalled.ObservedGeneration != tt.wantStalledGen {
					t.Errorf("Stalled condition = %+v, want True at ObservedGeneration=%d", stalled, tt.wantStalledGen)
				}
			}
			if tt.wantAccessKept {
				if diff := cmp.Diff(prevAccess, res.Access); diff != "" {
					t.Errorf("Access mismatch (-want +got):\n%s", diff)
				}
			}
			if tt.wantObsCall && tt.cms.lastObsReq == nil {
				t.Error("expected UpdateObservedGeneration to be called on CMS recovery, got nil")
			}
		})
	}
}

func TestReconcileComponent_AppliedIntentLogLevel(t *testing.T) {
	tests := []struct {
		name                string
		reported, committed int64
		reportedID          string
		committedID         int64
		wantLevel           slog.Level
		wantComponentID     string
	}{
		{name: "first apply without a reported generation", reported: 0, committed: 1, committedID: 1, wantLevel: slog.LevelInfo, wantComponentID: "1"},
		{name: "unchanged generation and ComponentId re-applied every pass", reported: 4, committed: 4, reportedID: "1", committedID: 1, wantLevel: slog.LevelDebug, wantComponentID: "1"},
		{name: "newly committed generation", reported: 4, committed: 5, reportedID: "1", committedID: 1, wantLevel: slog.LevelInfo, wantComponentID: "1"},
		{name: "new ComponentId at the same generation", reported: 4, committed: 4, reportedID: "1", committedID: 2, wantLevel: slog.LevelInfo, wantComponentID: "2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := NewReconciler(&mockCMS{componentGen: tt.committed, componentID: tt.committedID}, nil, nil)
			if err != nil {
				t.Fatalf("NewReconciler() error = %v", err)
			}
			ctx, logs := recordLogs()
			in := ReconcileComponentInput{
				Namespace:           "xmc",
				Name:                "redpanda",
				Generation:          7,
				UID:                 "uid-a",
				ComponentGeneration: tt.reported,
				ComponentID:         tt.reportedID,
				Enabled:             true,
				Spec:                &componentspb.ComponentSpec{Type: componentspb.ComponentType_COMPONENT_TYPE_CUSTOM_1P_COMPONENT},
			}
			if _, err := r.ReconcileComponent(ctx, in); err != nil {
				t.Fatalf("ReconcileComponent() error = %v", err)
			}
			got := logs.singleRecord(t, appliedIntentMessage)
			if got.level != tt.wantLevel {
				t.Errorf("%q level = %v, want %v", appliedIntentMessage, got.level, tt.wantLevel)
			}
			want := map[string]any{"previousComponentGeneration": tt.reported, "previousComponentId": tt.reportedID, "componentId": tt.wantComponentID}
			gotAttrs := make(map[string]any, len(want))
			for key := range want {
				gotAttrs[key] = got.attrs[key]
			}
			if diff := cmp.Diff(want, gotAttrs); diff != "" {
				t.Errorf("%q attributes mismatch (-want +got):\n%s", appliedIntentMessage, diff)
			}
		})
	}
}

func TestApplyIntentResponse(t *testing.T) {
	enabled := componentspb.ComponentState_COMPONENT_STATE_ENABLED
	pending := componentspb.ComponentState_COMPONENT_STATE_PENDING_RECONCILIATION
	tests := []struct {
		name    string
		resp    *componentspb.SetComponentIntentResponse
		wantRes ReconcileResult
	}{
		{name: "nil response", wantRes: ReconcileResult{State: pending, ComponentGeneration: 2}},
		{name: "no component", resp: &componentspb.SetComponentIntentResponse{}, wantRes: ReconcileResult{State: pending, ComponentGeneration: 2}},
		{name: "status and generation", resp: &componentspb.SetComponentIntentResponse{Component: &componentspb.Component{
			Spec:   &componentspb.ComponentSpec{Generation: 5},
			Status: &componentspb.ComponentAccessStatus{State: enabled},
		}}, wantRes: ReconcileResult{State: enabled, ComponentGeneration: 5}},
		{name: "unknown generation keeps previous", resp: &componentspb.SetComponentIntentResponse{Component: &componentspb.Component{
			Status: &componentspb.ComponentAccessStatus{State: enabled},
		}}, wantRes: ReconcileResult{State: enabled, ComponentGeneration: 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := ReconcileResult{State: pending, ComponentGeneration: 2}
			applyIntentResponse(&res, tt.resp)
			if diff := cmp.Diff(tt.wantRes, res); diff != "" {
				t.Errorf("applyIntentResponse() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
