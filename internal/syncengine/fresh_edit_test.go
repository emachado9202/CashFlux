// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/domain"
)

// A device that joined a shared workspace and edited it before its first
// copy arrived queues the edit; the first pull must not replace it with the
// server copy, whether or not the device counts as an established client.
func TestQueuedEditOnEmptyClientSurvivesFirstPull(t *testing.T) {
	for _, established := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "established"}[established], func(t *testing.T) {
			scope := conflictcheckpoint.Scope{ServerID: "server", AccountID: "account", WorkspaceID: "workspace"}
			server := newMemBlobSyncServer()
			remote := newSQLiteLocalAdapter(t)
			seedHousehold(t, remote.db)
			remoteEngine, err := New(Config{Scope: scope, DeviceID: "owner"}, server, &fakeCipher{}, remote, newMemStateStore())
			if err != nil {
				t.Fatal(err)
			}
			if err := remoteEngine.SyncOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			local := newSQLiteLocalAdapter(t)
			state := newMemStateStore()
			engine, err := New(Config{
				Scope: scope, DeviceID: "member",
				HasLocalDataset:  func() bool { return established },
				PreserveConflict: func(context.Context, StoredConflict, []byte) error { return errors.New("kept for review") },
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
			_ = engine.SyncOnce(context.Background())
			if _, ok, _ := local.db.GetTransaction("member-edit"); !ok {
				t.Fatal("the first pull erased an edit made before it")
			}
			if conflict, _ := state.LoadConflict(scope); conflict == nil {
				t.Fatal("the two copies were not kept for the person to settle")
			}
		})
	}
}
