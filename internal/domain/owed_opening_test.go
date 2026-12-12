// SPDX-License-Identifier: MIT

package domain

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/money"
)

func TestWithOwedOpening(t *testing.T) {
	card := Account{Class: ClassLiability, Type: TypeCreditCard, Currency: "USD"}
	for _, tc := range []struct {
		name    string
		in      Account
		opening int64
		sign    LiabilitySign
	}{
		{"an amount owed becomes a negative balance", withOpening(card, 600000), -600000, LiabilityNegativeOwed},
		{"a negative balance stays as typed", withOpening(card, -600000), -600000, LiabilityNegativeOwed},
		{"a card with nothing owed still books debt as negative", withOpening(card, 0), 0, LiabilityNegativeOwed},
		{"an earlier convention is replaced", withSign(withOpening(card, 600000), LiabilityPositiveOwed), -600000, LiabilityNegativeOwed},
		{"an asset is left alone", Account{Class: ClassAsset, Type: TypeChecking, Currency: "USD", OpeningBalance: money.New(600000, "USD")}, 600000, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in.WithOwedOpening()
			if got.OpeningBalance.Amount != tc.opening || got.LiabilitySign != tc.sign {
				t.Fatalf("got opening %d sign %q, want %d %q", got.OpeningBalance.Amount, got.LiabilitySign, tc.opening, tc.sign)
			}
			if got.OpeningBalance.Currency != tc.in.OpeningBalance.Currency {
				t.Fatalf("currency changed to %q", got.OpeningBalance.Currency)
			}
		})
	}
}

func withOpening(a Account, minor int64) Account {
	a.OpeningBalance = money.New(minor, a.Currency)
	return a
}

func withSign(a Account, s LiabilitySign) Account {
	a.LiabilitySign = s
	return a
}
