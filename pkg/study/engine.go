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

// Package study defines the StudyEngine abstraction and sentinel errors for study orchestration.
package study

import (
	"context"
	"errors"

	"google.golang.org/protobuf/types/known/structpb"
	spb "xmanager_cloud/api/protos/experiment"
)

// ErrInvalidStudyConfig marks permanent study configuration or validation rejections that must not
// be retried across reconcile ticks.
var ErrInvalidStudyConfig = errors.New("invalid study config")

// TrialState represents the terminal state of a trial in the optimization engine.
type TrialState int

const (
	// TrialStateUnspecified indicates a non-terminal or unknown trial state.
	TrialStateUnspecified TrialState = iota
	// TrialStateSucceeded indicates a feasible completed trial with a final measurement.
	TrialStateSucceeded
	// TrialStateInfeasible indicates a trial marked infeasible in the optimization engine.
	TrialStateInfeasible
)

// TrialSuggestion holds a suggested Vizier trial ID and its converted parameter values.
type TrialSuggestion struct {
	TrialID    string
	Parameters *structpb.Struct
}

// CompleteTrialParams specifies how to mark a trial complete in the study engine.
type CompleteTrialParams struct {
	StudyName        string
	TrialID          string
	Infeasible       bool
	InfeasibleReason string
	MetricID         string
	Value            float64
	Step             int64
}

// StudyEngine registers and orchestrates hyperparameter optimization studies in an external engine.
type StudyEngine interface {
	// CreateStudy idempotently registers the study identified by xid with cfg and returns the
	// backend study resource name.
	CreateStudy(ctx context.Context, xid int64, cfg *spb.StudyConfig) (string, error)
	// SuggestTrials requests up to count trial suggestions for studyName using clientID for
	// idempotent retry semantics.
	SuggestTrials(ctx context.Context, studyName string, count int32, clientID string) ([]TrialSuggestion, error)
	// ListTerminalTrialStates returns the terminal state (SUCCEEDED or INFEASIBLE) of each
	// terminal trial under studyName in the backend engine.
	ListTerminalTrialStates(ctx context.Context, studyName string) (map[string]TrialState, error)
	// CompleteTrial marks the trial identified by params as SUCCEEDED or INFEASIBLE in the backend
	// engine.
	CompleteTrial(ctx context.Context, params CompleteTrialParams) error
}
