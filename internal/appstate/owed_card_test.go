// SPDX-License-Identifier: MIT

package appstate_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/accountedit"
	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/ledger"
	"github.com/monstercameron/CashFlux/internal/reconcile"
	"github.com/monstercameron/CashFlux/internal/txnform"
)

// The owner's case: a credit card added with the amount owed typed as 6000,
// then a $50 gas purchase entered as Money out. The debt must grow to $6,050,
// and the purchase must count as spending.
func TestNewCardChargeGrowsTheDebtAndCountsAsSpending(t *testing.T) {
	for _, typed := range []string{"6000", "-6000"} {
		t.Run(typed, func(t *testing.T) {
			app, err := appstate.New(&bytes.Buffer{}, false)
			if err != nil {
				t.Fatal(err)
			}
			card, issues := accountedit.Apply(domain.Account{}, accountedit.Fields{
				Name: "Visa", Type: string(domain.TypeCreditCard), Owner: domain.GroupOwnerID, Currency: "USD", Opening: typed,
			})
			if len(issues) != 0 {
				t.Fatalf("issues: %+v", issues)
			}
			card.ID = "card"
			if err := app.PutAccount(card); err != nil {
				t.Fatal(err)
			}

			gas, err := txnform.BuildQuick(txnform.QuickDraft{Draft: txnform.Draft{
				Amount: "50", Direction: "Expense", Payee: "Shell", Date: "2026-12-12",
			}}, app.Accounts(), "card", "", "gas", time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			if err := app.PutTransaction(gas); err != nil {
				t.Fatal(err)
			}

			stored, ok := domain.AccountByID(app.Accounts(), "card")
			if !ok {
				t.Fatal("card not stored")
			}
			balance, err := ledger.Balance(stored, app.Transactions())
			if err != nil {
				t.Fatal(err)
			}
			shown := reconcile.DisplayBalance(stored, balance, balance).Balance.Amount
			if owed := reconcile.OwedMinor(shown); owed != 605000 {
				t.Fatalf("owed after the gas = %d, want 605000 (shown balance %d, stored %d, sign %q)", owed, shown, balance.Amount, stored.LiabilitySign)
			}
			if !gas.IsExpense() {
				t.Fatalf("the gas purchase (%d) does not count as spending", gas.Amount.Amount)
			}
		})
	}
}
