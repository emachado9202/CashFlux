// SPDX-License-Identifier: MIT

package syncengine

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/store"
)

// linkAccount gives acc-1 a bank link, as linking it on one device does.
func linkAccount(db *store.SQLiteStore) error {
	a, _, err := db.GetAccount("acc-1")
	if err != nil {
		return err
	}
	a.BankLink = &domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "item-1",
		ExternalAccountID: "plaid-acc-1", LinkedAt: time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)}
	return db.PutAccount(a)
}

// stripFieldInStore rewrites a record in the device's store without one of its
// top-level fields, as an older app build does when it reads the record into a
// type that lacks the field and writes it back. The sync engine is not told:
// the app only marks its data as changed outside the outbox.
func stripFieldInStore(t *testing.T, d *testDevice, table, id, field string) {
	t.Helper()
	before := json.RawMessage(d.rows()[table+"/"+id])
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(before, &obj); err != nil {
		t.Fatal(err)
	}
	if _, ok := obj[field]; !ok {
		t.Fatalf("setup: %s/%s has no %q to strip", table, id, field)
	}
	delete(obj, field)
	after, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.local.db.ReplayChanges([]store.RecordChange{{Table: table, ID: id, Before: before, After: after}}); err != nil {
		t.Fatal(err)
	}
}

func bankLinkOf(t *testing.T, d *testDevice) *domain.BankLink {
	t.Helper()
	a, ok, err := d.local.db.GetAccount("acc-1")
	if err != nil || !ok {
		t.Fatalf("%s: acc-1 unreadable: %v", d.name, err)
	}
	return a.BankLink
}

// TestOlderCopyMissingAFieldNeverRemovesItEverywhere replays the 2026-12-14
// bank-link loss: a phone whose saved copy lost the accounts' bank links (an
// older build dropped the field it did not know) compared that copy with the
// server's and sent the missing field as its own edit, unlinking every device.
// A field missing from an untracked copy is not an edit: it stays everywhere,
// and the phone gets it back.
func TestOlderCopyMissingAFieldNeverRemovesItEverywhere(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(linkAccount)
	a.sync()
	b.sync()
	if bankLinkOf(t, b) == nil {
		t.Fatal("setup: the link did not reach B")
	}
	stripFieldInStore(t, b, "accounts", "acc-1", "bankLink")
	if err := b.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	for _, d := range []*testDevice{a, b} {
		if bankLinkOf(t, d) == nil {
			t.Fatalf("%s: the bank link was removed by B's older copy", d.name)
		}
	}
	assertConverged(t, a, b)
}

// TestOlderCopyMissingAFieldStillSendsItsRealEdit pins that only the missing
// field is restored: a field the device really changed is still sent.
func TestOlderCopyMissingAFieldStillSendsItsRealEdit(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(linkAccount)
	a.sync()
	b.sync()
	stripFieldInStore(t, b, "accounts", "acc-1", "bankLink")
	// The older build also renamed the account, outside the outbox.
	row := json.RawMessage(b.rows()["accounts/acc-1"])
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(row, &obj); err != nil {
		t.Fatal(err)
	}
	obj["name"] = json.RawMessage(`"Renamed on B"`)
	renamed, _ := json.Marshal(obj)
	if err := b.local.db.ReplayChanges([]store.RecordChange{{Table: "accounts", ID: "acc-1", Before: row, After: renamed}}); err != nil {
		t.Fatal(err)
	}
	if err := b.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	for _, d := range []*testDevice{a, b} {
		acc, _, _ := d.local.db.GetAccount("acc-1")
		if acc.Name != "Renamed on B" || acc.BankLink == nil {
			t.Fatalf("%s: acc-1 = %q, link %v; want B's name and the link kept", d.name, acc.Name, acc.BankLink)
		}
	}
	assertConverged(t, a, b)
}

// TestUnknownAncestorMergeKeepsAFieldOnlyTheServerHas covers the same loss on
// the path that merges a device's data into the server copy without a trusted
// ancestor (a device whose base copy had to be rebuilt): the missing field is
// taken from the server, not raised as a conflict or dropped.
func TestUnknownAncestorMergeKeepsAFieldOnlyTheServerHas(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(linkAccount)
	a.sync()
	b.sync()
	stripFieldInStore(t, b, "accounts", "acc-1", "bankLink")
	// Lose B's base copy so the next sync rebuilds it from the server.
	delete(b.state.bases, testScope)
	b.sync()
	a.sync()
	for _, d := range []*testDevice{a, b} {
		if bankLinkOf(t, d) == nil {
			t.Fatalf("%s: the bank link was lost when B's base copy was rebuilt", d.name)
		}
	}
	if held := b.held(); len(held) != 0 {
		t.Fatalf("a missing field raised a decision: %+v", held)
	}
}

// TestAClearOutsideTheOutboxStillReachesOtherDevices pins the limit of the
// restore: a field a person clears while sync could not queue the edit is a
// real change and still reaches the other devices.
func TestAClearOutsideTheOutboxStillReachesOtherDevices(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error {
		acc, _, err := db.GetAccount("acc-1")
		if err != nil {
			return err
		}
		acc.Notes = "Joint with Ana"
		return db.PutAccount(acc)
	})
	a.sync()
	b.sync()
	stripFieldInStore(t, b, "accounts", "acc-1", "notes")
	if err := b.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	for _, d := range []*testDevice{a, b} {
		if acc, _, _ := d.local.db.GetAccount("acc-1"); acc.Notes != "" {
			t.Fatalf("%s: the cleared note came back as %q", d.name, acc.Notes)
		}
	}
	assertConverged(t, a, b)
}
