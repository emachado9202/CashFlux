// SPDX-License-Identifier: MIT

package memberrole

import (
	"maps"
	"slices"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// Roles returns what everyone may do, by id. A role nobody knows, for example from another version,
// allows only looking.
func Roles(members []domain.Member) map[string]domain.MemberRole {
	out := make(map[string]domain.MemberRole, len(members))
	for _, m := range members {
		role := Resolve(m)
		if !Valid(role) {
			role = domain.RoleViewer
		}
		out[m.ID] = role
	}
	return out
}

// MayReplace reports whether somebody with this role may put a household with the members after in the
// place of the one with before. An editor may, as long as everybody stays and may do what they may do now;
// otherwise it takes an owner. A household in which nobody is an owner by name is open to every editor.
func MayReplace(role domain.MemberRole, before, after []domain.Member) bool {
	if CanManageMembers(role) || len(before) == 0 {
		return true
	}
	owned := slices.ContainsFunc(before, func(m domain.Member) bool { return Resolve(m) == domain.RoleOwner })
	return CanEditEntities(role) && (!owned || maps.Equal(Roles(before), Roles(after)))
}
