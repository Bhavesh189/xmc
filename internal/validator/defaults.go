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

	essmsgpb "xmanager_cloud/api/protos/experiment"
	xidmessagespb "xmanager_cloud/api/protos/xid"
)

// FillExperimentNullValues fills in any null values in the Experiment proto with default values.
// This is necessary for fields that are optional in the proto definition, but are actually
// required in the database schema.
func FillExperimentNullValues(exp *essmsgpb.Experiment) *essmsgpb.Experiment {
	if exp.GetUrls() == nil {
		exp.Urls = []*essmsgpb.Url{}
	}
	if exp.GetTags() == nil {
		exp.Tags = []string{}
	}
	if exp.Priority == essmsgpb.Priority_PRIORITY_UNSPECIFIED {
		exp.Priority = essmsgpb.Priority_LOW
	}
	return exp
}

// FillExperimentDefaultACLs grants the creator OWNER on an experiment whose ACLs are unset or list
// no principals in any role. ACLs that list at least one principal are returned unchanged, so the
// server never rewrites access that the caller specified explicitly. Like FillExperimentNullValues,
// it modifies exp in place and returns it.
func FillExperimentDefaultACLs(exp *essmsgpb.Experiment, creator string) *essmsgpb.Experiment {
	if hasACLPrincipals(exp.GetAcls()) {
		return exp
	}
	exp.Acls = &xidmessagespb.XidAcls{
		Owners: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_User{User: creator}}},
	}
	return exp
}

// FillWorkUnitNullValues fills in any null values in the WorkUnit proto with default values.
// This is necessary for fields that are optional in the proto definition, but are actually
// required in the database schema.
func FillWorkUnitNullValues(wu *essmsgpb.WorkUnit) *essmsgpb.WorkUnit {
	if wu.GetUrls() == nil {
		wu.Urls = []*essmsgpb.Url{}
	}
	if wu.GetTags() == nil {
		wu.Tags = []string{}
	}
	if wu.Priority == essmsgpb.Priority_PRIORITY_UNSPECIFIED {
		wu.Priority = essmsgpb.Priority_LOW
	}
	return wu
}

// FillArtifactNullValues fills in any null values in the Artifact proto with default values.
// This is necessary for fields that are optional in the proto definition, but are actually
// required in the database schema.
func FillArtifactNullValues(art *essmsgpb.Artifact) *essmsgpb.Artifact {
	if art.GetTags() == nil {
		art.Tags = []string{}
	}
	if art.Priority == 0 && art.Url != nil && art.Url.Priority != 0 {
		art.Priority = art.Url.Priority
	} else if art.Priority != 0 && art.Url != nil && art.Url.Priority == 0 {
		art.Url.Priority = art.Priority
	}
	// A non-nil Url avoids nil-pointer dereferences in downstream Spanner
	// mutations, which read Url subfields unconditionally. ManagedXprof artifacts
	// legitimately carry no URL at creation, so this guard covers them too.
	if art.Url == nil {
		art.Url = &essmsgpb.Url{}
	}
	return art
}

// DefaultManagedXprofMetadata populates fallback values for DisplayName and RunGroup
// when they are empty or contain only whitespace. DisplayName defaults to
// "<expTitle>_<wid>" (or "<expTitle>" if not attached to a work unit), and RunGroup
// defaults to "<expTitle>".
func DefaultManagedXprofMetadata(mx *essmsgpb.ManagedXprofArtifact, expTitle string, wid int64) {
	if mx == nil {
		return
	}
	cleanedExp := strings.TrimSpace(expTitle)
	if strings.TrimSpace(mx.GetDisplayName()) == "" {
		if wid > 0 {
			mx.DisplayName = fmt.Sprintf("%s_%d", cleanedExp, wid)
		} else {
			mx.DisplayName = cleanedExp
		}
	}
	if strings.TrimSpace(mx.GetRunGroup()) == "" {
		mx.RunGroup = cleanedExp
	}
}

// FillXidEntryNullValues fills in any null values in the XidEntry proto with default values.
// This is necessary for fields that are optional in the proto definition, but are actually
// required in the database schema.
func FillXidEntryNullValues(xidEntry *xidmessagespb.XidEntry) *xidmessagespb.XidEntry {
	if xidEntry.GetAcls() == nil {
		xidEntry.Acls = &xidmessagespb.XidAcls{}
	}
	return xidEntry
}
