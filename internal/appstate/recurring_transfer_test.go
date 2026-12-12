// SPDX-License-Identifier: MIT

package appstate

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func TestPostDueRecurringLiabilityPaymentCreatesTransferPair(t *testing.T) {
	a := newApp(t, false)
	for _, account := range []domain.Account{
		{ID: "checking", Name: "Joint Checking", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(0, "USD")},
		{ID: "mortgage", Name: "Mortgage", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassLiability, Type: domain.TypeMortgage, Currency: "USD", OpeningBalance: money.New(-10000000, "USD"), MinPayment: money.New(148000, "USD")},
	} {
		if err := a.PutAccount(account); err != nil {
			t.Fatalf("PutAccount %q: %v", account.ID, err)
		}
	}
	due := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	if err := a.PutRecurring(domain.Recurring{
		ID: "mortgage-payment", Label: "Mortgage payment", Amount: money.New(-148000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", Autopost: true,
	}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}

	posted, err := a.PostDueRecurring(due)
	if err != nil {
		t.Fatalf("PostDueRecurring: %v", err)
	}
	if posted != 1 {
		t.Fatalf("posted count = %d, want 1 occurrence", posted)
	}
	var out, in []domain.Transaction
	for _, txn := range a.Transactions() {
		if txn.Date.Equal(due) {
			if txn.AccountID == "checking" {
				out = append(out, txn)
			}
			if txn.AccountID == "mortgage" {
				in = append(in, txn)
			}
		}
	}
	if len(out) != 1 || len(in) != 1 {
		t.Fatalf("transfer legs = %d out, %d in; want one pair", len(out), len(in))
	}
	if out[0].Amount.Amount != -148000 || out[0].TransferAccountID != "mortgage" || out[0].CategoryID != "" {
		t.Fatalf("outgoing leg = %#v", out[0])
	}
	if in[0].Amount.Amount <= 0 || in[0].TransferAccountID != "checking" || in[0].TransferGroupID != out[0].TransferGroupID {
		t.Fatalf("incoming leg = %#v", in[0])
	}
}

func TestRecordBillPaymentRecurringLiabilityCreatesTransferPair(t *testing.T) {
	a := newApp(t, false)
	for _, account := range []domain.Account{
		{ID: "checking", Name: "Joint Checking", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(0, "USD")},
		{ID: "priya-car", Name: "Priya's Car Loan", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassLiability, Type: domain.TypeLoan, Currency: "USD", OpeningBalance: money.New(-2000000, "USD"), MinPayment: money.New(48000, "USD")},
	} {
		if err := a.PutAccount(account); err != nil {
			t.Fatalf("PutAccount %q: %v", account.ID, err)
		}
	}
	if err := a.PutRecurring(domain.Recurring{
		ID: "car-p", Label: "Car payment (Priya)", Amount: money.New(-48000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: time.Date(2026, time.November, 17, 0, 0, 0, 0, time.UTC), AccountID: "checking",
	}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}
	if err := a.RecordBillPayment("recurring:car-p", "Car payment (Priya)", money.New(-48000, "USD")); err != nil {
		t.Fatalf("RecordBillPayment: %v", err)
	}
	if got := a.RecurringPaymentSuggestions(); len(got) != 0 {
		t.Fatalf("created transfer was suggested as an expense: %#v", got)
	}
	var legs int
	for _, txn := range a.Transactions() {
		if txn.TransferAccountID != "" && txn.Source == domain.TxnSourceRecurring {
			legs++
		}
	}
	if legs != 2 {
		t.Fatalf("recurring transfer legs = %d, want 2", legs)
	}
}

func recurringTransferAccounts(t *testing.T, a *App) {
	t.Helper()
	for _, account := range []domain.Account{
		{ID: "checking", Name: "Checking", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(500000, "USD")},
		{ID: "savings", Name: "Rainy day", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassAsset, Type: domain.TypeSavings, Currency: "USD", OpeningBalance: money.New(0, "USD")},
		{ID: "car", Name: "Car loan", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassLiability, Type: domain.TypeLoan, Currency: "USD", OpeningBalance: money.New(-2000000, "USD")},
		{ID: "old", Name: "Old card", OwnerID: domain.GroupOwnerID, Scope: domain.ScopeShared, Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD", OpeningBalance: money.New(0, "USD"), Archived: true},
	} {
		if err := a.PutAccount(account); err != nil {
			t.Fatalf("PutAccount %q: %v", account.ID, err)
		}
	}
}

func TestPutRecurringTransferValidatesAndNormalizes(t *testing.T) {
	due := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	base := domain.Recurring{ID: "r", Label: "Car payment", Amount: money.New(45000, "USD"), Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", TransferAccountID: "car", CategoryID: "cat-auto"}
	cases := []struct {
		name    string
		edit    func(r *domain.Recurring)
		wantErr string
	}{
		{name: "valid", edit: func(*domain.Recurring) {}},
		{name: "no source", edit: func(r *domain.Recurring) { r.AccountID = "" }, wantErr: "choose the account the money comes from"},
		{name: "same account", edit: func(r *domain.Recurring) { r.TransferAccountID = "checking" }, wantErr: "choose two different accounts for a transfer"},
		{name: "missing destination", edit: func(r *domain.Recurring) { r.TransferAccountID = "nope" }, wantErr: "choose an existing account"},
		{name: "archived destination", edit: func(r *domain.Recurring) { r.TransferAccountID = "old" }, wantErr: "choose an account that is not archived"},
		{name: "zero amount", edit: func(r *domain.Recurring) { r.Amount = money.New(0, "USD") }, wantErr: "enter how much to transfer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp(t, false)
			recurringTransferAccounts(t, a)
			r := base
			tc.edit(&r)
			err := a.PutRecurring(r)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("PutRecurring error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("PutRecurring: %v", err)
			}
			saved := a.Recurring()[0]
			if saved.Amount.Amount != -45000 || saved.CategoryID != "" || saved.TransferAccountID != "car" {
				t.Fatalf("saved transfer = %+v; want amount -45000, no category, destination car", saved)
			}
		})
	}
}

func TestPostDueRecurringExplicitTransferToSavings(t *testing.T) {
	a := newApp(t, false)
	recurringTransferAccounts(t, a)
	due := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	// Savings is an asset with no minimum payment: only an explicit destination
	// can make this a transfer.
	if err := a.PutRecurring(domain.Recurring{ID: "save", Label: "Monthly saving", Amount: money.New(-20000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", TransferAccountID: "savings", Autopost: true}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}
	posted, err := a.PostDueRecurring(due)
	if err != nil || posted != 1 {
		t.Fatalf("PostDueRecurring = %d, %v; want 1 occurrence", posted, err)
	}
	legs := map[string]domain.Transaction{}
	for _, txn := range a.Transactions() {
		legs[txn.AccountID] = txn
	}
	out, in := legs["checking"], legs["savings"]
	if out.Amount.Amount != -20000 || out.TransferAccountID != "savings" || out.CategoryID != "" {
		t.Fatalf("outgoing leg = %+v", out)
	}
	if in.Amount.Amount != 20000 || in.TransferAccountID != "checking" || in.TransferGroupID == "" || in.TransferGroupID != out.TransferGroupID {
		t.Fatalf("incoming leg = %+v", in)
	}
	if next := a.Recurring()[0].NextDue; !next.Equal(due.AddDate(0, 1, 0)) {
		t.Fatalf("next due = %v, want a month later", next)
	}
}

func TestPostDueRecurringTransferRefusesArchivedDestination(t *testing.T) {
	a := newApp(t, false)
	recurringTransferAccounts(t, a)
	due := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	if err := a.PutRecurring(domain.Recurring{ID: "car", Label: "Car payment", Amount: money.New(-45000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", TransferAccountID: "car", Autopost: true}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}
	// An ordinary bill due the same day must still post.
	if err := a.PutRecurring(domain.Recurring{ID: "gym", Label: "Gym", Amount: money.New(-5000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", Autopost: true}); err != nil {
		t.Fatalf("PutRecurring gym: %v", err)
	}
	car, _ := domain.AccountByID(a.Accounts(), "car")
	car.Archived = true
	if err := a.PutAccount(car); err != nil {
		t.Fatalf("archive car: %v", err)
	}
	posted, err := a.PostDueRecurring(due)
	if posted != 1 || err == nil {
		t.Fatalf("PostDueRecurring = %d, %v; want the gym bill posted and an error for the transfer", posted, err)
	}
	txns := a.Transactions()
	if len(txns) != 1 || txns[0].Desc != "Gym" {
		t.Fatalf("transactions = %+v; want only the gym bill", txns)
	}
	// Saves that keep the accounts, such as pausing, still work.
	transfer := a.recurringByID("car")
	transfer.Paused = true
	if err := a.PutRecurring(transfer); err != nil {
		t.Fatalf("pausing a transfer into an archived account: %v", err)
	}
	// Choosing the archived account anew is refused.
	transfer.TransferAccountID = "savings"
	if err := a.PutRecurring(transfer); err != nil {
		t.Fatalf("moving to an open account: %v", err)
	}
	transfer.TransferAccountID = "car"
	if err := a.PutRecurring(transfer); err == nil {
		t.Fatal("choosing an archived destination should be refused")
	}
}

func TestRecurringTransferSurvivesExportImport(t *testing.T) {
	a := newApp(t, false)
	recurringTransferAccounts(t, a)
	due := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	if err := a.PutRecurring(domain.Recurring{ID: "car", Label: "Car payment", Amount: money.New(-45000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", TransferAccountID: "car"}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}
	data, err := a.ExportJSON()
	if err != nil {
		t.Fatalf("ExportJSON: %v", err)
	}
	b := newApp(t, false)
	if err := b.ImportJSON(data); err != nil {
		t.Fatalf("ImportJSON: %v", err)
	}
	got := b.recurringByID("car")
	if got.TransferAccountID != "car" || got.AccountID != "checking" || got.Amount.Amount != -45000 {
		t.Fatalf("imported transfer = %+v", got)
	}
}

func TestEarlyPaymentOfRecurringTransferPostsBothLegs(t *testing.T) {
	a := newApp(t, false)
	recurringTransferAccounts(t, a)
	today := time.Date(2026, time.November, 10, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return today }
	due := time.Date(2026, time.November, 15, 0, 0, 0, 0, time.UTC)
	if err := a.PutRecurring(domain.Recurring{ID: "car", Label: "Car payment", Amount: money.New(-45000, "USD"),
		Cadence: domain.CadenceMonthly, NextDue: due, AccountID: "checking", TransferAccountID: "car"}); err != nil {
		t.Fatalf("PutRecurring: %v", err)
	}
	// Pay December's occurrence ahead of time: the early-payment path.
	december := due.AddDate(0, 1, 0)
	if err := a.RecordBillPaymentForOccurrence("recurring:car", "Car payment", money.New(45000, "USD"), december); err != nil {
		t.Fatalf("RecordBillPaymentForOccurrence: %v", err)
	}
	legs := map[string]domain.Transaction{}
	for _, txn := range a.Transactions() {
		legs[txn.AccountID] = txn
	}
	if len(legs) != 2 {
		t.Fatalf("legs = %d, want a transfer pair: %+v", len(legs), legs)
	}
	out, in := legs["checking"], legs["car"]
	if out.Amount.Amount != -45000 || out.TransferAccountID != "car" || in.TransferAccountID != "checking" || in.TransferGroupID != out.TransferGroupID {
		t.Fatalf("pair = out %+v / in %+v", out, in)
	}
	if !a.OccurrencePaid("recurring:car", december) {
		t.Fatal("December's occurrence should be marked paid")
	}
}
