// SPDX-License-Identifier: MIT

package bankfeedview

import (
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

var now = time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)

// usd is a bank account balance block that only names its currency.
var usd = bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}

func TestStatus(t *testing.T) {
	cases := []struct {
		name   string
		conn   backendrpc.BankConnection
		kind   StatusKind
		key    string
		ago    string
		repair bool
	}{
		{"up to date", backendrpc.BankConnection{Status: "active", LastSuccessAt: now.Add(-2 * time.Hour)}, StatusUpToDate, "bankfeed.statusUpToDate", "bankfeed.agoHours", false},
		{"never fetched", backendrpc.BankConnection{Status: "active"}, StatusWaiting, "bankfeed.statusWaiting", "", false},
		{"needs sign in", backendrpc.BankConnection{Status: "needs_signin", LastSuccessAt: now}, StatusNeedsSignin, "bankfeed.statusNeedsSignin", "", true},
		{"removed", backendrpc.BankConnection{Status: "removed"}, StatusRemoved, "bankfeed.statusRemoved", "", false},
		{"unknown", backendrpc.BankConnection{Status: "paused"}, StatusUnknown, "bankfeed.statusUnknown", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Status(tc.conn, now)
			if got.Kind != tc.kind || got.Text.Key != tc.key || got.Ago.Key != tc.ago || got.CanRepair != tc.repair {
				t.Fatalf("Status = %+v, want kind %v key %q ago %q repair %v", got, tc.kind, tc.key, tc.ago, tc.repair)
			}
		})
	}
}

func TestAgo(t *testing.T) {
	cases := []struct {
		d    time.Duration
		key  string
		args []any
	}{
		{-time.Minute, "bankfeed.agoJustNow", nil},
		{30 * time.Second, "bankfeed.agoJustNow", nil},
		{90 * time.Second, "bankfeed.agoMinute", nil},
		{10 * time.Minute, "bankfeed.agoMinutes", []any{10}},
		{time.Hour, "bankfeed.agoHour", nil},
		{5 * time.Hour, "bankfeed.agoHours", []any{5}},
		{30 * time.Hour, "bankfeed.agoDay", nil},
		{75 * time.Hour, "bankfeed.agoDays", []any{3}},
	}
	for _, tc := range cases {
		got := Ago(now.Add(-tc.d), now)
		if got.Key != tc.key || !reflect.DeepEqual(got.Args, tc.args) {
			t.Errorf("Ago(%v) = %+v, want %s %v", tc.d, got, tc.key, tc.args)
		}
	}
}

func TestBudget(t *testing.T) {
	cases := []struct {
		name               string
		used, limit        int
		remaining          int
		limited, low, full bool
		counter, warning   string
	}{
		{"no limit", 7, 0, 0, false, false, false, "", ""},
		{"plenty left", 10, 100, 90, true, false, false, "bankfeed.used", ""},
		{"six left", 94, 100, 6, true, false, false, "bankfeed.used", ""},
		{"five left", 95, 100, 5, true, true, false, "bankfeed.used", "bankfeed.lowMany"},
		{"one left", 99, 100, 1, true, true, false, "bankfeed.used", "bankfeed.lowOne"},
		{"none left", 100, 100, 0, true, false, true, "bankfeed.used", "bankfeed.usedAll"},
		{"over the limit", 103, 100, 0, true, false, true, "bankfeed.used", "bankfeed.usedAll"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBudget(tc.used, tc.limit)
			if b.Remaining != tc.remaining || b.Limited != tc.limited || b.Low != tc.low || b.Full != tc.full {
				t.Fatalf("NewBudget = %+v", b)
			}
			if b.Counter().Key != tc.counter || b.Warning().Key != tc.warning {
				t.Fatalf("counter %q warning %q, want %q %q", b.Counter().Key, b.Warning().Key, tc.counter, tc.warning)
			}
		})
	}
}

func TestRefusalFor(t *testing.T) {
	for code, want := range map[string]StartRefusal{
		"FailedPrecondition": StartNeedsConfirm,
		"ResourceExhausted":  StartAtLimit,
		"Unavailable":        StartFailed,
		"":                   StartFailed,
	} {
		if got := RefusalFor(code, ""); got != want {
			t.Errorf("RefusalFor(%q) = %v, want %v", code, got, want)
		}
	}
	// A refused key shares its code with "few connections left".
	if got := RefusalFor("FailedPrecondition", backendrpc.BankErrKeyMismatch); got != StartKeyMismatch {
		t.Errorf("a refused key = %v, want StartKeyMismatch", got)
	}
	if got := RefusalFor("InvalidArgument", backendrpc.BankErrClientOutdated); got != StartFailed {
		t.Errorf("an outdated app = %v, want StartFailed", got)
	}
}

