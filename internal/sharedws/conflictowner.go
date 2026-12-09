// SPDX-License-Identifier: MIT

package sharedws

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// ConflictOwnerVerified reports whether the loaded dataset may be protected
// in conflict copies and then published as the signed-in account's copy.
//
// The dataset owner record is the normal proof: it must name the signed-in
// account on this server. A member of a shared workspace can lack that
// record: it is written when a copy from the server is applied, and a member
// who edits the household before its first copy arrives meets a conflict
// before any copy has been applied. For that member, the workspace binding
// made when this account joined is the proof instead, but only while no
// other account has claimed the dataset: an unclaimed owner, and a member
// binding of this local workspace for this account on this server. A dataset
// claimed by a different account is never accepted (see syncstate.
// DatasetOwnerForeign).
func ConflictOwnerVerified(owner, signedIn syncstate.DatasetOwner, localID string, member *Binding) bool {
	if strings.TrimSpace(signedIn.ServerID) == "" || strings.TrimSpace(signedIn.UserID) == "" {
		return false
	}
	if owner == signedIn {
		return true
	}
	if owner.UserID != "" || member == nil || member.IsOwner() || strings.TrimSpace(localID) == "" {
		return false
	}
	return member.SelfUserID == signedIn.UserID && member.ServerID == signedIn.ServerID && member.LocalID == localID
}
