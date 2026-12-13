// SPDX-License-Identifier: MIT

package bankfeed

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// The 16 primary codes of Plaid's personal_finance_category taxonomy (v1).
var plaidTaxonomyPrimaries = []string{
	"INCOME", "TRANSFER_IN", "TRANSFER_OUT", "LOAN_PAYMENTS", "BANK_FEES", "ENTERTAINMENT", "FOOD_AND_DRINK",
	"GENERAL_MERCHANDISE", "HOME_IMPROVEMENT", "MEDICAL", "PERSONAL_CARE", "GENERAL_SERVICES",
	"GOVERNMENT_AND_NON_PROFIT", "TRANSPORTATION", "TRAVEL", "RENT_AND_UTILITIES",
}

func TestEveryPlaidPrimaryHasAPlainName(t *testing.T) {
	if len(plaidPrimaries) != len(plaidTaxonomyPrimaries) {
		t.Fatalf("%d codes described, taxonomy has %d", len(plaidPrimaries), len(plaidTaxonomyPrimaries))
	}
	for _, code := range plaidTaxonomyPrimaries {
		name, ok := PlaidCategoryName(code)
		if !ok || name == "" {
			t.Errorf("%s has no name", code)
		}
		for _, n := range plaidPrimaries[code].Names {
			if normalizeCategoryName(n) != n {
				t.Errorf("%s: name %q is not normalized", code, n)
			}
		}
	}
	if _, ok := PlaidCategoryName("NOT_A_CODE"); ok {
		t.Fatal("an unknown code has a name")
	}
}

func TestCategoryForPlaidHint(t *testing.T) {
	cat := func(id, name string, kind domain.CategoryKind) domain.Category {
		return domain.Category{ID: id, Name: name, Kind: kind}
	}
	household := []domain.Category{
		cat("food", "Food & Drink", domain.KindExpense),
		cat("groc", "Groceries", domain.KindExpense),
		cat("pay", "Income", domain.KindIncome),
		cat("travel", "Travel", domain.KindExpense),
		cat("health", "Health", domain.KindExpense),
		cat("med", "Medical", domain.KindExpense),
		cat("fees", "Bank-fees", domain.KindExpense),
		cat("xfer", "Transfers", domain.KindExpense),
	}
	cases := []struct {
		name, code string
		cats       []domain.Category
		want       string
	}{
		{"a broad name matches", "FOOD_AND_DRINK", household, "food"},
		{"lower case and spaces are accepted", " food_and_drink ", household, "food"},
		{"punctuation is folded", "BANK_FEES", household, "fees"},
		{"income matches only an income category", "INCOME", household, "pay"},
		{"an income code never files into an expense category", "INCOME", []domain.Category{cat("x", "Income", domain.KindExpense)}, ""},
		{"an expense code never files into an income category", "TRAVEL", []domain.Category{cat("x", "Travel", domain.KindIncome)}, ""},
		{"two matching categories is ambiguous", "MEDICAL", household, ""},
		{"a narrower name never matches", "FOOD_AND_DRINK", []domain.Category{cat("groc", "Groceries", domain.KindExpense)}, ""},
		{"transfers match nothing", "TRANSFER_OUT", household, ""},
		{"an unknown code matches nothing", "GROCERIES", household, ""},
		{"no categories", "TRAVEL", nil, ""},
		{"empty code", "", household, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := CategoryForPlaidHint(c.code, c.cats)
			if got != c.want || ok != (c.want != "") {
				t.Fatalf("CategoryForPlaidHint(%q) = %q, %v; want %q", c.code, got, ok, c.want)
			}
		})
	}
}

func TestNormalizeCategoryName(t *testing.T) {
	cases := map[string]string{
		"Food & Drink":           "food and drink",
		"  Auto  and Transport ": "auto and transport",
		"Government/Non-Profit":  "government non profit",
		"Health-care":            "health care",
		"Café & Bar":             "café and bar",
		"":                       "",
	}
	for in, want := range cases {
		if got := normalizeCategoryName(in); got != want {
			t.Errorf("normalizeCategoryName(%q) = %q, want %q", in, got, want)
		}
	}
}
