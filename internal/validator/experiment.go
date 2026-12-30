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
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	xidmessagespb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/internal/grpcerr"
)

const (
	// These are just some arbitrary limits for sanity. We don't expect users to hit these limits,
	// and if they are, they're probably doing something weird or wrong anyways.
	// maxTags defines the maximum number of tags an experiment can have.
	maxTags = 1000
	// maxTagLen defines the maximum character length of a tag string.
	maxTagLen = 51200 // 50 KiB
	// maxNotesLen defines the maximum character length of the notes field.
	maxNotesLen = 51200 // 50 KiB
	// maxURLs defines the maximum number of URLs an experiment can have.
	maxURLs = 1000
	// maxURLLen defines the maximum character length of a URL string.
	maxURLLen = 51200 // 50 KiB
)

// ValidateCreateExperimentRequest validates the given CreateExperimentRequest.
func ValidateCreateExperimentRequest(in *essmsgpb.CreateExperimentRequest) error {
	if in == nil {
		return fmt.Errorf("request cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if in.GetExperiment() == nil {
		return fmt.Errorf("experiment cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	exp := in.GetExperiment()
	if exp.GetName() != "" {
		return fmt.Errorf("experiment.name must be empty for CreateExperimentRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if exp.GetCreator() != "" {
		return fmt.Errorf("experiment.creator must be empty for CreateExperimentRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if strings.TrimSpace(exp.GetTitle()) == "" {
		return fmt.Errorf("experiment.title must be set and not only contain whitespace: %w", grpcerr.ErrInvalidArgument)
	}
	if exp.GetCreateTime() != nil {
		return fmt.Errorf("experiment.create_time must be empty for CreateExperimentRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if exp.GetUpdateTime() != nil {
		return fmt.Errorf("experiment.update_time must be empty for CreateExperimentRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if exp.GetStatus() != nil {
		return fmt.Errorf("experiment.status must be empty for CreateExperimentRequest: %w", grpcerr.ErrInvalidArgument)
	}
	// experiment_type is immutable after creation, so an unknown value must not be persisted.
	if expType := exp.GetExperimentType(); !isKnownEnumValue(expType) {
		return fmt.Errorf("experiment.experiment_type %d is not a known type: %w", expType, grpcerr.ErrInvalidArgument)
	}
	// Only studies carry a study config; UNSPECIFIED is stored as STANDARD.
	if exp.GetExperimentType() != essmsgpb.Experiment_STUDY && exp.GetStudyConfig() != nil {
		return fmt.Errorf("experiment.study_config must be unset unless experiment.experiment_type is STUDY: %w", grpcerr.ErrInvalidArgument)
	}
	if err := validateExperimentStudyConfig(exp); err != nil {
		return err
	}
	if err := validateExperimentACLs(exp.GetAcls()); err != nil {
		return err
	}
	return validateExperimentMetadata(exp)
}

// isKnownEnumValue reports whether e is a value declared by its enum. Values unknown to this server
// must not be persisted in fields that cannot be updated later.
func isKnownEnumValue(e protoreflect.Enum) bool {
	return e.Descriptor().Values().ByNumber(e.Number()) != nil
}

// validateExperimentACLs rejects malformed ACLs on experiment creation. Unset or empty ACLs are
// valid because FillExperimentDefaultACLs grants the creator OWNER. Otherwise, every role must name
// a principal and, as for any root XID, at least one owner must be listed.
func validateExperimentACLs(acls *xidmessagespb.XidAcls) error {
	if err := validateACLRoles(acls); err != nil {
		return fmt.Errorf("experiment.acls: %w", err)
	}
	if hasACLPrincipals(acls) && len(acls.GetOwners()) == 0 {
		return fmt.Errorf("experiment.acls.owners cannot be empty when writers or readers are set: %w", grpcerr.ErrInvalidArgument)
	}
	return nil
}

func validateExperimentMetadata(exp *essmsgpb.Experiment) error {
	return validateMetadataLimits("experiment", exp.GetTags(), exp.GetNotes(), exp.GetUrls())
}

// validateMetadataLimits enforces the size limits shared by experiment and work unit tags, notes,
// and URLs. The resource prefixes the field names in error messages, e.g. "experiment.tags".
func validateMetadataLimits(resource string, tags []string, notes string, urls []*essmsgpb.Url) error {
	if len(tags) > maxTags {
		return fmt.Errorf("%s.tags cannot contain more than %d tags: %w", resource, maxTags, grpcerr.ErrInvalidArgument)
	}
	for _, tag := range tags {
		if len(tag) > maxTagLen {
			return fmt.Errorf("%s.tags cannot contain tags longer than %d characters: %w", resource, maxTagLen, grpcerr.ErrInvalidArgument)
		}
	}
	if len(notes) > maxNotesLen {
		return fmt.Errorf("%s.notes cannot be longer than %d characters: %w", resource, maxNotesLen, grpcerr.ErrInvalidArgument)
	}
	if len(urls) > maxURLs {
		return fmt.Errorf("%s.urls cannot contain more than %d urls: %w", resource, maxURLs, grpcerr.ErrInvalidArgument)
	}
	for _, url := range urls {
		if len(url.GetUrl()) > maxURLLen {
			return fmt.Errorf("%s.urls cannot contain urls longer than %d characters: %w", resource, maxURLLen, grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}

// immutableExperimentPaths are Experiment fields that clients cannot update via UpdateExperiment.
var immutableExperimentPaths = []string{"experiment_type", "study_config", "study_result"}

// ValidateUpdateExperimentRequest validates updates in UpdateExperimentRequest.
func ValidateUpdateExperimentRequest(req *essmsgpb.UpdateExperimentRequest) error {
	for _, path := range req.GetUpdateMask().GetPaths() {
		if isImmutableExperimentPath(path) {
			return fmt.Errorf("experiment field %q cannot be updated after creation: %w", path, grpcerr.ErrInvalidArgument)
		}
		if path == "title" {
			if strings.TrimSpace(req.GetExperiment().GetTitle()) == "" {
				return fmt.Errorf("experiment title cannot be empty or contain only whitespaces: %w", grpcerr.ErrInvalidArgument)
			}
		}
	}
	return nil
}

// isImmutableExperimentPath reports whether the update mask path names an immutable Experiment
// field or one of its subfields.
func isImmutableExperimentPath(path string) bool {
	for _, field := range immutableExperimentPaths {
		if path == field || strings.HasPrefix(path, field+".") {
			return true
		}
	}
	return false
}
