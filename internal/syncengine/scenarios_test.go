// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// fresh marks a device as holding nothing of its own (a new install).
func fresh(c *Config) { c.HasLocalDataset = func() bool { return false } }

// twoDevices starts a workspace on A (seeded household) and clones it to B.
func twoDevices(t *testing.T) (*memBlobSyncServer, *testDevice, *testDevice) {
	t.Helper()
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A")
	seedHousehold(t, a.local.db)
	a.sync()
	b := newDevice(t, server, "B", fresh)
	b.sync()
	assertConverged(t, a, b)
	return server, a, b
}

func TestFirstDeviceSeedsTheWorkspaceAsRecordCommits(t *testing.T) {
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A")
	seedHousehold(t, a.local.db)
	a.sync()
	for _, b := range server.decodedLog(t, testScope.WorkspaceID) {
		if b.Kind != BatchKindRecords {
			t.Fatalf("first device uploaded a %s batch", b.Kind)
		}
	}
	if a.engine.Status().Phase != syncstate.PhaseSynced {
		t.Fatalf("status = %+v", a.engine.Status())
	}
	if snap, _ := server.GetSnapshot(context.Background(), getSnapshotReq()); !snap.Found {
		t.Fatal("no compacted snapshot after the first sync")
	}
}

func TestNewDeviceCloneDoesNotUploadItsDefaultHousehold(t *testing.T) {
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A")
	seedHousehold(t, a.local.db)
	a.sync()
	b := newDevice(t, server, "B", fresh)
	// The untouched default household a fresh install creates.
	if err := addCategory(b.local.db, "default-cat", "Everyday"); err != nil {
		t.Fatal(err)
	}
	b.sync()
	if n := batchesFrom(t, server, "B"); n != 0 {
		t.Fatalf("the new device uploaded %d batches", n)
	}
	if b.has("categories", "default-cat") || !b.has("accounts", "acc-1") {
		t.Fatalf("clone did not take the server copy: %v", b.rows())
	}
	assertConverged(t, a, b)
}

func TestDevicesEditingDifferentRecordsOfflineBothGetEverything(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "Savings") })
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "Fuel") })
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Main checking") })
	a.sync()
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	if !a.has("categories", "cat-b") || !b.has("accounts", "acc-a") {
		t.Fatal("an offline edit did not reach the other device")
	}
	if len(a.held())+len(b.held()) != 0 {
		t.Fatal("independent edits were held as conflicts")
	}
}

func TestStaleDeviceWithoutEditsUploadsNothingAndCatchesUp(t *testing.T) {
	server, a, b := twoDevices(t)
	before := batchesFrom(t, server, "B")
	for i := 0; i < 5; i++ {
		i := i
		a.edit(func(db *store.SQLiteStore) error { return addAccount(db, fmt.Sprintf("acc-new-%d", i), "New") })
		a.sync()
	}
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Renamed on A") })
	a.sync()
	b.sync()
	if n := batchesFrom(t, server, "B"); n != before {
		t.Fatalf("the stale device uploaded %d batches", n-before)
	}
	assertConverged(t, a, b)
}

func TestStaleDeviceEditsToUntouchedRecordsMergeAutomatically(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Renamed on A") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameCategory(db, "cat-1", "Food") })
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	if len(b.held()) != 0 {
		t.Fatalf("held = %+v", b.held())
	}
}

func TestSameRecordDifferentFieldsMergeByField(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Renamed on A") })
	b.edit(func(db *store.SQLiteStore) error {
		acc, _, err := db.GetAccount("acc-1")
		if err != nil {
			return err
		}
		acc.Institution = "Credit union"
		return db.PutAccount(acc)
	})
	a.sync()
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	acc, _, _ := a.local.db.GetAccount("acc-1")
	if acc.Name != "Renamed on A" || acc.Institution != "Credit union" {
		t.Fatalf("fields were not merged: %+v", acc)
	}
}

func TestSameFieldConflictIsHeldForThatRecordOnlyWhileTheRestSyncs(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-a", "From A") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "From B") })
	b.sync()
	held := b.held()
	if len(held) != 1 || held[0].Table != "accounts" || held[0].ID != "acc-1" || held[0].Kind != syncconflict.KindEditEdit {
		t.Fatalf("held = %+v", held)
	}
	if !equalStrings(held[0].ConflictingFields, []string{"name"}) {
		t.Fatalf("conflicting fields = %v", held[0].ConflictingFields)
	}
	// This device keeps showing its own version; everything else synced.
	acc, _, _ := b.local.db.GetAccount("acc-1")
	if acc.Name != "From B" || !b.has("categories", "cat-a") {
		t.Fatalf("B shows %q and has cat-a=%v", acc.Name, b.has("categories", "cat-a"))
	}
	if st := b.engine.Status(); st.Conflicts != 1 || st.Message != "1 item needs your decision" {
		t.Fatalf("status = %+v", st)
	}
	a.sync()
	if !a.has("categories", "cat-b") {
		t.Fatal("B's other edit did not reach A")
	}
	acc, _, _ = a.local.db.GetAccount("acc-1")
	if acc.Name != "From A" {
		t.Fatalf("B pushed its held version: A shows %q", acc.Name)
	}
	for _, batch := range server.decodedLog(t, testScope.WorkspaceID) {
		if batch.DeviceID != "B" {
			continue
		}
		for _, c := range batch.Changes {
			if c.Table == "accounts" && c.ID == "acc-1" {
				t.Fatal("the held record was pushed before a decision")
			}
		}
	}
	items := b.engine.Conflicts()
	if len(items) != 1 || items[0].DisplayName != "From B" || items[0].TheirsDevice != "A" || items[0].TheirsAuthor != "user-A" || items[0].TheirsSeq == 0 {
		t.Fatalf("items = %+v", items)
	}
}

