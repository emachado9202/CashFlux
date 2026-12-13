// SPDX-License-Identifier: MIT

package bankfeed

import (
	"errors"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func linked(id string, class domain.AccountClass, sign domain.LiabilitySign) domain.Account {
	return domain.Account{ID: id, Class: class, Currency: "USD", LiabilitySign: sign, BankLink: &domain.BankLink{
		Provider: domain.BankProviderTeller, EnrollmentID: "enr_1", ExternalAccountID: "acc_" + id,
	}}
}

var (
	checking = linked("chk", domain.ClassAsset, "")
	newCard  = linked("card", domain.ClassLiability, domain.LiabilityNegativeOwed)
	oldCard  = linked("old", domain.ClassLiability, domain.LiabilityPositiveOwed)
)

func tellerTxn(account, id, amount, date, status string) TellerTransaction {
	return TellerTransaction{ID: id, AccountID: "acc_" + account, Amount: amount, Date: date, Description: "SHELL OIL 123", Status: status,
		Details: TellerDetails{Category: "fuel", Counterparty: TellerCounterparty{Name: "Shell"}}}
}

func TestDecodeTellerResponses(t *testing.T) {
	accounts, err := DecodeAccounts([]byte(`[{"id":"acc_1","enrollment_id":"enr_1","name":"Checking","type":"depository","subtype":"checking","currency":"USD","last_four":"1234","status":"open","institution":{"id":"chase","name":"Chase"}}]`))
	if err != nil || len(accounts) != 1 || accounts[0].Institution.Name != "Chase" || accounts[0].IsCredit() || accounts[0].LastFour != "1234" {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	txns, err := DecodeTransactions([]byte(`[{"id":"txn_1","account_id":"acc_1","amount":"-86.46","date":"2026-12-10","description":"Starbucks","status":"pending","details":{"processing_status":"complete","category":"dining","counterparty":{"name":"STARBUCKS","type":"organization"}}}]`))
	if err != nil || len(txns) != 1 || !txns[0].IsPending() || txns[0].Details.Counterparty.Name != "STARBUCKS" {
		t.Fatalf("transactions = %+v, %v", txns, err)
	}
	bal, err := DecodeBalance([]byte(`{"account_id":"acc_1","ledger":"100.00","available":null}`))
	if err != nil || bal.Ledger == nil || *bal.Ledger != "100.00" || bal.Available != nil {
		t.Fatalf("balance = %+v, %v", bal, err)
	}
	if _, err := DecodeTransactions([]byte(`{`)); err == nil {
		t.Fatal("broken JSON decoded")
	}
}

func TestCashFlowMinorParsesExactly(t *testing.T) {
	for _, tc := range []struct {
		amount   string
		currency string
		want     int64
		ok       bool
	}{
		{"-86.46", "USD", -8646, true},
		{"0.1", "USD", 10, true},
		{"1000", "USD", 100000, true},
		{"1234", "JPY", 1234, true},
		{"12.345", "USD", 0, false},
		{"abc", "USD", 0, false},
		{"", "USD", 0, false},
	} {
		got, err := CashFlowMinor(tc.amount, false, tc.currency)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("CashFlowMinor(%q, %s) = %d, %v; want %d ok=%v", tc.amount, tc.currency, got, err, tc.want, tc.ok)
		}
	}
}

func TestMapTransactionBooksInTheAccountsOwnSign(t *testing.T) {
	for _, tc := range []struct {
		name     string
		acc      domain.Account
		credit   bool
		amount   string
		wantBook int64
	}{
		{"a purchase on checking is money out", checking, false, "-50.00", -5000},
		{"a deposit on checking is money in", checking, false, "1200.00", 120000},
		{"a purchase on a card kept negative adds debt", newCard, true, "-50.00", -5000},
		{"a payment on a card kept negative pays it down", newCard, true, "300.00", 30000},
		{"a purchase on an older card kept positive adds debt", oldCard, true, "-50.00", 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acct := tc.acc.ID
			m, err := MapTransaction(tellerTxn(acct, "txn_1", tc.amount, "2026-12-10", "posted"), tc.acc, tc.credit)
			if err != nil {
				t.Fatal(err)
			}
			if m.Transaction.Amount != money.New(tc.wantBook, "USD") {
				t.Fatalf("amount = %+v, want %d", m.Transaction.Amount, tc.wantBook)
			}
		})
	}
}

