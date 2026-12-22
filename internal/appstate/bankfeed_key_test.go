// SPDX-License-Identifier: MIT

package appstate

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

func TestTheBankInboxKeyIsMadeOnceAndTravelsWithTheData(t *testing.T) {
	a := bankApp(t)
	if _, ok := a.BankInboxKey(); ok {
		t.Fatal("a new household already has a key")
	}
	made, err := a.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err := a.EnsureBankInboxKey(nil)
	if err != nil || !bytes.Equal(again.Private, made.Private) {
		t.Fatal("a second call made another key")
	}
	data, err := a.ExportJSON()
	if err != nil || !strings.Contains(string(data), BankInboxKeyPrefix) {
		t.Fatal("the exported data does not carry the key")
	}
	other := newTestAppAt(t, bankDay(12))
	if err := other.ImportJSON(data); err != nil {
		t.Fatal(err)
	}
	got, ok := other.BankInboxKey()
	if !ok || !bytes.Equal(got.Private, made.Private) {
		t.Fatal("another device does not read the same key")
	}
	enc, ct, err := bankfeed.SealInbox(made.Public, "owner", "ws", bankfeed.InboxPayload{EnrollmentID: "enr_1"})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := bankfeed.OpenInbox(got.Private, "owner", "ws", enc, ct); err != nil || p.EnrollmentID != "enr_1" {
		t.Fatalf("the other device cannot open an item: %v", err)
	}
}

func TestDevicesThatEachMadeAKeyAgreeOnOneAfterSync(t *testing.T) {
	devA, devB := bankApp(t), bankApp(t)
	keyA, err := devA.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := devB.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Sync gives each device the other's key record.
	for _, pair := range []struct {
		to  *App
		key bankfeed.InboxKeyPair
	}{{devA, keyB}, {devB, keyA}} {
		value, ok, err := map[*App]*App{devA: devB, devB: devA}[pair.to].Store().GetKV(bankInboxKeyName(pair.key.Public))
		if err != nil || !ok {
			t.Fatal("key record missing")
		}
		if err := pair.to.Store().SetKV(bankInboxKeyName(pair.key.Public), value); err != nil {
			t.Fatal(err)
		}
	}
	chosenA, err := devA.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	chosenB, err := devB.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(chosenA.Public, chosenB.Public) {
		t.Fatal("the devices chose different keys")
	}
	// Neither pair is dropped until the server registered one, whichever it is.
	for _, d := range []*App{devA, devB} {
		if keys, _ := d.bankInboxKeys(); len(keys) != 2 {
			t.Fatalf("%d keys before one is registered, want both", len(keys))
		}
	}
	registered := keyA
	if bytes.Equal(chosenA.Public, keyA.Public) {
		registered = keyB // not the smallest one
	}
	for _, d := range []*App{devA, devB} {
		got, err := d.EnsureBankInboxKey(registered.Public)
		if err != nil || !bytes.Equal(got.Private, registered.Private) {
			t.Fatalf("the registered key was not chosen: %v", err)
		}
		if keys, _ := d.bankInboxKeys(); len(keys) != 1 || !bytes.Equal(keys[0].pair.Public, registered.Public) {
			t.Fatalf("%d keys left, want only the registered one", len(keys))
		}
	}
}

func TestAKeyTheDataDoesNotHoldChangesNothing(t *testing.T) {
	a := bankApp(t)
	foreign, err := bankfeed.GenerateInboxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.EnsureBankInboxKey(foreign.Public); !errors.Is(err, ErrBankInboxKeyNotHeld) {
		t.Fatalf("err = %v", err)
	}
	if keys, _ := a.bankInboxKeys(); len(keys) != 0 {
		t.Fatal("a key was made although the server has another")
	}
	mine, err := a.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.EnsureBankInboxKey(foreign.Public); !errors.Is(err, ErrBankInboxKeyNotHeld) {
		t.Fatalf("err = %v", err)
	}
	if got, ok := a.BankInboxKey(); !ok || !bytes.Equal(got.Private, mine.Private) {
		t.Fatal("the household's own key was dropped")
	}
	if err := a.RestoreBankInboxKey(foreign); err != nil {
		t.Fatal(err)
	}
	if got, err := a.EnsureBankInboxKey(foreign.Public); err != nil || !bytes.Equal(got.Private, foreign.Private) {
		t.Fatalf("after putting the key back: %v", err)
	}
}