func TestDeleteAgainstEditIsHeld(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameCategory(db, "cat-1", "Food") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error {
		_, err := db.DeleteCategory("cat-1")
		return err
	})
	b.sync()
	var found bool
	for _, h := range b.held() {
		if h.Table == "categories" && h.ID == "cat-1" {
			found = true
			if h.Kind != syncconflict.KindDeleteEdit || h.Ours != nil {
				t.Fatalf("held = %+v", h)
			}
		}
	}
	if !found {
		t.Fatalf("delete against edit was not held: %+v", b.held())
	}
	if b.has("categories", "cat-1") {
		t.Fatal("the incoming edit brought back a record this device deleted before a decision")
	}
}

// The 2026-12-09 incident: B was offline for a day while A added 9 accounts
// and 22 categories; B came online with its old copy. A's data must survive on
// every device and B must upload nothing.
func TestIncidentReplayStaleDeviceComesBackOnline(t *testing.T) {
	server, a, b := twoDevices(t)
	before := batchesFrom(t, server, "B")
	addIncidentData(t, a)
	b.sync()
	if n := batchesFrom(t, server, "B"); n != before {
		t.Fatalf("B uploaded %d batches", n-before)
	}
	a.sync()
	assertConverged(t, a, b)
	assertIncidentDataPresent(t, a, b)
	c := newDevice(t, server, "C", fresh)
	c.sync()
	assertConverged(t, a, b, c)
	assertIncidentDataPresent(t, c)
}

// The same incident where B is also upgrading from whole-copy sync with an
// unknown state (no record of what it last synced, an old whole-copy entry
// queued and an old conflict saved): B merges, uploads no deletions, and A's
// data survives.
func TestIncidentReplayWithUnknownStaleDeviceUploadsNoDeletes(t *testing.T) {
	server, a, b := twoDevices(t)
	addIncidentData(t, a)
	// B upgrades: its old engine left a cursor without a base copy or synced
	// hash, a queued whole copy, a saved whole-copy conflict, and one edit of
	// its own the old engine never queued.
	cursor, _ := b.state.LoadCursor(testScope)
	delete(b.state.bases, testScope)
	cursor.LastSyncedHash = ""
	_ = b.state.SaveCursor(cursor)
	old, _ := b.local.ExportRedactedJSON()
	b.state.outbox = append(b.state.outbox, OutboxEntry{ChangeID: "old-whole-copy", ServerID: testScope.ServerID, AccountID: testScope.AccountID, WorkspaceID: testScope.WorkspaceID, DeviceID: "B", Kind: BatchKindSnapshot, SnapshotJSON: old})
	b.state.legacy[testScope] = &StoredConflict{}
	b.state.legacy[testScope].Checkpoint.ID = "old-conflict"
	if err := addCategory(b.local.db, "cat-from-b", "Made on B"); err != nil {
		t.Fatal(err)
	}
	archived := false
	b.engine.cfg.ArchiveLegacyConflict = func(context.Context, StoredConflict) error { archived = true; return nil }
	b.sync()
	if dels := deletesFrom(t, server, "B"); len(dels) != 0 {
		t.Fatalf("B uploaded deletions or a whole copy: %v", dels)
	}
	if !archived || b.state.legacy[testScope] != nil {
		t.Fatal("the old conflict copies were not archived and cleared")
	}
	a.sync()
	assertIncidentDataPresent(t, a, b)
	// With no record of what B last synced, its record the server lacks may
	// be new or a deletion it missed: it waits for B's decision ("add this?").
	if a.has("categories", "cat-from-b") {
		t.Fatal("a record of unknown origin was sent without a decision")
	}
	held := b.held()
	if len(held) != 1 || held[0].ID != "cat-from-b" || held[0].Kind != syncconflict.KindEditDelete || held[0].Base != nil || held[0].Theirs != nil {
		t.Fatalf("held = %+v, want cat-from-b as an add-this decision", held)
	}
	if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{{Table: "categories", ID: "cat-from-b", Choice: syncconflict.ChoiceOurs}}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	if !a.has("categories", "cat-from-b") {
		t.Fatal("B's record did not reach A once B chose to add it")
	}
	assertConverged(t, a, b)
}

func addIncidentData(t *testing.T, a *testDevice) {
	t.Helper()
	for i := 0; i < 9; i++ {
		i := i
		a.edit(func(db *store.SQLiteStore) error {
			return addAccount(db, fmt.Sprintf("inc-acc-%d", i), fmt.Sprintf("Account %d", i))
		})
		a.sync()
	}
	for i := 0; i < 22; i++ {
		i := i
		a.edit(func(db *store.SQLiteStore) error {
			return addCategory(db, fmt.Sprintf("inc-cat-%d", i), fmt.Sprintf("Category %d", i))
		})
	}
	a.sync()
}

