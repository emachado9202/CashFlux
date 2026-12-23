// SPDX-License-Identifier: MIT

package memberrole

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

func TestMayReplace(t *testing.T) {
	ana := domain.Member{ID: "ana", Name: "Ana", Role: domain.RoleOwner}
	ben := domain.Member{ID: "ben", Name: "Ben", Role: domain.RoleAdmin}
	cleo := domain.Member{ID: "cleo", Name: "Cleo", Role: domain.RoleViewer}
	with := func(m domain.Member, change func(*domain.Member)) domain.Member { change(&m); return m }
	home := []domain.Member{ana, ben, cleo}
	for name, test := range map[string]struct {
		before, after []domain.Member
		editor        bool
	}{
		"the same people":                  {home, []domain.Member{cleo, ana, ben}, true},
		"another name, colour":             {home, []domain.Member{ana, with(ben, func(m *domain.Member) { m.Name, m.Color = "Benno", "#123456" }), cleo}, true},
		"a role written out":               {[]domain.Member{ana, with(ben, func(m *domain.Member) { m.Role = "" })}, home[:2], true},
		"an editor who would become owner": {home, []domain.Member{ana, with(ben, func(m *domain.Member) { m.Role = domain.RoleOwner }), cleo}, false},
		"a viewer who could edit":          {home, []domain.Member{ana, ben, with(cleo, func(m *domain.Member) { m.Role = domain.RoleAdmin })}, false},
		"an owner who is missing":          {home, home[1:], false},
		"from before somebody joined":      {home, home[:2], false},
		"nobody in the file":               {home, nil, false},
		"nobody here":                      {nil, home, true},
		"nobody is an owner here":          {home[1:], home, true},
	} {
		for role, want := range map[domain.MemberRole]bool{domain.RoleOwner: true, domain.RoleAdmin: test.editor, domain.RoleViewer: len(test.before) == 0} {
			if got := MayReplace(role, test.before, test.after); got != want {
				t.Errorf("%s, %s: %v, want %v", name, role, got, want)
			}
		}
	}
}
