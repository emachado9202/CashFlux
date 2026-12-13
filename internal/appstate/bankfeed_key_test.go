// SPDX-License-Identifier: MIT

package appstate

import (
	"bytes"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

func TestTheBankInboxKeyIsMadeOnceAndTravelsWithTheData(t *testing.T) {
	a := bankApp(t)
	if _, ok := a.BankInboxKey(); ok {
		t.Fatal("a new household already has a key")
	}
	made, err := a.EnsureBankInboxKey()
	if err != nil {
		t.Fatal(err)
	}
	again, err := a.EnsureBankInboxKey()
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
	keyA, err := devA.EnsureBankInboxKey()
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := devB.EnsureBankInboxKey()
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
	chosenA, err := devA.EnsureBankInboxKey()
	if err != nil {
		t.Fatal(err)
	}
	chosenB, err := devB.EnsureBankInboxKey()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(chosenA.Public, chosenB.Public) {
		t.Fatal("the devices chose different keys")
	}
	for _, d := range []*App{devA, devB} {
		if keys, _ := d.bankInboxKeys(); len(keys) != 1 {
			t.Fatalf("%d keys left, want 1", len(keys))
		}
	}
}