func assertIncidentDataPresent(t *testing.T, devices ...*testDevice) {
	t.Helper()
	for _, d := range devices {
		for i := 0; i < 9; i++ {
			if !d.has("accounts", fmt.Sprintf("inc-acc-%d", i)) {
				t.Fatalf("%s lost account %d", d.name, i)
			}
		}
		for i := 0; i < 22; i++ {
			if !d.has("categories", fmt.Sprintf("inc-cat-%d", i)) {
				t.Fatalf("%s lost category %d", d.name, i)
			}
		}
	}
}

func TestImportBecomesRecordCommits(t *testing.T) {
	server, a, b := twoDevices(t)
	// An import writes straight to the store; the app then marks it untracked.
	if err := addAccount(a.local.db, "imp-acc", "Imported"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.local.db.DeleteAccount("acc-1"); err != nil {
		t.Fatal(err)
	}
	if err := a.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	a.sync()
	b.sync()
	assertConverged(t, a, b)
	if !b.has("accounts", "imp-acc") || b.has("accounts", "acc-1") {
		t.Fatal("the import did not reach the other device")
	}
	for _, batch := range server.decodedLog(t, testScope.WorkspaceID) {
		if batch.Kind != BatchKindRecords {
			t.Fatal("the import was uploaded as a whole copy")
		}
	}
}

func TestPushRacingAnotherPushPullsAndRetries(t *testing.T) {
	server, a, b := twoDevices(t)
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "From B") })
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "From A") })
	// While A is about to append, B appends first.
	server.beforeAppend = func() { b.sync() }
	a.sync()
	if server.headMoved == 0 {
		t.Fatal("the race was not exercised")
	}
	b.sync()
	assertConverged(t, a, b)
	if !a.has("categories", "cat-b") || !b.has("accounts", "acc-a") {
		t.Fatal("an edit was lost in the race")
	}
}

func TestDroppedReplyIsRecognizedAsOwnCommit(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "From A") })
	server.dropReply = true
	if err := a.engine.SyncOnce(context.Background()); err == nil {
		t.Fatal("expected an error when the reply was dropped")
	}
	head := server.head[testScope.WorkspaceID]
	a.sync()
	if server.head[testScope.WorkspaceID] != head {
		t.Fatalf("the retried commit was appended again: head %d -> %d", head, server.head[testScope.WorkspaceID])
	}
	if len(a.outbox()) != 0 {
		t.Fatalf("outbox = %+v", a.outbox())
	}
	b.sync()
	assertConverged(t, a, b)
}

// The reply to a push is lost and another device appends before the retry:
// the server answers the retry with the seqs it already holds (below the new
// head), and the device settles them without appending anything twice.
func TestDroppedReplyThenAnotherPushIsSettledWithoutDuplicates(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "From A") })
	server.dropReply = true
	if err := a.engine.SyncOnce(context.Background()); err == nil {
		t.Fatal("expected an error when the reply was dropped")
	}
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "From B") })
	b.sync()
	head := server.head[testScope.WorkspaceID]
	a.sync()
	if got := server.head[testScope.WorkspaceID]; got != head {
		t.Fatalf("the retried commit was appended again: head %d -> %d", head, got)
	}
	if len(a.outbox()) != 0 {
		t.Fatalf("outbox = %+v", a.outbox())
	}
	b.sync()
	assertConverged(t, a, b)
	if !a.has("categories", "cat-b") || !b.has("accounts", "acc-a") {
		t.Fatal("an edit was lost")
	}
}

func TestServerWithoutHeadCheckStillConverges(t *testing.T) {
	server, a, b := twoDevices(t)
	server.ignoreExpectedHead = true
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b", "From B") })
	a.sync()
	b.sync()
	a.sync()
	assertConverged(t, a, b)
}

func TestEditDuringSyncIsNeverOverwritten(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	// B edits the same record while sync is applying A's change, before the
	// edit reaches the outbox.
	b.local.beforeApply = func() {
		if err := renameAccount(b.local.db, "acc-1", "Typed on B"); err != nil {
			t.Fatal(err)
		}
	}
	b.sync()
	acc, _, _ := b.local.db.GetAccount("acc-1")
	if acc.Name != "Typed on B" {
		t.Fatalf("the edit made during sync was overwritten: %q", acc.Name)
	}
	if len(b.held()) != 1 {
		t.Fatalf("the concurrent edit was not held for a decision: %+v", b.held())
	}
}

func TestThreeDevicesConverge(t *testing.T) {
	server, a, b := twoDevices(t)
	c := newDevice(t, server, "C", fresh)
	c.sync()
	a.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-a", "A") })
	b.edit(func(db *store.SQLiteStore) error { return addAccount(db, "acc-b", "B") })
	c.edit(func(db *store.SQLiteStore) error { return renameCategory(db, "cat-1", "C's name") })
	c.sync()
	b.sync()
	a.sync()
	b.sync()
	c.sync()
	assertConverged(t, a, b, c)
}

