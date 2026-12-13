// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func pday(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

// pm maps a Plaid row on plaidChecking. amount is Plaid's: positive is money out.
func pm(t *testing.T, id, amount string, d int, pending bool, name string) Mapped {
	t.Helper()
	pt := PlaidTransaction{TransactionID: id, AccountID: "acc_chk", Amount: jsonNum(amount), ISOCurrencyCode: "USD",
		Date: pday(d).Format(time.DateOnly), Name: name, Pending: pending}
	m, err := MapPlaidTransaction(pt, plaidChecking, PlaidTypeDepository)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func replacing(m Mapped, pendingID string) Mapped { m.ReplacesPending = pendingID; return m }

func txIDs(ts []domain.Transaction) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func apply(existing []domain.Transaction, p Plan) []domain.Transaction {
	byID := map[string]domain.Transaction{}
	var order []string
	put := func(t domain.Transaction) {
		if _, ok := byID[t.ID]; !ok {
			order = append(order, t.ID)
		}
		byID[t.ID] = t
	}
	for _, t := range existing {
		put(t)
	}
	for _, t := range append(append([]domain.Transaction{}, p.Delete...), p.Duplicates...) {
		delete(byID, t.ID)
	}
	for _, u := range p.Update {
		put(u.After)
	}
	for _, r := range p.Replace {
		delete(byID, r.Old.ID)
		put(r.New.Transaction)
	}
	for _, m := range p.Add {
		put(m.Transaction)
	}
	var out []domain.Transaction
	for _, id := range order {
		if t, ok := byID[id]; ok {
			out = append(out, t)
		}
	}
	return out
}

func TestPlanChangesAddsUpdatesAndIgnoresUnknownRemovals(t *testing.T) {
	known := pm(t, "t1", "10.00", 5, false, "COFFEE").Transaction
	p := PlanChanges(Changes{Account: plaidChecking,
		Upserts: []Mapped{pm(t, "t2", "20.00", 6, false, "LUNCH"), pm(t, "t1", "10.00", 5, false, "COFFEE")},
		Removed: []string{"never_seen"}}, []domain.Transaction{known})
	if len(p.Add) != 1 || p.Add[0].Transaction.ID != "bank-plaid-t2" || p.Unchanged != 1 ||
		len(p.Update)+len(p.Delete)+len(p.Replace)+len(p.Keep) != 0 {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanChangesModifiedFollowsTheBankAndKeepsEdits(t *testing.T) {
	cur := pm(t, "t1", "40.00", 5, true, "RESTAURANT").Transaction
	cur.CategoryID, cur.Payee, cur.Note, cur.Tags = "dining", "Luigi's", "date night", []string{"fun"}
	p := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "t1", "48.00", 6, false, "RESTAURANT LUIGI")}}, []domain.Transaction{cur})
	if len(p.Update) != 1 {
		t.Fatalf("plan = %+v", p)
	}
	after := p.Update[0].After
	if after.Amount != money.New(-4800, "USD") || !after.Date.Equal(pday(6)) || after.Pending || after.Desc != "RESTAURANT LUIGI" {
		t.Fatalf("bank fields did not follow: %+v", after)
	}
	if after.CategoryID != "dining" || after.Payee != "Luigi's" || after.Note != "date night" || !reflect.DeepEqual(after.Tags, []string{"fun"}) || after.ID != cur.ID {
		t.Fatalf("household edits lost: %+v", after)
	}

	// A modified row the ledger does not have is added: the bank holds it.
	p = PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "t9", "1.00", 6, false, "X")}}, nil)
	if len(p.Add) != 1 {
		t.Fatalf("unknown modified row: %+v", p)
	}
}

