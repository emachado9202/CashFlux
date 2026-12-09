// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"errors"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
)

// ErrSnapshotNotCurrent means a forced snapshot could not be published at the
// applied head (this device still has commits to push, or the head moved);
// the caller should sync and try again.
var ErrSnapshotNotCurrent = errors.New("syncengine: snapshot was not accepted at the current head")

// PublishSnapshot runs one sync cycle and then uploads a compacted snapshot of
// the server state at the head, regardless of the compaction interval. Callers
// use it when every device must be able to start from a snapshot sealed a new
// way (a workspace becoming shared, or a key rotation).
//
// The snapshot is built from the base copy, never from this device's data, so
// it can only ever restate what the log already holds. The server accepts a
// snapshot only beyond its latest one, so when the head has not moved since,
// the base copy is first appended as a whole-copy batch at the expected head;
// every device takes it as the server state, which it already holds.
func (e *Engine) PublishSnapshot(ctx context.Context) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if err := e.syncOnceLocked(ctx); err != nil {
		return err
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	if len(OutboxForScope(outbox, e.cfg.Scope)) > 0 {
		return ErrSnapshotNotCurrent
	}
	cursor, err := e.loadCursor()
	if err != nil {
		return err
	}
	if cursor.AppliedSeq > 0 && cursor.SnapshotSeq >= cursor.AppliedSeq {
		if err := e.appendBaseCopyLocked(ctx, &cursor); err != nil {
			return err
		}
	}
	if cursor.AppliedSeq <= 0 {
		return ErrSnapshotNotCurrent
	}
	return e.putBaseSnapshotLocked(ctx, &cursor)
}

// appendBaseCopyLocked appends the base copy as a whole-copy batch exactly at
// the applied head, moving the head by one without changing any record.
func (e *Engine) appendBaseCopyLocked(ctx context.Context, cursor *WorkspaceCursor) error {
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return err
	}
	if base == nil || base.Seq != cursor.AppliedSeq {
		return ErrSnapshotNotCurrent
	}
	dataset, err := store.RecordsDataset(base.Records)
	if err != nil {
		return err
	}
	batch := ChangeBatch{
		Version:      BatchFormatVersion,
		ChangeID:     e.nextID(),
		WorkspaceID:  e.cfg.Scope.WorkspaceID,
		DeviceID:     e.cfg.DeviceID,
		BaseSeq:      cursor.AppliedSeq,
		Kind:         BatchKindSnapshot,
		SnapshotJSON: dataset,
		CreatedAt:    e.cfg.Now(),
	}
	plain, err := batch.Encode()
	if err != nil {
		return err
	}
	enc, err := e.cipher.Encrypt(ctx, plain)
	if err != nil {
		return fmt.Errorf("encrypt workspace copy: %w", err)
	}
	resp, err := e.transport.AppendChanges(ctx, backendrpc.AppendChangesRequest{
		Workspace:    e.cfg.Scope.WorkspaceID,
		Changes:      []backendrpc.BlobChange{{ChangeID: batch.ChangeID, DeviceID: e.cfg.DeviceID, Blob: enc}},
		ExpectedHead: cursor.AppliedSeq,
		RequireHead:  true,
	})
	if err != nil {
		if isHeadMoved(err) {
			return ErrSnapshotNotCurrent
		}
		return fmt.Errorf("append workspace copy: %w", err)
	}
	if len(resp.Seqs) != 1 || resp.Seqs[0] != cursor.AppliedSeq+1 {
		return ErrSnapshotNotCurrent
	}
	cursor.rememberAck(batch.ChangeID)
	cursor.AppliedSeq, cursor.AppliedChangeID = resp.Seqs[0], batch.ChangeID
	cursor.ChangesSinceSnapshot++
	next := *base
	next.Seq = cursor.AppliedSeq
	all, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return err
	}
	return e.state.SaveSyncState(e.cfg.Scope, SyncState{Cursor: *cursor, Base: &next, Outbox: all, Conflicts: held})
}
