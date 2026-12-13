// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func plaidLinked(id string, class domain.AccountClass, sign domain.LiabilitySign) domain.Account {
	return domain.Account{ID: id, Class: class, Currency: "USD", LiabilitySign: sign, BankLink: &domain.BankLink{
		Provider: domain.BankProviderPlaid, EnrollmentID: "item_1", ExternalAccountID: "acc_" + id,
	}}
}

var (
	plaidChecking = plaidLinked("chk", domain.ClassAsset, "")
	plaidNewCard  = plaidLinked("card", domain.ClassLiability, domain.LiabilityNegativeOwed)
	plaidOldCard  = plaidLinked("old", domain.ClassLiability, domain.LiabilityPositiveOwed)
)

func plaidTxn(account, id, amount, date string, pending bool) PlaidTransaction {
	return PlaidTransaction{TransactionID: id, AccountID: "acc_" + account, Amount: json.Number(amount), ISOCurrencyCode: "USD",
		Date: date, Name: "SHELL OIL 123", MerchantName: "Shell", Pending: pending,
		PersonalFinanceCategory: &PlaidCategory{Primary: "TRANSPORTATION", Detailed: "TRANSPORTATION_GAS"}}
}

func num(s string) *json.Number { n := json.Number(s); return &n }

func TestPlaidCashFlowMinorParsesExactly(t *testing.T) {
	for _, tc := range []struct {
		amount, typ, currency string
		want                  int64
		ok                    bool
	}{
		{"12.34", PlaidTypeDepository, "USD", -1234, true},
		{"-500", PlaidTypeDepository, "USD", 50000, true},
		{"0.1", PlaidTypeDepository, "USD", -10, true},
		{"12.340", PlaidTypeDepository, "USD", -1234, true},
		{"12.345", PlaidTypeDepository, "USD", 0, false},
		{"1500", PlaidTypeDepository, "JPY", -1500, true},
		{"1500.00", PlaidTypeDepository, "JPY", -1500, true},
		{"1500.5", PlaidTypeDepository, "JPY", 0, false},
		{"89.40", PlaidTypeCredit, "USD", -8940, true},
		{"1e3", PlaidTypeDepository, "USD", 0, false},
		{"", PlaidTypeDepository, "USD", 0, false},
	} {
		got, err := PlaidCashFlowMinor(json.Number(tc.amount), tc.typ, tc.currency)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("PlaidCashFlowMinor(%q, %s, %s) = %d, %v; want %d ok=%v", tc.amount, tc.typ, tc.currency, got, err, tc.want, tc.ok)
		}
	}
}

func TestMapPlaidTransactionBooksInTheAccountsOwnSign(t *testing.T) {
	for _, tc := range []struct {
		name     string
		acc      domain.Account
		typ      string
		amount   string
		wantBook int64
	}{
		{"a purchase on checking is money out", plaidChecking, PlaidTypeDepository, "50.00", -5000},
		{"a deposit on checking is money in", plaidChecking, PlaidTypeDepository, "-1200.00", 120000},
		{"a purchase on a card kept negative adds debt", plaidNewCard, PlaidTypeCredit, "50.00", -5000},
		{"a payment on a card kept negative pays it down", plaidNewCard, PlaidTypeCredit, "-300.00", 30000},
		{"a purchase on an older card kept positive adds debt", plaidOldCard, PlaidTypeCredit, "50.00", 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, err := MapPlaidTransaction(plaidTxn(tc.acc.ID, "t1", tc.amount, "2026-12-10", false), tc.acc, tc.typ)
			if err != nil {
				t.Fatal(err)
			}
			if m.Transaction.Amount != money.New(tc.wantBook, "USD") {
				t.Fatalf("amount = %+v, want %d", m.Transaction.Amount, tc.wantBook)
			}
		})
	}
}

func TestMapPlaidTransactionFields(t *testing.T) {
	pt := plaidTxn("chk", "t7", "4.50", "2026-12-10", true)
	m, err := MapPlaidTransaction(pt, plaidChecking, PlaidTypeDepository)
	if err != nil {
		t.Fatal(err)
	}
	got := m.Transaction
	if got.ID != "bank-plaid-t7" || got.AccountID != "chk" || !got.Date.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)) ||
		got.Payee != "Shell" || got.Desc != "SHELL OIL 123" || got.Amount != money.New(-450, "USD") ||
		got.Source != domain.TxnSourceBankFeed || got.ExternalID != "t7" || !got.Pending || got.CategoryID != "" {
		t.Fatalf("mapped = %+v", got)
	}
	if m.CategoryHint != "TRANSPORTATION" || m.ReplacesPending != "" {
		t.Fatalf("hint %q, replaces %q", m.CategoryHint, m.ReplacesPending)
	}

	posted := plaidTxn("chk", "t8", "4.50", "2026-12-11", false)
	posted.MerchantName, posted.PendingTransactionID, posted.PersonalFinanceCategory = "", "t7", nil
	m, _ = MapPlaidTransaction(posted, plaidChecking, PlaidTypeDepository)
	if m.Transaction.Payee != "SHELL OIL 123" || m.ReplacesPending != "t7" || m.CategoryHint != "" {
		t.Fatalf("posted = %+v", m)
	}
}