func linkedAccount(id, external string) domain.Account {
	return domain.Account{ID: id, Name: id, Currency: "USD",
		BankLink: &domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_1", ExternalAccountID: external}}
}

func TestUnlinked(t *testing.T) {
	conns := []backendrpc.BankConnection{
		{EnrollmentID: "enr_1", Institution: "Chase", Status: "active", Accounts: []backendrpc.BankAccount{
			{AccountID: "acc_a", Name: "Savings", Type: "depository", Subtype: "savings", Currency: "USD", LastFour: "1111"},
			{AccountID: "acc_b", Name: "Checking", Type: "depository", Subtype: "checking", Currency: "USD", LastFour: "2222"},
		}},
		{EnrollmentID: "enr_2", Institution: "Amex", Status: "needs_signin", Accounts: []backendrpc.BankAccount{
			{AccountID: "acc_d", Name: "Gold", Type: "credit", Subtype: "credit_card", Currency: "USD", LastFour: "3333"},
		}},
		{EnrollmentID: "enr_3", Institution: "Gone", Status: "removed", Accounts: []backendrpc.BankAccount{
			{AccountID: "acc_e", Name: "Gone", Currency: "USD"},
		}},
	}
	imported := []bankfeed.BankAccountSnapshot{
		{AccountID: "acc_f", EnrollmentID: "enr_1", Name: "Brokerage cash", Balances: usd},
		{AccountID: "acc_b", EnrollmentID: "enr_1", Name: "Checking", Balances: usd},
		{AccountID: "acc_g", EnrollmentID: "enr_9", Name: "Unknown login", Balances: usd},
	}
	accounts := []domain.Account{linkedAccount("mine", "acc_a")}

	got := Unlinked(conns, imported, accounts)
	var ids []string
	for _, u := range got {
		ids = append(ids, u.Account.AccountID)
	}
	want := []string{"acc_d", "acc_f", "acc_b"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("Unlinked ids = %v, want %v", ids, want)
	}
	if got[0].Institution != "Amex" || got[0].Account.EnrollmentID != "enr_2" {
		t.Fatalf("Amex row = %+v", got[0])
	}
	if got[2].Account.Mask != "2222" || got[2].Account.Currency() != "USD" || got[2].Account.Subtype != "checking" {
		t.Fatalf("server row lost fields: %+v", got[2].Account)
	}
	if len(Unlinked(nil, imported, nil)) != 0 {
		t.Fatal("accounts of a login the server does not list must be left out")
	}
}

func TestLinkCandidates(t *testing.T) {
	accounts := []domain.Account{
		{ID: "2", Name: "Joint checking", Currency: "usd"},
		{ID: "1", Name: "Everyday", Currency: ""},
		{ID: "3", Name: "Euro account", Currency: "EUR"},
		{ID: "4", Name: "Archived", Currency: "USD", Archived: true},
		linkedAccount("5", "acc_x"),
	}
	got := LinkCandidates(bankfeed.BankAccountSnapshot{Balances: usd}, accounts, "USD")
	var names []string
	for _, a := range got {
		names = append(names, a.Name)
	}
	if want := []string{"Everyday", "Joint checking"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("LinkCandidates = %v, want %v", names, want)
	}
	if got := LinkCandidates(bankfeed.BankAccountSnapshot{Balances: usd}, accounts, "EUR"); len(got) != 1 {
		t.Fatalf("a currency-less account follows the base currency; got %d", len(got))
	}
	if got := LinkCandidates(bankfeed.BankAccountSnapshot{}, accounts, "USD"); len(got) != 0 {
		t.Fatal("a bank account without a currency matches nothing")
	}
}

func TestBankAccountLabel(t *testing.T) {
	cases := []struct {
		acct bankfeed.BankAccountSnapshot
		want Phrase
	}{
		{bankfeed.BankAccountSnapshot{Name: "Checking", Mask: "1234"}, Phrase{"bankfeed.accountWithDigits", []any{"Checking", "1234"}}},
		{bankfeed.BankAccountSnapshot{Subtype: "savings"}, Phrase{"bankfeed.account", []any{"savings"}}},
	}
	for _, tc := range cases {
		if got := BankAccountLabel(tc.acct); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("BankAccountLabel(%+v) = %+v, want %+v", tc.acct, got, tc.want)
		}
	}
}