func TestLogTruncationBootstrapsFromSnapshot(t *testing.T) {
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A", func(c *Config) { c.SnapshotInterval = 2 })
	seedHousehold(t, a.local.db)
	a.sync()
	b := newDevice(t, server, "B", fresh)
	b.sync()
	for i := 1; i <= 3; i++ {
		i := i
		a.edit(func(db *store.SQLiteStore) error { return addAccount(db, fmt.Sprintf("acc-p-%d", i), "Shop") })
		a.sync()
	}
	snap, _ := server.GetSnapshot(context.Background(), getSnapshotReq())
	server.pruneBefore(testScope.WorkspaceID, snap.CoversSeq)
	b.sync()
	assertConverged(t, a, b)
}

func TestOlderClientWholeCopyNeverDeletesItHoldsWhatItLacks(t *testing.T) {
	server, a, b := twoDevices(t)
	for i := 0; i < 30; i++ {
		i := i
		a.edit(func(db *store.SQLiteStore) error { return addCategory(db, fmt.Sprintf("bulk-%d", i), "Bulk") })
	}
	a.sync()
	b.sync()
	// An older client publishes its whole copy: one renamed account. The
	// rename waits for a decision instead of overwriting this device's value.
	ds, _ := a.local.ExportRedactedJSON()
	renamed := strings.Replace(string(ds), `"name": "Checking"`, `"name": "Old client name"`, 1)
	server.appendRaw(t, ChangeBatch{Version: BatchFormatVersion, ChangeID: "old-copy", WorkspaceID: testScope.WorkspaceID, DeviceID: "old", Kind: BatchKindSnapshot, SnapshotJSON: json.RawMessage(renamed)})
	b.sync()
	b.assertInvariant()
	if acc, _, _ := b.local.db.GetAccount("acc-1"); acc.Name != "Checking" {
		t.Fatalf("an edit in a whole copy overwrote this device's record: %q", acc.Name)
	}
	if held := b.held(); len(held) != 1 || held[0].ID != "acc-1" || held[0].Kind != syncconflict.KindEditEdit {
		t.Fatalf("a whole copy's edit was not held for a decision: %+v", held)
	}
	// A stale older client publishes a copy missing every bulk category and
	// with an older account name.
	stale := newSQLiteLocalAdapter(t)
	seedHousehold(t, stale.db)
	staleJSON, _ := stale.ExportRedactedJSON()
	server.appendRaw(t, ChangeBatch{Version: BatchFormatVersion, ChangeID: "stale-copy", WorkspaceID: testScope.WorkspaceID, DeviceID: "old", Kind: BatchKindSnapshot, SnapshotJSON: staleJSON})
	allDeletes := func() int { return len(deletesFrom(t, server, "a")) + len(deletesFrom(t, server, "b")) }
	deletesBefore := allDeletes()
	for _, d := range []*testDevice{a, b} {
		d.sync()
		d.assertInvariant()
		for i := 0; i < 30; i++ {
			if !d.has("categories", fmt.Sprintf("bulk-%d", i)) {
				t.Fatalf("%s: a whole copy deleted bulk-%d", d.name, i)
			}
		}
		held := d.held()
		if len(held) != 30 {
			t.Fatalf("%s: held %d records, want the 30 the copy lacks", d.name, len(held))
		}
		for _, h := range held {
			if h.Kind != syncconflict.KindEditDelete || h.Theirs != nil || h.Ours == nil {
				t.Fatalf("%s: %s/%s held as %s (theirs %s), want an edit-delete with only this device's copy", d.name, h.Table, h.ID, h.Kind, h.Theirs)
			}
		}
	}
	if got := allDeletes(); got != deletesBefore {
		t.Fatalf("holding a whole copy's missing records pushed %d deletes", got-deletesBefore)
	}
	// The user decides: keep one, accept the removal of another.
	if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{
		{Table: "categories", ID: "bulk-0", Choice: syncconflict.ChoiceOurs},
		{Table: "categories", ID: "bulk-1", Choice: syncconflict.ChoiceTheirs},
	}); err != nil {
		t.Fatal(err)
	}
	b.assertInvariant()
	b.sync()
	if !b.has("categories", "bulk-0") || b.has("categories", "bulk-1") {
		t.Fatal("the decisions were not applied on the deciding device")
	}
	if len(b.held()) != 28 {
		t.Fatalf("held %d after two decisions, want 28", len(b.held()))
	}
}

func TestResolutionChoicesPushAndConverge(t *testing.T) {
	tests := []struct {
		name   string
		choice syncconflict.Resolution
		want   string
	}{
		{name: "keep this device's", choice: syncconflict.Resolution{Choice: syncconflict.ChoiceOurs}, want: "From B"},
		{name: "keep incoming", choice: syncconflict.Resolution{Choice: syncconflict.ChoiceTheirs}, want: "From A"},
		{name: "choose per field", choice: syncconflict.Resolution{Choice: syncconflict.ChoiceFields, Fields: map[string]syncconflict.Side{"name": syncconflict.SideTheirs}}, want: "From A"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, a, b := twoDevices(t)
			a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
			a.sync()
			b.edit(func(db *store.SQLiteStore) error {
				acc, _, _ := db.GetAccount("acc-1")
				acc.Name, acc.Institution = "From B", "Kept from B"
				return db.PutAccount(acc)
			})
			b.sync()
			res := tc.choice
			res.Table, res.ID = "accounts", "acc-1"
			if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{res}); err != nil {
				t.Fatal(err)
			}
			b.assertInvariant()
			if len(b.held()) != 0 {
				t.Fatal("the decision did not clear the conflict")
			}
			b.sync()
			a.sync()
			assertConverged(t, a, b)
			acc, _, _ := a.local.db.GetAccount("acc-1")
			if acc.Name != tc.want || acc.Institution != "Kept from B" {
				t.Fatalf("A shows %q / %q, want %q with B's other field", acc.Name, acc.Institution, tc.want)
			}
		})
	}
}

