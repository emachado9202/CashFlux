// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// rollbackTo restores the server's log to how it was at seq, as a backup
// restore would: later changes and snapshots are gone.
func (s *memBlobSyncServer) rollbackTo(ws string, seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.changes[ws][:0:0]
	for _, ch := range s.changes[ws] {
		if ch.Seq <= seq {
			kept = append(kept, ch)
			continue
		}
		delete(s.byChangeID[ws], ch.ChangeID)
	}
	s.changes[ws] = kept
	s.head[ws] = seq
	if s.snapshots[ws].CoversSeq > seq {
		delete(s.snapshots, ws)
	}
}

func (s *memBlobSyncServer) logIDs(ws string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, ch := range s.changes[ws] {
		out = append(out, ch.ChangeID)
	}
	return out
}

func TestLogRolledBack(t *testing.T) {
	cases := []struct {
		name   string
		cursor WorkspaceCursor
		page   backendrpc.ListChangesResponse
		want   bool
	}{
		{"never synced", WorkspaceCursor{}, backendrpc.ListChangesResponse{Head: 0}, false},
		{"in step", WorkspaceCursor{AppliedSeq: 5, AppliedChangeID: "c5"}, backendrpc.ListChangesResponse{Head: 7, SinceChangeID: "c5"}, false},
		{"emptied server", WorkspaceCursor{AppliedSeq: 5, AppliedChangeID: "c5"}, backendrpc.ListChangesResponse{Head: 0}, true},
		{"head behind", WorkspaceCursor{AppliedSeq: 5}, backendrpc.ListChangesResponse{Head: 3}, true},
		{"sequence reused", WorkspaceCursor{AppliedSeq: 5, AppliedChangeID: "c5"}, backendrpc.ListChangesResponse{Head: 6, SinceChangeID: "other"}, true},
		{"change pruned by a snapshot", WorkspaceCursor{AppliedSeq: 5, AppliedChangeID: "c5"}, backendrpc.ListChangesResponse{Head: 9}, false},
		{"applied from a snapshot", WorkspaceCursor{AppliedSeq: 5}, backendrpc.ListChangesResponse{Head: 9, SinceChangeID: "c5"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := LogRolledBack(tc.cursor, tc.page); got != tc.want {
				t.Fatalf("LogRolledBack = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestServerThatLostItsHistoryAsksOneQuestion pins M4 and the follow-up: a
// server that comes back holding less than a device synced (emptied, or
// restored to an earlier point with nothing written since) is one decision,
// not one per record. Until the person answers, nothing is sent and nothing
// on the device changes; "yes" sends everything through the normal path.
func TestServerThatLostItsHistoryAsksOneQuestion(t *testing.T) {
	for _, tc := range []struct {
		name string
		to   func(server *memBlobSyncServer) int64
	}{
		{name: "emptied server", to: func(*memBlobSyncServer) int64 { return 0 }},
		{name: "server restored to an earlier point", to: func(s *memBlobSyncServer) int64 { return 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, a, b := twoDevices(t)
			a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Renamed before the loss") })
			a.sync()
			b.sync()
			b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-unsent", "Not sent yet") })
			restored := tc.to(server)
			server.rollbackTo(testScope.WorkspaceID, restored)
			logBefore := len(server.logIDs(testScope.WorkspaceID))
			for i := 0; i < 2; i++ {
				err := b.engine.SyncOnce(context.Background())
				if !errors.Is(err, ErrServerHistoryLost) {
					t.Fatalf("cycle %d: err = %v, want ErrServerHistoryLost", i, err)
				}
			}
			st := b.engine.Status()
			if !st.HistoryLost || st.Message != ServerHistoryLostQuestion {
				t.Fatalf("status = %+v, want the one question", st)
			}
			if got := len(server.logIDs(testScope.WorkspaceID)); got != logBefore {
				t.Fatalf("B sent %d batches before the person answered", got-logBefore)
			}
			if len(b.held()) != 0 {
				t.Fatalf("B held %d records instead of asking once", len(b.held()))
			}
			if acc, _, _ := b.local.db.GetAccount("acc-1"); acc.Name != "Renamed before the loss" || !b.has("categories", "cat-unsent") {
				t.Fatal("B's data changed before the person answered")
			}
			if err := b.engine.UploadAfterLostHistory(context.Background()); err != nil {
				t.Fatalf("UploadAfterLostHistory: %v", err)
			}
			if st := b.engine.Status(); st.HistoryLost || st.Phase != syncstate.PhaseSynced {
				t.Fatalf("after yes, status = %+v", st)
			}
			if len(b.held()) != 0 || len(b.outbox()) != 0 {
				t.Fatalf("after yes: held %d, unsent %d", len(b.held()), len(b.outbox()))
			}
			d := newDevice(t, server, "D", fresh)
			d.sync()
			if acc, _, _ := d.local.db.GetAccount("acc-1"); acc.Name != "Renamed before the loss" || !d.has("categories", "cat-unsent") || !d.has("transactions", "tx-1") {
				t.Fatal("a new device did not get everything B uploaded")
			}
		})
	}
}

// TestRestoredServerWithReusedSequencesIsDetected pins H3: the server is
// restored to an earlier point and another device writes again, so the log
// is as long as before but holds different changes. The device notices,
// never pushes its old base or unsent commits, and holds what differs.
func TestRestoredServerWithReusedSequencesIsDetected(t *testing.T) {
	server, a, b := twoDevices(t)
	restorePoint := server.head[testScope.WorkspaceID]
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Lost in the restore") })
	a.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-lost", "Lost in the restore") })
	a.sync()
	b.sync()
	server.rollbackTo(testScope.WorkspaceID, restorePoint)
	// A fresh device writes after the restore, reusing the sequences.
	c := newDevice(t, server, "C", fresh)
	c.sync()
	c.edit(func(db *store.SQLiteStore) error { return renameCategory(db, "cat-1", "After the restore") })
	c.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-c", "Made after the restore") })
	c.sync()
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-b-unsent", "Unsent on B") })
	before := batchesFrom(t, server, "B")
	b.sync()
	if got := batchesFrom(t, server, "B"); got != before {
		t.Fatalf("B pushed %d batches onto a history it never saw", got-before)
	}
	held := map[string]*HeldConflict{}
	for _, h := range b.held() {
		h := h
		held[h.Table+"/"+h.ID] = &h
	}
	for _, key := range []string{"accounts/acc-1", "categories/cat-lost", "categories/cat-b-unsent", "categories/cat-1", "categories/cat-c"} {
		if held[key] == nil {
			t.Fatalf("%s is not held; held=%v", key, keysOf(held))
		}
	}
	if b.has("categories", "cat-c") || !b.has("categories", "cat-lost") {
		t.Fatal("B's view changed before a decision")
	}
	if err := b.engine.Resolve(t.Context(), []syncconflict.Resolution{
		{Table: "categories", ID: "cat-lost", Choice: syncconflict.ChoiceOurs},
		{Table: "categories", ID: "cat-c", Choice: syncconflict.ChoiceTheirs},
	}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	c.sync()
	if !c.has("categories", "cat-lost") || !b.has("categories", "cat-c") {
		t.Fatal("decisions after the restore did not reach the other device")
	}
}

func keysOf(m map[string]*HeldConflict) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// After "yes", a record only the restored server holds (this device deleted
// it, unsent, before the loss) is held for a decision, never deleted.
func TestUploadAfterLostHistoryHoldsWhatOnlyTheServerHas(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "Renamed before the loss") })
	a.sync()
	b.sync()
	b.edit(func(db *store.SQLiteStore) error {
		_, err := db.DeleteCategory("cat-1")
		return err
	})
	server.rollbackTo(testScope.WorkspaceID, 1)
	if err := b.engine.SyncOnce(context.Background()); !errors.Is(err, ErrServerHistoryLost) {
		t.Fatalf("err = %v, want ErrServerHistoryLost", err)
	}
	deletesBefore := len(deletesFrom(t, server, "B"))
	if err := b.engine.UploadAfterLostHistory(context.Background()); err != nil {
		t.Fatalf("UploadAfterLostHistory: %v", err)
	}
	if got := len(deletesFrom(t, server, "B")); got != deletesBefore {
		t.Fatalf("B sent %d deletions after the loss", got-deletesBefore)
	}
	if held := b.held(); len(held) != 1 || held[0].ID != "cat-1" {
		t.Fatalf("held = %+v, want cat-1 held for a decision", held)
	}
	d := newDevice(t, server, "d", fresh)
	d.sync()
	if !d.has("categories", "cat-1") {
		t.Fatal("the server lost cat-1")
	}
	if acc, _, _ := d.local.db.GetAccount("acc-1"); acc.Name != "Renamed before the loss" {
		t.Fatalf("B's edit was not uploaded: %q", acc.Name)
	}
}

// deletedTransport answers as the server does once a workspace's copy was deleted.
type deletedTransport struct {
	*memBlobSyncServer
	deleted bool
}

func (d *deletedTransport) refusal() error {
	if d.deleted {
		return errors.New("rpc error: code = FailedPrecondition desc = workspace has been deleted")
	}
	return nil
}

func (d *deletedTransport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	if err := d.refusal(); err != nil {
		return backendrpc.ListChangesResponse{}, err
	}
	return d.memBlobSyncServer.ListChanges(ctx, req)
}

func (d *deletedTransport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	if err := d.refusal(); err != nil {
		return backendrpc.AppendChangesResponse{}, err
	}
	return d.memBlobSyncServer.AppendChanges(ctx, req)
}

// Another device deleted the server copy: this one keeps its data and its
// unsent work, sends nothing, explains itself and does not try again.
func TestDeletedServerCopyLeavesTheOtherDeviceItsData(t *testing.T) {
	server := &deletedTransport{memBlobSyncServer: newMemBlobSyncServer()}
	b := newDevice(t, server, "b")
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-sent", "Sent") })
	b.sync()
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-unsent", "Not sent yet") })
	before, err := b.local.Records()
	if err != nil {
		t.Fatal(err)
	}
	pending := len(b.state.outbox)
	appends := server.appends
	server.deleted = true
	for i := 0; i < 2; i++ {
		if err := b.engine.SyncOnce(context.Background()); err == nil {
			t.Fatal("sync reported success for a deleted server copy")
		}
	}
	after, err := b.local.Records()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || len(b.state.outbox) < pending || server.appends != appends {
		t.Fatalf("records %d -> %d, queue %d -> %d, appends %d -> %d", len(before), len(after), pending, len(b.state.outbox), appends, server.appends)
	}
	if st := b.engine.Status(); st.Message != WorkspaceDeletedMessage || !st.NextRetryAt.IsZero() {
		t.Fatalf("status = %+v, want the plain message and no retry", st)
	}
}
