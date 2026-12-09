// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// recordingTransport keeps the client protocol of every request it sees.
type recordingTransport struct {
	Transport
	seen map[string]int
}

func (r *recordingTransport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	r.seen["append"] = req.ClientProtocol
	return r.Transport.AppendChanges(ctx, req)
}

func (r *recordingTransport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	r.seen["list"] = req.ClientProtocol
	return r.Transport.ListChanges(ctx, req)
}

func (r *recordingTransport) PutSnapshot(ctx context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error) {
	r.seen["snapshot"] = req.ClientProtocol
	return r.Transport.PutSnapshot(ctx, req)
}

// Every write and read the engine sends says it comes from a current client,
// so the server can refuse whole copies from older app versions.
func TestEngineMarksEveryRequestAsACurrentClient(t *testing.T) {
	rec := &recordingTransport{Transport: newMemBlobSyncServer(), seen: map[string]int{}}
	a := newDevice(t, rec, "A")
	seedHousehold(t, a.local.db)
	a.sync()
	if err := a.engine.PublishSnapshot(context.Background()); err != nil {
		t.Fatalf("PublishSnapshot: %v", err)
	}
	for _, call := range []string{"append", "list", "snapshot"} {
		if got := rec.seen[call]; got != backendrpc.ClientProtocolRecordSync {
			t.Errorf("%s sent client protocol %d, want %d", call, got, backendrpc.ClientProtocolRecordSync)
		}
	}
}
