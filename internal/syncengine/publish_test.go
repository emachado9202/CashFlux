// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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

// TestBaseCopyKeepsTheServersValuesNotThisDevicesSettings pins M2: a device
// shows incoming records with its own device-only parts, but its base copy
// and every snapshot it publishes carry the server's values.
func TestBaseCopyKeepsTheServersValuesNotThisDevicesSettings(t *testing.T) {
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
	b.edit(setPrefs("light", "device B"))
	b.sync()
	a.sync()
	a.edit(setPrefs("dark", "device A"))
	a.sync()
	b.sync()
	if got := b.rows()["settingskv/prefs"]; !strings.Contains(got, "device B") || !strings.Contains(got, "dark") {
		t.Fatalf("B shows %s, want its own device field with A's theme", got)
	}
	base, err := b.state.LoadBase(testScope)
	if err != nil || base == nil {
		t.Fatalf("load base: %v", err)
	}
	for _, r := range base.Records {
		if r.Table == "settingskv" && r.ID == "prefs" && strings.Contains(string(r.Value), "device B") {
			t.Fatalf("B's base copy carries its own device field: %s", r.Value)
		}
	}
	b.assertInvariant()
	// Reloading the engine and re-checking the whole store finds nothing to send.
	before := batchesFrom(t, server, "B")
	if err := b.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	b.sync()
	if got := batchesFrom(t, server, "B"); got != before {
		t.Fatalf("B sent %d batches for a difference only in its own device field", got-before)
	}
	ctx := context.Background()
	if err := b.engine.PublishSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	snap, _ := server.GetSnapshot(ctx, getSnapshotReq())
	plain, err := (&fakeCipher{}).Decrypt(ctx, snap.Blob)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "device B") {
		t.Fatal("B's published snapshot carries its own device field")
	}
}