func TestMapPlaidTransactionRefusesBadInput(t *testing.T) {
	cases := map[string]struct {
		pt   PlaidTransaction
		acc  domain.Account
		want error
	}{
		"another account's row": {plaidTxn("card", "t1", "1.00", "2026-12-10", false), plaidChecking, ErrWrongAccount},
		"unlinked account":      {plaidTxn("chk", "t1", "1.00", "2026-12-10", false), domain.Account{ID: "chk"}, ErrWrongAccount},
		"no id":                 {plaidTxn("chk", "", "1.00", "2026-12-10", false), plaidChecking, ErrWrongAccount},
		"another currency": {func() PlaidTransaction {
			p := plaidTxn("chk", "t1", "1.00", "2026-12-10", false)
			p.ISOCurrencyCode = "EUR"
			return p
		}(), plaidChecking, ErrCurrencyMismatch},
		"bad date":   {plaidTxn("chk", "t1", "1.00", "12/10/2026", false), plaidChecking, nil},
		"bad amount": {plaidTxn("chk", "t1", "one", "2026-12-10", false), plaidChecking, nil},
	}
	for name, tc := range cases {
		_, err := MapPlaidTransaction(tc.pt, tc.acc, PlaidTypeDepository)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestPlaidBalanceMinor(t *testing.T) {
	snap := func(typ string, current, available *json.Number) BankAccountSnapshot {
		return BankAccountSnapshot{AccountID: "a", Type: typ, Balances: PlaidBalances{Current: current, Available: available, ISOCurrencyCode: "USD"}}
	}
	for _, tc := range []struct {
		name string
		snap BankAccountSnapshot
		acc  domain.Account
		want int64
		ok   bool
	}{
		{"checking current", snap(PlaidTypeDepository, num("1500.25"), num("1400")), plaidChecking, 150025, true},
		{"falls back to available", snap(PlaidTypeDepository, nil, num("1400.00")), plaidChecking, 140000, true},
		{"overdrawn checking", snap(PlaidTypeDepository, num("-20.5"), nil), plaidChecking, -2050, true},
		{"card owed, kept negative", snap(PlaidTypeCredit, num("600"), nil), plaidNewCard, -60000, true},
		{"card owed, older card kept positive", snap(PlaidTypeCredit, num("600"), nil), plaidOldCard, 60000, true},
		{"loan owed, kept negative", snap(PlaidTypeLoan, num("9000"), nil), plaidNewCard, -900000, true},
		{"no balance", snap(PlaidTypeDepository, nil, nil), plaidChecking, 0, false},
		{"unreadable", snap(PlaidTypeDepository, num("n/a"), nil), plaidChecking, 0, false},
	} {
		got, err := PlaidBalanceMinor(tc.snap, tc.acc)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%s: got %d, %v; want %d ok=%v", tc.name, got, err, tc.want, tc.ok)
		}
	}
}

func TestRecordIDIsTheSameOnEveryDevice(t *testing.T) {
	if RecordID(domain.BankProviderPlaid, "t1") != "bank-plaid-t1" || RecordID(domain.BankProviderPlaid, "t1") == RecordID(domain.BankProviderPlaid, "t2") {
		t.Fatal("RecordID is not a function of the bank's id")
	}
}

func TestTypeForAccountReadsALinkedAccountTheBankDidNotDescribe(t *testing.T) {
	cases := []struct {
		typ  domain.AccountType
		want string
	}{
		{domain.TypeChecking, PlaidTypeDepository},
		{domain.TypeSavings, PlaidTypeDepository},
		{domain.TypeCreditCard, PlaidTypeCredit},
		{domain.TypeLineOfCredit, PlaidTypeCredit},
		{domain.TypeMortgage, PlaidTypeLoan},
		{domain.TypeLoan, PlaidTypeLoan},
		{domain.TypePersonalLoan, PlaidTypeLoan},
	}
	for _, c := range cases {
		if got := typeForAccount(domain.Account{Type: c.typ, Class: c.typ.Class()}); got != c.want {
			t.Errorf("%s = %q, want %q", c.typ, got, c.want)
		}
	}
}
