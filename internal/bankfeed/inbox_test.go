// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

func TestInboxSealsForTheHouseholdOnly(t *testing.T) {
	keys, err := GenerateInboxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	current := json.Number("120.50")
	payload := InboxPayload{EnrollmentID: "item_1", Institution: "Chase", Seq: 7, Full: true,
		FetchedAt: time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC),
		Accounts: []BankAccountSnapshot{{AccountID: "acc_1", Type: PlaidTypeDepository, Mask: "0000",
			Balances: PlaidBalances{Current: &current, ISOCurrencyCode: "USD"}}},
		Added:    []PlaidTransaction{{TransactionID: "t1", AccountID: "acc_1", Amount: "1.00", Date: "2026-12-12", Name: "X"}},
		Modified: []PlaidTransaction{{TransactionID: "t2", AccountID: "acc_1", Amount: "-2.50", Date: "2026-12-11", Pending: true}},
		Removed:  []RemovedTransaction{{TransactionID: "t0", AccountID: "acc_1"}}}
	enc, ct, err := SealInbox(keys.Public, "u1", "ws1", payload)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenInbox(keys.Private, "u1", "ws1", enc, ct)
	if err != nil {
		t.Fatal(err)
	}
	payload.Version = InboxVersion
	if !reflect.DeepEqual(got, payload) {
		t.Fatalf("opened = %+v\nwant     %+v", got, payload)
	}

	other, _ := GenerateInboxKeyPair()
	if _, err := OpenInbox(other.Private, "u1", "ws1", enc, ct); err == nil {
		t.Fatal("another household's key opened the item")
	}
	if _, err := OpenInbox(keys.Private, "u1", "ws2", enc, ct); err == nil {
		t.Fatal("the item opened for another workspace")
	}
	ct[0] ^= 1
	if _, err := OpenInbox(keys.Private, "u1", "ws1", enc, ct); err == nil {
		t.Fatal("a tampered item opened")
	}
	if _, err := OpenInbox([]byte("short"), "u1", "ws1", enc, ct); err == nil {
		t.Fatal("a bad private key was accepted")
	}
}

func TestInboxRefusesANewerFormat(t *testing.T) {
	keys, _ := GenerateInboxKeyPair()
	plain, _ := json.Marshal(InboxPayload{Version: InboxVersion + 1})
	enc, ct, err := keyring.SealForDevice(keys.Public, plain, inboxInfo("u", "w"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenInbox(keys.Private, "u", "w", enc, ct); !errors.Is(err, ErrInboxVersion) {
		t.Fatalf("newer format: err = %v", err)
	}
	if _, _, err := SealInbox([]byte("bad"), "u", "w", InboxPayload{}); err == nil {
		t.Fatal("a bad public key sealed")
	}
}
