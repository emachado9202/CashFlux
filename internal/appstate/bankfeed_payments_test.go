// SPDX-License-Identifier: MIT

package appstate

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/reports"
	"github.com/monstercameron/CashFlux/internal/txnclassify"
)

var bankCard = domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_card",
	ExternalAccountID: "acc_card", LinkedAt: bankDay(1)}

// cardBankApp is bankApp plus a credit card linked through a second bank,
// recorded as every new debt is (WithOwedOpening): a charge is negative and a
// payment positive, so an unlinked payment counts as income.
func cardBankApp(t *testing.T) *App {
	t.Helper()
	a := bankApp(t)
	link := bankCard
	if err := a.PutAccount(domain.Account{ID: "card", Name: "Visa", OwnerID: "m1", Scope: domain.ScopeIndividual,
		Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD", OpeningBalance: money.New(0, "USD"),
		LiabilitySign: domain.LiabilityNegativeOwed, BankLink: &link}); err != nil {
		t.Fatal(err)
	}
	return a
}

// cardPayload is a change item from the card's bank. amount is as the
// household sees it on the card: positive for a payment arriving.
func cardPayload(seq int64, id, amount string, d int, desc, category string) bankfeed.InboxPayload {
	row := bankRow(id, amount, d, "posted", desc, category)
	row.AccountID = "acc_card"
	acct := bankfeed.BankAccountSnapshot{AccountID: "acc_card", EnrollmentID: "enr_card", Name: "Visa", Type: "credit", Subtype: "credit card",
		Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}
	return bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_card", Seq: seq, Full: seq == 1, FetchedAt: bankDay(12),
		Accounts: []bankfeed.BankAccountSnapshot{acct}, Added: []bankfeed.PlaidTransaction{row}}
}

func monthFlow(t *testing.T, a *App) reports.PeriodFlow {
	t.Helper()
	flow, err := reports.IncomeVsExpense(a.Transactions(), bankDay(1), bankDay(31), currency.Rates{Base: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	return flow
}

func TestBankImportLinksACardPaymentAcrossTwoBanks(t *testing.T) {
	a := cardBankApp(t)
	mustApply(t, a, bankPayload("", bankRow("p-chk", "-250.00", 10, "posted", "CHASE CREDIT CRD AUTOPAY", "LOAN_PAYMENTS")))
	res := mustApply(t, a, cardPayload(1, "p-card", "250.00", 11, "PAYMENT THANK YOU", ""))
	if res.PaymentsLinked != 1 {
		t.Fatalf("PaymentsLinked = %d, want 1", res.PaymentsLinked)
	}
	var legs []domain.Transaction
	for _, t := range a.Transactions() {
		legs = append(legs, t)
	}
	if len(legs) != 2 || !legs[0].IsTransfer() || !legs[1].IsTransfer() || legs[0].TransferGroupID != legs[1].TransferGroupID {
		t.Fatalf("legs = %+v, want two linked legs of one transfer", legs)
	}
	if got := monthFlow(t, a); got.Income != 0 || got.Expense != 0 {
		t.Fatalf("month flow = %+v, want the card payment left out of both", got)
	}
}

func TestBankImportLinksPaymentsAlreadyInTheDatasetOnce(t *testing.T) {
	a := cardBankApp(t)
	for _, r := range []domain.Transaction{
		{ID: "old-out", AccountID: "chk", Desc: "CARD PAYMENT", Amount: money.New(-9000, "USD"), Date: bankDay(2), Source: domain.TxnSourceBankFeed},
		{ID: "old-in", AccountID: "card", Desc: "PAYMENT THANK YOU", Amount: money.New(9000, "USD"), Date: bankDay(3), Source: domain.TxnSourceBankFeed},
	} {
		if err := a.PutTransaction(r); err != nil {
			t.Fatal(err)
		}
	}
	if got := monthFlow(t, a); got.Income != 9000 {
		t.Fatalf("before the import income = %d, want the old payment counted (9000)", got.Income)
	}
	res := mustApply(t, a, bankChanges([]bankfeed.PlaidTransaction{bankRow("coffee", "-4.00", 8, "posted", "BEANERY", "")}))
	if got := monthFlow(t, a); res.PaymentsLinked != 1 || got.Income != 0 || got.Expense != 400 {
		t.Fatalf("PaymentsLinked = %d, flow %+v; want the old payment linked and only the coffee counted", res.PaymentsLinked, got)
	}

	// A person unlinks it by editing the row, then the next item arrives.
	in, _ := bankTxn(t, a, "old-in")
	in.TransferAccountID, in.TransferGroupID = "", ""
	if err := a.PutTransaction(in); err != nil {
		t.Fatal(err)
	}
	res = mustApply(t, a, bankChanges([]bankfeed.PlaidTransaction{bankRow("lunch", "-12.00", 9, "posted", "DELI", "")}))
	if got, _ := bankTxn(t, a, "old-in"); got.IsTransfer() || res.PaymentsLinked != 0 {
		t.Fatalf("the next import linked a payment a person unlinked (linked %d)", res.PaymentsLinked)
	}
}

func TestBankImportLeavesAReviewedRowAlone(t *testing.T) {
	a := cardBankApp(t)
	mustApply(t, a, bankPayload("", bankRow("p-chk", "-250.00", 10, "posted", "CHASE CREDIT CRD AUTOPAY", "LOAN_PAYMENTS")))
	chk, ok := bankTxn(t, a, bankfeed.RecordID(domain.BankProviderPlaid, "p-chk"))
	if !ok {
		t.Fatal("checking row missing")
	}
	chk, err := txnclassify.Apply(chk, "", false, a.Accounts())
	if err != nil {
		t.Fatal(err)
	}
	chk.Reviewed = true
	if err := a.PutTransaction(chk); err != nil {
		t.Fatal(err)
	}
	if res := mustApply(t, a, cardPayload(1, "p-card", "250.00", 11, "PAYMENT THANK YOU", "LOAN_PAYMENTS")); res.PaymentsLinked != 0 {
		t.Fatalf("linked a payment whose other side a person reviewed (%d)", res.PaymentsLinked)
	}
}

func TestBankImportLinksPaymentsTheSameOnEveryDevice(t *testing.T) {
	apply := func() map[string]string {
		a := cardBankApp(t)
		mustApply(t, a, bankPayload("", bankRow("p-chk", "-250.00", 10, "posted", "GSBANK 0099", "LOAN_PAYMENTS")))
		mustApply(t, a, cardPayload(1, "p-card", "250.00", 10, "ACH CREDIT", "LOAN_PAYMENTS"))
		before := records(t, a, "transactions")
		mustApply(t, a, cardPayload(1, "p-card", "250.00", 10, "ACH CREDIT", "LOAN_PAYMENTS"))
		if after := records(t, a, "transactions"); !reflect.DeepEqual(before, after) {
			t.Fatal("applying the card item again changed the ledger")
		}
		return before
	}
	first, second := apply(), apply()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two devices wrote different records:\n%v\n%v", first, second)
	}
	var in domain.Transaction
	if err := json.Unmarshal([]byte(first[bankfeed.RecordID(domain.BankProviderPlaid, "p-card")]), &in); err != nil || !in.IsTransfer() {
		t.Fatalf("card leg not linked on the bank's category alone: %v %+v", err, in)
	}
}