func TestPlanChangesPostedRowTakesOverItsPendingRow(t *testing.T) {
	pending := pm(t, "p1", "40.00", 5, true, "RESTAURANT").Transaction
	pending.CategoryID, pending.Note, pending.Tags, pending.Reviewed = "dining", "with Ana", []string{"fun"}, true
	pending.MemberIDs = []string{"ana"}
	posted := replacing(pm(t, "s1", "48.00", 7, false, "RESTAURANT LUIGI"), "p1")
	c := Changes{Account: plaidChecking, Upserts: []Mapped{posted}, Removed: []string{"p1"}}
	p := PlanChanges(c, []domain.Transaction{pending})
	if len(p.Replace) != 1 || len(p.Add)+len(p.Delete)+len(p.Update)+len(p.Keep) != 0 {
		t.Fatalf("plan = %+v", p)
	}
	n := p.Replace[0].New.Transaction
	if p.Replace[0].Old.ID != pending.ID || n.ID != "bank-plaid-s1" || n.ExternalID != "s1" || n.Pending || n.Amount != money.New(-4800, "USD") ||
		n.CategoryID != "dining" || n.Note != "with Ana" || !n.Reviewed || !reflect.DeepEqual(n.MemberIDs, []string{"ana"}) || n.Source != domain.TxnSourceBankFeed {
		t.Fatalf("replace = %+v", n)
	}

	// Applying the same item again changes nothing.
	after := apply([]domain.Transaction{pending}, p)
	if again := PlanChanges(c, after); !again.Empty() {
		t.Fatalf("second apply = %+v", again)
	}

	// A pending row someone adopted keeps its own id when it posts.
	typed := domain.Transaction{ID: "typed", AccountID: "chk", Date: pday(5), Payee: "Gym", Amount: money.New(-2500, "USD"),
		Source: domain.TxnSourceManual, ExternalID: "p2", Pending: true, CategoryID: "health"}
	p = PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{replacing(pm(t, "s2", "25.00", 6, false, "GYM"), "p2")}, Removed: []string{"p2"}},
		[]domain.Transaction{typed})
	if len(p.Update) != 1 || !p.Update[0].Adopted || p.Update[0].After.ID != "typed" || p.Update[0].After.ExternalID != "s2" ||
		p.Update[0].After.Pending || p.Update[0].After.CategoryID != "health" || len(p.Replace)+len(p.Delete) != 0 {
		t.Fatalf("adopted pending row posting: %+v", p)
	}
}

func TestPlanChangesExplicitLinkWinsOverAGuess(t *testing.T) {
	pending := pm(t, "p1", "30.00", 5, true, "Shell").Transaction
	pending.CategoryID = "fuel"
	guess := pm(t, "s0", "31.00", 5, false, "Shell")
	linked := replacing(pm(t, "s1", "30.00", 6, false, "Shell"), "p1")
	p := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{guess, linked}, Removed: []string{"p1"}}, []domain.Transaction{pending})
	if len(p.Replace) != 1 || p.Replace[0].New.Transaction.ExternalID != "s1" || len(p.Add) != 1 || p.Add[0].Transaction.ExternalID != "s0" {
		t.Fatalf("plan = %+v", p)
	}
}

func TestPlanChangesMatchesAnUnlinkedReissue(t *testing.T) {
	pending := pm(t, "p1", "40.00", 5, true, "RESTAURANT").Transaction
	pending.CategoryID = "dining"
	p := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "s1", "48.00", 6, false, "RESTAURANT")}, Removed: []string{"p1"}},
		[]domain.Transaction{pending})
	if len(p.Replace) != 1 || p.Replace[0].New.Transaction.CategoryID != "dining" {
		t.Fatalf("plan = %+v", p)
	}
	// Without the removal the pending row is still the bank's: no guess.
	p = PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "s1", "48.00", 6, false, "RESTAURANT")}}, []domain.Transaction{pending})
	if len(p.Replace) != 0 || len(p.Add) != 1 {
		t.Fatalf("a held pending row was taken over: %+v", p)
	}
}

