// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/catname"
	"github.com/monstercameron/CashFlux/internal/domain"
)

func TestSplitRemainderWarnsOnlyAfterSaveAttempt(t *testing.T) {
	if got := splitRemainderTone(false); got != "split-remainder-neutral" {
		t.Fatalf("untouched remainder tone = %q, want neutral", got)
	}
	if got := splitRemainderTone(true); got != "neg" {
		t.Fatalf("remainder tone after save attempt = %q, want neg", got)
	}
}

func TestSplitGridKeepsCategoryAndOwnerReadable(t *testing.T) {
	if got, want := splitColumns(true), "minmax(180px, 1fr) 160px 120px 32px"; got != want {
		t.Fatalf("split grid with owners = %q, want %q", got, want)
	}
	if got, want := splitColumns(false), "minmax(180px, 1fr) 120px 32px"; got != want {
		t.Fatalf("split grid without owners = %q, want %q", got, want)
	}
}

func TestTransactionCategoryFilterUsesTreeOrderAndPaths(t *testing.T) {
	categories := []domain.Category{
		{ID: "utilities", Name: "Utilities", Kind: domain.KindExpense},
		{ID: "gas-u", Name: "Gas", ParentID: "utilities", Kind: domain.KindExpense},
		{ID: "housing", Name: "Housing", Kind: domain.KindExpense},
		{ID: "hoa", Name: "HOA dues", ParentID: "housing", Kind: domain.KindExpense},
		{ID: "fees", Name: "Fees", ParentID: "hoa", Kind: domain.KindExpense},
	}
	var got []string
	for _, option := range categoryFilterOptions(categories) {
		got = append(got, option.Value+"="+option.Label)
	}
	want := []string{"housing=Housing", "hoa=Housing > HOA dues", "fees=Housing > HOA dues > Fees", "utilities=Utilities", "gas-u=Utilities > Gas"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("category filter options = %v, want %v", got, want)
	}
	for _, c := range categories {
		for _, option := range categoryFilterOptions(categories) {
			if option.Value == c.ID && option.Label != catname.Path(categories, c) {
				t.Fatalf("label %q differs from the shared category path %q", option.Label, catname.Path(categories, c))
			}
		}
	}
}
