// SPDX-License-Identifier: MIT

package categorypicker

import (
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/ui"
)

var testCats = []domain.Category{
	{ID: "util", Name: "Utilities", Kind: domain.KindExpense},
	{ID: "ugas", Name: "Gas", Kind: domain.KindExpense, ParentID: "util"},
	{ID: "auto", Name: "Auto", Kind: domain.KindExpense},
	{ID: "agas", Name: "Gas", Kind: domain.KindExpense, ParentID: "auto"},
	{ID: "car", Name: "Car", Kind: domain.KindExpense, ParentID: "auto"},
	{ID: "ins", Name: "Insurance", Kind: domain.KindExpense, ParentID: "car"},
	{ID: "aah", Name: "Auto & Home", Kind: domain.KindExpense},
	{ID: "sal", Name: "salary", Kind: domain.KindIncome},
	{ID: "i10", Name: "Item 10", Kind: domain.KindExpense},
	{ID: "i9", Name: "Item 9", Kind: domain.KindExpense},
}

type row struct {
	Value, Label, Secondary string
	Depth                   int
	Disabled                bool
	Group                   string
}

func rows(options []ui.PickerOption) []row {
	out := make([]row, 0, len(options))
	for _, o := range options {
		out = append(out, row{o.Value, o.Label, o.Secondary, o.Depth, o.Disabled, o.Group})
	}
	return out
}

func TestOptionsTreeOrderWithParents(t *testing.T) {
	got := rows(Options(testCats, OfKind(testCats, domain.KindExpense), nil))
	want := []row{
		{"auto", "Auto", "", 0, false, ""},
		{"car", "Car", "Auto", 1, false, ""},
		{"ins", "Insurance", "Auto > Car", 2, false, ""},
		{"agas", "Gas", "Auto", 1, false, ""},
		// A sibling whose name starts like another root sorts after that
		// root's whole subtree, not between the root and its children.
		{"aah", "Auto & Home", "", 0, false, ""},
		{"i9", "Item 9", "", 0, false, ""},
		{"i10", "Item 10", "", 0, false, ""},
		{"util", "Utilities", "", 0, false, ""},
		{"ugas", "Gas", "Utilities", 1, false, ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Options =\n%v\nwant\n%v", got, want)
	}
}

func TestOptionsKeepsParentOfOfferedChildDisabled(t *testing.T) {
	offered := []domain.Category{testCats[5], testCats[1]} // Insurance, Utilities > Gas
	got := rows(Options(testCats, offered, nil))
	want := []row{
		{"auto", "Auto", "", 0, true, ""},
		{"car", "Car", "Auto", 1, true, ""},
		{"ins", "Insurance", "Auto > Car", 2, false, ""},
		{"util", "Utilities", "", 0, true, ""},
		{"ugas", "Gas", "Utilities", 1, false, ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Options =\n%v\nwant\n%v", got, want)
	}
}

func TestOptionsGroupsByKindOnlyWhenMixed(t *testing.T) {
	heading := func(k domain.CategoryKind) string { return "H:" + string(k) }
	got := Options(testCats, nil, heading)
	if got[0].Group != "H:expense" || got[len(got)-1].Group != "H:income" || got[len(got)-1].Value != "sal" {
		t.Fatalf("mixed kinds not grouped spending first: %v", rows(got))
	}
	for _, o := range Options(testCats, OfKind(testCats, domain.KindIncome), heading) {
		if o.Group != "" {
			t.Fatalf("single kind got a heading: %v", o)
		}
	}
}

func TestOptionsSearchFindsChildrenByParentName(t *testing.T) {
	got := ui.FilterPickerOptions(Options(testCats, nil, nil), "auto")
	var values []string
	for _, o := range got {
		values = append(values, o.Value)
	}
	want := []string{"auto", "car", "ins", "agas", "aah"}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("search auto = %v, want %v", values, want)
	}
}

func TestOptionsSurvivesBadData(t *testing.T) {
	bad := []domain.Category{
		{ID: "a", Name: "A", ParentID: "b", Kind: domain.KindExpense},
		{ID: "b", Name: "B", ParentID: "a", Kind: domain.KindExpense},
		{ID: "o", Name: "Orphan", ParentID: "missing", Kind: domain.KindExpense},
	}
	got := rows(Options(bad, nil, nil))
	if len(got) != 1 || got[0].Value != "o" || got[0].Depth != 0 {
		t.Fatalf("bad data = %v, want only the orphan as a root", got)
	}
}

func TestSelectedLabel(t *testing.T) {
	cases := []struct{ selected, clear, want string }{
		{"ins", "", "Auto > Car > Insurance"},
		{"auto", "", "Auto"},
		{"", "No category", "No category"},
		{"gone", "No category", ""},
	}
	for _, c := range cases {
		if got := SelectedLabel(testCats, c.selected, c.clear); got != c.want {
			t.Errorf("SelectedLabel(%q) = %q, want %q", c.selected, got, c.want)
		}
	}
}

func TestMarkUnavailable(t *testing.T) {
	options := Options(testCats, OfKind(testCats, domain.KindExpense), nil)
	got := rows(MarkUnavailable(options, map[string]string{"car": "Taken", "util": "Taken", "i9": ""}))
	for _, r := range got {
		switch r.Value {
		case "car":
			if !r.Disabled || r.Secondary != "Auto · Taken" {
				t.Errorf("car = %+v", r)
			}
		case "util":
			if !r.Disabled || r.Secondary != "Taken" {
				t.Errorf("util = %+v", r)
			}
		case "i9":
			if !r.Disabled || r.Secondary != "" {
				t.Errorf("i9 = %+v", r)
			}
		default:
			if r.Disabled {
				t.Errorf("%s disabled", r.Value)
			}
		}
	}
	if options[1].Disabled {
		t.Fatal("MarkUnavailable changed its input")
	}
}
