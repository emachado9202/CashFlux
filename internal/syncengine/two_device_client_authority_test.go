// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// appDevice builds an engine configured the way the web client configures it:
// client-authoritative conflict protection is on, and the device counts as an
// established client once it has committed a dataset.
type appDevice struct {
	engine    *Engine
	local     *sqliteLocalAdapter
	state     *memStateStore
	preserved int
	hasData   bool
	// resaveAfterApply models the web client, which saves its whole copy again
	// after taking remote data and queues that save for upload.
	resaveAfterApply bool
	resaves          int
}

func newAppDevice(t *testing.T, srv *memBlobSyncServer, scope conflictcheckpoint.Scope, id string, now time.Time, seed bool) *appDevice {
	t.Helper()
	d := &appDevice{local: newSQLiteLocalAdapter(t), state: newMemStateStore(), hasData: seed}
	if seed {
		seedHousehold(t, d.local.db)
	}
	engine, err := New(Config{
		Scope:            scope,
		DeviceID:         id,
		Now:              func() time.Time { return now },
		HasLocalDataset:  func() bool { return d.hasData },
		PreserveConflict: func(context.Context, StoredConflict, []byte) error { d.preserved++; return nil },
	}, srv, &fakeCipher{}, d.local, d.state)
	if err != nil {
		t.Fatal(err)
	}
	d.engine = engine
	return d
}

func (d *appDevice) sync(t *testing.T, label string) {
	t.Helper()
	applied := d.local.snapshotCount + d.local.liveApplyCount
	if err := d.engine.SyncOnce(context.Background()); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	d.hasData = true
	if d.resaveAfterApply && d.local.snapshotCount+d.local.liveApplyCount > applied {
		copyJSON, err := d.local.ExportRedactedJSON()
		if err != nil {
			t.Fatal(err)
		}
		d.resaves++
		if err := d.engine.EnqueueSnapshot(fmt.Sprintf("%s-resave-%d", d.engine.cfg.DeviceID, d.resaves), copyJSON); err != nil {
			t.Fatal(err)
		}
		if err := d.engine.SyncOnce(context.Background()); err != nil {
			t.Fatalf("%s (upload resave): %v", label, err)
		}
	}
	if phase := d.engine.Status().Phase; phase != syncstate.PhaseSynced {
		t.Fatalf("%s: phase = %q (%s), want synced", label, phase, d.engine.Status().Message)
	}
}

func (d *appDevice) addTransaction(t *testing.T, changeID, txID, payee string, now time.Time) {
	t.Helper()
	changes := captureDelta(t, d.local.db, func() {
		if err := d.local.db.PutTransaction(domain.Transaction{
			ID: txID, AccountID: "acc-1", CategoryID: "cat-1",
			Date: now, Amount: money.New(-1000, "USD"), Payee: payee, Desc: payee,
		}); err != nil {
			t.Fatal(err)
		}
	})
	if err := d.engine.EnqueueRecords(changeID, changes); err != nil {
		t.Fatal(err)
	}
}

