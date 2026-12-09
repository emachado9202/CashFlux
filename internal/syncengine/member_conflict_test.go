// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"testing"

	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// A member who edits a shared household before its first copy arrives meets
// a conflict on the first sync. Once the member's device can save its
// conflict copies, the member keeps syncing: the copies are kept, the sync
// settles, and both people end up with the household plus the member's edit
// (publishing the member's copy as it was would delete the household).
func TestMemberEditBeforeFirstCopyKeepsSyncing(t *testing.T) {
	const joined = true
	scope := conflictcheckpoint.Scope{ServerID: "server", AccountID: "member", WorkspaceID: "workspace"}
	server := newMemBlobSyncServer()
	owner := newSQLiteLocalAdapter(t)
	seedHousehold(t, owner.db)
	ownerEngine, err := New(Config{Scope: conflictcheckpoint.Scope{ServerID: "server", AccountID: "owner", WorkspaceID: "workspace"}, DeviceID: "owner"}, server, &fakeCipher{}, owner, newMemStateStore())
	if err != nil {
		t.Fatal(err)
	}
	if err := ownerEngine.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	local := newSQLiteLocalAdapter(t)
	state := newMemStateStore()
	var preserved [][]byte
	engine, err := New(Config{
		Scope: scope, DeviceID: "member",
		HasLocalDataset: func() bool { return true },
		JoinedWorkspace: func() bool { return joined },
		PreserveConflict: func(_ context.Context, c StoredConflict, localJSON []byte) error {
			preserved = append(preserved, append([]byte(nil), localJSON...), append([]byte(nil), c.ServerJSON...))
			return nil
		},
	}, server, &fakeCipher{}, local, state)
	if err != nil {
		t.Fatal(err)
	}
	changes := captureDelta(t, local.db, func() {
		if err := local.db.PutTransaction(domain.Transaction{ID: "member-edit", Desc: "Made before the first copy arrived"}); err != nil {
			t.Fatal(err)
		}
	})
	if err := engine.EnqueueRecords("member-edit", changes); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3 && engine.Status().Phase != syncstate.PhaseSynced; i++ {
		_ = engine.SyncOnce(context.Background())
	}
	if phase := engine.Status().Phase; phase != syncstate.PhaseSynced {
		t.Fatalf("member sync phase = %q (%s), want synced", phase, engine.Status().Message)
	}
	if len(preserved) == 0 {
		t.Fatal("the member's conflict copies were not kept")
	}
	if _, ok, _ := local.db.GetTransaction("member-edit"); !ok {
		t.Fatal("the member's edit was lost")
	}
	if err := ownerEngine.SyncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := owner.db.GetTransaction("tx-1"); !ok {
		t.Fatal("the owner's household was replaced by the member's nearly empty copy")
	}
	if _, ok, _ := owner.db.GetTransaction("member-edit"); !ok {
		t.Fatal("the member's edit did not reach the owner")
	}
	if _, ok, _ := local.db.GetTransaction("tx-1"); !ok {
		t.Fatal("the member did not receive the household")
	}
}
