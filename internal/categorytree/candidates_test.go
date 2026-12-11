// SPDX-License-Identifier: MIT

package categorytree

import (
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

func ids(cats []domain.Category) []string {
	out := []string{}
	for _, c := range cats {
		out = append(out, c.ID)
	}
	return out
}

func candidateCats() []domain.Category {
	salary := cat("salary", "Salary", "")
	salary.Kind = domain.KindIncome
	return append(rollupCats(), salary)
}

func TestParentCandidates(t *testing.T) {
	tests := []struct {
		name string
		cats []domain.Category
		self string
		kind domain.CategoryKind
		want []string
	}{
		{"new category offers every category of its kind", candidateCats(), "", domain.KindExpense, []string{"food", "groc", "org", "rest", "transport"}},
		{"a root cannot sit under itself or its descendants", candidateCats(), "food", domain.KindExpense, []string{"transport"}},
		{"a mid-tree category excludes its own subtree only", candidateCats(), "groc", domain.KindExpense, []string{"food", "rest", "transport"}},
		{"a leaf excludes only itself", candidateCats(), "org", domain.KindExpense, []string{"food", "groc", "rest", "transport"}},
		{"other kinds are left out", candidateCats(), "", domain.KindIncome, []string{"salary"}},
		{"the only category of its kind has no candidates", candidateCats(), "salary", domain.KindIncome, []string{}},
		{"no categories gives an empty, non-nil list", nil, "", domain.KindExpense, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParentCandidates(tt.cats, tt.self, tt.kind)
			if got == nil {
				t.Fatal("ParentCandidates returned nil; a picker would read that as offer all")
			}
			if !reflect.DeepEqual(ids(got), tt.want) {
				t.Errorf("ParentCandidates = %v, want %v", ids(got), tt.want)
			}
		})
	}
}

func TestParentCandidatesCycleSafe(t *testing.T) {
	cats := []domain.Category{cat("a", "A", "b"), cat("b", "B", "a"), cat("c", "C", "")}
	if got := ids(ParentCandidates(cats, "a", domain.KindExpense)); !reflect.DeepEqual(got, []string{"c"}) {
		t.Errorf("ParentCandidates in a cycle = %v, want [c]", got)
	}
}

func TestMergeTargets(t *testing.T) {
	tests := []struct {
		name   string
		cats   []domain.Category
		source string
		want   []string
	}{
		{"same kind minus the source", candidateCats(), "groc", []string{"food", "org", "rest", "transport"}},
		{"income source offers only income", candidateCats(), "salary", []string{}},
		{"no source yet offers everything", candidateCats(), "", []string{"food", "groc", "org", "rest", "transport", "salary"}},
		{"an unknown source offers everything", candidateCats(), "__pick__", []string{"food", "groc", "org", "rest", "transport", "salary"}},
		{"no categories gives an empty, non-nil list", nil, "x", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MergeTargets(tt.cats, tt.source)
			if got == nil {
				t.Fatal("MergeTargets returned nil; a picker would read that as offer all")
			}
			if !reflect.DeepEqual(ids(got), tt.want) {
				t.Errorf("MergeTargets = %v, want %v", ids(got), tt.want)
			}
		})
	}
}
