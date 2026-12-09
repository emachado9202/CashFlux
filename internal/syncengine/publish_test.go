// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
)

func TestPublishSnapshotCoversTheAppliedHead(t *testing.T) {
	scope := conflictcheckpoint.Scope{ServerID: "server", AccountID: "account", WorkspaceID: "workspace"}
	server := newMemBlobSyncServer()
	state, local := newMemStateStore(), newSQLiteLocalAdapter(t)
	engine, err := New(Config{Scope: scope, DeviceID: "device", SnapshotInterval: 1000}, server, &fakeCipher{}, local, state)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// The first cycle bootstraps the workspace and compacts it at its head.
	if err := engine.PublishSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := server.GetSnapshot(ctx, getSnapshotReq(scope))
	if !first.Found {
		t.Fatal("bootstrap left no snapshot")
	}

	snap, err := local.ExportRedactedJSON()
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"c1", "c2"} {
		if err := engine.EnqueueSnapshot(id, snap); err != nil {
			t.Fatal(err)
		}
		if err := engine.PublishSnapshot(ctx); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
		got, _ := server.GetSnapshot(ctx, getSnapshotReq(scope))
		if want := first.CoversSeq + int64(i+1); !got.Found || got.CoversSeq != want {
			t.Fatalf("publish %d: snapshot covers %d, want %d", i, got.CoversSeq, want)
		}
	}
	// Publishing again without a new change is already current.
	if err := engine.PublishSnapshot(ctx); err != nil {
		t.Fatalf("republish at the same head: %v", err)
	}
}

func getSnapshotReq(scope conflictcheckpoint.Scope) backendrpc.GetSnapshotRequest {
	return backendrpc.GetSnapshotRequest{Workspace: scope.WorkspaceID}
}
