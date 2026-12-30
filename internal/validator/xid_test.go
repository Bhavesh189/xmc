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
	"testing"

	"google.golang.org/protobuf/proto"
	xidmessagespb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/internal/grpcerr"
	"xmanager_cloud/internal/prototest"
)

func TestValidateCreateXidRequest(t *testing.T) {
	validReq := &xidmessagespb.CreateXidEntryRequest{
		XidEntry: &xidmessagespb.XidEntry{
			Acls: &xidmessagespb.XidAcls{
				Owners: []*xidmessagespb.XidAcls_Role{
					{Principal: &xidmessagespb.XidAcls_Role_Group{Group: "group"}},
				},
			},
			Origin: &xidmessagespb.OriginatingSystem{},
		},
	}

	tests := []struct {
		name    string
		req     *xidmessagespb.CreateXidEntryRequest
		wantErr error
	}{
		{
			name:    "nil_request",
			req:     nil,
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name:    "nil_xid_entry",
			req:     &xidmessagespb.CreateXidEntryRequest{},
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "xid_entry_name_not_empty",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Name = proto.String("xids/123")
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_acls",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Acls = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "empty_acls",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Acls = &xidmessagespb.XidAcls{}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "nil_origin",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Origin = nil
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_owner_role",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Acls.Owners = []*xidmessagespb.XidAcls_Role{{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_writer_role",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Acls.Writers = []*xidmessagespb.XidAcls_Role{{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name: "invalid_reader_role",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.Acls.Readers = []*xidmessagespb.XidAcls_Role{{}}
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
		{
			name:    "valid_request",
			req:     validReq,
			wantErr: nil,
		},
		{
			name: "valid_parent_xid",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.ParentXid = proto.String("xids/123")
			}),
			wantErr: nil,
		},
		{
			name: "valid_parent_xid_nil_acls",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.ParentXid = proto.String("xids/123")
				r.XidEntry.Acls = nil
			}),
			wantErr: nil,
		},
		{
			name: "invalid_parent_xid",
			req: prototest.Modify(validReq, func(r *xidmessagespb.CreateXidEntryRequest) {
				r.XidEntry.ParentXid = proto.String("invalid/123")
			}),
			wantErr: grpcerr.ErrInvalidArgument,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCreateXidRequest(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateCreateXidRequest(%v) returned unexpected error: %v, want %v", tc.req, err, tc.wantErr)
			}
		})
	}
}
