// Copyright 2025 Google LLC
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

package validator

import (
	"errors"
	"strings"
	"testing"
	"time"

	fmpb "google.golang.org/protobuf/types/known/fieldmaskpb"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"

	essmsgpb "xmanager_cloud/api/protos/experiment"
	xidmessagespb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/internal/experiment/experimenttest"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
)

func TestValidateCreateExperimentRequest(t *testing.T) {
	validReq := &essmsgpb.CreateExperimentRequest{
		Experiment: &essmsgpb.Experiment{
			Title: "title",
			Acls:  &xidmessagespb.XidAcls{},
		},
	}

	tests := []struct {
		name    string
		req     *essmsgpb.CreateExperimentRequest
		wantErr error
	}{
		{
			name:    "nil_request",
			req:     nil,
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name:    "nil_experiment",
			req:     &essmsgpb.CreateExperimentRequest{},
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "name_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Name = "experiments/123"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "creator_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Creator = "user"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "title_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Title = ""
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "title_whitespace",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Title = " "
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "experiment_type_unknown",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.ExperimentType = essmsgpb.Experiment_ExperimentType(99)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			// study_config rules are covered by TestValidateCreateExperimentRequest_StudyConfig.
			name: "experiment_type_study",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.ExperimentType = essmsgpb.Experiment_STUDY
				r.Experiment.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: experimenttest.StudyConfig()}
			}),
			wantErr: nil,
		},
		{
			// An empty study config fails the study config rules.
			name: "study_with_empty_study_config",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.ExperimentType = essmsgpb.Experiment_STUDY
				r.Experiment.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: &essmsgpb.StudyConfig{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "standard_with_study_config",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.ExperimentType = essmsgpb.Experiment_STANDARD
				r.Experiment.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: &essmsgpb.StudyConfig{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "unspecified_type_with_study_config",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.TypeConfig = &essmsgpb.Experiment_StudyConfig{StudyConfig: &essmsgpb.StudyConfig{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "create_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.CreateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "update_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.UpdateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "status_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Status = &essmsgpb.ExperimentStatus{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_tags",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Tags = make([]string, maxTags+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tag_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Tags = []string{strings.Repeat("a", maxTagLen+1)}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "notes_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Notes = strings.Repeat("a", maxNotesLen+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_urls",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Urls = make([]*essmsgpb.Url, maxURLs+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "url_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Urls = []*essmsgpb.Url{
					{
						Url: strings.Repeat("a", maxURLLen+1),
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			// Unset ACLs are defaulted to the creator by FillExperimentDefaultACLs.
			name: "nil_acls",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Acls = nil
			}),
			wantErr: nil,
		},
		{
			name: "acls_role_without_principal",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Acls = &xidmessagespb.XidAcls{Owners: []*xidmessagespb.XidAcls_Role{{}}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "acls_writers_without_owners",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Acls = &xidmessagespb.XidAcls{
					Writers: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_User{User: "user@example.com"}}},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "acls_with_owner",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateExperimentRequest) {
				r.Experiment.Acls = &xidmessagespb.XidAcls{
					Owners:  []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_User{User: "user@example.com"}}},
					Readers: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_Group{Group: "team@example.com"}}},
				}
			}),
			wantErr: nil,
		},
		{
			name:    "valid_request",
			req:     validReq,
			wantErr: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateExperimentRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateExperimentRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

func TestValidateUpdateExperimentRequest(t *testing.T) {
	validReq := &essmsgpb.UpdateExperimentRequest{
		Experiment: &essmsgpb.Experiment{
			Title: "title",
		},
		UpdateMask: &fmpb.FieldMask{Paths: []string{"title"}},
	}
	withMaskPaths := func(paths ...string) *essmsgpb.UpdateExperimentRequest {
		return prototest.Modify(validReq, func(r *essmsgpb.UpdateExperimentRequest) {
			r.UpdateMask = &fmpb.FieldMask{Paths: paths}
		})
	}

	tests := []struct {
		name    string
		req     *essmsgpb.UpdateExperimentRequest
		wantErr error
	}{
		{
			name: "title_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.UpdateExperimentRequest) {
				r.Experiment.Title = ""
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "title_whitespace",
			req: prototest.Modify(validReq, func(r *essmsgpb.UpdateExperimentRequest) {
				r.Experiment.Title = " "
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name:    "valid_request",
			req:     validReq,
			wantErr: nil,
		},
		{
			name: "title_empty_no_mask",
			req: prototest.Modify(validReq, func(r *essmsgpb.UpdateExperimentRequest) {
				r.Experiment.Title = ""
				r.UpdateMask = &fmpb.FieldMask{Paths: []string{}}
			}),
			wantErr: nil,
		},
		{name: "immutable_experiment_type", req: withMaskPaths("title", "experiment_type"), wantErr: grpcerr.ErrInvalidArgument},
		{name: "immutable_study_config", req: withMaskPaths("study_config"), wantErr: grpcerr.ErrInvalidArgument},
		{name: "immutable_study_config_subfield", req: withMaskPaths("study_config.max_trial_budget"), wantErr: grpcerr.ErrInvalidArgument},
		{name: "output_only_study_result", req: withMaskPaths("study_result"), wantErr: grpcerr.ErrInvalidArgument},
		{name: "output_only_study_result_subfield", req: withMaskPaths("study_result.best_trial"), wantErr: grpcerr.ErrInvalidArgument},
		{name: "path_sharing_an_immutable_prefix", req: withMaskPaths("study_configs"), wantErr: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateUpdateExperimentRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateUpdateExperimentRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}
