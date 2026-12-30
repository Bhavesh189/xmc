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

	xidmessagespb "xmanager_cloud/api/protos/xid"
	"xmanager_cloud/internal/grpcerr"
)

func validateRoles(roles []*xidmessagespb.XidAcls_Role) error {
	for _, role := range roles {
		if role.GetPrincipal() == nil {
			return fmt.Errorf("role cannot be nil: %w", grpcerr.ErrInvalidArgument)
		}
	}
	return nil
}

// ValidateCreateXidRequest validates the given CreateXidEntryRequest.
func ValidateCreateXidRequest(in *xidmessagespb.CreateXidEntryRequest) error {
	if in == nil {
		return fmt.Errorf("request cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if in.GetXidEntry() == nil {
		return fmt.Errorf("xid_entry cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if in.GetXidEntry().GetName() != "" {
		return fmt.Errorf("xid_entry.name must be empty for CreateXidEntryRequest: %w", grpcerr.ErrInvalidArgument)
	}
	if in.GetXidEntry().GetOrigin() == nil {
		return fmt.Errorf("xid_entry.origin cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	acls := in.GetXidEntry().GetAcls()
	if parentXID := in.GetXidEntry().GetParentXid(); parentXID != "" {
		if _, err := ValidateXIDName(parentXID); err != nil {
			return fmt.Errorf("xid_entry.parent_xid must be in the format xids/{xid}: %w", err)
		}
	} else if err := validateRootACLs(acls); err != nil {
		return err
	}
	return validateACLRoles(acls)
}

// validateACLRoles rejects ACLs containing a role without a principal in any role list. Nil ACLs
// are valid.
func validateACLRoles(acls *xidmessagespb.XidAcls) error {
	for _, roles := range [][]*xidmessagespb.XidAcls_Role{acls.GetOwners(), acls.GetWriters(), acls.GetReaders()} {
		if err := validateRoles(roles); err != nil {
			return err
		}
	}
	return nil
}

func validateRootACLs(acls *xidmessagespb.XidAcls) error {
	if acls == nil {
		return fmt.Errorf("xid_entry.acls cannot be nil: %w", grpcerr.ErrInvalidArgument)
	}
	if len(acls.GetOwners()) == 0 {
		return fmt.Errorf("xid_entry.acls.owners cannot be empty for an XID with no parent: %w", grpcerr.ErrInvalidArgument)
	}
	return nil
}

// hasACLPrincipals reports whether the ACLs list at least one role in any role list. Callers must
// reject roles without a principal first (see validateACLRoles).
func hasACLPrincipals(acls *xidmessagespb.XidAcls) bool {
	return len(acls.GetOwners())+len(acls.GetWriters())+len(acls.GetReaders()) > 0
}
