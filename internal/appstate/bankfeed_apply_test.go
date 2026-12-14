// SPDX-License-Identifier: MIT

package appstate

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/rules"
	"github.com/monstercameron/CashFlux/internal/workflow"
)

func bankDay(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

var bankChecking = domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_1",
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

// bankRow is a Plaid row on the checking account. amount is written as the
// household sees it, negative for money out; Plaid's own sign is the
// opposite, so the row carries it negated.
func bankRow(id, amount string, d int, status, desc, category string) bankfeed.PlaidTransaction {
	plaidAmount := "-" + amount
	if strings.HasPrefix(amount, "-") {
		plaidAmount = strings.TrimPrefix(amount, "-")
	}
	row := bankfeed.PlaidTransaction{TransactionID: id, AccountID: "acc_chk", Amount: json.Number(plaidAmount), ISOCurrencyCode: "USD",
		Date: bankDay(d).Format(time.DateOnly), Name: desc, Pending: status == "pending"}
	if category != "" {
		row.PersonalFinanceCategory = &bankfeed.PlaidCategory{Primary: category}
	}
	return row
}

// bankPayload is a Full item holding the checking account's whole history,
// with its current balance when current is not empty.
func bankPayload(current string, rows ...bankfeed.PlaidTransaction) bankfeed.InboxPayload {
	acct := bankfeed.BankAccountSnapshot{AccountID: "acc_chk", EnrollmentID: "enr_1", Name: "Checking", Type: "depository", Subtype: "checking",
		Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}
	if current != "" {
		n := json.Number(current)
		acct.Balances.Current = &n
	}
	return bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: 1, Full: true, FetchedAt: bankDay(12),
		Accounts: []bankfeed.BankAccountSnapshot{acct}, Added: rows}
}