func TestPlanChangesAdoptsARowAlreadyInTheLedger(t *testing.T) {
	typed := domain.Transaction{ID: "typed-1", AccountID: "chk", Date: pday(4), Payee: "Shell", Amount: money.New(-3000, "USD"), Source: domain.TxnSourceManual, CategoryID: "fuel"}
	fromCSV := domain.Transaction{ID: "csv-1", AccountID: "chk", Date: pday(1), Desc: "NETFLIX.COM", Amount: money.New(-1599, "USD"), Source: domain.TxnSourceImported}
	tooFar := domain.Transaction{ID: "far", AccountID: "chk", Date: pday(20), Payee: "Shell", Amount: money.New(-3000, "USD")}
	otherAccount := domain.Transaction{ID: "other", AccountID: "card", Date: pday(6), Payee: "Shell", Amount: money.New(-3000, "USD")}
	checkpoint := domain.Transaction{ID: "cp", AccountID: "chk", Date: pday(6), Desc: "Shell", Amount: money.New(-3000, "USD"), BalanceCheckpointAt: pday(6)}
	p := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "t_shell", "30.00", 6, false, "Shell"), pm(t, "t_nf", "15.99", 1, false, "NETFLIX.COM")}},
		[]domain.Transaction{typed, fromCSV, tooFar, otherAccount, checkpoint})
	if len(p.Add) != 0 || len(p.Update) != 2 {
		t.Fatalf("plan = %+v", p)
	}
	byID := map[string]Update{}
	for _, u := range p.Update {
		byID[u.Before.ID] = u
	}
	if u := byID["typed-1"]; !u.Adopted || u.After.ExternalID != "t_shell" || u.After.Source != domain.TxnSourceManual || u.After.CategoryID != "fuel" || !u.After.Date.Equal(pday(6)) {
		t.Fatalf("typed row adoption = %+v", u)
	}
	if u := byID["csv-1"]; !u.Adopted || u.After.ExternalID != "t_nf" || u.After.Source != domain.TxnSourceImported {
		t.Fatalf("CSV row adoption = %+v", u)
	}
	// Each ledger row is adopted once.
	one := domain.Transaction{ID: "typed", AccountID: "chk", Date: pday(5), Payee: "Shell", Amount: money.New(-3000, "USD")}
	p = PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "t_b", "30.00", 5, false, "Shell"), pm(t, "t_a", "30.00", 5, false, "Shell")}}, []domain.Transaction{one})
	if len(p.Update) != 1 || p.Update[0].After.ExternalID != "t_a" || len(p.Add) != 1 || p.Add[0].Transaction.ExternalID != "t_b" {
		t.Fatalf("two purchases against one typed row: %+v", p)
	}
}

func TestPlanChangesRemovals(t *testing.T) {
	plain := pm(t, "gone", "5.00", 5, true, "HOLD").Transaction
	noted := pm(t, "noted", "6.00", 5, true, "ANOTHER HOLD").Transaction
	noted.Note = "check this"
	split := pm(t, "split", "7.00", 5, false, "POSTED").Transaction
	split.Splits = []domain.CategorySplit{{CategoryID: "a", Amount: money.New(-700, "USD")}}
	tagged := pm(t, "tagged", "8.00", 5, true, "RULE TAGGED").Transaction
	tagged.Tags = []string{"auto"}
	adoptedRow := domain.Transaction{ID: "typed", AccountID: "chk", Date: pday(6), Payee: "Gym", Amount: money.New(-2500, "USD"),
		Source: domain.TxnSourceManual, ExternalID: "gym", Pending: true}
	kept := pm(t, "stays", "9.00", 5, false, "STAYS").Transaction

	p := PlanChanges(Changes{Account: plaidChecking, Removed: []string{"gone", "noted", "split", "tagged", "gym"}},
		[]domain.Transaction{plain, noted, split, tagged, adoptedRow, kept})
	if got := txIDs(p.Delete); !reflect.DeepEqual(got, []string{plain.ID, tagged.ID}) {
		t.Fatalf("delete = %v", got)
	}
	if got := txIDs(p.Keep); !reflect.DeepEqual(got, []string{noted.ID, split.ID}) {
		t.Fatalf("keep = %v", got)
	}
	if len(p.Update) != 1 || !p.Update[0].Detached || p.Update[0].After.ExternalID != "" || p.Update[0].After.Pending || p.Update[0].After.ID != "typed" {
		t.Fatalf("the adopted row is not released: %+v", p.Update)
	}
	// A row both removed and held (the bank changed its mind within the
	// item) stays.
	p = PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{pm(t, "gone", "5.00", 5, true, "HOLD")}, Removed: []string{"gone"}}, []domain.Transaction{plain})
	if !p.Empty() || p.Unchanged != 1 {
		t.Fatalf("held and removed: %+v", p)
	}
}

