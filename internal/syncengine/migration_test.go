// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"testing"

	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// upgradeFromWholeCopySync makes d look like a device the whole-copy engine
// left: a cursor at its applied sequence, no base copy.
func upgradeFromWholeCopySync(t *testing.T, d *testDevice, lastSynced bool) {
	t.Helper()
	cursor, _ := d.state.LoadCursor(testScope)
	delete(d.state.bases, testScope)
	cursor.LastSyncedHash = ""
	if lastSynced {
		exported, err := d.local.ExportRedactedJSON()
		if err != nil {
			t.Fatal(err)
		}
		cursor.LastSyncedHash = HashBytes(exported)
	}
	_ = d.state.SaveCursor(cursor)
}

func TestCleanUpgradeKeepsItsCopyAsBaseAndUploadsNothing(t *testing.T) {
	server, a, b := twoDevices(t)
	upgradeFromWholeCopySync(t, b, true)
	before := batchesFrom(t, server, "B")
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	b.sync()
	if n := batchesFrom(t, server, "B"); n != before {
		t.Fatalf("a clean upgrade uploaded %d batches", n-before)
	}
	if len(b.held()) != 0 {
		t.Fatalf("a clean upgrade held conflicts: %+v", b.held())
	}
	assertConverged(t, a, b)
}

func TestCleanUpgradeWithQueuedCommitsReplaysThem(t *testing.T) {
	_, a, b := twoDevices(t)
	upgradeFromWholeCopySync(t, b, true)
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "Queued before upgrade") })
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	b.sync()
	a.sync()
	if len(b.held()) != 0 {
		t.Fatalf("held = %+v", b.held())
	}
	assertConverged(t, a, b)
	if !a.has("categories", "cat-b") {
		t.Fatal("the queued commit was lost")
	}
}

func TestUnknownUpgradeMergesWithoutDeletingOrOverwriting(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Newer on A") })
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "Only on A") })
	a.sync()
	upgradeFromWholeCopySync(t, b, false)
	// B changed a record the old engine never queued.
	if err := renameCategory(b.local.db, "cat-1", "Changed on B"); err != nil {
		t.Fatal(err)
	}
	if err := addAccount(b.local.db, "acc-b", "Only on B"); err != nil {
		t.Fatal(err)
	}
	b.sync()
	if dels := deletesFrom(t, server, "B"); len(dels) != 0 {
		t.Fatalf("B uploaded deletions: %v", dels)
	}
	// With no trusted ancestor, every record both sides hold differently
	// waits for a decision (B's stale copy of acc-1 included); nothing is
	// overwritten silently in either direction.
	held := b.held()
	if len(held) != 2 || held[0].ID != "acc-1" || held[1].ID != "cat-1" || held[0].Kind != syncconflict.KindCreateCreate {
		t.Fatalf("held = %+v", held)
	}
	a.sync()
	if !a.has("accounts", "acc-b") || !b.has("accounts", "acc-a") {
		t.Fatal("records only one side had did not reach the other")
	}
	if c, _, _ := a.local.db.GetCategory("cat-1"); c.Name != "Groceries" {
		t.Fatalf("B's undecided version reached A: %q", c.Name)
	}
	if acc, _, _ := a.local.db.GetAccount("acc-1"); acc.Name != "Newer on A" {
		t.Fatalf("B's stale copy overwrote A's newer record: %q", acc.Name)
	}
	if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{
		{Table: "accounts", ID: "acc-1", Choice: syncconflict.ChoiceTheirs},
		{Table: "categories", ID: "cat-1", Choice: syncconflict.ChoiceOurs},
	}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	assertConverged(t, a, b)
}
