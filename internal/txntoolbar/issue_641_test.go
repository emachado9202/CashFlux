// SPDX-License-Identifier: MIT

package txntoolbar

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/txnfilter"
)

func TestIssue641FilteredTransferIsNotUnpairedWhenPartnerExists(t *testing.T) {
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	accounts := []domain.Account{
		{ID: "checking", Name: "Checking", Type: domain.AccountType("checking"), Currency: "USD"},
		{ID: "savings", Name: "Savings", Type: domain.AccountType("savings"), Currency: "USD"},
	}
	all := []domain.Transaction{
		{ID: "leg-out", Date: day, AccountID: "checking", TransferAccountID: "savings", TransferGroupID: "g1", Amount: money.New(-50_000, "USD")},
		{ID: "leg-in", Date: day, AccountID: "savings", TransferAccountID: "checking", TransferGroupID: "g1", Amount: money.New(50_000, "USD")},
		{ID: "orphan", Date: day, AccountID: "checking", TransferAccountID: "other", Amount: money.New(-1_000, "USD")},
	}
	derivedLinked, err := DeriveWithAccounts(all, accounts, txnfilter.Criteria{Account: "checking", From: "2026-12-01", To: "2026-12-31"}, txnfilter.Labels{}, currency.Rates{Base: "USD"}, "USD", day)
	if err != nil {
		t.Fatal(err)
	}
	if derivedLinked.View.UnpairedRows != 1 {
		t.Fatalf("UnpairedRows = %d, want 1 (only true orphan)", derivedLinked.View.UnpairedRows)
	}
	derivedOne, err := DeriveWithAccounts(all[:2], accounts, txnfilter.Criteria{Account: "checking"}, txnfilter.Labels{}, currency.Rates{Base: "USD"}, "USD", day)
	if err != nil {
		t.Fatal(err)
	}
	if derivedOne.View.UnpairedRows != 0 {
		t.Fatalf("linked transfer filtered to one account: UnpairedRows = %d, want 0", derivedOne.View.UnpairedRows)
	}
}
