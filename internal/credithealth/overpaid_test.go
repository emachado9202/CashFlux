// SPDX-License-Identifier: MIT

package credithealth_test

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/credithealth"
	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// A card that was paid too much uses nothing of its limit. On a card kept in
// the older convention the same balance can be a debt, so it stays one. It used to count as if that much were owed, and somebody
// was told to pay for a card that owes them money.
func TestOverpaidCardUsesNothing(t *testing.T) {
	rates := currency.Rates{Base: "USD"}
	for _, tt := range []struct {
		name          string
		sign          domain.LiabilitySign
		balance       int64
		percent, to30 int64
	}{
		{"owes, stored above zero", domain.LiabilityPositiveOwed, 50000, 50, 20000},
		{"owes, stored below zero", domain.LiabilityNegativeOwed, -50000, 50, 20000},
		{"below zero in the older convention", domain.LiabilityPositiveOwed, -50000, 50, 20000},
		{"overpaid, stored below zero", domain.LiabilityNegativeOwed, 50000, 0, 0},
		{"no known sign counts as debt", "", -50000, 50, 20000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			card := domain.Account{ID: "card", Name: "Card", Type: domain.TypeCreditCard, Class: domain.ClassLiability,
				Currency: "USD", CreditLimit: money.New(100000, "USD"), LiabilitySign: tt.sign}
			in := credithealth.Inputs{Accounts: []domain.Account{card}, Balances: map[string]int64{"card": tt.balance}, Now: baseNow}
			got := credithealth.EvaluateWithRates(in, rates)
			if got.UtilErr != nil || got.UtilPct != tt.percent || got.PayTo30.Amount != tt.to30 || got.Cards[0].UtilPct != tt.percent {
				t.Errorf("%d%% used, pay %v, card %+v", got.UtilPct, got.PayTo30, got.Cards[0])
			}
			plain := credithealth.Evaluate(in)
			if int64(plain.Agg.UtilPct) != tt.percent || plain.Cards[0].Target30Minor != tt.to30 {
				t.Errorf("in reports: %d%% used, pay %d", plain.Agg.UtilPct, plain.Cards[0].Target30Minor)
			}
			history := credithealth.BuildUtilizationHistory(card, []domain.BalanceSnapshot{{ID: "s", AccountID: "card", BalanceMinor: tt.balance, Currency: "USD", AsOf: baseNow}}, rates)
			if history.Err != nil || len(history.Points) != 1 || history.Points[0].UtilPct != tt.percent {
				t.Errorf("history: %+v", history)
			}
		})
	}
}
