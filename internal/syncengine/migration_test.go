// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"fmt"
	"strings"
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
	// overwritten silently in either direction. A record only B holds may be
	// new or a deletion B missed, so it waits too ("add this?").
	held := b.held()
	if len(held) != 3 || held[0].ID != "acc-1" || held[1].ID != "acc-b" || held[2].ID != "cat-1" ||
		held[0].Kind != syncconflict.KindCreateCreate || held[1].Kind != syncconflict.KindEditDelete || held[1].Theirs != nil {
		t.Fatalf("held = %+v", held)
	}
	a.sync()
	if a.has("accounts", "acc-b") || !b.has("accounts", "acc-a") {
		t.Fatal("B's undecided record was sent, or A's new record did not reach B")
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
		{Table: "accounts", ID: "acc-b", Choice: syncconflict.ChoiceOurs},
	}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	assertConverged(t, a, b)
}

// A member who edits a shared household before its first copy arrives: the
// member's first sync clones the household and replays only the member's
// own commits on top. Nothing else the member's device holds (the default
// rows a new workspace starts with) is offered, nothing is deleted, and both
// people end with the household plus the member's edit.
func TestJoinedMemberEditBeforeFirstCopyReplaysOnlyItsCommits(t *testing.T) {
	server := newMemBlobSyncServer()
	owner := newDevice(t, server, "owner")
	seedHousehold(t, owner.local.db)
	for i := 0; i < 40; i++ {
		i := i
		if err := addCategory(owner.local.db, fmt.Sprintf("owner-%d", i), "Owner's"); err != nil {
			t.Fatal(err)
		}
	}
	owner.sync()
	member := newDevice(t, server, "member", func(c *Config) { c.JoinedWorkspace = func() bool { return true } })
	// The new local workspace's own starting rows, never edited by the member.
	if err := addCategory(member.local.db, "member-default", "Everyday"); err != nil {
		t.Fatal(err)
	}
	member.edit(func(db *store.SQLiteStore) error {
		return addAccount(db, "member-edit", "Made before the first copy arrived")
	})
	member.sync()
	if dels := deletesFrom(t, server, "member"); len(dels) != 0 {
		t.Fatalf("the member uploaded deletions: %v", dels)
	}
	if len(member.held()) != 0 {
		t.Fatalf("held = %+v", member.held())
	}
	owner.sync()
	assertConverged(t, owner, member)
	if !owner.has("accounts", "member-edit") || !member.has("categories", "owner-39") {
		t.Fatal("the household or the member's edit did not reach both people")
	}
	if owner.has("categories", "member-default") {
		t.Fatal("the member's untouched starting rows were offered as edits")
	}
}

// A member who joins and edits nothing takes the household as a whole copy
// (the same import a new device uses), not record by record.
func TestJoinedMemberWithoutEditsClonesTheHousehold(t *testing.T) {
	server := newMemBlobSyncServer()
	owner := newDevice(t, server, "owner")
	seedHousehold(t, owner.local.db)
	owner.sync()
	member := newDevice(t, server, "member", fresh, func(c *Config) { c.JoinedWorkspace = func() bool { return true } })
	member.sync()
	if member.local.snapshotCount == 0 {
		t.Fatal("the household was not taken as a whole copy")
	}
	if n := batchesFrom(t, server, "member"); n != 0 {
		t.Fatalf("the member uploaded %d batches", n)
	}
	assertConverged(t, owner, member)
}

// A device whose base copy is lost while a record waits for a decision
// rebuilds the base from the server and keeps the decision waiting: the
// record is not merged away, sent, or overwritten.
func TestBaseRebuildKeepsRecordsWaitingForADecision(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error {
		acc, _, _ := db.GetAccount("acc-1")
		acc.Name, acc.Institution = "From A", "Bank from A"
		return db.PutAccount(acc)
	})
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.sync()
	if len(b.held()) != 1 || strings.Join(b.held()[0].ConflictingFields, ",") != "name" {
		t.Fatalf("setup: held = %+v", b.held())
	}
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A again") })
	a.sync()
	delete(b.state.bases, testScope)
	before := batchesFrom(t, server, "B")
	b.sync()
	held := b.held()
	if len(held) != 1 || held[0].ID != "acc-1" {
		t.Fatalf("held after the rebuild = %+v", held)
	}
	if !strings.Contains(string(held[0].Ours), "From B") || !strings.Contains(string(held[0].Theirs), "From A again") {
		t.Fatalf("held sides after the rebuild: ours %s, theirs %s", held[0].Ours, held[0].Theirs)
	}
	// The decision keeps its real ancestor: only the name is in question,
	// the institution A changed alone still merges.
	if got := strings.Join(held[0].ConflictingFields, ","); got != "name" || held[0].Base == nil {
		t.Fatalf("the rebuilt decision lost its ancestor: fields %q, base %s", got, held[0].Base)
	}
	if got := batchesFrom(t, server, "B"); got != before {
		t.Fatalf("B sent %d batches while the record waited for a decision", got-before)
	}
	if acc, _, _ := b.local.db.GetAccount("acc-1"); acc.Name != "From B" {
		t.Fatalf("B's undecided version was replaced: %q", acc.Name)
	}
}