func TestMapTransactionFields(t *testing.T) {
	m, err := MapTransaction(tellerTxn("chk", "txn_7", "-4.50", "2026-12-10", "pending"), checking, false)
	if err != nil {
		t.Fatal(err)
	}
	got := m.Transaction
	want := domain.Transaction{ID: "bank-teller-txn_7", AccountID: "chk", Date: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		Payee: "Shell", Desc: "SHELL OIL 123", Amount: money.New(-450, "USD"), Source: domain.TxnSourceBankFeed, ExternalID: "txn_7", Pending: true}
	if got.ID != want.ID || got.AccountID != want.AccountID || !got.Date.Equal(want.Date) || got.Payee != want.Payee ||
		got.Desc != want.Desc || got.Amount != want.Amount || got.Source != want.Source || got.ExternalID != want.ExternalID || got.Pending != want.Pending {
		t.Fatalf("mapped = %+v\nwant     %+v", got, want)
	}
	if m.CategoryHint != "fuel" || got.CategoryID != "" {
		t.Fatalf("category: hint %q, id %q", m.CategoryHint, got.CategoryID)
	}

	noName := tellerTxn("chk", "txn_8", "-1.00", "2026-12-10", "posted")
	noName.Details.Counterparty.Name = ""
	if m, _ := MapTransaction(noName, checking, false); m.Transaction.Payee != "SHELL OIL 123" {
		t.Fatalf("payee without a counterparty = %q, want the description", m.Transaction.Payee)
	}
}

func TestMapTransactionRefusesBadInput(t *testing.T) {
	if _, err := MapTransaction(tellerTxn("card", "txn_1", "-1.00", "2026-12-10", "posted"), checking, false); !errors.Is(err, ErrWrongAccount) {
		t.Fatalf("another account's row: err = %v", err)
	}
	if _, err := MapTransaction(tellerTxn("chk", "txn_1", "-1.00", "2026-12-10", "posted"), domain.Account{ID: "chk"}, false); !errors.Is(err, ErrWrongAccount) {
		t.Fatalf("unlinked account: err = %v", err)
	}
	if _, err := MapTransaction(tellerTxn("chk", "txn_1", "-1.00", "12/10/2026", "posted"), checking, false); err == nil {
		t.Fatal("bad date mapped")
	}
	if _, err := MapTransaction(tellerTxn("chk", "txn_1", "one", "2026-12-10", "posted"), checking, false); err == nil {
		t.Fatal("bad amount mapped")
	}
}

func TestRecordIDIsTheSameOnEveryDevice(t *testing.T) {
	if RecordID(domain.BankProviderTeller, "txn_1") != RecordID(domain.BankProviderTeller, "txn_1") ||
		RecordID(domain.BankProviderTeller, "txn_1") == RecordID(domain.BankProviderTeller, "txn_2") {
		t.Fatal("RecordID is not a function of the bank's id")
	}
}

func TestBankBalanceMinor(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name   string
		bal    TellerBalance
		acc    domain.Account
		credit bool
		want   int64
		ok     bool
	}{
		{"checking ledger", TellerBalance{Ledger: str("1500.25"), Available: str("1400.00")}, checking, false, 150025, true},
		{"falls back to available", TellerBalance{Available: str("1400.00")}, checking, false, 140000, true},
		{"card owed, kept negative", TellerBalance{Ledger: str("600.00")}, newCard, true, -60000, true},
		{"card owed, older card kept positive", TellerBalance{Ledger: str("600.00")}, oldCard, true, 60000, true},
		{"no balance", TellerBalance{}, checking, false, 0, false},
		{"unreadable", TellerBalance{Ledger: str("n/a")}, checking, false, 0, false},
	} {
		got, err := BankBalanceMinor(tc.bal, tc.acc, tc.credit)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%s: got %d, %v; want %d ok=%v", tc.name, got, err, tc.want, tc.ok)
		}
	}
}
