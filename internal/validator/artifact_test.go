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

func TestValidateCreateArtifactRequest(t *testing.T) {
	validReq := &essmsgpb.CreateArtifactRequest{
		Parent: "experiments/123",
		Artifact: &essmsgpb.Artifact{
			Url: &essmsgpb.Url{
				Url: "http://example.com",
			},
			Payload: &essmsgpb.ArtifactPayload{
				Type: &essmsgpb.ArtifactPayload_Text{
					Text: &essmsgpb.TextArtifact{
						Title: "title",
						Text:  "text",
					},
				},
			},
		},
	}

	tests := []struct {
		name    string
		req     *essmsgpb.CreateArtifactRequest
		wantErr error
	}{
		{
			name:    "nil_request",
			req:     nil,
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_parent",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Parent = "invalid/123"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_artifact",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "name_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Name = "artifacts/1"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "parent_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Parent = "experiments/123"
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "create_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.CreateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "update_time_not_empty",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.UpdateTime = timestamppb.New(time.Now())
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_url_non_managed_xprof",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Url = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "empty_url_non_managed_xprof",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Url = &essmsgpb.Url{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			// EXECUTION phase alone must NOT exempt the URL requirement; only a
			// ManagedXprof payload does.
			name: "execution_phase_does_not_exempt_url",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.LifecyclePhase = essmsgpb.Artifact_EXECUTION
				r.Artifact.Url = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "managed_xprof_no_url_ok",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Url = nil
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						DisplayName: "display_name",
						RunGroup:    "run_group",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "url_url_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Url = &essmsgpb.Url{
					Url: strings.Repeat("a", maxURLLen+1),
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "too_many_tags",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Tags = make([]string, maxTags+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "tag_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Tags = []string{strings.Repeat("a", maxTagLen+1)}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "notes_too_long",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Notes = strings.Repeat("a", maxNotesLen+1)
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "payload_missing",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload = nil
			}),
			wantErr: nil,
		},
		{
			name:    "valid_request_exp_parent",
			req:     validReq,
			wantErr: nil,
		},
		{
			name: "valid_request_wu_parent",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Parent = "experiments/123/workUnits/1"
			}),
			wantErr: nil,
		},
		{
			name: "payload_type_nil",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload = &essmsgpb.ArtifactPayload{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "payload_managed_xprof_missing_display_name_is_valid",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						RunGroup: "run_group",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "payload_managed_xprof_missing_run_group_is_valid",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						DisplayName: "display_name",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "payload_code_source_missing_title",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_CodeSource{
					CodeSource: &essmsgpb.CodeSourceArtifact{
						CodeBlock: "code_block",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "payload_code_source_missing_code_block",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_CodeSource{
					CodeSource: &essmsgpb.CodeSourceArtifact{
						Title: "title",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "payload_text_missing_title",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Text{
					Text: &essmsgpb.TextArtifact{
						Text: "text",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "payload_text_missing_text",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Text{
					Text: &essmsgpb.TextArtifact{
						Title: "title",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_request_with_managed_xprof_payload",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						DisplayName: "display_name",
						RunGroup:    "run_group",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "valid_request_with_code_source_payload",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_CodeSource{
					CodeSource: &essmsgpb.CodeSourceArtifact{
						Title:     "title",
						CodeBlock: "code_block",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "valid_request_with_text_payload",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Text{
					Text: &essmsgpb.TextArtifact{
						Title: "title",
						Text:  "text",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "payload_url_missing_url",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Url{
					Url: &essmsgpb.UrlArtifact{
						DisplayName: "Example Link",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_request_with_url_payload",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Url{
					Url: &essmsgpb.UrlArtifact{
						Url:         "http://example.com",
						DisplayName: "Example Link",
					},
				}
			}),
			wantErr: nil,
		},
		{
			name: "payload_chart_missing_metrics",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Chart{
					Chart: &essmsgpb.ChartArtifact{
						Title: "Test Chart",
					},
				}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "valid_request_with_chart_payload",
			req: prototest.Modify(validReq, func(r *essmsgpb.CreateArtifactRequest) {
				r.Artifact.Payload.Type = &essmsgpb.ArtifactPayload_Chart{
					Chart: &essmsgpb.ChartArtifact{
						Title:       "Test Chart",
						MetricNames: []string{"accuracy"},
					},
				}
			}),
			wantErr: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateArtifactRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateArtifactRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}
