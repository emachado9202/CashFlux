package accountedit

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func cardFields(opening string) Fields {
	f := valid()
	f.Name, f.Type, f.Opening = "Visa", string(domain.TypeCreditCard), opening
	return f
}

// The add form asks for the amount owed. Whichever sign was typed, a new card
// keeps its debt as a negative balance, so a charge grows it.
func TestApplyRecordsANewDebtAsANegativeBalance(t *testing.T) {
	for _, typed := range []string{"6000", "-6000"} {
		a, issues := Apply(domain.Account{}, cardFields(typed))
		issuesOf(t, issues)
		if a.OpeningBalance.Amount != -600000 || a.LiabilitySign != domain.LiabilityNegativeOwed {
			t.Fatalf("typed %s: opening %d sign %q, want -600000 negative_owed", typed, a.OpeningBalance.Amount, a.LiabilitySign)
		}
	}
	a, _ := Apply(domain.Account{}, cardFields("0"))
	if a.LiabilitySign != domain.LiabilityNegativeOwed {
		t.Fatalf("a card with nothing owed got sign %q, want negative_owed", a.LiabilitySign)
	}
}

func TestApplyKeepsAnEditedDebtNegative(t *testing.T) {
	base := domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
		LiabilitySign: domain.LiabilityNegativeOwed, OpeningBalance: money.New(-600000, "USD")}
	a, issues := Apply(base, cardFields("6500"))
	issuesOf(t, issues)
	if a.OpeningBalance.Amount != -650000 || a.LiabilitySign != domain.LiabilityNegativeOwed {
		t.Fatalf("opening %d sign %q, want -650000 negative_owed", a.OpeningBalance.Amount, a.LiabilitySign)
	}
}

// Saving an overpaid card without touching its opening keeps the credit.
func TestApplyKeepsAnUnchangedCreditOpening(t *testing.T) {
	base := domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
		LiabilitySign: domain.LiabilityNegativeOwed, OpeningBalance: money.New(2500, "USD")}
	a, issues := Apply(base, cardFields("25"))
	issuesOf(t, issues)
	if a.OpeningBalance.Amount != 2500 {
		t.Fatalf("opening %d, want the unchanged 2500 credit", a.OpeningBalance.Amount)
	}
}

// A card with no stored sign and a negative opening is kept as a negative balance too.
func TestApplyTreatsAnUnsignedNegativeCardAsNegative(t *testing.T) {
	base := domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
		OpeningBalance: money.New(-600000, "USD")}
	a, issues := Apply(base, cardFields("6500"))
	issuesOf(t, issues)
	if a.OpeningBalance.Amount != -650000 {
		t.Fatalf("opening %d, want -650000", a.OpeningBalance.Amount)
	}
}

// A card saved under the older positive convention keeps what was typed: its
// posted amounts were written in that convention.
func TestApplyLeavesAPositiveConventionCardAsTyped(t *testing.T) {
	base := domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
		LiabilitySign: domain.LiabilityPositiveOwed, OpeningBalance: money.New(600000, "USD")}
	a, issues := Apply(base, cardFields("6500"))
	issuesOf(t, issues)
	if a.OpeningBalance.Amount != 650000 || a.LiabilitySign != domain.LiabilityPositiveOwed {
		t.Fatalf("opening %d sign %q, want 650000 positive_owed", a.OpeningBalance.Amount, a.LiabilitySign)
	}
}

// The form shows a debt's opening as the amount owed, and saving that text unchanged
// keeps the stored balance, debt or credit.
func TestOpeningTextRoundTrips(t *testing.T) {
	card := func(opening int64, sign domain.LiabilitySign) domain.Account {
		return domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
			LiabilitySign: sign, OpeningBalance: money.New(opening, "USD")}
	}
	for _, tc := range []struct {
		name string
		a    domain.Account
		text string
	}{
		{"a debt shows the amount owed", card(-600000, domain.LiabilityNegativeOwed), "6000.00"},
		{"an overpaid card shows its credit as a figure", card(2500, domain.LiabilityNegativeOwed), "25.00"},
		{"an older positive card shows what is stored", card(600000, domain.LiabilityPositiveOwed), "6000.00"},
		{"an asset shows what is stored", domain.Account{ID: "chk", Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(-1500, "USD")}, "-15.00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OpeningText(tc.a, 2); got != tc.text {
				t.Fatalf("OpeningText = %q, want %q", got, tc.text)
			}
			f := valid()
			f.Type, f.Opening = string(tc.a.Type), tc.text
			got, issues := Apply(tc.a, f)
			issuesOf(t, issues)
			if got.OpeningBalance.Amount != tc.a.OpeningBalance.Amount {
				t.Fatalf("saving the shown text changed the opening from %d to %d", tc.a.OpeningBalance.Amount, got.OpeningBalance.Amount)
			}
		})
	}
}