func TestLinkedLabel(t *testing.T) {
	conns := []backendrpc.BankConnection{{EnrollmentID: "enr_1", Institution: "Chase",
		Accounts: []backendrpc.BankAccount{{AccountID: "acc_a", LastFour: "9876"}}}}
	withMask := linkedAccount("x", "acc_a")
	withMask.Institution, withMask.Mask = "My bank", "xx-1234"
	bare := linkedAccount("y", "acc_z")
	cases := []struct {
		name  string
		acct  domain.Account
		conns []backendrpc.BankConnection
		want  Phrase
	}{
		{"not linked", domain.Account{}, conns, Phrase{}},
		{"server knows", withMask, conns, Phrase{"bankfeed.linkedToDigits", []any{"Chase", "9876"}}},
		{"account only", withMask, nil, Phrase{"bankfeed.linkedToDigits", []any{"My bank", "1234"}}},
		{"no digits", bare, []backendrpc.BankConnection{{EnrollmentID: "enr_1", Institution: "Chase"}}, Phrase{"bankfeed.linkedTo", []any{"Chase"}}},
		{"nothing known", bare, nil, Phrase{Key: "bankfeed.linkedToBank"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LinkedLabel(tc.acct, tc.conns); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("LinkedLabel = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSummarizeAndNotice(t *testing.T) {
	result := func(added, sorted int, unlinked ...string) appstate.BankImportResult {
		r := appstate.BankImportResult{Accounts: []appstate.BankAccountImport{{Added: added, Categorized: sorted}}}
		for _, id := range unlinked {
			r.Unlinked = append(r.Unlinked, bankfeed.BankAccountSnapshot{AccountID: id})
		}
		return r
	}
	cases := []struct {
		name     string
		results  []appstate.BankImportResult
		ok       bool
		text     Phrase
		unlinked Phrase
	}{
		{"nothing new", []appstate.BankImportResult{result(0, 0, "acc_a")}, false, Phrase{}, Phrase{}},
		{"one sorted", []appstate.BankImportResult{result(1, 1)}, true, Phrase{Key: "bankfeed.noticeOneSorted"}, Phrase{}},
		{"one", []appstate.BankImportResult{result(1, 0)}, true, Phrase{Key: "bankfeed.noticeOne"}, Phrase{}},
		{"many across items", []appstate.BankImportResult{result(5, 3, "acc_a"), result(7, 6, "acc_a")}, true,
			Phrase{"bankfeed.noticeManySorted", []any{12, 9}}, Phrase{Key: "bankfeed.noticeUnlinkedOne"}},
		{"many none sorted", []appstate.BankImportResult{result(4, 0, "acc_a", "acc_b")}, true,
			Phrase{"bankfeed.noticeMany", []any{4}}, Phrase{"bankfeed.noticeUnlinkedMany", []any{2}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, ok := Summarize(tc.results).Notice()
			if ok != tc.ok || !reflect.DeepEqual(n.Text, tc.text) || !reflect.DeepEqual(n.Unlinked, tc.unlinked) {
				t.Fatalf("Notice = %+v, %v; want %+v %+v %v", n, ok, tc.text, tc.unlinked, tc.ok)
			}
		})
	}
}

func TestDriftNotes(t *testing.T) {
	checking := domain.Account{ID: "chk", Name: "Checking", Currency: "USD", Class: domain.ClassAsset,
		OpeningBalance: money.New(10000, "USD")}
	card := domain.Account{ID: "card", Name: "Visa", Currency: "USD", Class: domain.ClassLiability,
		LiabilitySign: domain.LiabilityNegativeOwed, OpeningBalance: money.New(-50000, "USD")}
	positive := domain.Account{ID: "loan", Name: "Loan", Currency: "USD", Class: domain.ClassLiability,
		LiabilitySign: domain.LiabilityPositiveOwed, OpeningBalance: money.New(70000, "USD")}
	agrees := domain.Account{ID: "ok", Name: "Agrees", Currency: "USD", OpeningBalance: money.New(0, "USD")}
	txns := []domain.Transaction{
		{AccountID: "chk", Amount: money.New(-2500, "USD")},
		{AccountID: "chk", Amount: money.New(-999, "USD"), Pending: true},
		{AccountID: "card", Amount: money.New(-10000, "USD")},
	}
	results := []appstate.BankImportResult{
		{Accounts: []appstate.BankAccountImport{{AccountID: "chk", HasDrift: true, Drift: 300}, {AccountID: "ok", HasDrift: true}}},
		{Accounts: []appstate.BankAccountImport{{AccountID: "card", HasDrift: true, Drift: 5000}, {AccountID: "loan", HasDrift: true, Drift: -1000},
			{AccountID: "missing", HasDrift: true, Drift: 1}, {AccountID: "chk", HasDrift: false}}},
	}
	got := DriftNotes(results, []domain.Account{checking, card, positive, agrees}, txns)
	want := []DriftNote{
		{AccountID: "loan", AccountName: "Loan", Bank: money.New(71000, "USD"), CashFlux: money.New(70000, "USD"), Owed: true},
		{AccountID: "card", AccountName: "Visa", Bank: money.New(65000, "USD"), CashFlux: money.New(60000, "USD"), Owed: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DriftNotes =\n%+v\nwant\n%+v", got, want)
	}
	// A later result without drift replaces an earlier note for the account.
	only := DriftNotes(results[:1], []domain.Account{checking}, txns)
	if len(only) != 1 || only[0].CashFlux.Amount != 7500 || only[0].Bank.Amount != 7200 || only[0].Owed {
		t.Fatalf("checking note = %+v", only)
	}
	text := only[0].Text(func(m money.Money) string { return "$" })
	if text.Key != "bankfeed.drift" || len(text.Args) != 3 || text.Args[0] != "Checking" {
		t.Fatalf("Text = %+v", text)
	}
	if want[0].Text(func(money.Money) string { return "" }).Key != "bankfeed.driftOwed" {
		t.Fatal("a debt uses the owed wording")
	}
}

func TestMergeDrift(t *testing.T) {
	prev := []DriftNote{{AccountID: "a", AccountName: "A"}, {AccountID: "b", AccountName: "B"}}
	fresh := []DriftNote{{AccountID: "c", AccountName: "C"}}
	results := []appstate.BankImportResult{{Accounts: []appstate.BankAccountImport{{AccountID: "b"}, {AccountID: "c"}}}}
	got := MergeDrift(prev, fresh, results)
	var ids []string
	for _, n := range got {
		ids = append(ids, n.AccountID)
	}
	if want := []string{"a", "c"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("MergeDrift = %v, want %v (b now agrees with the bank)", ids, want)
	}
}

func TestMergeUnlinked(t *testing.T) {
	prev := []bankfeed.BankAccountSnapshot{{AccountID: "x", EnrollmentID: "enr_1"}, {AccountID: "y", EnrollmentID: "enr_2"}}
	results := []appstate.BankImportResult{
		{EnrollmentID: "enr_1", Unlinked: []bankfeed.BankAccountSnapshot{{AccountID: "z"}}},
		{EnrollmentID: "enr_3", Unlinked: []bankfeed.BankAccountSnapshot{{AccountID: "y", EnrollmentID: "enr_2"}}},
	}
	got := MergeUnlinked(prev, results)
	var ids []string
	for _, a := range got {
		ids = append(ids, a.AccountID+"/"+a.EnrollmentID)
	}
	if want := []string{"y/enr_2", "z/enr_1"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("MergeUnlinked = %v, want %v", ids, want)
	}
}

func TestUnsupportedBankAccounts(t *testing.T) {
	cases := []struct {
		typ, subtype string
		want         string
	}{
		{"depository", "checking", ""},
		{"credit", "credit card", ""},
		{"loan", "mortgage", ""},
		{"loan", "student", ""},
		{"investment", "brokerage", "bankfeed.investmentUnsupported"},
		{"other", "", "bankfeed.unsupportedType"},
	}
	for _, c := range cases {
		got, unsupported := Unsupported(bankfeed.BankAccountSnapshot{AccountID: "a", Type: c.typ, Subtype: c.subtype})
		if got.Key != c.want || unsupported != (c.want != "") {
			t.Errorf("%s/%s: %+v %v, want %q", c.typ, c.subtype, got, unsupported, c.want)
		}
	}
}