func TestResolveKeepBothForDuplicateCreates(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return addCategory(db, "same-id", "A's") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "same-id", "B's") })
	b.sync()
	held := b.held()
	if len(held) != 1 || held[0].Kind != syncconflict.KindCreateCreate {
		t.Fatalf("held = %+v", held)
	}
	if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{{Table: "categories", ID: "same-id", Choice: syncconflict.ChoiceBoth}}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	names := map[string]bool{}
	for k, v := range a.rows() {
		if strings.HasPrefix(k, "categories/") {
			var c struct{ Name string }
			_ = json.Unmarshal([]byte(v), &c)
			names[c.Name] = true
		}
	}
	if !names["A's"] || !names["B's"] {
		t.Fatalf("both versions were not kept: %v", names)
	}
}

func TestResolveValidatesEveryDecisionBeforeApplyingAny(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.sync()
	tests := []struct {
		name string
		res  []syncconflict.Resolution
		want error
	}{
		{name: "unknown record", res: []syncconflict.Resolution{{Table: "accounts", ID: "acc-1", Choice: syncconflict.ChoiceTheirs}, {Table: "accounts", ID: "nope", Choice: syncconflict.ChoiceOurs}}, want: ErrNoSuchConflict},
		{name: "missing field choice", res: []syncconflict.Resolution{{Table: "accounts", ID: "acc-1", Choice: syncconflict.ChoiceFields}}},
		{name: "keep both for an edit", res: []syncconflict.Resolution{{Table: "accounts", ID: "acc-1", Choice: syncconflict.ChoiceBoth}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := b.engine.Resolve(context.Background(), tc.res)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("err = %v", err)
			}
			if len(b.held()) != 1 {
				t.Fatal("an invalid batch of decisions was partly applied")
			}
		})
	}
}

func TestHeldRecordEditedAgainMergesWhenItNoLongerConflicts(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.sync()
	if len(b.held()) != 1 {
		t.Fatal("setup: no conflict")
	}
	// The person types the incoming name themselves.
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	b.sync()
	if len(b.held()) != 0 {
		t.Fatalf("still held: %+v", b.held())
	}
	a.sync()
	assertConverged(t, a, b)
}

func TestActivityRowsWithTheSameIDKeepBoth(t *testing.T) {
	_, a, b := twoDevices(t)
	put := func(summary string) func(db *store.SQLiteStore) error {
		return func(db *store.SQLiteStore) error {
			return db.ReplayChanges([]store.RecordChange{{Table: "audit_log", ID: "ae-1", After: json.RawMessage(fmt.Sprintf(`{"ID":"ae-1","Summary":%q}`, summary))}})
		}
	}
	a.edit(put("Added on A"))
	a.sync()
	b.edit(put("Added on B"))
	b.sync()
	if len(b.held()) != 0 {
		t.Fatalf("Activity rows were held for a decision: %+v", b.held())
	}
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	n := 0
	for k := range a.rows() {
		if strings.HasPrefix(k, "audit_log/") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("Activity rows = %d, want both kept", n)
	}
}

func renameCategory(db *store.SQLiteStore, id, name string) error {
	c, ok, err := db.GetCategory(id)
	if err != nil || !ok {
		return fmt.Errorf("category %s: %v", id, err)
	}
	c.Name = name
	return db.PutCategory(c)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOnlyAppBookkeepingClashesSettleWithoutAsking(t *testing.T) {
	bookkeeping := func(c *Config) {
		c.AppBookkeeping = func(table, id string) bool { return table == "appkv" && id == "cashflux:notify:lastSeen" }
	}
	tests := []struct {
		name     string
		table    string
		id       string
		wantHeld bool
	}{
		{name: "a last-seen marker takes the incoming value", table: "appkv", id: "cashflux:notify:lastSeen"},
		{name: "a stored preference waits for the person", table: "settingskv", id: "cashflux:prefs", wantHeld: true},
		{name: "a person's saved app data waits for the person", table: "appkv", id: "cashflux:subs:confirmed", wantHeld: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := newMemBlobSyncServer()
			a := newDevice(t, server, "A", bookkeeping)
			seedHousehold(t, a.local.db)
			a.sync()
			b := newDevice(t, server, "B", fresh, bookkeeping)
			b.sync()
			put := func(v string) func(db *store.SQLiteStore) error {
				return func(db *store.SQLiteStore) error {
					raw, _ := json.Marshal(fmt.Sprintf(`{"value":%q}`, v))
					return db.ReplayChanges([]store.RecordChange{{Table: tc.table, ID: tc.id, After: raw}})
				}
			}
			a.edit(put("from A"))
			a.sync()
			b.edit(put("from B"))
			b.sync()
			if got := len(b.held()) == 1; got != tc.wantHeld {
				t.Fatalf("held = %+v, want held %v", b.held(), tc.wantHeld)
			}
			if tc.wantHeld {
				return
			}
			a.sync()
			assertConverged(t, a, b)
		})
	}
}