func TestPlanChangesFullItemRemovesWhatItNoLongerHolds(t *testing.T) {
	old := pm(t, "old", "1.00", 1, false, "BEFORE THE WINDOW").Transaction
	stale := pm(t, "stale", "2.00", 5, true, "DROPPED HOLD").Transaction
	held := pm(t, "held", "3.00", 6, false, "STILL THERE").Transaction
	other := pm(t, "other", "4.00", 6, false, "OTHER ACCOUNT").Transaction
	other.AccountID = "card"
	full := Changes{Account: plaidChecking, Full: true, Upserts: []Mapped{pm(t, "held", "3.00", 6, false, "STILL THERE"), pm(t, "new", "5.00", 3, false, "NEW")}}
	p := PlanChanges(full, []domain.Transaction{old, stale, held, other})
	if got := txIDs(p.Delete); !reflect.DeepEqual(got, []string{stale.ID}) {
		t.Fatalf("delete = %v (rows older than the full set's oldest must stay)", got)
	}
	if len(p.Add) != 1 || p.Unchanged != 1 {
		t.Fatalf("plan = %+v", p)
	}
	// An empty full set (Plaid not ready) removes nothing.
	if p := PlanChanges(Changes{Account: plaidChecking, Full: true}, []domain.Transaction{old, stale, held}); !p.Empty() {
		t.Fatalf("empty full item = %+v", p)
	}
	// Without Full, absence means nothing.
	if p := PlanChanges(Changes{Account: plaidChecking, Upserts: full.Upserts}, []domain.Transaction{stale, held}); len(p.Delete) != 0 {
		t.Fatalf("a change item removed rows: %+v", p)
	}
}

func TestPlanChangesIsTheSameOnEveryDevice(t *testing.T) {
	typed := domain.Transaction{ID: "typed", AccountID: "chk", Date: pday(5), Payee: "Shell", Amount: money.New(-3000, "USD")}
	pending := pm(t, "p", "5.00", 5, true, "HOLD").Transaction
	in := []Mapped{pm(t, "a", "30.00", 5, false, "Shell"), pm(t, "b", "30.00", 5, false, "Shell"), pm(t, "c", "1.00", 7, false, "Other")}
	p1 := PlanChanges(Changes{Account: plaidChecking, Upserts: in, Removed: []string{"p"}}, []domain.Transaction{typed, pending})
	p2 := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{in[2], in[1], in[0]}, Removed: []string{"p"}}, []domain.Transaction{pending, typed})
	if !reflect.DeepEqual(p1, p2) {
		t.Fatalf("plans differ by input order:\n%+v\n%+v", p1, p2)
	}
}

