// SPDX-License-Identifier: MIT

package syncengine

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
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

// TestEmptiedServerIsNotReseededSilently pins M4: a server that comes back
// empty under a device that had synced is a rollback, not a first device.
// The device uploads nothing and holds its household for a decision.
func TestEmptiedServerIsNotReseededSilently(t *testing.T) {
	server, _, b := twoDevices(t)
	b.edit(func(db *store.SQLiteStore) error { return addCategory(db, "cat-unsent", "Not sent yet") })
	server.rollbackTo(testScope.WorkspaceID, 0)
	b.sync()
	if ids := server.logIDs(testScope.WorkspaceID); len(ids) != 0 {
		t.Fatalf("B reseeded the emptied server with %d batches", len(ids))
	}
	if len(b.outbox()) != 0 {
		t.Fatal("commits based on the lost history are still waiting to be sent")
	}
	if !b.has("categories", "cat-unsent") || !b.has("accounts", "acc-1") {
		t.Fatal("B's data was removed")
	}
	heldIDs := map[string]syncconflict.Kind{}
	for _, h := range b.held() {
		heldIDs[h.ID] = h.Kind
	}
	for _, id := range []string{"acc-1", "cat-1", "tx-1", "cat-unsent"} {
		if heldIDs[id] != syncconflict.KindEditDelete {
			t.Fatalf("%s held as %q, want an add-this decision; held=%v", id, heldIDs[id], heldIDs)
		}
	}
	b.sync()
	if ids := server.logIDs(testScope.WorkspaceID); len(ids) != 0 {
		t.Fatal("a second cycle uploaded what is waiting for a decision")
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
