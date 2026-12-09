// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncmerge"
)

// ensureBaseLocked makes sure this device has a base copy before it pulls.
// A device gets one in one of four ways (docs/GIT_LIKE_SYNC.md, Migration and
// rule 8), and in none of them is anything it holds uploaded as a whole:
//
//   - clean upgrade: the device synced with the whole-copy engine and its data
//     is exactly what it last synced plus its queued commits, so that data,
//     minus the queued commits, is the base at its applied sequence;
//   - first device: the server is empty, so every local record becomes a
//     create commit on an empty base;
//   - fresh device: it holds nothing of its own, so it takes the server copy;
//   - joined device (a member's first sync of a shared workspace): it clones
//     the server copy and replays only its queued commits on top;
//   - otherwise (a dirty or unknown upgrade, or a device with data of its own
//     joining an existing workspace): the server copy becomes the base, and
//     the device's differences are merged in record by record. With no
//     trusted ancestor a difference never deletes anything: a record only the
//     server has is taken, one only this device has is offered as a create,
//     and one both have with different content is held for a decision.
//
// It returns the server head when it had to read it, else the applied seq.
func (e *Engine) ensureBaseLocked(ctx context.Context, cursor *WorkspaceCursor) (int64, error) {
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return 0, err
	}
	if base != nil && base.Seq == cursor.AppliedSeq {
		return cursor.AppliedSeq, nil
	}
	if base != nil {
		e.cfg.Logger.Warn("v2 base copy does not match the sync cursor; rebuilding it from the server", "workspace", e.cfg.Scope.WorkspaceID, "base", base.Seq, "cursor", cursor.AppliedSeq)
	}
	legacy, err := e.state.LoadLegacyConflict(e.cfg.Scope)
	if err != nil {
		e.cfg.Logger.Warn("v2 older conflict copy unreadable; treating this device's data as unverified", "workspace", e.cfg.Scope.WorkspaceID, "err", err)
		legacy = &StoredConflict{}
	}
	all, err := e.state.LoadOutbox()
	if err != nil {
		return 0, err
	}
	scoped := OutboxForScope(all, e.cfg.Scope)
	var records []OutboxEntry
	hadWholeCopy := false
	for _, entry := range scoped {
		if entry.Kind == BatchKindRecords {
			records = append(records, entry)
		} else {
			hadWholeCopy = true
		}
	}
	if base == nil && legacy == nil && !hadWholeCopy && cursor.AppliedSeq > 0 && cursor.LastSyncedHash != "" {
		clean, ok, err := e.cleanUpgradeBase(records, cursor.LastSyncedHash)
		if err != nil {
			return 0, err
		}
		if ok {
			e.cfg.Logger.Info("v2 upgraded to git-like sync from a clean copy", "workspace", e.cfg.Scope.WorkspaceID, "seq", cursor.AppliedSeq)
			clean.Seq = cursor.AppliedSeq
			return cursor.AppliedSeq, e.state.SaveSyncState(e.cfg.Scope, SyncState{
				Cursor: *cursor,
				Base:   clean,
				Outbox: replaceScopeOutbox(all, e.cfg.Scope, records),
			})
		}
	}

	server, head, err := e.serverStateLocked(ctx)
	if err != nil {
		return 0, err
	}
	actual, err := e.local.Records()
	if err != nil {
		return 0, fmt.Errorf("read this device's data: %w", err)
	}
	w := e.newWorksetLocked(nil, nil, nil)
	w.baseSeq = head
	switch {
	case head == 0:
		e.cfg.Logger.Info("v2 first device: offering every record as a commit", "workspace", e.cfg.Scope.WorkspaceID, "records", len(actual))
		w.captureUntracked(actual)
	case cursor.AppliedSeq == 0 && len(records) == 0 && legacy == nil && !hadWholeCopy && (e.cfg.HasLocalDataset == nil || !e.cfg.HasLocalDataset()):
		e.cfg.Logger.Info("v2 fresh device: taking the server copy", "workspace", e.cfg.Scope.WorkspaceID, "records", len(server))
		dataset, err := store.RecordsDataset(server)
		if err != nil {
			return 0, err
		}
		if err := e.local.ApplyRemoteSnapshot(dataset); err != nil {
			return 0, fmt.Errorf("apply the server copy: %w", err)
		}
		// The applied copy is the server copy as this device stores it: with
		// its own preferences and the rows loading adds. That is the base, so
		// none of those differences is ever pushed as an edit.
		applied, err := e.local.Records()
		if err != nil {
			return 0, fmt.Errorf("read the applied server copy: %w", err)
		}
		if err := e.adoptServerState(w, applied, nil, nil, adoptBaseOnly); err != nil {
			return 0, err
		}
	case cursor.AppliedSeq == 0 && e.cfg.JoinedWorkspace != nil && e.cfg.JoinedWorkspace():
		e.cfg.Logger.Info("v2 joined device: taking the server copy and replaying this device's commits", "workspace", e.cfg.Scope.WorkspaceID, "server", len(server), "queued", len(records))
		if err := e.adoptServerState(w, server, actual, ancestors(records), adoptQueuedOnly); err != nil {
			return 0, err
		}
	default:
		e.cfg.Logger.Info("v2 merging this device's data into the server copy", "workspace", e.cfg.Scope.WorkspaceID, "local", len(actual), "server", len(server), "queued", len(records))
		if err := e.adoptServerState(w, server, actual, ancestors(records), adoptMergeAll); err != nil {
			return 0, err
		}
	}
	cursor.SnapshotSeq, cursor.ChangesSinceSnapshot, cursor.Untracked = 0, 0, false
	if err := e.commitWorksetLocked(w, cursor, nil); err != nil {
		return 0, err
	}
	if legacy != nil && legacy.Checkpoint.ID != "" {
		if e.cfg.ArchiveLegacyConflict != nil {
			if err := e.cfg.ArchiveLegacyConflict(ctx, *legacy); err != nil {
				e.cfg.Logger.Warn("v2 older conflict copies not archived; keeping them", "workspace", e.cfg.Scope.WorkspaceID, "err", err)
				return head, nil
			}
		}
		if err := e.state.ClearLegacyConflict(e.cfg.Scope); err != nil {
			e.cfg.Logger.Warn("v2 older conflict not cleared", "workspace", e.cfg.Scope.WorkspaceID, "err", err)
		}
	}
	return head, nil
}