// bankChanges is a change item: rows added and rows removed since the last.
func bankChanges(added []bankfeed.PlaidTransaction, removed ...string) bankfeed.InboxPayload {
	p := bankPayload("", added...)
	p.Seq, p.Full = 2, false
	for _, id := range removed {
		p.Removed = append(p.Removed, bankfeed.RemovedTransaction{TransactionID: id, AccountID: "acc_chk"})
	}
	return p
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
	if err := a.PutCategory(domain.Category{ID: "cat-food", Name: "Food & Drink", Kind: domain.KindExpense}); err != nil {
		t.Fatal(err)
	}
	p := bankPayload("",
		bankRow("txn_1", "-4.50", 5, "posted", "BEANERY 42", "FOOD_AND_DRINK"),
		bankRow("txn_2", "-30.00", 6, "posted", "WHOLE FOODS", "FOOD_AND_DRINK"),
		bankRow("txn_3", "-12.00", 7, "posted", "MYSTERY SHOP", "GENERAL_MERCHANDISE"),
	)
	res := mustApply(t, a, p)
	if res.Added() != 3 || res.Categorized() != 2 || len(res.Accounts) != 1 {
		t.Fatalf("result = %+v", res)
	}
	cases := []struct{ id, category, desc string }{
		{"bank-plaid-txn_1", "cat-coffee", "BEANERY 42"}, // rule files it; the bank keeps the description
		{"bank-plaid-txn_2", "cat-food", "WHOLE FOODS"},  // Plaid's category means one category
		{"bank-plaid-txn_3", "", "MYSTERY SHOP"},         // no rule, no matching category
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
	p := bankPayload("500.00",
		bankRow("txn_1", "-4.50", 5, "posted", "BEANERY 42", ""),
		bankRow("txn_2", "-30.00", 6, "pending", "WHOLE FOODS", "FOOD_AND_DRINK"),
		bankRow("txn_3", "1200.00", 7, "posted", "PAYROLL", "INCOME"),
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
	p := bankPayload("", bankRow("txn_p", "-25.00", 6, "posted", "PIZZA PLACE", ""))
	if res := mustApply(t, devA, p); res.Accounts[0].Updated != 1 || res.Added() != 0 {
		t.Fatalf("device A should adopt its typed row: %+v", res)
	}
	if res := mustApply(t, devB, p); res.Added() != 1 {
		t.Fatalf("device B should add the bank row: %+v", res)
	}
	// Sync brings B's bank row to A.
	feedRow, _ := bankTxn(t, devB, "bank-plaid-txn_p")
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
	mustApply(t, a, bankPayload("", bankRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	pending, ok := bankTxn(t, a, "bank-plaid-txn_a")
	if !ok || !pending.Pending {
		t.Fatalf("pending row = %+v", pending)
	}
	pending.CategoryID = "cat-groc"
	if err := a.PutTransaction(pending); err != nil {
		t.Fatal(err)
	}
	posted := bankRow("txn_b", "-23.00", 6, "posted", "CAFE ROMA", "")
	posted.PendingTransactionID = "txn_a"
	res := mustApply(t, a, bankChanges([]bankfeed.PlaidTransaction{posted}, "txn_a"))
	if res.Accounts[0].Updated != 1 || res.Added() != 0 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := bankTxn(t, a, "bank-plaid-txn_a"); ok {
		t.Fatal("the pending row is still there")
	}
	stored, ok := bankTxn(t, a, "bank-plaid-txn_b")
	if !ok || stored.Pending || stored.CategoryID != "cat-groc" || stored.Amount != money.New(-2300, "USD") {
		t.Fatalf("posted row = %+v", stored)
	}
}

func TestAFullItemWithNoRowsDeletesNothing(t *testing.T) {
	a := bankApp(t)
	mustApply(t, a, bankPayload("", bankRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	res := mustApply(t, a, bankPayload(""))
	if len(res.Accounts) != 1 || res.Accounts[0].Removed != 0 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := bankTxn(t, a, "bank-plaid-txn_a"); !ok {
		t.Fatal("an empty whole history removed a row")
	}
}

func TestAnUnlinkedBankAccountIsReportedAndLeftAlone(t *testing.T) {
	a := bankApp(t)
	p := bankPayload("", bankRow("txn_1", "-4.50", 5, "posted", "BEANERY", ""))
	p.Accounts[0].AccountID = "acc_other"
	p.Added[0].AccountID = "acc_other"
	res := mustApply(t, a, p)
	if len(res.Unlinked) != 1 || len(res.Accounts) != 0 || len(a.Transactions()) != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestTheFirstImportAnchorsTheOpeningAndLaterOnesOnlyReportDrift(t *testing.T) {
	a := bankApp(t)
	rows := []bankfeed.PlaidTransaction{
		bankRow("txn_1", "-50.00", 5, "posted", "GAS", ""),
		bankRow("txn_2", "200.00", 6, "posted", "REFUND", ""),
		bankRow("txn_3", "-10.00", 7, "pending", "SNACK", ""),
	}
	first := mustApply(t, a, bankPayload("1000.00", rows...))
	if !first.Accounts[0].Anchored || first.Accounts[0].Drift != 0 {
		t.Fatalf("first import = %+v", first.Accounts[0])
	}
	acc, _, _ := a.Store().GetAccount("chk")
	if acc.OpeningBalance != money.New(85000, "USD") {
		t.Fatalf("opening = %v, want 850.00 so the posted balance is 1000.00", acc.OpeningBalance)
	}
	second := mustApply(t, a, bankPayload("990.00", rows...))
	acc, _, _ = a.Store().GetAccount("chk")
	if second.Accounts[0].Anchored || !second.Accounts[0].HasDrift || second.Accounts[0].Drift != 1000 || acc.OpeningBalance != money.New(85000, "USD") {
		t.Fatalf("second import = %+v, opening %v", second.Accounts[0], acc.OpeningBalance)
	}
}

func TestABankBalanceThatAgreesConfirmsTheAccountAtTheFetchTime(t *testing.T) {
	a := bankApp(t)
	rows := []bankfeed.PlaidTransaction{bankRow("txn_1", "-50.00", 5, "posted", "GAS", "")}
	mustApply(t, a, bankPayload("1000.00", rows...))
	acc, _, _ := a.Store().GetAccount("chk")
	if !acc.BalanceAsOf.Equal(bankDay(12)) {
		t.Fatalf("after the first item BalanceAsOf = %v, want the item's fetch time %v", acc.BalanceAsOf, bankDay(12))
	}
	later := bankPayload("1000.00", rows...)
	later.Seq, later.FetchedAt = 2, bankDay(14)
	mustApply(t, a, later)
	acc, _, _ = a.Store().GetAccount("chk")
	if !acc.BalanceAsOf.Equal(bankDay(14)) {
		t.Fatalf("an agreeing later item: BalanceAsOf = %v, want %v", acc.BalanceAsOf, bankDay(14))
	}
	older := later
	older.Seq, older.FetchedAt = 3, bankDay(13)
	mustApply(t, a, older)
	acc, _, _ = a.Store().GetAccount("chk")
	if !acc.BalanceAsOf.Equal(bankDay(14)) {
		t.Fatalf("an older fetch moved BalanceAsOf back to %v", acc.BalanceAsOf)
	}
	drifted := bankPayload("990.00", rows...)
	drifted.Seq, drifted.FetchedAt = 4, bankDay(15)
	res := mustApply(t, a, drifted)
	acc, _, _ = a.Store().GetAccount("chk")
	if res.Accounts[0].Drift == 0 || !acc.BalanceAsOf.Equal(bankDay(14)) {
		t.Fatalf("a balance that disagrees confirmed the account: drift %d, BalanceAsOf %v", res.Accounts[0].Drift, acc.BalanceAsOf)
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
	res := mustApply(t, a, bankPayload("",
		bankRow("txn_big", "-250.00", 5, "posted", "TV STORE", ""),
		bankRow("txn_small", "-5.00", 6, "posted", "KIOSK", ""),
	))
	if res.WorkflowsNotRun != 1 {
		t.Fatalf("workflows not run = %d, want 1", res.WorkflowsNotRun)
	}
	big, _ := bankTxn(t, a, "bank-plaid-txn_big")
	small, _ := bankTxn(t, a, "bank-plaid-txn_small")
	if !reflect.DeepEqual(big.Tags, []string{"big"}) || len(small.Tags) != 0 {
		t.Fatalf("tags: big %v, small %v", big.Tags, small.Tags)
	}
}

func TestACreditCardFromTheBankAnchorsToTheAmountOwed(t *testing.T) {
	a := bankApp(t)
	cardAcct := bankfeed.BankAccountSnapshot{AccountID: "acc_card", Name: "Card", Type: "credit", Subtype: "credit card",
		Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}
	card, err := a.CreateAccountFromBank(cardAcct, "enr_1", "Bank", "m1")
	if err != nil {
		t.Fatal(err)
	}
	owed := json.Number("500.00")
	cardAcct.Balances.Current = &owed
	// Plaid writes a purchase as a positive amount on every account type.
	p := bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: 1, Full: true,
		Accounts: []bankfeed.BankAccountSnapshot{cardAcct},
		Added: []bankfeed.PlaidTransaction{{TransactionID: "txn_gas", AccountID: "acc_card", Amount: "25.00", ISOCurrencyCode: "USD",
			Date: "2026-12-05", Name: "GAS"}}}
	res := mustApply(t, a, p)
	if len(res.Accounts) != 1 || !res.Accounts[0].Anchored {
		t.Fatalf("result = %+v", res)
	}
	stored, _, _ := a.Store().GetAccount(card.ID)
	gas, _ := bankTxn(t, a, "bank-plaid-txn_gas")
	// A purchase is more debt and the card owes 500: opening + rows = -500.00.
	if gas.Amount != money.New(-2500, "USD") || stored.OpeningBalance.Amount+gas.Amount.Amount != -50000 {
		t.Fatalf("opening %v, purchase %v", stored.OpeningBalance, gas.Amount)
	}
}

func TestALoanFromTheBankFollowsTheAmountOwedWithoutTransactions(t *testing.T) {
	a := bankApp(t)
	loanAcct := bankfeed.BankAccountSnapshot{AccountID: "acc_loan", Name: "Mortgage", Type: "loan", Subtype: "mortgage",
		Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}
	loan, err := a.CreateAccountFromBank(loanAcct, "enr_1", "Bank", "m1")
	if err != nil {
		t.Fatal(err)
	}
	if loan.Type != domain.TypeMortgage || loan.LiabilitySign != domain.LiabilityNegativeOwed {
		t.Fatalf("loan = %+v", loan)
	}
	item := func(seq int64, owed string) bankfeed.InboxPayload {
		n := json.Number(owed)
		acct := loanAcct
		acct.Balances.Current = &n
		return bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: seq, Full: seq == 1,
			Accounts: []bankfeed.BankAccountSnapshot{acct}}
	}
	// Plaid sends a mortgage with its principal owed and no transactions.
	for _, step := range []struct {
		seq   int64
		owed  string
		minor int64
	}{{1, "250000.00", -25000000}, {2, "249100.50", -24910050}} {
		res := mustApply(t, a, item(step.seq, step.owed))
		if len(res.Accounts) != 1 || !res.Accounts[0].Anchored {
			t.Fatalf("seq %d: result = %+v", step.seq, res)
		}
		stored, _, _ := a.Store().GetAccount(loan.ID)
		if stored.OpeningBalance != money.New(step.minor, "USD") {
			t.Fatalf("seq %d: opening %v, want %d owed as a negative balance", step.seq, stored.OpeningBalance, step.minor)
		}
	}
	// Once the bank sends rows, the opening stays where it was anchored.
	n := json.Number("249000.00")
	acct := loanAcct
	acct.Balances.Current = &n
	withRow := bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: 3, Accounts: []bankfeed.BankAccountSnapshot{acct},
		Added: []bankfeed.PlaidTransaction{{TransactionID: "txn_pay", AccountID: "acc_loan", Amount: "-100.50", ISOCurrencyCode: "USD", Date: "2026-12-10", Name: "PAYMENT"}}}
	mustApply(t, a, withRow)
	n = json.Number("248000.00")
	later := withRow
	later.Seq, later.Added = 4, nil
	res := mustApply(t, a, later)
	stored, _, _ := a.Store().GetAccount(loan.ID)
	pay, _ := bankTxn(t, a, "bank-plaid-txn_pay")
	if res.Accounts[0].Anchored || pay.Amount != money.New(10050, "USD") || stored.OpeningBalance.Amount+pay.Amount.Amount != -24900000 {
		t.Fatalf("after rows: opening %v, payment %v, result %+v", stored.OpeningBalance, pay.Amount, res.Accounts[0])
	}
}

// The two tests below show a gap in internal/bankfeed (out of this step's
// scope): workedOn counts tags and the reviewed mark, which the household's
// rules set on new rows by themselves, as a person's work.
func TestARuleTaggedPendingRowTheBankDropsIsRemoved(t *testing.T) {
	a := bankApp(t)
	if err := a.PutRule(rules.Rule{ID: "r-tag", Match: "ROMA", SetTags: []string{"eating-out"}}); err != nil {
		t.Fatal(err)
	}
	mustApply(t, a, bankPayload("", bankRow("txn_a", "-20.00", 5, "pending", "CAFE ROMA", "")))
	res := mustApply(t, a, bankChanges(nil, "txn_a"))
	if res.Accounts[0].Removed != 1 || res.Accounts[0].KeptForReview != 0 {
		t.Fatalf("result = %+v", res.Accounts[0])
	}
}

func TestARuleTaggedFeedRowCollapsesIntoTheAdoptedRow(t *testing.T) {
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
	p := bankPayload("", bankRow("txn_p", "-25.00", 6, "posted", "PIZZA PLACE", ""))
	mustApply(t, devA, p)
	mustApply(t, devB, p)
	feedRow, _ := bankTxn(t, devB, "bank-plaid-txn_p")
	if err := devA.Store().PutTransaction(feedRow); err != nil {
		t.Fatal(err)
	}
	if res := mustApply(t, devA, p); res.Accounts[0].DuplicatesRemoved != 1 {
		t.Fatalf("result = %+v", res.Accounts[0])
	}
}
