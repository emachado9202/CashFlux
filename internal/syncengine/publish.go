// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"errors"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
)

// ErrSnapshotNotCurrent means a forced snapshot could not be published at the
// applied head (the server holds a snapshot at or beyond it, or the head
// moved); the caller should sync and try again.
var ErrSnapshotNotCurrent = errors.New("syncengine: snapshot was not accepted at the current head")

// PublishSnapshot runs one sync cycle and then uploads a compacted snapshot
// covering the applied head, regardless of the compaction interval. Callers
// use it when every device must be able to start from a snapshot sealed a new
// way (a workspace becoming shared, or a key rotation). The server only
// accepts a snapshot newer than its latest one, so callers append a change
// first when the head has not moved since the last snapshot.
func (e *Engine) PublishSnapshot(ctx context.Context) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if err := e.syncOnceLocked(ctx); err != nil {
		return err
	}
	if conflict, err := e.state.LoadConflict(e.cfg.Scope); err != nil {
		return err
	} else if conflict != nil && conflict.Checkpoint.State == conflictcheckpoint.StateKept {
		return errors.New("syncengine: resolve the sync conflict before publishing a snapshot")
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	if len(OutboxForScope(outbox, e.cfg.Scope)) > 0 {
		return ErrSnapshotNotCurrent
	}
	cursor, err := e.state.LoadCursor(e.cfg.Scope)
	if err != nil {
		return err
	}
	if cursor.AppliedSeq <= 0 {
		return ErrSnapshotNotCurrent
	}
	if cursor.SnapshotSeq >= cursor.AppliedSeq {
		// This cycle's own compaction already covered the head.
		return nil
	}
	localJSON, err := e.local.ExportRedactedJSON()
	if err != nil {
		return err
	}
	enc, err := e.cipher.Encrypt(ctx, localJSON)
	if err != nil {
		return err
	}
	resp, err := e.transport.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{
		Workspace: e.cfg.Scope.WorkspaceID,
		CoversSeq: cursor.AppliedSeq,
		Blob:      enc,
	})
	if err != nil {
		return err
	}
	if !resp.Accepted {
		return ErrSnapshotNotCurrent
	}
	cursor.SnapshotSeq = cursor.AppliedSeq
	cursor.ChangesSinceSnapshot = 0
	cursor.LastSyncedHash = HashBytes(localJSON)
	return e.state.SaveCursor(cursor)
}
