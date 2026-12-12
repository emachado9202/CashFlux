// SPDX-License-Identifier: MIT

package categorytree

import (
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

func TestLayout(t *testing.T) {
	cats := []domain.Category{
		{ID: "util", Name: "Utilities"},
		{ID: "ugas", Name: "Gas", ParentID: "util"},
		{ID: "auto", Name: "Auto"},
		{ID: "car", Name: "Car", ParentID: "auto"},
		{ID: "ins", Name: "Insurance", ParentID: "car"},
		{ID: "loop1", Name: "L1", ParentID: "loop2"},
		{ID: "loop2", Name: "L2", ParentID: "loop1"},
	}
	type got struct {
		ID, Parents string
		Depth       int
		Context     bool
	}
	flat := func(rows []Row) []got {
		var out []got
		for _, r := range rows {
			out = append(out, got{r.Category.ID, r.Parents, r.Depth, r.Context})
		}
		return out
	}
	all := flat(Layout(cats, nil))
	wantAll := []got{
		{"auto", "", 0, false}, {"car", "Auto", 1, false}, {"ins", "Auto > Car", 2, false},
		{"util", "", 0, false}, {"ugas", "Utilities", 1, false},
	}
	if !reflect.DeepEqual(all, wantAll) {
		t.Fatalf("Layout(all) = %v, want %v", all, wantAll)
	}
	some := flat(Layout(cats, []domain.Category{cats[4]}))
	wantSome := []got{{"auto", "", 0, true}, {"car", "Auto", 1, true}, {"ins", "Auto > Car", 2, false}}
	if !reflect.DeepEqual(some, wantSome) {
		t.Fatalf("Layout(insurance) = %v, want %v", some, wantSome)
	}
	if rows := Layout(cats, []domain.Category{}); len(rows) != 0 {
		t.Fatalf("an empty offer listed %v", flat(rows))
	}
}