// A row that mixes a person's choices with fields the app writes by itself:
// a clash confined to those fields settles by taking their incoming values,
// keeping each side's other changes, while a clash over a choice waits.
func TestBookkeepingFieldClashesSettleWithoutAsking(t *testing.T) {
	const table, id = "settingskv", "cashflux:smart-settings"
	fields := func(c *Config) {
		c.AppBookkeepingFields = func(tb, k string) []string {
			if tb == table && k == id {
				return []string{"lastRun", "results"}
			}
			return nil
		}
	}
	tests := []struct {
		name     string
		fromA    string
		fromB    string
		wantHeld bool
		want     string
	}{
		{
			name:  "both devices ran a feature",
			fromA: `{"enabled":{"x":true},"lastRun":{"x":2}}`,
			fromB: `{"enabled":{"x":true},"lastRun":{"x":3}}`,
			want:  `{"enabled":{"x":true},"lastRun":{"x":2}}`,
		},
		{
			name:  "a choice on one device and runs on both",
			fromA: `{"enabled":{"x":true},"lastRun":{"x":2},"results":{"x":"a"}}`,
			fromB: `{"enabled":{"x":false},"lastRun":{"x":3},"results":{"x":"b"}}`,
			want:  `{"enabled":{"x":false},"lastRun":{"x":2},"results":{"x":"a"}}`,
		},
		{
			name:     "different choices on both devices",
			fromA:    `{"enabled":{"x":false},"lastRun":{"x":2}}`,
			fromB:    `{"enabled":{"y":true},"lastRun":{"x":3}}`,
			wantHeld: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			put := func(v string) func(db *store.SQLiteStore) error {
				return func(db *store.SQLiteStore) error {
					raw, _ := json.Marshal(v)
					return db.ReplayChanges([]store.RecordChange{{Table: table, ID: id, After: raw}})
				}
			}
			server := newMemBlobSyncServer()
			a := newDevice(t, server, "A", fields)
			seedHousehold(t, a.local.db)
			a.edit(put(`{"enabled":{"x":true},"lastRun":{"x":1}}`))
			a.sync()
			b := newDevice(t, server, "B", fresh, fields)
			b.sync()
			a.edit(put(tc.fromA))
			a.sync()
			b.edit(put(tc.fromB))
			b.sync()
			if got := len(b.held()) == 1; got != tc.wantHeld {
				t.Fatalf("held = %+v, want held %v", b.held(), tc.wantHeld)
			}
			if tc.wantHeld {
				return
			}
			a.sync()
			assertConverged(t, a, b)
			got, _, err := b.local.db.GetSettingKV(id)
			if err != nil {
				t.Fatalf("read settled row: %v", err)
			}
			if !jsonEqual(got, tc.want) {
				t.Fatalf("settled row = %s, want %s", got, tc.want)
			}
		})
	}
}

func jsonEqual(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	ax, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return string(ax) == string(by)
}

// A device that never synced this workspace but already holds data of its
// own (rule 8): it clones the server copy, uploads nothing it held before,
// and keeps that earlier data as a downloadable copy first.
func TestNewDeviceWithItsOwnDataClonesAndKeepsItsEarlierCopy(t *testing.T) {
	tests := []struct {
		name       string
		archiveErr error
		ownRecord  bool
		wantKept   bool
		wantClone  bool
	}{
		{name: "household data is kept as a copy", ownRecord: true, wantKept: true, wantClone: true},
		{name: "only starting device state is dropped", ownRecord: false, wantKept: false, wantClone: true},
		{name: "no clone when the copy cannot be kept", ownRecord: true, archiveErr: errors.New("storage full"), wantKept: true, wantClone: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := newMemBlobSyncServer()
			a := newDevice(t, server, "A")
			seedHousehold(t, a.local.db)
			a.sync()
			var kept [][]byte
			b := newDevice(t, server, "B", func(c *Config) {
				c.KeepLocalCopy = func(_ context.Context, local, _ []byte, copy KeptCopy) error {
					if copy.Records != 1 {
						t.Errorf("kept copy reports %d differing records, want 1", copy.Records)
					}
					kept = append(kept, local)
					return tc.archiveErr
				}
			})
			if err := b.local.db.ReplayChanges([]store.RecordChange{{Table: "appkv", ID: "cashflux:last-screen", After: json.RawMessage(`"goals"`)}}); err != nil {
				t.Fatal(err)
			}
			if tc.ownRecord {
				b.edit(func(db *store.SQLiteStore) error { return addAccount(db, "b-own", "Made before signing in") })
			}
			err := b.engine.SyncOnce(context.Background())
			if (err == nil) != tc.wantClone {
				t.Fatalf("sync err = %v", err)
			}
			if n := batchesFrom(t, server, "B"); n != 0 {
				t.Fatalf("the new device uploaded %d batches", n)
			}
			if got := len(kept) > 0; got != tc.wantKept {
				t.Fatalf("earlier copy kept = %v, want %v", got, tc.wantKept)
			}
			if tc.wantKept && !strings.Contains(string(kept[0]), "b-own") {
				t.Fatal("the kept copy does not hold the device's own record")
			}
			if !tc.wantClone {
				if !b.has("accounts", "b-own") || b.has("accounts", "acc-1") {
					t.Fatal("the device's data was replaced without a kept copy")
				}
				return
			}
			b.assertInvariant()
			if b.has("accounts", "b-own") || !b.has("accounts", "acc-1") {
				t.Fatalf("the device did not take the server copy: %v", b.rows())
			}
			b.sync()
			if n := batchesFrom(t, server, "B"); n != 0 {
				t.Fatalf("the new device uploaded %d batches after cloning", n)
			}
			assertConverged(t, a, b)
		})
	}
}

