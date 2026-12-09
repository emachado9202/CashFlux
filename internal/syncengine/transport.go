// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// currentClientTransport marks every request the engine sends as coming from
// a current client (backendrpc.ClientProtocolRecordSync). A server refuses
// whole-copy writes without the marker on a workspace a current client has
// written to, so an older app version cannot overwrite it.
type currentClientTransport struct {
	Transport
}

func (t currentClientTransport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	req.ClientProtocol = backendrpc.ClientProtocolRecordSync
	return t.Transport.AppendChanges(ctx, req)
}

func (t currentClientTransport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	req.ClientProtocol = backendrpc.ClientProtocolRecordSync
	return t.Transport.ListChanges(ctx, req)
}

func (t currentClientTransport) PutSnapshot(ctx context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error) {
	req.ClientProtocol = backendrpc.ClientProtocolRecordSync
	return t.Transport.PutSnapshot(ctx, req)
}