// cleanUpgradeBase rebuilds what the device last synced by undoing its queued
// commits, and accepts it only if it hashes to the copy last synced.
func (e *Engine) cleanUpgradeBase(queued []OutboxEntry, lastSynced string) (*BaseCopy, bool, error) {
	if len(queued) == 0 {
		exported, err := e.local.ExportRedactedJSON()
		if err != nil {
			return nil, false, fmt.Errorf("read this device's data: %w", err)
		}
		if HashBytes(exported) != lastSynced {
			return nil, false, nil
		}
	}
	rows, err := e.local.Records()
	if err != nil {
		return nil, false, fmt.Errorf("read this device's data: %w", err)
	}
	current := make(map[RecordKey]json.RawMessage, len(rows))
	for _, r := range rows {
		current[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	for i := len(queued) - 1; i >= 0; i-- {
		changes := queued[i].Changes
		for j := len(changes) - 1; j >= 0; j-- {
			c := changes[j]
			k := RecordKey{Table: c.Table, ID: c.ID}
			if c.Before == nil {
				delete(current, k)
			} else {
				current[k] = c.Before
			}
		}
	}
	out := &BaseCopy{ServerID: e.cfg.Scope.ServerID, AccountID: e.cfg.Scope.AccountID, WorkspaceID: e.cfg.Scope.WorkspaceID}
	for k, v := range current {
		out.Records = append(out.Records, store.RecordRow{Table: k.Table, ID: k.ID, Value: v})
	}
	store.SortRecords(out.Records)
	if len(queued) > 0 {
		dataset, err := store.RecordsDataset(out.Records)
		if err != nil || HashBytes(dataset) != lastSynced {
			return nil, false, nil
		}
	}
	return out, true, nil
}

// ancestors maps each record touched by queued commits to the value it had
// before them: a trusted common ancestor for merging that record.
func ancestors(queued []OutboxEntry) map[RecordKey]json.RawMessage {
	out := map[RecordKey]json.RawMessage{}
	seen := map[RecordKey]bool{}
	for _, entry := range queued {
		for _, c := range entry.Changes {
			k := RecordKey{Table: c.Table, ID: c.ID}
			if !seen[k] {
				seen[k] = true
				out[k] = c.Before
			}
		}
	}
	return out
}

// adoptMode says which of this device's records adoptServerState merges into
// the server copy.
type adoptMode int

const (
	// adoptBaseOnly takes the server copy and merges nothing.
	adoptBaseOnly adoptMode = iota
	// adoptMergeAll merges every record that differs.
	adoptMergeAll
	// adoptQueuedOnly merges only records touched by queued commits; every
	// other record becomes the server's, as in a clone.
	adoptQueuedOnly
)

// adoptServerState makes server the base, with device-local parts taken from
// this device's records (actual), and merges those records into it as mode
// says. With anc a record has a trusted ancestor and merges three ways;
// without, a nil ancestor means "unknown", which can only add or hold.
func (e *Engine) adoptServerState(w *workset, server, actual []store.RecordRow, anc map[RecordKey]json.RawMessage, mode adoptMode) error {
	have := make(map[RecordKey]json.RawMessage, len(actual))
	for _, r := range actual {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	for _, r := range server {
		k := RecordKey{Table: r.Table, ID: r.ID}
		theirs := r.Value
		if w.localize != nil {
			localized, err := w.localize(k, theirs, have[k])
			if err != nil {
				return err
			}
			theirs = localized
		}
		w.base[k] = theirs
	}
	if mode == adoptBaseOnly {
		return nil
	}
	keys := make([]RecordKey, 0, len(have)+len(w.base))
	for k := range have {
		keys = append(keys, k)
	}
	for k := range w.base {
		if _, ok := have[k]; !ok {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		ours, theirs := have[k], w.base[k]
		if syncmerge.Equal(ours, theirs) {
			continue
		}
		w.seen[k], w.start[k] = true, ours
		ancestor, queued := anc[k]
		if mode == adoptQueuedOnly && !queued {
			// Not this device's work: the record becomes the server's.
			continue
		}
		r := syncmerge.Merge(ancestor, ours, theirs)
		if r.OK {
			w.setPending(k, theirs, r.Merged)
			continue
		}
		h := &HeldConflict{
			Table: k.Table, ID: k.ID, Kind: r.Kind,
			Base: ancestor, Ours: ours, Theirs: theirs,
			AutoMerged: r.Merged, ConflictingFields: r.Conflicting,
			OursChangedAt: w.now(), TheirsChangedAt: w.now(),
		}
		w.held[k] = h
		w.changedHeld = true
		if err := w.autoResolveHeld(h); err != nil {
			return err
		}
	}
	return nil
}

// serverStateLocked reads the server state at its head: the newest snapshot
// plus every change after it, each whole copy in the log taken as the server
// state at its sequence.
func (e *Engine) serverStateLocked(ctx context.Context) ([]store.RecordRow, int64, error) {
	w := e.newWorksetLocked(nil, nil, nil)
	w.localize, w.autoResolve = nil, nil
	page, err := e.transport.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: e.cfg.Scope.WorkspaceID, Since: 0, Limit: e.cfg.PageLimit})
	if err != nil {
		return nil, 0, fmt.Errorf("list v2 changes: %w", err)
	}
	if page.Head == 0 {
		return nil, 0, nil
	}
	if DetectLogTruncation(0, page.Head, page.Changes) {
		if page, err = e.bootstrapFromSnapshotLocked(ctx, w, 0); err != nil {
			return nil, 0, err
		}
	} else if snap, err := e.transport.GetSnapshot(ctx, backendrpc.GetSnapshotRequest{Workspace: e.cfg.Scope.WorkspaceID}); err == nil && snap.Found && snap.CoversSeq > 0 {
		// Starting from the newest snapshot keeps a clone fast.
		if page, err = e.bootstrapFromSnapshotLocked(ctx, w, 0); err != nil {
			return nil, 0, err
		}
	}
	// Whole copies in the log are the server state at their sequence; a
	// clone takes them as they are.
	if _, _, err := e.rebasePagesLocked(ctx, w, page, false); err != nil {
		return nil, 0, err
	}
	return w.baseCopy(BaseCopy{}).Records, w.baseSeq, nil
}