func TestPlanChangesCollapsesDuplicatesAndSkipsUnlinked(t *testing.T) {
	typed := domain.Transaction{ID: "typed", AccountID: "chk", Date: pday(5), Payee: "Shell", Desc: "Shell", Amount: money.New(-3000, "USD"),
		Source: domain.TxnSourceManual, ExternalID: "s", CategoryID: "fuel"}
	in := pm(t, "s", "30.00", 5, false, "Shell")
	for _, order := range [][]domain.Transaction{{typed, in.Transaction}, {in.Transaction, typed}} {
		p := PlanChanges(Changes{Account: plaidChecking, Upserts: []Mapped{in}}, order)
		if got := txIDs(p.Duplicates); !reflect.DeepEqual(got, []string{in.Transaction.ID}) || p.Unchanged != 1 || len(p.Add)+len(p.Update) != 0 {
			t.Fatalf("order %v: plan = %+v", txIDs(order), p)
		}
	}
	if p := PlanChanges(Changes{Account: domain.Account{ID: "chk"}, Upserts: []Mapped{in}}, nil); !p.Empty() {
		t.Fatalf("plan for an unlinked account = %+v", p)
	}
}

func jsonNum(s string) json.Number { return json.Number(s) }

func TestBalanceAnchor(t *testing.T) {
	acc := plaidChecking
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

func TestPlanPayload(t *testing.T) {
	pending := pm(t, "p", "5.00", 5, true, "HOLD").Transaction
	card := plaidLinked("card", domain.ClassLiability, domain.LiabilityNegativeOwed)
	cardRow := pm(t, "cardrow", "1.00", 5, false, "X").Transaction
	cardRow.ID, cardRow.AccountID = "bank-plaid-cardrow", "card"
	archived := plaidLinked("arch", domain.ClassAsset, "")
	archived.Archived = true
	payload := InboxPayload{EnrollmentID: "item_1", Full: true, Seq: 3,
		Accounts: []BankAccountSnapshot{
			{AccountID: "acc_chk", Type: PlaidTypeDepository, Balances: PlaidBalances{Current: num("250.00"), ISOCurrencyCode: "USD"}},
			{AccountID: "acc_savings", Type: PlaidTypeDepository, Name: "Savings"},
			{AccountID: "acc_arch", Type: PlaidTypeDepository},
		},
		Added: []PlaidTransaction{
			{TransactionID: "new", AccountID: "acc_chk", Amount: "9.99", Date: "2026-12-12", Name: "NEW"},
			{TransactionID: "bad", AccountID: "acc_chk", Amount: "nine", Date: "2026-12-12"},
			{TransactionID: "c2", AccountID: "acc_card", Amount: "3.00", Date: "2026-12-12", Name: "CARD"},
		},
		Removed: []RemovedTransaction{{TransactionID: "p", AccountID: "acc_chk"}},
	}
	plan := PlanPayload(payload, []domain.Account{plaidChecking, card, archived}, []domain.Transaction{pending, cardRow})
	if len(plan.Accounts) != 2 || plan.Accounts[0].Account.ID != "card" || plan.Accounts[1].Account.ID != "chk" {
		t.Fatalf("accounts = %+v", plan.Accounts)
	}
	ap := plan.Accounts[1]
	if len(ap.Plan.Add) != 1 || ap.Plan.Add[0].Transaction.ExternalID != "new" || ap.Skipped != 1 || !ap.HasBalance || ap.BankBalance != 25000 {
		t.Fatalf("checking plan = %+v", ap)
	}
	if got := txIDs(ap.Plan.Delete); !reflect.DeepEqual(got, []string{pending.ID}) {
		t.Fatalf("the removed pending row on checking: delete = %v", got)
	}
	// The card is not listed in the item: its rows are read as a credit
	// account's, and the full item removes nothing there.
	cp := plan.Accounts[0]
	if len(cp.Plan.Add) != 1 || cp.Plan.Add[0].Transaction.Amount != money.New(-300, "USD") || len(cp.Plan.Delete) != 0 || cp.HasBalance {
		t.Fatalf("card plan = %+v", cp)
	}
	if len(plan.Unlinked) != 2 || plan.Unlinked[0].AccountID != "acc_arch" || plan.Unlinked[1].Name != "Savings" || plan.Unlinked[1].EnrollmentID != "item_1" {
		t.Fatalf("unlinked = %+v", plan.Unlinked)
	}
}
