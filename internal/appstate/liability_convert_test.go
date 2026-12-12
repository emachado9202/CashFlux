// SPDX-License-Identifier: MIT

package appstate_test

import (
	"bytes"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/ledger"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/reconcile"
	"github.com/monstercameron/CashFlux/internal/txnform"
)

func day(d int) time.Time { return time.Date(2026, 11, d, 12, 0, 0, 0, time.UTC) }

// cardLedger plays the same history through the app's own writers on a card
// with the given opening and sign: a charge, a payment from checking, a balance
// update, another charge and a refund.
func cardLedger(t *testing.T, opening int64, sign domain.LiabilitySign) *appstate.App {
	t.Helper()
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	card := domain.Account{ID: "card", Name: "Visa", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
		OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, OpeningBalance: money.New(opening, "USD"), LiabilitySign: sign}
	checking := domain.Account{ID: "chk", Name: "Checking", Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD",
		OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, OpeningBalance: money.New(1000000, "USD")}
	for _, ac := range []domain.Account{card, checking} {
		if err := app.PutAccount(ac); err != nil {
			t.Fatal(err)
		}
	}
	quick := func(id, amount, direction string, when time.Time) {
		t.Helper()
		row, err := txnform.BuildQuick(txnform.QuickDraft{Draft: txnform.Draft{
			Amount: amount, Direction: direction, Payee: id, Date: when.Format(time.DateOnly),
		}}, app.Accounts(), "card", "", id, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.PutTransaction(row); err != nil {
			t.Fatal(err)
		}
	}
	quick("gas", "50", "Expense", day(1))
	if _, _, err := app.CreateTransferPair(appstate.TransferParams{OperationID: "pay", FromAccountID: "chk", ToAccountID: "card",
		AmountMinor: 20000, Date: day(2), Desc: "Card payment"}); err != nil {
		t.Fatal(err)
	}
	preview, err := app.PreviewAccountReconciliation("card", -500000, day(3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.CommitAccountReconciliation(preview, "Balance checkpoint"); err != nil {
		t.Fatal(err)
	}
	quick("groceries", "30", "Expense", day(4))
	quick("refund", "10", "Income", day(5))
	return app
}

// owed is the card's balance as the accounts page shows it, in stated minor units.
func owed(t *testing.T, app *appstate.App) int64 {
	t.Helper()
	card, _ := domain.AccountByID(app.Accounts(), "card")
	balance, err := ledger.Balance(card, app.Transactions())
	if err != nil {
		t.Fatal(err)
	}
	return reconcile.DisplayBalance(card, balance, balance).Balance.Amount
}

// shape lists the card's rows by what they are and their amount, without generated IDs.
func shape(app *appstate.App) []string {
	var out []string
	for _, row := range app.Transactions() {
		if row.AccountID == "card" {
			out = append(out, fmt.Sprintf("%s %s %d", row.Date.Format(time.DateOnly), row.Desc+row.Payee, row.Amount.Amount))
		}
	}
	sort.Strings(out)
	return out
}

// The oracle: a card written under the old convention and then converted must end
// exactly where the same history leaves a card that was negative-owed from the start.
func TestConvertedCardMatchesACardBornNegative(t *testing.T) {
	born := cardLedger(t, -600000, domain.LiabilityNegativeOwed)
	old := cardLedger(t, 600000, domain.LiabilityPositiveOwed)
	if owed(t, old) == owed(t, born) {
		t.Fatal("the old-convention card already agrees: the history does not exercise the bug")
	}
	report, err := old.ConvertPositiveOwedDebts()
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Converted) != 1 || len(report.Held) != 0 {
		t.Fatalf("report = %+v, want the card converted", report)
	}
	if got, want := owed(t, old), owed(t, born); got != want || want != -502000 {
		t.Fatalf("converted card shows %d, the card born negative shows %d; want both -502000", got, want)
	}
	if got, want := fmt.Sprint(shape(old)), fmt.Sprint(shape(born)); got != want {
		t.Fatalf("rows differ:\nconverted %s\nborn      %s", got, want)
	}
	card, _ := domain.AccountByID(old.Accounts(), "card")
	if card.LiabilitySign != domain.LiabilityNegativeOwed || card.OpeningBalance.Amount != -600000 {
		t.Fatalf("account = sign %q opening %d", card.LiabilitySign, card.OpeningBalance.Amount)
	}
	// A retried payment still matches the operation it repeats: its stored receipt was converted too.
	if _, _, err := old.CreateTransferPair(appstate.TransferParams{OperationID: "pay", FromAccountID: "chk", ToAccountID: "card",
		AmountMinor: 20000, Date: day(2), Desc: "Card payment"}); err != nil {
		t.Fatalf("retrying the payment after converting: %v", err)
	}
	if got := owed(t, old); got != -502000 {
		t.Fatalf("the retried payment was booked again: card shows %d", got)
	}
	again, err := old.ConvertPositiveOwedDebts()
	if err != nil || len(again.Converted)+len(again.Held) != 0 {
		t.Fatalf("a second run = %+v, %v; want nothing to do", again, err)
	}
}

// The owner's card: $6,000 owed typed as a positive opening, then $50 of gas.
func TestConvertingTheOwnersCardShowsTheChargeAsMoreDebt(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PutAccount(domain.Account{ID: "card", Name: "Visa", Class: domain.ClassLiability, Type: domain.TypeCreditCard,
		Currency: "USD", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, OpeningBalance: money.New(600000, "USD")}); err != nil {
		t.Fatal(err)
	}
	gas, err := txnform.BuildQuick(txnform.QuickDraft{Draft: txnform.Draft{Amount: "50", Direction: "Expense", Payee: "Shell", Date: "2026-12-12"}},
		app.Accounts(), "card", "", "gas", day(12))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PutTransaction(gas); err != nil {
		t.Fatal(err)
	}
	if got := owed(t, app); got != -595000 {
		t.Fatalf("before converting the card shows %d, want the reported -595000", got)
	}
	if _, err := app.ConvertPositiveOwedDebts(); err != nil {
		t.Fatal(err)
	}
	if got := owed(t, app); got != -605000 {
		t.Fatalf("after converting the card shows %d, want -605000", got)
	}
	for _, row := range app.Transactions() {
		if row.ID == "gas" && !row.IsExpense() {
			t.Fatalf("the gas (%d) no longer counts as spending", row.Amount.Amount)
		}
	}
}

// A CSV row's sign cannot be told, so its card is left alone and reported.
func TestConvertHoldsACardWithAnImportedRow(t *testing.T) {
	app, err := appstate.New(&bytes.Buffer{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PutAccount(domain.Account{ID: "card", Name: "Visa", Class: domain.ClassLiability, Type: domain.TypeCreditCard,
		Currency: "USD", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, OpeningBalance: money.New(600000, "USD")}); err != nil {
		t.Fatal(err)
	}
	if err := app.PutTransaction(domain.Transaction{ID: "csv", AccountID: "card", Amount: money.New(-1200, "USD"), Date: day(3),
		Desc: "Coffee", Source: domain.TxnSourceImported}); err != nil {
		t.Fatal(err)
	}
	before := owed(t, app)
	report, err := app.ConvertPositiveOwedDebts()
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Converted) != 0 || len(report.Held) != 1 || report.Held[0].Rows[0].TransactionID != "csv" {
		t.Fatalf("report = %+v, want the card held on the csv row", report)
	}
	if owed(t, app) != before {
		t.Fatal("a held card changed")
	}
}
