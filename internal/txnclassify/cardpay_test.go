// SPDX-License-Identifier: MIT

package txnclassify

import (
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/reports"
)

func cardPayAccounts() []domain.Account {
	return []domain.Account{
		{ID: "chk", Name: "Checking", Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD"},
		{ID: "card", Name: "Visa", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD"},
	}
}

func cardPayRow(id, acct, desc string, minor int64, day int) domain.Transaction {
	return domain.Transaction{ID: id, AccountID: acct, Desc: desc, Amount: money.New(minor, "USD"),
		Date: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC), Source: domain.TxnSourceBankFeed}
}

func TestLinkCardPaymentsStopsCountingThePaymentAsIncome(t *testing.T) {
	out := cardPayRow("out", "chk", "CHASE CREDIT CRD AUTOPAY", -25000, 10)
	in := cardPayRow("in", "card", "PAYMENT THANK YOU", 25000, 11)
	salary := cardPayRow("pay", "chk", "ACME PAYROLL", 300000, 1)
	ledger := []domain.Transaction{out, in, salary}

	linked := LinkCardPayments([]domain.Transaction{in}, ledger, cardPayAccounts(), nil)
	if len(linked) != 2 {
		t.Fatalf("linked %d rows, want both legs", len(linked))
	}
	byID := map[string]domain.Transaction{}
	for _, r := range linked {
		byID[r.ID] = r
	}
	gotIn, gotOut := byID["in"], byID["out"]
	if gotIn.TransferAccountID != "chk" || gotOut.TransferAccountID != "card" {
		t.Fatalf("legs point at %q and %q, want each other's account", gotIn.TransferAccountID, gotOut.TransferAccountID)
	}
	if gotIn.TransferGroupID == "" || gotIn.TransferGroupID != gotOut.TransferGroupID {
		t.Fatalf("group ids %q and %q, want one shared id", gotIn.TransferGroupID, gotOut.TransferGroupID)
	}
	if gotIn.Reviewed || gotOut.Reviewed || gotIn.BillAccountID != "" || gotOut.BillAccountID != "" {
		t.Fatal("an inferred link marked a row reviewed or counted it toward the debt")
	}

	month := func(rows []domain.Transaction) reports.PeriodFlow {
		t.Helper()
		got, err := reports.IncomeVsExpense(rows, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), currency.Rates{Base: "USD"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if before := month(ledger); before.Income != 325000 {
		t.Fatalf("before linking income = %d, want the payment counted (325000)", before.Income)
	}
	if after := month([]domain.Transaction{gotOut, gotIn, salary}); after.Income != 300000 || after.Expense != 0 {
		t.Fatalf("after linking income %d expense %d, want 300000 and 0", after.Income, after.Expense)
	}
}

func TestLinkCardPaymentsIsTheSameOnEveryDevice(t *testing.T) {
	ledger := []domain.Transaction{
		cardPayRow("out1", "chk", "CARD PAYMENT", -10000, 2),
		cardPayRow("in1", "card", "PAYMENT THANK YOU", 10000, 3),
		cardPayRow("out2", "chk", "CARD PAYMENT", -20000, 20),
		cardPayRow("in2", "card", "PAYMENT THANK YOU", 20000, 21),
	}
	first := LinkCardPayments(ledger, ledger, cardPayAccounts(), nil)
	reversed := []domain.Transaction{ledger[3], ledger[2], ledger[1], ledger[0]}
	second := LinkCardPayments(reversed, reversed, cardPayAccounts(), nil)
	if len(first) != 4 || !reflect.DeepEqual(first, second) {
		t.Fatalf("two orders linked differently:\n%+v\n%+v", first, second)
	}
	if again := LinkCardPayments(first, first, cardPayAccounts(), nil); len(again) != 0 {
		t.Fatalf("linking again changed %d rows, want none", len(again))
	}
}

func TestLinkCardPaymentsLeavesAPersonsDecision(t *testing.T) {
	out := cardPayRow("out", "chk", "CARD PAYMENT", -25000, 10)
	in := cardPayRow("in", "card", "PAYMENT THANK YOU", 25000, 11)
	unlinked, err := Apply(in, "", false, cardPayAccounts())
	if err != nil {
		t.Fatal(err)
	}
	unlinked.Reviewed = true // a person said "not a transfer"
	for _, ledger := range [][]domain.Transaction{{out, unlinked}, {unlinked, out}} {
		if got := LinkCardPayments(ledger, ledger, cardPayAccounts(), nil); len(got) != 0 {
			t.Fatalf("relinked a reviewed row: %+v", got)
		}
	}
}

func TestLinkCardPaymentsIgnoresSubjectsOutsideTheLedger(t *testing.T) {
	in := cardPayRow("in", "card", "PAYMENT THANK YOU", 25000, 11)
	if got := LinkCardPayments([]domain.Transaction{in}, nil, cardPayAccounts(), nil); got != nil {
		t.Fatalf("linked %+v from an empty ledger", got)
	}
}
