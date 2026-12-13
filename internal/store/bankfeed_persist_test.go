// SPDX-License-Identifier: MIT

package store

import (
	"bytes"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func TestBankFeedFieldsRoundTrip(t *testing.T) {
	linkedAt := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	ds := Dataset{
		Accounts: []domain.Account{{ID: "chk", Name: "Checking", Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD",
			OpeningBalance: money.New(0, "USD"), BankLink: &domain.BankLink{
				Provider: domain.BankProviderTeller, EnrollmentID: "enr_1", ExternalAccountID: "acc_1", LinkedAt: linkedAt,
			}}},
		Transactions: []domain.Transaction{{ID: "bank-teller-txn_1", AccountID: "chk", Date: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
			Desc: "SHELL", Amount: money.New(-3000, "USD"), Source: domain.TxnSourceBankFeed, ExternalID: "txn_1", Pending: true}},
	}
	exported, err := Export(ds)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	imported, err := Import(exported)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if reexported, _ := Export(imported); !bytes.Equal(exported, reexported) {
		t.Fatal("round-trip not lossless")
	}

	st, err := NewMemory()
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer st.Close()
	if err := st.Load(imported); err != nil {
		t.Fatalf("load: %v", err)
	}
	snap, err := st.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	link := snap.Accounts[0].BankLink
	if link == nil || link.ExternalAccountID != "acc_1" || link.EnrollmentID != "enr_1" || !link.LinkedAt.Equal(linkedAt) || link.Provider != domain.BankProviderTeller {
		t.Fatalf("bank link = %+v", link)
	}
	txn := snap.Transactions[0]
	if txn.ExternalID != "txn_1" || !txn.Pending || txn.Source != domain.TxnSourceBankFeed {
		t.Fatalf("transaction = %+v", txn)
	}
}

func TestBankFeedFieldsRoundTripThroughCSV(t *testing.T) {
	in := []domain.Transaction{{ID: "bank-teller-txn_1", AccountID: "chk", Date: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
		Desc: "SHELL", Amount: money.New(-3000, "USD"), Source: domain.TxnSourceBankFeed, ExternalID: "txn_1", Pending: true}}
	data, err := TransactionsToCSV(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := TransactionsFromCSV(data, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].ExternalID != "txn_1" || !out[0].Pending || out[0].Source != domain.TxnSourceBankFeed {
		t.Fatalf("CSV round trip = %+v", out)
	}
}
