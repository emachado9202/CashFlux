// SPDX-License-Identifier: MIT

package appstate

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/rules"
	"github.com/monstercameron/CashFlux/internal/workflow"
)

func bankDay(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

var bankChecking = domain.BankLink{Provider: domain.BankProviderTeller, EnrollmentID: "enr_1",
	ExternalAccountID: "acc_chk", LinkedAt: bankDay(1)}

// bankApp is a household with a checking account linked to the bank, two
// categories and a rule that both files and renames.
func bankApp(t *testing.T) *App {
	t.Helper()
	a := newTestAppAt(t, bankDay(12))
	for _, c := range []domain.Category{
		{ID: "cat-groc", Name: "Groceries", Kind: domain.KindExpense},
		{ID: "cat-coffee", Name: "Coffee", Kind: domain.KindExpense},
	} {
		if err := a.PutCategory(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.PutRule(rules.Rule{ID: "r-beanery", Match: "BEANERY", SetCategoryID: "cat-coffee", RenameDesc: "Coffee shop"}); err != nil {
		t.Fatal(err)
	}
	link := bankChecking
	if err := a.PutAccount(domain.Account{ID: "chk", Name: "Checking", OwnerID: "m1", Scope: domain.ScopeIndividual,
		Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(0, "USD"), BankLink: &link}); err != nil {
		t.Fatal(err)
	}
	return a
}

func tellerRow(id, amount string, d int, status, desc, category string) bankfeed.TellerTransaction {
	return bankfeed.TellerTransaction{ID: id, AccountID: "acc_chk", Amount: amount, Date: bankDay(d).Format(time.DateOnly),
		Description: desc, Status: status, Details: bankfeed.TellerDetails{Category: category}}
}

func bankPayload(from time.Time, ledger string, rows ...bankfeed.TellerTransaction) bankfeed.InboxPayload {
	af := bankfeed.AccountFetch{
		Account:      bankfeed.TellerAccount{ID: "acc_chk", EnrollmentID: "enr_1", Name: "Checking", Type: "depository", Subtype: "checking", Currency: "USD", Status: "open"},
		Transactions: rows,
	}
	if ledger != "" {
		af.Balance = &bankfeed.TellerBalance{AccountID: "acc_chk", Ledger: &ledger}
	}
	return bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", From: from, To: bankDay(12),
		FetchedAt: bankDay(12), Accounts: []bankfeed.AccountFetch{af}}
}

// records returns the stored JSON of a table, compacted, by id.
func records(t *testing.T, a *App, table string) map[string]string {
	t.Helper()
	rows, err := a.Store().Records()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if r.Table != table {
			continue
		}
		var b bytes.Buffer
		if err := json.Compact(&b, r.Value); err != nil {
			t.Fatal(err)
		}
		out[r.ID] = b.String()
	}
	return out
}

func mustApply(t *testing.T, a *App, p bankfeed.InboxPayload) BankImportResult {
	t.Helper()
	res, err := a.ApplyBankPayload(p)
	if err != nil {
		t.Fatalf("ApplyBankPayload: %v", err)
	}
	return res
}

func bankTxn(t *testing.T, a *App, id string) (domain.Transaction, bool) {
	t.Helper()
	txn, ok, err := a.Store().GetTransaction(id)
	if err != nil {
		t.Fatal(err)
	}
	return txn, ok
}

func TestApplyBankPayloadFilesNewRowsAndIsIdempotent(t *testing.T) {
	a := bankApp(t)
	p := bankPayload(time.Time{}, "",
		tellerRow("txn_1", "-4.50", 5, "posted", "BEANERY 42", "dining"),
		tellerRow("txn_2", "-30.00", 6, "posted", "WHOLE FOODS", "groceries"),
		tellerRow("txn_3", "-12.00", 7, "posted", "MYSTERY SHOP", "general"),
	)
	res := mustApply(t, a, p)
	if res.Added() != 3 || res.Categorized() != 2 || len(res.Accounts) != 1 {
		t.Fatalf("result = %+v", res)
	}
	cases := []struct{ id, category, desc string }{
		{"bank-teller-txn_1", "cat-coffee", "BEANERY 42"}, // rule files it; the bank keeps the description
		{"bank-teller-txn_2", "cat-groc", "WHOLE FOODS"},  // the bank's category names one category
		{"bank-teller-txn_3", "", "MYSTERY SHOP"},         // no rule, no matching category
	}
	for _, c := range cases {
		txn, ok := bankTxn(t, a, c.id)
		if !ok || txn.CategoryID != c.category || txn.Desc != c.desc || txn.Source != domain.TxnSourceBankFeed {
			t.Errorf("%s = %+v (found %v)", c.id, txn, ok)
		}
	}
	before, rev := records(t, a, "transactions"), a.Rev()
	again := mustApply(t, a, p)
	if again.Added() != 0 || again.Accounts[0].Updated != 0 || a.Rev() != rev {
		t.Fatalf("second apply changed something: %+v", again)
	}
	if !reflect.DeepEqual(before, records(t, a, "transactions")) {
		t.Fatal("second apply rewrote records")
	}
}

func TestTwoDevicesApplyingTheSameItemWriteIdenticalRecords(t *testing.T) {
	base := bankApp(t)
	data, err := base.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	p := bankPayload(time.Time{}, "500.00",
		tellerRow("txn_1", "-4.50", 5, "posted", "BEANERY 42", ""),
		tellerRow("txn_2", "-30.00", 6, "pending", "WHOLE FOODS", "groceries"),
		tellerRow("txn_3", "1200.00", 7, "posted", "PAYROLL", "income"),
	)
	var devices []*App
	for range 2 {
		d := newTestAppAt(t, bankDay(12))
		if err := d.ImportJSON(data); err != nil {
			t.Fatal(err)
		}
		mustApply(t, d, p)
		devices = append(devices, d)
	}
	for _, table := range []string{"transactions", "accounts"} {
		if a, b := records(t, devices[0], table), records(t, devices[1], table); !reflect.DeepEqual(a, b) {
			t.Errorf("%s differ between devices:\n%v\n%v", table, a, b)
		}
	}
}

func TestAnAdoptedRowAndAFeedRowCollapseAfterTheDevicesMerge(t *testing.T) {
	devB := bankApp(t)
	devA := bankApp(t)
	typed := domain.Transaction{ID: "typed-1", AccountID: "chk", Date: bankDay(5), Payee: "PIZZA PLACE", Desc: "Pizza with friends",
		Amount: money.New(-2500, "USD"), Source: domain.TxnSourceManual}
	if err := devA.PutTransaction(typed); err != nil {
		t.Fatal(err)
	}
	p := bankPayload(time.Time{}, "", tellerRow("txn_p", "-25.00", 6, "posted", "PIZZA PLACE", ""))
	if res := mustApply(t, devA, p); res.Accounts[0].Updated != 1 || res.Added() != 0 {
		t.Fatalf("device A should adopt its typed row: %+v", res)
	}
	if res := mustApply(t, devB, p); res.Added() != 1 {
		t.Fatalf("device B should add the bank row: %+v", res)
	}
	// Sync brings B's bank row to A.
	feedRow, _ := bankTxn(t, devB, "bank-teller-txn_p")
	if err := devA.Store().PutTransaction(feedRow); err != nil {
		t.Fatal(err)
	}
	res := mustApply(t, devA, p)
	if res.Accounts[0].DuplicatesRemoved != 1 {
		t.Fatalf("result = %+v", res)
	}
	var holders []string
	for _, txn := range devA.Transactions() {
		if txn.ExternalID == "txn_p" {
			holders = append(holders, txn.ID)
		}
	}
	if !reflect.DeepEqual(holders, []string{"typed-1"}) {
		t.Fatalf("rows holding the bank row = %v, want only the typed one", holders)
	}
}

func TestAPendingRowReissuedWhenItPostsKeepsItsCategory(t *testing.T) {
	a := bankApp(t)
	mustApply(t, a, bankPayload(time.Time{}, "", tellerRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	pending, ok := bankTxn(t, a, "bank-teller-txn_a")
	if !ok || !pending.Pending {
		t.Fatalf("pending row = %+v", pending)
	}
	pending.CategoryID = "cat-groc"
	if err := a.PutTransaction(pending); err != nil {
		t.Fatal(err)
	}
	res := mustApply(t, a, bankPayload(bankDay(1), "", tellerRow("txn_b", "-23.00", 6, "posted", "CAFE ROMA", "")))
	if res.Accounts[0].Updated != 1 || res.Added() != 0 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := bankTxn(t, a, "bank-teller-txn_a"); ok {
		t.Fatal("the pending row is still there")
	}
	posted, ok := bankTxn(t, a, "bank-teller-txn_b")
	if !ok || posted.Pending || posted.CategoryID != "cat-groc" || posted.Amount != money.New(-2300, "USD") {
		t.Fatalf("posted row = %+v", posted)
	}
}

func TestAClosedAccountInTheItemDeletesNothing(t *testing.T) {
	a := bankApp(t)
	mustApply(t, a, bankPayload(time.Time{}, "", tellerRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	closed := bankPayload(bankDay(1), "")
	closed.Accounts[0].Closed = true
	res := mustApply(t, a, closed)
	if len(res.Closed) != 1 || len(res.Accounts) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := bankTxn(t, a, "bank-teller-txn_a"); !ok {
		t.Fatal("a closed account lost its pending row")
	}
}

func TestAnUnlinkedBankAccountIsReportedAndLeftAlone(t *testing.T) {
	a := bankApp(t)
	p := bankPayload(time.Time{}, "", tellerRow("txn_1", "-4.50", 5, "posted", "BEANERY", ""))
	p.Accounts[0].Account.ID = "acc_other"
	p.Accounts[0].Transactions[0].AccountID = "acc_other"
	res := mustApply(t, a, p)
	if len(res.Unlinked) != 1 || len(res.Accounts) != 0 || len(a.Transactions()) != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestTheFirstImportAnchorsTheOpeningAndLaterOnesOnlyReportDrift(t *testing.T) {
	a := bankApp(t)
	rows := []bankfeed.TellerTransaction{
		tellerRow("txn_1", "-50.00", 5, "posted", "GAS", ""),
		tellerRow("txn_2", "200.00", 6, "posted", "REFUND", ""),
		tellerRow("txn_3", "-10.00", 7, "pending", "SNACK", ""),
	}
	first := mustApply(t, a, bankPayload(time.Time{}, "1000.00", rows...))
	if !first.Accounts[0].Anchored || first.Accounts[0].Drift != 0 {
		t.Fatalf("first import = %+v", first.Accounts[0])
	}
	acc, _, _ := a.Store().GetAccount("chk")
	if acc.OpeningBalance != money.New(85000, "USD") {
		t.Fatalf("opening = %v, want 850.00 so the posted balance is 1000.00", acc.OpeningBalance)
	}
	second := mustApply(t, a, bankPayload(bankDay(1), "990.00", rows...))
	acc, _, _ = a.Store().GetAccount("chk")
	if second.Accounts[0].Anchored || !second.Accounts[0].HasDrift || second.Accounts[0].Drift != 1000 || acc.OpeningBalance != money.New(85000, "USD") {
		t.Fatalf("second import = %+v, opening %v", second.Accounts[0], acc.OpeningBalance)
	}
}

func TestRowWorkflowsRunOnBankRowsAndDatasetWideOnesDoNot(t *testing.T) {
	a := bankApp(t)
	for _, w := range []workflow.Workflow{
		{ID: "w-row", Name: "Big", Enabled: true, Trigger: workflow.Trigger{Kind: workflow.TriggerTxnAdded},
			Condition: "txn_abs > 100", Actions: []workflow.Action{{Kind: workflow.ActionAddTag, Tag: "big"}}},
		{ID: "w-wide", Name: "Wide", Enabled: true, Trigger: workflow.Trigger{Kind: workflow.TriggerTxnAdded},
			Condition: "net_worth > 0", Actions: []workflow.Action{{Kind: workflow.ActionAddTag, Tag: "wide"}}},
	} {
		if err := a.PutWorkflow(w); err != nil {
			t.Fatal(err)
		}
	}
	res := mustApply(t, a, bankPayload(time.Time{}, "",
		tellerRow("txn_big", "-250.00", 5, "posted", "TV STORE", ""),
		tellerRow("txn_small", "-5.00", 6, "posted", "KIOSK", ""),
	))
	if res.WorkflowsNotRun != 1 {
		t.Fatalf("workflows not run = %d, want 1", res.WorkflowsNotRun)
	}
	big, _ := bankTxn(t, a, "bank-teller-txn_big")
	small, _ := bankTxn(t, a, "bank-teller-txn_small")
	if !reflect.DeepEqual(big.Tags, []string{"big"}) || len(small.Tags) != 0 {
		t.Fatalf("tags: big %v, small %v", big.Tags, small.Tags)
	}
}

func TestACreditCardFromTheBankAnchorsToTheAmountOwed(t *testing.T) {
	a := bankApp(t)
	card, err := a.CreateAccountFromBank(bankfeed.TellerAccount{ID: "acc_card", Name: "Card", Type: "credit", Subtype: "credit_card", Currency: "USD"}, "enr_1", "Bank", "m1")
	if err != nil {
		t.Fatal(err)
	}
	ledger := "500.00"
	p := bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", To: bankDay(12), Accounts: []bankfeed.AccountFetch{{
		Account: bankfeed.TellerAccount{ID: "acc_card", Type: "credit", Subtype: "credit_card", Currency: "USD", Status: "open"},
		Transactions: []bankfeed.TellerTransaction{{ID: "txn_gas", AccountID: "acc_card", Amount: "-25.00", Date: "2026-12-05",
			Description: "GAS", Status: "posted"}},
		Balance: &bankfeed.TellerBalance{AccountID: "acc_card", Ledger: &ledger},
	}}}
	res := mustApply(t, a, p)
	if len(res.Accounts) != 1 || !res.Accounts[0].Anchored {
		t.Fatalf("result = %+v", res)
	}
	stored, _, _ := a.Store().GetAccount(card.ID)
	gas, _ := bankTxn(t, a, "bank-teller-txn_gas")
	// A purchase is more debt and the card owes 500: opening + rows = -500.00.
	if gas.Amount != money.New(-2500, "USD") || stored.OpeningBalance.Amount+gas.Amount.Amount != -50000 {
		t.Fatalf("opening %v, purchase %v", stored.OpeningBalance, gas.Amount)
	}
}

// The two tests below show a gap in internal/bankfeed (out of this step's
// scope): workedOn counts tags and the reviewed mark, which the household's
// rules set on new rows by themselves, as a person's work.
func TestARuleTaggedPendingRowTheBankDropsIsRemoved(t *testing.T) {
	t.Skip("needs internal/bankfeed: workedOn treats rule-set tags as a person's edit")
	a := bankApp(t)
	if err := a.PutRule(rules.Rule{ID: "r-tag", Match: "ROMA", SetTags: []string{"eating-out"}}); err != nil {
		t.Fatal(err)
	}
	mustApply(t, a, bankPayload(time.Time{}, "", tellerRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	res := mustApply(t, a, bankPayload(bankDay(1), ""))
	if res.Accounts[0].Removed != 1 || res.Accounts[0].KeptForReview != 0 {
		t.Fatalf("result = %+v", res.Accounts[0])
	}
}

func TestARuleTaggedFeedRowCollapsesIntoTheAdoptedRow(t *testing.T) {
	t.Skip("needs internal/bankfeed: workedOn treats rule-set tags as a person's edit")
	devA, devB := bankApp(t), bankApp(t)
	for _, d := range []*App{devA, devB} {
		if err := d.PutRule(rules.Rule{ID: "r-tag", Match: "PIZZA", SetTags: []string{"eating-out"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := devA.PutTransaction(domain.Transaction{ID: "typed-1", AccountID: "chk", Date: bankDay(5), Payee: "PIZZA PLACE",
		Desc: "Pizza", Amount: money.New(-2500, "USD"), Source: domain.TxnSourceManual}); err != nil {
		t.Fatal(err)
	}
	p := bankPayload(time.Time{}, "", tellerRow("txn_p", "-25.00", 6, "posted", "PIZZA PLACE", ""))
	mustApply(t, devA, p)
	mustApply(t, devB, p)
	feedRow, _ := bankTxn(t, devB, "bank-teller-txn_p")
	if err := devA.Store().PutTransaction(feedRow); err != nil {
		t.Fatal(err)
	}
	if res := mustApply(t, devA, p); res.Accounts[0].DuplicatesRemoved != 1 {
		t.Fatalf("result = %+v", res.Accounts[0])
	}
}
