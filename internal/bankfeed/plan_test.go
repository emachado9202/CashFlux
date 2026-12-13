// SPDX-License-Identifier: MIT

package bankfeed

import (
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func day(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

func mapped(t *testing.T, id, amount string, d int, status, desc string) Mapped {
	t.Helper()
	tt := TellerTransaction{ID: id, AccountID: "acc_chk", Amount: amount, Date: day(d).Format(time.DateOnly), Description: desc, Status: status}
	m, err := MapTransaction(tt, checking, false)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ids(ts []domain.Transaction) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func TestReconcileAddsNewRowsAndSkipsKnownOnes(t *testing.T) {
	m1 := mapped(t, "txn_1", "-10.00", 5, "posted", "COFFEE")
	m2 := mapped(t, "txn_2", "-20.00", 6, "posted", "LUNCH")
	existing := []domain.Transaction{m1.Transaction}
	p := Reconcile(Fetch{Account: checking, Incoming: []Mapped{m2, m1, m1}}, existing)
	if len(p.Add) != 1 || p.Add[0].Transaction.ID != "bank-teller-txn_2" || p.Unchanged != 1 || len(p.Update)+len(p.Delete)+len(p.Replace) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	if Reconcile(Fetch{Account: checking, Incoming: []Mapped{m1}}, existing).Empty() != true {
		t.Fatal("a fetch the ledger already holds changes something")
	}
}

func TestReconcileFollowsTheBankButKeepsTheHouseholdsEdits(t *testing.T) {
	pending := mapped(t, "txn_1", "-40.00", 5, "pending", "RESTAURANT")
	cur := pending.Transaction
	cur.CategoryID, cur.Payee, cur.Note, cur.Tags = "dining", "Luigi's", "date night", []string{"fun"}
	posted := mapped(t, "txn_1", "-48.00", 6, "posted", "RESTAURANT LUIGI")
	p := Reconcile(Fetch{Account: checking, Incoming: []Mapped{posted}}, []domain.Transaction{cur})
	if len(p.Update) != 1 {
		t.Fatalf("plan = %+v", p)
	}
	after := p.Update[0].After
	if after.Amount != money.New(-4800, "USD") || !after.Date.Equal(day(6)) || after.Pending || after.Desc != "RESTAURANT LUIGI" {
		t.Fatalf("bank fields did not follow: %+v", after)
	}
	if after.CategoryID != "dining" || after.Payee != "Luigi's" || after.Note != "date night" || !reflect.DeepEqual(after.Tags, []string{"fun"}) || after.ID != cur.ID {
		t.Fatalf("household edits lost: %+v", after)
	}
}

func TestReconcileAdoptsARowAlreadyInTheLedger(t *testing.T) {
	typed := domain.Transaction{ID: "typed-1", AccountID: "chk", Date: day(4), Payee: "Shell", Amount: money.New(-3000, "USD"), Source: domain.TxnSourceManual, CategoryID: "fuel"}
	fromCSV := domain.Transaction{ID: "csv-1", AccountID: "chk", Date: day(1), Desc: "NETFLIX.COM", Amount: money.New(-1599, "USD"), Source: domain.TxnSourceImported}
	tooFar := domain.Transaction{ID: "far", AccountID: "chk", Date: day(20), Payee: "Shell", Amount: money.New(-3000, "USD")}
	otherAccount := domain.Transaction{ID: "other", AccountID: "card", Date: day(6), Payee: "Shell", Amount: money.New(-3000, "USD")}
	checkpoint := domain.Transaction{ID: "cp", AccountID: "chk", Date: day(6), Desc: "Shell", Amount: money.New(-3000, "USD"), BalanceCheckpointAt: day(6)}

	shell := mapped(t, "txn_shell", "-30.00", 6, "posted", "Shell")
	netflix := mapped(t, "txn_nf", "-15.99", 1, "posted", "NETFLIX.COM")
	p := Reconcile(Fetch{Account: checking, Incoming: []Mapped{shell, netflix}}, []domain.Transaction{typed, fromCSV, tooFar, otherAccount, checkpoint})
	if len(p.Add) != 0 || len(p.Update) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	byID := map[string]Update{}
	for _, u := range p.Update {
		byID[u.Before.ID] = u
	}
	u := byID["typed-1"]
	if !u.Adopted || u.After.ExternalID != "txn_shell" || u.After.Source != domain.TxnSourceManual || u.After.CategoryID != "fuel" || !u.After.Date.Equal(day(4)) {
		t.Fatalf("typed row adoption = %+v", u)
	}
	if u := byID["csv-1"]; !u.Adopted || u.After.ExternalID != "txn_nf" || u.After.Source != domain.TxnSourceImported {
		t.Fatalf("CSV row adoption = %+v", u)
	}
}

func TestReconcileAdoptsEachLedgerRowOnce(t *testing.T) {
	typed := domain.Transaction{ID: "typed", AccountID: "chk", Date: day(5), Payee: "Shell", Amount: money.New(-3000, "USD")}
	a := mapped(t, "txn_a", "-30.00", 5, "posted", "Shell")
	b := mapped(t, "txn_b", "-30.00", 5, "posted", "Shell")
	p := Reconcile(Fetch{Account: checking, Incoming: []Mapped{b, a}}, []domain.Transaction{typed})
	if len(p.Update) != 1 || p.Update[0].After.ExternalID != "txn_a" || len(p.Add) != 1 || p.Add[0].Transaction.ExternalID != "txn_b" {
		t.Fatalf("two same-day purchases against one typed row: %+v", p)
	}
}

func TestReconcileReplacesAPendingRowTheBankReissued(t *testing.T) {
	old := mapped(t, "txn_p", "-40.00", 5, "pending", "RESTAURANT").Transaction
	old.CategoryID, old.Note = "dining", "with Ana"
	posted := mapped(t, "txn_new", "-48.00", 6, "posted", "RESTAURANT")
	p := Reconcile(Fetch{Account: checking, Incoming: []Mapped{posted}, From: day(1), To: day(10)}, []domain.Transaction{old})
	if len(p.Replace) != 1 || len(p.Add)+len(p.Delete)+len(p.Update) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	r := p.Replace[0]
	n := r.New.Transaction
	if r.Old.ID != old.ID || n.ID != "bank-teller-txn_new" || n.ExternalID != "txn_new" || n.Pending || n.Amount != money.New(-4800, "USD") ||
		n.CategoryID != "dining" || n.Note != "with Ana" || n.Source != domain.TxnSourceBankFeed {
		t.Fatalf("replace = %+v", r)
	}
}

func TestReconcileDropsPendingRowsTheBankNoLongerShows(t *testing.T) {
	plain := mapped(t, "txn_gone", "-5.00", 5, "pending", "HOLD").Transaction
	noted := mapped(t, "txn_noted", "-6.00", 5, "pending", "ANOTHER HOLD").Transaction
	noted.Note = "check this"
	outside := mapped(t, "txn_old", "-7.00", 1, "pending", "OLD HOLD").Transaction
	postedGone := mapped(t, "txn_posted", "-8.00", 5, "posted", "POSTED").Transaction
	adoptedRow := domain.Transaction{ID: "typed", AccountID: "chk", Date: day(6), Payee: "Gym", Amount: money.New(-2500, "USD"),
		Source: domain.TxnSourceManual, ExternalID: "txn_gym", Pending: true}

	p := Reconcile(Fetch{Account: checking, From: day(3), To: day(10)}, []domain.Transaction{plain, noted, outside, postedGone, adoptedRow})
	if got := ids(p.Delete); !reflect.DeepEqual(got, []string{plain.ID}) {
		t.Fatalf("delete = %v", got)
	}
	if got := ids(p.Keep); !reflect.DeepEqual(got, []string{noted.ID}) {
		t.Fatalf("keep = %v", got)
	}
	if len(p.Update) != 1 || !p.Update[0].Detached || p.Update[0].After.ExternalID != "" || p.Update[0].After.Pending || p.Update[0].After.ID != "typed" {
		t.Fatalf("the adopted row is not released: %+v", p.Update)
	}
}

func TestReconcileIsTheSameOnEveryDevice(t *testing.T) {
	typed := domain.Transaction{ID: "typed", AccountID: "chk", Date: day(5), Payee: "Shell", Amount: money.New(-3000, "USD")}
	pending := mapped(t, "txn_p", "-5.00", 5, "pending", "HOLD").Transaction
	in := []Mapped{
		mapped(t, "txn_a", "-30.00", 5, "posted", "Shell"),
		mapped(t, "txn_b", "-30.00", 5, "posted", "Shell"),
		mapped(t, "txn_c", "-1.00", 7, "posted", "Other"),
	}
	reversed := []Mapped{in[2], in[1], in[0]}
	f1 := Fetch{Account: checking, Incoming: in, From: day(1), To: day(10)}
	f2 := Fetch{Account: checking, Incoming: reversed, From: day(1), To: day(10)}
	p1 := Reconcile(f1, []domain.Transaction{typed, pending})
	p2 := Reconcile(f2, []domain.Transaction{pending, typed})
	if !reflect.DeepEqual(p1, p2) {
		t.Fatalf("plans differ by input order:\n%+v\n%+v", p1, p2)
	}
}

func TestBalanceAnchor(t *testing.T) {
	acc := checking
	acc.OpeningBalance = money.New(0, "USD")
	txns := []domain.Transaction{
		{ID: "a", AccountID: "chk", Amount: money.New(-2000, "USD")},
		{ID: "b", AccountID: "chk", Amount: money.New(50000, "USD")},
		{ID: "p", AccountID: "chk", Amount: money.New(-999, "USD"), Pending: true},
		{ID: "x", AccountID: "card", Amount: money.New(-123, "USD")},
	}
	opening, err := AnchorOpening(acc, 100000, txns)
	if err != nil || opening != money.New(52000, "USD") {
		t.Fatalf("opening = %+v, %v; want 520.00", opening, err)
	}
	acc.OpeningBalance = opening
	if d, err := Drift(acc, 100000, txns); err != nil || d != 0 {
		t.Fatalf("drift after anchoring = %d, %v", d, err)
	}
	if d, _ := Drift(acc, 99000, txns); d != 1000 {
		t.Fatalf("drift = %d, want 1000", d)
	}
	bad := append(txns, domain.Transaction{ID: "eur", AccountID: "chk", Amount: money.New(1, "EUR")})
	if _, err := AnchorOpening(acc, 0, bad); err == nil {
		t.Fatal("a row in another currency summed")
	}
}
