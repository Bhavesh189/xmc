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
	"fmt"

	essmsgpb "xmanager_cloud/api/protos/experiment"
	"xmanager_cloud/internal/grpcerr"
)

// isManagedXprofArtifact reports whether the artifact carries a ManagedXprof
// payload. ManagedXprof artifacts are enriched with their MLRun URL on the ESS
// read path, so unlike other artifacts they carry no URL at creation time.
func isManagedXprofArtifact(art *essmsgpb.Artifact) bool {
	return art.GetPayload().GetManagedXprof() != nil
}

// ValidateCreateArtifactRequest validates the given CreateArtifactRequest.
func ValidateCreateArtifactRequest(in *essmsgpb.CreateArtifactRequest) error {
	if in == nil {
		return fmt.Errorf("request cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}

	_, _, err := ValidateArtifactParent(in.GetParent())
	if err != nil {
		return fmt.Errorf("parent must be in the format experiments/{xid} or experiments/{xid}/workUnits/{wid}: %w", err)
	}

	if in.GetArtifact() == nil {
		return fmt.Errorf("artifact cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}

	art := in.GetArtifact()
	if art.GetName() != "" || art.GetParent() != "" || art.GetCreateTime() != nil || art.GetUpdateTime() != nil {
		return fmt.Errorf("artifact name, parent, create_time, and update_time must be empty for CreateArtifactRequest: %w", grpcerr.ErrInvalidArgument)
	}
	return validateArtifactMetadata(art)
}

func validateArtifactMetadata(art *essmsgpb.Artifact) error {
	if !isManagedXprofArtifact(art) && art.GetUrl().GetUrl() == "" {
		return fmt.Errorf("artifact.url.url must be set: %w", grpcerr.ErrInvalidArgument)
	}
	if len(art.GetUrl().GetUrl()) > maxURLLen {
		return fmt.Errorf("artifact.url.url cannot be longer than %d characters: %w", maxURLLen, grpcerr.ErrInvalidArgument)
	}
	// Artifacts carry a single URL (validated above) rather than a URL list.
	if err := validateMetadataLimits("artifact", art.GetTags(), art.GetNotes(), nil); err != nil {
		return err
	}
	if info := art.GetAdditionalInfo(); info != nil {
		if info.GetContent() == nil {
			return fmt.Errorf("artifact.additional_info.content must be set when additional_info is provided: %w", grpcerr.ErrInvalidArgument)
		}
	}
	if payload := art.GetPayload(); payload != nil {
		if err := validatePayload(payload); err != nil {
			return err
		}
	}
	return nil
}

func validatePayload(payload *essmsgpb.ArtifactPayload) error {
	if payload.GetType() == nil {
		return fmt.Errorf("artifact.payload.type must be set when payload is provided: %w", grpcerr.ErrInvalidArgument)
	}
	switch p := payload.Type.(type) {
	case *essmsgpb.ArtifactPayload_ManagedXprof:
		// DisplayName and RunGroup are optional on creation; when left empty, ESS
		// populates them with default values derived from the parent experiment title
		// and work unit ID.
	case *essmsgpb.ArtifactPayload_CodeSource:
		if p.CodeSource.GetTitle() == "" {
			return fmt.Errorf("artifact.payload.code_source.title must be set: %w", grpcerr.ErrInvalidArgument)
		}
		if p.CodeSource.GetCodeBlock() == "" {
			return fmt.Errorf("artifact.payload.code_source.code_block must be set: %w", grpcerr.ErrInvalidArgument)
		}
	case *essmsgpb.ArtifactPayload_Text:
		if p.Text.GetTitle() == "" {
			return fmt.Errorf("artifact.payload.text.title must be set: %w", grpcerr.ErrInvalidArgument)
		}
		if p.Text.GetText() == "" {
			return fmt.Errorf("artifact.payload.text.text must be set: %w", grpcerr.ErrInvalidArgument)
		}
	case *essmsgpb.ArtifactPayload_Url:
		if p.Url.GetUrl() == "" {
			return fmt.Errorf("artifact.payload.url.url must be set: %w", grpcerr.ErrInvalidArgument)
		}
	case *essmsgpb.ArtifactPayload_Chart:
		if len(p.Chart.GetMetricNames()) == 0 {
			return fmt.Errorf("artifact.payload.chart.metric_names must not be empty: %w", grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}
