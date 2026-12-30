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
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/testing/protocmp"
	essmsgpb "xmanager_cloud/api/protos/experiment"
	xidmessagespb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/internal/prototest"
)

func TestFillExperimentNullValues(t *testing.T) {
	exp := &essmsgpb.Experiment{}
	got := FillExperimentNullValues(exp)
	want := &essmsgpb.Experiment{
		Urls:     []*essmsgpb.Url{},
		Tags:     []string{},
		Priority: essmsgpb.Priority_LOW,
	}
	if diff := cmp.Diff(got, want, protocmp.Transform()); diff != "" {
		t.Errorf("FillExperimentNullValues(%v) returned unexpected diff (-got +want):\n%s", exp, diff)
	}
}

func TestFillExperimentDefaultACLs(t *testing.T) {
	const creator = "creator@example.com"
	creatorOwner := &xidmessagespb.XidAcls{
		Owners: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_User{User: creator}}},
	}
	groupReaders := &xidmessagespb.XidAcls{
		Readers: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_Group{Group: "team@example.com"}}},
	}
	otherWriter := &xidmessagespb.XidAcls{
		Writers: []*xidmessagespb.XidAcls_Role{{Principal: &xidmessagespb.XidAcls_Role_User{User: "other@example.com"}}},
	}
	baseExp := &essmsgpb.Experiment{Title: "title"}

	tests := []struct {
		name     string
		acls     *xidmessagespb.XidAcls
		wantACLs *xidmessagespb.XidAcls
	}{
		{name: "nil_acls_default_to_creator_owner", acls: nil, wantACLs: creatorOwner},
		{name: "empty_acls_default_to_creator_owner", acls: &xidmessagespb.XidAcls{}, wantACLs: creatorOwner},
		{name: "readers_only_unchanged", acls: groupReaders, wantACLs: groupReaders},
		{name: "writers_without_creator_unchanged", acls: otherWriter, wantACLs: otherWriter},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exp := prototest.Modify(baseExp, func(e *essmsgpb.Experiment) { e.Acls = tc.acls })
			want := prototest.Modify(baseExp, func(e *essmsgpb.Experiment) { e.Acls = tc.wantACLs })

			got := FillExperimentDefaultACLs(exp, creator)

			if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
				t.Errorf("FillExperimentDefaultACLs() returned unexpected diff (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFillWorkUnitNullValues(t *testing.T) {
	wu := &essmsgpb.WorkUnit{}
	got := FillWorkUnitNullValues(wu)
	want := &essmsgpb.WorkUnit{
		Urls:     []*essmsgpb.Url{},
		Tags:     []string{},
		Priority: essmsgpb.Priority_LOW,
	}
	if diff := cmp.Diff(got, want, protocmp.Transform()); diff != "" {
		t.Errorf("FillWorkUnitNullValues(%v) returned unexpected diff (-got +want):\n%s", wu, diff)
	}
}

func TestFillArtifactNullValues(t *testing.T) {
	t.Run("basic", func(t *testing.T) {
		art := &essmsgpb.Artifact{}
		got := FillArtifactNullValues(art)
		want := &essmsgpb.Artifact{
			Tags: []string{},
			Url:  &essmsgpb.Url{},
		}
		if diff := cmp.Diff(got, want, protocmp.Transform()); diff != "" {
			t.Errorf("FillArtifactNullValues(%v) returned unexpected diff (-got +want):\n%s", art, diff)
		}
	})

	t.Run("managed_xprof_keeps_unspecified_phase", func(t *testing.T) {
		art := &essmsgpb.Artifact{
			Payload: &essmsgpb.ArtifactPayload{
				Type: &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						DisplayName: "display",
						RunGroup:    "group",
					},
				},
			},
		}
		got := FillArtifactNullValues(art)
		want := &essmsgpb.Artifact{
			Tags: []string{},
			Url:  &essmsgpb.Url{},
			Payload: &essmsgpb.ArtifactPayload{
				Type: &essmsgpb.ArtifactPayload_ManagedXprof{
					ManagedXprof: &essmsgpb.ManagedXprofArtifact{
						DisplayName: "display",
						RunGroup:    "group",
					},
				},
			},
		}
		if diff := cmp.Diff(got, want, protocmp.Transform()); diff != "" {
			t.Errorf("FillArtifactNullValues(%v) returned unexpected diff (-got +want):\n%s", art, diff)
		}
	})
}

func TestDefaultManagedXprofMetadata(t *testing.T) {
	tests := []struct {
		name         string
		mx           *essmsgpb.ManagedXprofArtifact
		expTitle     string
		wid          int64
		wantDisplay  string
		wantRunGroup string
	}{
		{
			name:        "nil_artifact_safely_ignored",
			mx:          nil,
			expTitle:    "my-exp",
			wid:         1,
			wantDisplay: "",
		},
		{
			name: "both_empty_work_unit_parent",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "",
				RunGroup:    "",
			},
			expTitle:     "my-exp",
			wid:          1,
			wantDisplay:  "my-exp_1",
			wantRunGroup: "my-exp",
		},
		{
			name: "both_whitespace_work_unit_parent",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "   ",
				RunGroup:    " ",
			},
			expTitle:     "  my-exp  ",
			wid:          42,
			wantDisplay:  "my-exp_42",
			wantRunGroup: "my-exp",
		},
		{
			name: "both_empty_experiment_parent",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "",
				RunGroup:    "",
			},
			expTitle:     "my-exp",
			wid:          0,
			wantDisplay:  "my-exp",
			wantRunGroup: "my-exp",
		},
		{
			name: "explicit_display_name_empty_run_group",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "custom-display",
				RunGroup:    "",
			},
			expTitle:     "my-exp",
			wid:          2,
			wantDisplay:  "custom-display",
			wantRunGroup: "my-exp",
		},
		{
			name: "empty_display_name_explicit_run_group",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "",
				RunGroup:    "custom-group",
			},
			expTitle:     "my-exp",
			wid:          3,
			wantDisplay:  "my-exp_3",
			wantRunGroup: "custom-group",
		},
		{
			name: "both_explicitly_set",
			mx: &essmsgpb.ManagedXprofArtifact{
				DisplayName: "custom-display",
				RunGroup:    "custom-group",
			},
			expTitle:     "my-exp",
			wid:          5,
			wantDisplay:  "custom-display",
			wantRunGroup: "custom-group",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			DefaultManagedXprofMetadata(tc.mx, tc.expTitle, tc.wid)
			if tc.mx == nil {
				return
			}
			if tc.mx.GetDisplayName() != tc.wantDisplay {
				t.Errorf("DisplayName = %q, want %q", tc.mx.GetDisplayName(), tc.wantDisplay)
			}
			if tc.mx.GetRunGroup() != tc.wantRunGroup {
				t.Errorf("RunGroup = %q, want %q", tc.mx.GetRunGroup(), tc.wantRunGroup)
			}
		})
	}
}

func TestFillXidEntryNullValues(t *testing.T) {
	xid := &xidmessagespb.XidEntry{}
	got := FillXidEntryNullValues(xid)
	want := &xidmessagespb.XidEntry{
		Acls: &xidmessagespb.XidAcls{},
	}
	if diff := cmp.Diff(got, want, protocmp.Transform()); diff != "" {
		t.Errorf("FillXidEntryNullValues(%v) returned unexpected diff (-got +want):\n%s", xid, diff)
	}
}
