// SPDX-License-Identifier: MIT

package bankfeed

import (
	"strings"
	"unicode"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// plaidPrimary describes one of Plaid's personal_finance_category primary
// codes (taxonomy v1, the 16 codes of Plaid's published taxonomy CSV).
type plaidPrimary struct {
	// Name is the plain-English name of the code.
	Name string
	// Kind is the kind of category the code can file a row into.
	Kind domain.CategoryKind
	// Names are the household category names, normalized (normalizeCategoryName),
	// that mean the whole code. Only names as broad as the code are listed: a
	// narrower one ("Groceries" for FOOD_AND_DRINK) would misfile the rest of
	// the code (restaurants). A code without names files nothing.
	Names []string
}

// plaidPrimaries maps each Plaid primary code to its description. Transfers
// and loan payments move money between the household's own accounts, so they
// match no category.
var plaidPrimaries = map[string]plaidPrimary{
	"INCOME":              {Name: "Income", Kind: domain.KindIncome, Names: []string{"income"}},
	"TRANSFER_IN":         {Name: "Transfers in", Kind: domain.KindIncome},
	"TRANSFER_OUT":        {Name: "Transfers out", Kind: domain.KindExpense},
	"LOAN_PAYMENTS":       {Name: "Loan payments", Kind: domain.KindExpense},
	"BANK_FEES":           {Name: "Bank fees", Kind: domain.KindExpense, Names: []string{"bank fees", "fees", "bank charges", "fees and charges"}},
	"ENTERTAINMENT":       {Name: "Entertainment", Kind: domain.KindExpense, Names: []string{"entertainment"}},
	"FOOD_AND_DRINK":      {Name: "Food and drink", Kind: domain.KindExpense, Names: []string{"food and drink", "food", "food and dining"}},
	"GENERAL_MERCHANDISE": {Name: "Shopping", Kind: domain.KindExpense, Names: []string{"shopping", "general merchandise"}},
	"HOME_IMPROVEMENT":    {Name: "Home improvement", Kind: domain.KindExpense, Names: []string{"home improvement", "home and garden", "home maintenance"}},
	"MEDICAL":             {Name: "Medical", Kind: domain.KindExpense, Names: []string{"medical", "health", "healthcare", "health care", "health and medical", "medical and health"}},
	"PERSONAL_CARE":       {Name: "Personal care", Kind: domain.KindExpense, Names: []string{"personal care"}},
	"GENERAL_SERVICES":    {Name: "Services", Kind: domain.KindExpense, Names: []string{"services", "general services"}},
	"GOVERNMENT_AND_NON_PROFIT": {Name: "Government and nonprofits", Kind: domain.KindExpense,
		Names: []string{"government and non profit", "government and nonprofit", "government and nonprofits"}},
	"TRANSPORTATION":     {Name: "Transportation", Kind: domain.KindExpense, Names: []string{"transportation", "transport", "auto and transport"}},
	"TRAVEL":             {Name: "Travel", Kind: domain.KindExpense, Names: []string{"travel", "travel and vacation", "vacation"}},
	"RENT_AND_UTILITIES": {Name: "Rent and utilities", Kind: domain.KindExpense, Names: []string{"rent and utilities", "housing and utilities", "bills and utilities"}},
}

// PlaidCategoryName is the plain-English name of a Plaid primary category
// code ("FOOD_AND_DRINK" is "Food and drink"), and false for a code Plaid's
// taxonomy does not list.
func PlaidCategoryName(code string) (string, bool) {
	p, ok := plaidPrimaries[strings.ToUpper(strings.TrimSpace(code))]
	return p.Name, ok
}

// CategoryForPlaidHint returns the one household category Plaid's primary
// category code means: a category of the code's kind whose name, normalized,
// is one of the code's names ("Food & Drink" or "Food" for FOOD_AND_DRINK).
// An unknown code, no match, or more than one match files nothing; a category
// is never created.
func CategoryForPlaidHint(code string, categories []domain.Category) (string, bool) {
	p, ok := plaidPrimaries[strings.ToUpper(strings.TrimSpace(code))]
	if !ok || len(p.Names) == 0 {
		return "", false
	}
	names := make(map[string]bool, len(p.Names))
	for _, n := range p.Names {
		names[n] = true
	}
	found := ""
	for _, c := range categories {
		if c.Kind != p.Kind || !names[normalizeCategoryName(c.Name)] {
			continue
		}
		if found != "" && found != c.ID {
			return "", false
		}
		found = c.ID
	}
	return found, found != ""
}

// normalizeCategoryName folds a category name for comparison: lower case,
// "&" read as "and", every other run of non-letters and non-digits one space.
func normalizeCategoryName(name string) string {
	name = strings.ReplaceAll(strings.ToLower(name), "&", " and ")
	var b strings.Builder
	space := false
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
			continue
		}
		space = true
	}
	return b.String()
}
