// SPDX-License-Identifier: MIT

package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBankFeedFieldsRoundTripThroughJSON(t *testing.T) {
	linked := time.Date(2026, 12, 13, 15, 4, 5, 0, time.UTC)
	acc := Account{ID: "chk", Name: "Checking", BankLink: &BankLink{
		Provider: BankProviderTeller, EnrollmentID: "enr_1", ExternalAccountID: "acc_1", LinkedAt: linked,
	}}
	raw, err := json.Marshal(acc)
	if err != nil {
		t.Fatal(err)
	}
	var back Account
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.BankLink, acc.BankLink) {
		t.Fatalf("BankLink = %+v, want %+v", back.BankLink, acc.BankLink)
	}

	txn := Transaction{ID: "t1", ExternalID: "txn_1", Pending: true, Source: TxnSourceBankFeed}
	raw, err = json.Marshal(txn)
	if err != nil {
		t.Fatal(err)
	}
	var backTxn Transaction
	if err := json.Unmarshal(raw, &backTxn); err != nil {
		t.Fatal(err)
	}
	if backTxn.ExternalID != "txn_1" || !backTxn.Pending || backTxn.Source != TxnSourceBankFeed {
		t.Fatalf("transaction = %+v", backTxn)
	}
}

func TestBankFeedFieldsAreOmittedWhenUnset(t *testing.T) {
	for name, v := range map[string]any{"account": Account{ID: "a"}, "transaction": Transaction{ID: "t"}} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"bankLink", "externalId", "pending"} {
			if strings.Contains(string(raw), `"`+key+`"`) {
				t.Errorf("%s JSON carries %q when unset: %s", name, key, raw)
			}
		}
	}
}

func TestIsLinkedAndIsFromBank(t *testing.T) {
	for _, tc := range []struct {
		name string
		acc  Account
		want bool
	}{
		{"no link", Account{}, false},
		{"empty link", Account{BankLink: &BankLink{Provider: BankProviderTeller}}, false},
		{"linked", Account{BankLink: &BankLink{Provider: BankProviderTeller, ExternalAccountID: "acc_1"}}, true},
	} {
		if got := tc.acc.IsLinked(); got != tc.want {
			t.Errorf("%s: IsLinked = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		txn  Transaction
		want bool
	}{
		{"manual", Transaction{Source: TxnSourceManual}, false},
		{"manual row adopted by the bank", Transaction{Source: TxnSourceManual, ExternalID: "txn_9"}, true},
		{"bank feed without id", Transaction{Source: TxnSourceBankFeed}, false},
		{"bank feed", Transaction{Source: TxnSourceBankFeed, ExternalID: "txn_1"}, true},
	} {
		if got := tc.txn.IsFromBank(); got != tc.want {
			t.Errorf("%s: IsFromBank = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBankFeedSourceAndProvider(t *testing.T) {
	if !TxnSourceBankFeed.Valid() || TxnSourceBankFeed.Label() != "From the bank" {
		t.Fatalf("bank feed source: valid=%v label=%q", TxnSourceBankFeed.Valid(), TxnSourceBankFeed.Label())
	}
	if AllTxnSources[len(AllTxnSources)-1] != TxnSourceBankFeed {
		t.Fatalf("AllTxnSources does not list the bank feed: %v", AllTxnSources)
	}
	if !BankProviderTeller.Valid() || !BankProviderPlaid.Valid() || BankProvider("simplefin").Valid() {
		t.Fatal("BankProvider.Valid is wrong")
	}
}
