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

	timestamppb "google.golang.org/protobuf/types/known/timestamppb"

	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
)

func validCreateWorkUnitRequest() *essmsgpb.CreateWorkUnitRequest {
	return &essmsgpb.CreateWorkUnitRequest{
		Parent: "experiments/123",
		WorkUnit: &essmsgpb.WorkUnit{
			Executable: &essmsgpb.Executable{
				SchedulingConstraints: &essmsgpb.SchedulingConstraints{
					QueueName: "queue",
				},
				Type: &essmsgpb.Executable_Jobset{Jobset: &essmsgpb.JobSetExecutable{
					Jobs: []*essmsgpb.KubernetesJob{
						{
							Name:     "job1",
							Replicas: 1,
							Spec: &essmsgpb.ExecutableSpec{
								DockerImage: "image",
								Resources: &essmsgpb.ResourceSet{
									Resources: &essmsgpb.ResourceSet_CpuResources{CpuResources: &essmsgpb.CpuResources{
										CpuMillicores: 1,
										MemoryBytes:   1,
									}},
								},
							},
						},
					},
				}},
			},
			WorkUnitType: essmsgpb.WorkUnit_STANDARD,
		},
	}
}

func TestValidateCreateWorkUnitRequest(t *testing.T) {
	validReq := validCreateWorkUnitRequest()

	tests := []struct {
		name    string
		req     *essmsgpb.CreateWorkUnitRequest
		wantErr error
	}{
		{
			name:    "nil_request",
			req:     nil,
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_parent",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.Parent = "invalid/123"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_work_unit",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "name_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Name = "experiments/123/workUnits/1"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "create_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.CreateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "update_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.UpdateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "current_work_unit_execution_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.CurrentWorkUnitExecution = &essmsgpb.WorkUnitExecution{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_tags",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Tags = make([]string, maxTags+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tag_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Tags = []string{strings.Repeat("a", maxTagLen+1)}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "notes_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Notes = strings.Repeat("a", maxNotesLen+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_urls",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Urls = make([]*essmsgpb.Url, maxURLs+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "url_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Urls = []*essmsgpb.Url{
					{
						Url: strings.Repeat("a", maxURLLen+1),
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_executable",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.Executable = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "work_unit_type_unspecified",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateWorkUnitRequest) {
				r.WorkUnit.WorkUnitType = essmsgpb.WorkUnit_WORK_UNIT_TYPE_UNSPECIFIED
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name:    "valid_request",
			req:     validReq,
			wantErr: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateWorkUnitRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateWorkUnitRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}

// batchCreateRequest returns a valid batch of n requests under experiments/123, mutated by fn.
func batchCreateRequest(n int, fn func(req *essmsgpb.BatchCreateWorkUnitsRequest)) *essmsgpb.BatchCreateWorkUnitsRequest {
	req := &essmsgpb.BatchCreateWorkUnitsRequest{Parent: "experiments/123"}
	for i := range n {
		inner := prototest.Modify(baseWorkUnitReqWithSuccessPolicy, func(r *essmsgpb.CreateWorkUnitRequest) {
			r.Parent = ""
			r.WorkUnit.TrialId = strings.Repeat("t", i+1)
		})
		req.Requests = append(req.Requests, inner)
	}
	return prototest.Modify(req, fn)
}

func TestValidateBatchCreateWorkUnitsRequest(t *testing.T) {
	tests := []struct {
		name    string
		req     *essmsgpb.BatchCreateWorkUnitsRequest
		wantMsg string
	}{
		{name: "valid with empty inner parents", req: batchCreateRequest(3, nil)},
		{name: "valid with matching inner parent", req: batchCreateRequest(2, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[1].Parent = "experiments/123" })},
		{name: "valid at max batch size", req: batchCreateRequest(maxBatchCreateWorkUnits, nil)},
		{name: "valid with repeated empty trial IDs", req: batchCreateRequest(2, func(r *essmsgpb.BatchCreateWorkUnitsRequest) {
			r.Requests[0].WorkUnit.TrialId = ""
			r.Requests[1].WorkUnit.TrialId = ""
		})},
		{name: "nil request", req: nil, wantMsg: "parent must be in the format"},
		{name: "invalid parent", req: batchCreateRequest(1, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Parent = "experiments/abc" }), wantMsg: "parent must be in the format"},
		{name: "no requests", req: batchCreateRequest(0, nil), wantMsg: "between 1 and 500 requests, got 0"},
		{name: "too many requests", req: batchCreateRequest(maxBatchCreateWorkUnits+1, nil), wantMsg: "between 1 and 500 requests, got 501"},
		{name: "mismatched inner parent", req: batchCreateRequest(2, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[1].Parent = "experiments/124" }), wantMsg: `requests[1]: parent must be empty or "experiments/123"`},
		{name: "work unit ID set", req: batchCreateRequest(1, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[0].WorkUnitId = 7 }), wantMsg: "work_unit_id must be unset"},
		{name: "nil inner request", req: batchCreateRequest(2, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[1] = nil }), wantMsg: "requests[1]: request cannot be nil"},
		{name: "nil inner work unit", req: batchCreateRequest(2, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[1].WorkUnit = nil }), wantMsg: "requests[1]: work_unit cannot be nil"},
		{name: "invalid inner work unit", req: batchCreateRequest(1, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[0].WorkUnit.Executable = nil }), wantMsg: "work_unit.executable cannot be nil"},
		{name: "duplicate trial IDs", req: batchCreateRequest(3, func(r *essmsgpb.BatchCreateWorkUnitsRequest) { r.Requests[2].WorkUnit.TrialId = "t" }), wantMsg: `requests[2]: work_unit.trial_id "t" is not unique`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xid, err := ValidateBatchCreateWorkUnitsRequest(tt.req)
			if tt.wantMsg == "" {
				if err != nil || xid != 123 {
					t.Errorf("ValidateBatchCreateWorkUnitsRequest() = (%d, %v), want (123, nil)", xid, err)
				}
				return
			}
			if !errors.Is(err, grpcerr.ErrInvalidArgument) || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("ValidateBatchCreateWorkUnitsRequest() = %v, want InvalidArgument containing %q", err, tt.wantMsg)
			}
		})
	}
}