func (d *appDevice) hasTransaction(t *testing.T, txID string) bool {
	t.Helper()
	_, ok, err := d.local.db.GetTransaction(txID)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestEstablishedClientsExchangeEditsWithoutConflicts covers a PC and a phone
// that are both signed in: each edit made on one device must reach the other,
// with no conflict checkpoint and no device republishing its stale copy over
// the other's edit.
func TestEstablishedClientsExchangeEditsWithoutConflicts(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.sync(t, "phone bootstrap")

	pc.addTransaction(t, "pc-1", "tx-pc", "Made on PC", now)
	pc.sync(t, "pc pushes its edit")
	phone.sync(t, "phone pulls the PC edit")
	if !phone.hasTransaction(t, "tx-pc") {
		t.Fatal("phone does not have the PC's edit")
	}

	phone.addTransaction(t, "phone-1", "tx-phone", "Made on phone", now)
	phone.sync(t, "phone pushes its edit")
	pc.sync(t, "pc pulls the phone edit")
	if !pc.hasTransaction(t, "tx-phone") {
		t.Fatal("pc does not have the phone's edit")
	}

	// Both edit different records before either syncs: both edits survive.
	pc.addTransaction(t, "pc-2", "tx-pc-2", "Second PC edit", now)
	phone.addTransaction(t, "phone-2", "tx-phone-2", "Second phone edit", now)
	pc.sync(t, "pc pushes second edit")
	phone.sync(t, "phone merges and pushes second edit")
	pc.sync(t, "pc pulls phone's second edit")

	for name, d := range map[string]*appDevice{"pc": pc, "phone": phone} {
		for _, id := range []string{"tx-1", "tx-pc", "tx-phone", "tx-pc-2", "tx-phone-2"} {
			if !d.hasTransaction(t, id) {
				t.Errorf("%s is missing %s", name, id)
			}
		}
		if d.preserved != 0 {
			t.Errorf("%s preserved %d conflict copies, want 0", name, d.preserved)
		}
		if conflict, _ := d.state.LoadConflict(scope); conflict != nil {
			t.Errorf("%s has an open conflict", name)
		}
	}
}

// TestEstablishedClientsSettleSameRecordEdits checks the case that cannot be
// merged: both devices changed the same transaction. The second device to sync
// keeps its own edit after preserving both copies, the other device then takes
// that result, and the devices stop rewriting the server.
func TestEstablishedClientsSettleSameRecordEdits(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.sync(t, "phone bootstrap")

	pc.addTransaction(t, "pc-edit", "tx-1", "PC version", now)
	phone.addTransaction(t, "phone-edit", "tx-1", "Phone version", now)
	pc.sync(t, "pc pushes its version")
	phone.sync(t, "phone keeps its version")
	if phone.preserved == 0 {
		t.Fatal("phone published its copy without preserving the PC's")
	}
	pc.sync(t, "pc takes the settled copy")
	head := srv.head[scope.WorkspaceID]
	for i := 0; i < 3; i++ {
		pc.sync(t, "pc idle")
		phone.sync(t, "phone idle")
	}
	if after := srv.head[scope.WorkspaceID]; after != head {
		t.Fatalf("devices kept republishing: head %d -> %d", head, after)
	}
	for name, d := range map[string]*appDevice{"pc": pc, "phone": phone} {
		row, _, err := d.local.db.GetTransaction("tx-1")
		if err != nil {
			t.Fatal(err)
		}
		if row.Payee != "Phone version" {
			t.Errorf("%s has %q, want the settled phone version", name, row.Payee)
		}
	}
}

// TestUnqueuedLocalEditKeepsClientProtection covers a local change that never
// reached the outbox. The client no longer matches what it last synced, so a
// remote edit must not replace it silently: both copies are preserved first.
func TestUnqueuedLocalEditKeepsClientProtection(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.sync(t, "phone bootstrap")

	if err := phone.local.db.PutTransaction(domain.Transaction{
		ID: "tx-unqueued", AccountID: "acc-1", CategoryID: "cat-1",
		Date: now, Amount: money.New(-700, "USD"), Payee: "Not queued", Desc: "Not queued",
	}); err != nil {
		t.Fatal(err)
	}
	pc.addTransaction(t, "pc-1", "tx-pc", "Made on PC", now)
	pc.sync(t, "pc pushes its edit")
	_ = phone.engine.SyncOnce(context.Background())

	if phone.preserved == 0 {
		t.Fatal("phone applied a remote edit over an unqueued local change without preserving copies")
	}
	if !phone.hasTransaction(t, "tx-unqueued") {
		t.Fatal("phone lost its unqueued local change")
	}
}

// TestForgottenBaselineCarriesUnqueuedEditToOtherDevice covers an edit made
// while pushes were blocked, followed by a normal queued edit. The unqueued
// edit must still reach the other device instead of being absorbed into the
// baseline when the queued edit drains.
func TestForgottenBaselineCarriesUnqueuedEditToOtherDevice(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.sync(t, "phone bootstrap")

	if err := phone.local.db.PutTransaction(domain.Transaction{
		ID: "tx-unqueued", AccountID: "acc-1", CategoryID: "cat-1",
		Date: now, Amount: money.New(-700, "USD"), Payee: "Not queued", Desc: "Not queued",
	}); err != nil {
		t.Fatal(err)
	}
	if err := phone.engine.ForgetSyncBaseline(); err != nil {
		t.Fatal(err)
	}
	phone.addTransaction(t, "phone-1", "tx-phone", "Queued on phone", now)
	phone.sync(t, "phone pushes its queued edit")
	pc.addTransaction(t, "pc-1", "tx-pc", "Made on PC", now)
	pc.sync(t, "pc pushes its edit")
	phone.sync(t, "phone republishes its whole copy")
	pc.sync(t, "pc takes the phone copy")

	for _, id := range []string{"tx-unqueued", "tx-phone"} {
		if !pc.hasTransaction(t, id) {
			t.Errorf("pc is missing %s", id)
		}
	}
	if phone.preserved == 0 {
		t.Error("phone replaced the server copy without preserving it")
	}
}

// TestResavedCopiesDoNotBounceBetweenDevices covers the web client saving its
// whole copy again after it takes remote data, and uploading that save. The
// other device already holds that data, so it must acknowledge the upload
// rather than apply it and upload its own save in turn: otherwise the two
// devices send each other the same copy forever.
func TestResavedCopiesDoNotBounceBetweenDevices(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.resaveAfterApply = true
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.resaveAfterApply = true
	phone.sync(t, "phone bootstrap")
	pc.sync(t, "pc takes the phone's resave")

	pc.addTransaction(t, "pc-1", "tx-pc", "Made on PC", now)
	pc.sync(t, "pc pushes its edit")
	phone.sync(t, "phone pulls the PC edit and resaves")
	pc.sync(t, "pc sees the phone's resave")
	phone.sync(t, "phone settles")

	head := srv.head[scope.WorkspaceID]
	for i := 0; i < 3; i++ {
		pc.sync(t, "pc idle")
		phone.sync(t, "phone idle")
	}
	if after := srv.head[scope.WorkspaceID]; after != head {
		t.Fatalf("devices kept uploading the same copy: head %d -> %d", head, after)
	}
	for name, d := range map[string]*appDevice{"pc": pc, "phone": phone} {
		if !d.hasTransaction(t, "tx-pc") {
			t.Errorf("%s is missing the PC edit", name)
		}
		if d.preserved != 0 {
			t.Errorf("%s preserved %d conflict copies, want 0", name, d.preserved)
		}
		if conflict, _ := d.state.LoadConflict(scope); conflict != nil {
			t.Errorf("%s has an open conflict", name)
		}
	}
}

// TestQueuedEditCrossesAResavedCopy covers an edit queued on one device while
// the other device uploads its save of the first device's earlier edit. That
// copy holds only what the first device last synced, so its queued edit must
// go out on top of it: no saved conflict copies, no whole-copy republish, and
// no "another device keeps changing the server copy" pause on a later edit.
func TestQueuedEditCrossesAResavedCopy(t *testing.T) {
	srv := newMemBlobSyncServer()
	scope := conflictcheckpoint.Scope{ServerID: "srv-1", AccountID: "acct-1", WorkspaceID: "ws-default"}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	pc := newAppDevice(t, srv, scope, "pc", now, true)
	pc.resaveAfterApply = true
	pc.sync(t, "pc first sync")
	phone := newAppDevice(t, srv, scope, "phone", now, false)
	phone.resaveAfterApply = true
	phone.sync(t, "phone bootstrap")
	pc.sync(t, "pc sees the phone's resave")

	pc.addTransaction(t, "pc-1", "tx-pc", "First PC edit", now)
	pc.sync(t, "pc pushes its first edit")
	phone.sync(t, "phone takes the edit and uploads its save")
	pc.addTransaction(t, "pc-2", "tx-pc-2", "Second PC edit", now)
	pc.sync(t, "pc pushes its second edit across the phone's save")
	phone.sync(t, "phone takes the second edit")
	phone.addTransaction(t, "phone-1", "tx-phone", "Phone edit", now)
	phone.sync(t, "phone pushes its edit")
	pc.sync(t, "pc takes the phone edit")

	head := srv.head[scope.WorkspaceID]
	for i := 0; i < 3; i++ {
		pc.sync(t, "pc idle")
		phone.sync(t, "phone idle")
	}
	if after := srv.head[scope.WorkspaceID]; after != head {
		t.Fatalf("devices kept uploading: head %d -> %d", head, after)
	}
	for name, d := range map[string]*appDevice{"pc": pc, "phone": phone} {
		for _, id := range []string{"tx-pc", "tx-pc-2", "tx-phone"} {
			if !d.hasTransaction(t, id) {
				t.Errorf("%s is missing %s", name, id)
			}
		}
		if d.preserved != 0 {
			t.Errorf("%s preserved %d conflict copies, want 0", name, d.preserved)
		}
	}
}
