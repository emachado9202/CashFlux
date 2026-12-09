// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
)

func TestPublishSnapshotCoversTheAppliedHead(t *testing.T) {
	server := newMemBlobSyncServer()
	a := newDevice(t, server, "A", func(c *Config) { c.SnapshotInterval = 1000 })
	seedHousehold(t, a.local.db)
	ctx := context.Background()

	if err := a.engine.PublishSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := server.GetSnapshot(ctx, getSnapshotReq())
	if !first.Found {
		t.Fatal("bootstrap left no snapshot")
	}
	// Publishing again at the same head appends the base copy to move the
	// head, then compacts there; nothing changes for any device.
	for i := 0; i < 2; i++ {
		if err := a.engine.PublishSnapshot(ctx); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
		got, _ := server.GetSnapshot(ctx, getSnapshotReq())
		if want := first.CoversSeq + int64(i+1); !got.Found || got.CoversSeq != want {
			t.Fatalf("publish %d: snapshot covers %d, want %d", i, got.CoversSeq, want)
		}
		a.assertInvariant()
	}
	b := newDevice(t, server, "B", fresh)
	b.sync()
	assertConverged(t, a, b)
}

func TestPublishSnapshotNeverIncludesHeldOrUnpushedWork(t *testing.T) {
	server, a, b := twoDevices(t)
	a.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From A") })
	a.sync()
	b.edit(func(db *store.SQLiteStore) error { return renameAccount(db, "acc-1", "From B") })
	b.sync()
	if len(b.held()) != 1 {
		t.Fatal("setup: no conflict")
	}
	if err := b.engine.PublishSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := newDevice(t, server, "C", fresh)
	c.sync()
	acc, _, _ := c.local.db.GetAccount("acc-1")
	if acc.Name != "From A" {
		t.Fatalf("the snapshot carried B's undecided version: %q", acc.Name)
	}
}

func getSnapshotReq() backendrpc.GetSnapshotRequest {
	return backendrpc.GetSnapshotRequest{Workspace: testScope.WorkspaceID}
}