// keepDeviceField is a test LocalizeRecord: in the preferences record (a JSON
// string holding an object), the "device" field always keeps this device's
// value, like sharedws.LocalizeDevicePrefs does for real device fields.
func keepDeviceField(c *Config) {
	c.LocalizeRecord = func(table, id string, incoming, local json.RawMessage) (json.RawMessage, error) {
		if table != "settingskv" || id != "prefs" || incoming == nil || local == nil {
			return incoming, nil
		}
		var in, mine string
		if err := json.Unmarshal(incoming, &in); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(local, &mine); err != nil {
			return nil, err
		}
		var inObj, mineObj map[string]any
		if err := json.Unmarshal([]byte(in), &inObj); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(mine), &mineObj); err != nil {
			return nil, err
		}
		inObj["device"] = mineObj["device"]
		out, err := json.Marshal(inObj)
		if err != nil {
			return nil, err
		}
		return json.Marshal(string(out))
	}
}

func TestDeviceFieldsStayOnTheirDevice(t *testing.T) {
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A", keepDeviceField)
	seedHousehold(t, a.local.db)
	a.sync()
	b := newDevice(t, server, "B", fresh, keepDeviceField)
	b.sync()
	setPrefs := func(theme, device string) func(db *store.SQLiteStore) error {
		return func(db *store.SQLiteStore) error {
			v, _ := json.Marshal(fmt.Sprintf(`{"device":%q,"theme":%q}`, device, theme))
			return db.ReplayChanges([]store.RecordChange{{Table: "settingskv", ID: "prefs", After: v}})
		}
	}
	prefs := func(d *testDevice) string { return d.rows()["settingskv/prefs"] }
	a.edit(setPrefs("light", "device A"))
	a.sync()
	b.sync()
	b.edit(setPrefs("light", "device B"))
	b.sync()
	a.sync()
	a.edit(setPrefs("dark", "device A"))
	a.sync()
	b.sync()
	if got := prefs(a); !strings.Contains(got, `device A`) || !strings.Contains(got, `dark`) {
		t.Fatalf("A prefs = %s", got)
	}
	if got := prefs(b); !strings.Contains(got, `device B`) || !strings.Contains(got, `dark`) {
		t.Fatalf("B prefs = %s, want B's own device field with A's theme", got)
	}
	if len(a.held())+len(b.held()) != 0 {
		t.Fatal("a device field was held as a conflict")
	}
}

// TestEditReadBeforeAPullIsComparedAgainstTheRightValue pins H2: an edit whose
// before-image was read before a pull landed, and queued after it, is not
// queued with that stale before-image (which would merge against the wrong
// ancestor and raise a false conflict). The store comparison sends it instead.
func TestEditReadBeforeAPullIsComparedAgainstTheRightValue(t *testing.T) {
	_, a, b := twoDevices(t)
	staleBefore := json.RawMessage(b.rows()["accounts/acc-1"])
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "A1") })
	a.sync()
	b.sync() // the pull lands A1 on B
	// B's edit was read before that pull: its before-image is the old record.
	var change store.RecordChange
	func() {
		acc, _, _ := b.local.db.GetAccount("acc-1")
		acc.Institution = "Changed on B"
		if err := b.local.db.PutAccount(acc); err != nil {
			t.Fatal(err)
		}
		change = store.RecordChange{Table: "accounts", ID: "acc-1", Before: staleBefore, After: json.RawMessage(b.rows()["accounts/acc-1"])}
	}()
	if err := b.engine.EnqueueRecords("b-stale", []store.RecordChange{change}); err != nil {
		t.Fatal(err)
	}
	for _, e := range b.outbox() {
		for _, c := range e.Changes {
			if string(c.Before) == string(staleBefore) {
				t.Fatal("an edit was queued with a before-image older than the base copy")
			}
		}
	}
	// Meanwhile A renames again; B's edit touches another field.
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "A3") })
	a.sync()
	b.sync()
	a.sync()
	if len(b.held()) != 0 {
		t.Fatalf("a stale before-image raised a false conflict: %+v", b.held())
	}
	for _, d := range []*testDevice{a, b} {
		acc, _, _ := d.local.db.GetAccount("acc-1")
		if acc.Name != "A3" || acc.Institution != "Changed on B" {
			t.Fatalf("%s: acc-1 = %q / %q, want A's name and B's institution", d.name, acc.Name, acc.Institution)
		}
	}
}

// TestImportedCopySendsItsRecordsButHoldsWhatItLacks pins H1: replacing the
// whole dataset (an import or restore) sends the copy's new and changed
// records, but a record the copy lacks is held for the user, never deleted on
// the server.
func TestImportedCopySendsItsRecordsButHoldsWhatItLacks(t *testing.T) {
	server, a, b := twoDevices(t)
	// The backup B will restore: the household before cat-new existed, with
	// the account renamed and one category of its own.
	backup := newSQLiteLocalAdapter(t)
	seedHousehold(t, backup.db)
	if err := renameAccount(backup.db, "acc-1", "From the backup"); err != nil {
		t.Fatal(err)
	}
	if err := addCategory(backup.db, "cat-backup", "Only in the backup"); err != nil {
		t.Fatal(err)
	}
	backupJSON, err := backup.ExportRedactedJSON()
	if err != nil {
		t.Fatal(err)
	}
	a.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-new", "Added on A") })
	a.sync()
	b.sync()
	deletesBefore := len(deletesFrom(t, server, "B"))

	if err := b.local.ApplyRemoteSnapshot(backupJSON); err != nil {
		t.Fatal(err)
	}
	if err := b.engine.MarkReplaced(); err != nil {
		t.Fatal(err)
	}
	b.sync()
	a.sync()

	if got := len(deletesFrom(t, server, "B")); got != deletesBefore {
		t.Fatalf("restoring a backup pushed %d deletes", got-deletesBefore)
	}
	if !a.has("categories", "cat-new") {
		t.Fatal("a record the backup lacked was deleted on another device")
	}
	if !a.has("categories", "cat-backup") {
		t.Fatal("a record only in the backup was not sent")
	}
	if acc, _, _ := a.local.db.GetAccount("acc-1"); acc.Name != "From the backup" {
		t.Fatalf("a record the backup changed was not sent: %q", acc.Name)
	}
	var held *HeldConflict
	for _, h := range b.held() {
		if h.Table == "categories" && h.ID == "cat-new" {
			h := h
			held = &h
		}
	}
	if held == nil || held.Kind != syncconflict.KindDeleteEdit || held.Ours != nil || held.Theirs == nil {
		t.Fatalf("the record the backup lacks was not held as a decision: %+v", b.held())
	}
	if b.has("categories", "cat-new") {
		t.Fatal("the held record should stay as the backup left it until decided")
	}
	if err := b.engine.Resolve(context.Background(), []syncconflict.Resolution{{Table: "categories", ID: "cat-new", Choice: syncconflict.ChoiceTheirs}}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	if !b.has("categories", "cat-new") {
		t.Fatal("keeping the server's record did not bring it back")
	}
	a.sync()
	assertConverged(t, a, b)
}

// A record waiting for a decision keeps its plain-English status through
// every later cycle, including the moment a new cycle starts.
func TestWaitingDecisionStaysInTheStatusWhileSyncing(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	var seen []StatusSnapshot
	b.engine.cfg.OnStatus = func(s StatusSnapshot) { seen = append(seen, s) }
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.sync()
	seen = nil
	b.sync()
	if len(seen) == 0 {
		t.Fatal("no status was published")
	}
	for _, s := range seen {
		if s.Conflicts == 1 && s.Message != ConflictsMessage(1) {
			t.Errorf("%s status with a waiting decision says %q, want %q", s.Phase, s.Message, ConflictsMessage(1))
		}
	}
}

// The incident shape: a device that is up to date edits a record, then an
// older app version uploads its stale whole copy holding the record's older
// value and a record of its own. The newer value stays on every device until
// someone decides; the older client's new record arrives; nothing is pushed
// over the newer edit.
func TestOlderClientStaleCopyNeverOverwritesNewerWork(t *testing.T) {
	server, a, b := twoDevices(t)
	staleJSON, _ := a.local.ExportRedactedJSON()
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Newer name") })
	a.sync()
	b.sync()
	stale := strings.Replace(string(staleJSON), `"categories": [`, `"categories": [{"id": "old-only", "name": "From the older app", "kind": "expense"},`, 1)
	if stale == string(staleJSON) {
		t.Fatal("setup: could not add a record to the stale copy")
	}
	server.appendRaw(t, ChangeBatch{Version: BatchFormatVersion, ChangeID: "stale", WorkspaceID: testScope.WorkspaceID, DeviceID: "old", Kind: BatchKindSnapshot, SnapshotJSON: json.RawMessage(stale)})
	before := batchesFrom(t, server, "a") + batchesFrom(t, server, "b")
	for _, d := range []*testDevice{a, b} {
		d.sync()
		d.assertInvariant()
		if acc, _, _ := d.local.db.GetAccount("acc-1"); acc.Name != "Newer name" {
			t.Fatalf("%s: the stale copy overwrote the newer name with %q", d.name, acc.Name)
		}
		held := d.held()
		if len(held) != 1 || held[0].ID != "acc-1" || held[0].Kind != syncconflict.KindEditEdit {
			t.Fatalf("%s: held = %+v, want the account's edit waiting for a decision", d.name, held)
		}
		if !strings.Contains(string(held[0].Theirs), "Checking") || !strings.Contains(strings.Join(held[0].ConflictingFields, ","), "name") {
			t.Fatalf("%s: the decision does not show the older value: theirs %s, fields %v", d.name, held[0].Theirs, held[0].ConflictingFields)
		}
		if !d.has("categories", "old-only") {
			t.Fatalf("%s: the older client's new record did not arrive", d.name)
		}
	}
	if got := batchesFrom(t, server, "a") + batchesFrom(t, server, "b"); got != before {
		t.Fatalf("the devices pushed %d batches while the stale copy waited for a decision", got-before)
	}
}
