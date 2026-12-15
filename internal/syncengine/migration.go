// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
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
//   - joined device (a member's first sync of a shared workspace): it clones
//     the server copy and replays only its queued commits on top;
//   - new device (never synced this workspace): it clones the server copy;
//     what it held before is never uploaded, and is kept as a downloadable
//     copy unless it is only an untouched starting household;
//   - otherwise (a dirty or unknown upgrade of a device that synced
//     before): the server copy becomes the base, and
//     the device's differences are merged in record by record. With no
//     trusted ancestor a difference never deletes anything: a record only the
//     server has is taken, and one only this device has, or one both have
//     with different content, is held for a decision.
//
// Records already held for a decision stay held through every case but the
// clone (whose earlier data is kept as a copy): only their incoming side is
// refreshed from the server.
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
	held, err := e.state.LoadConflicts(e.cfg.Scope)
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
				Cursor:    *cursor,
				Base:      clean,
				Outbox:    replaceScopeOutbox(all, e.cfg.Scope, records),
				Conflicts: held,
			})
		}
	}

	server, head, headChangeID, err := e.serverStateLocked(ctx)
	if err != nil {
		return 0, err
	}
	actual, err := e.local.Records()
	if err != nil {
		return 0, fmt.Errorf("read this device's data: %w", err)
	}
	w := e.newWorksetLocked(nil, nil, held)
	w.baseSeq, w.baseChangeID = head, headChangeID
	if cursor.AppliedSeq == head {
		cursor.AppliedChangeID = headChangeID
	}
	switch {
	case head == 0:
		e.cfg.Logger.Info("v2 first device: offering every record as a commit", "workspace", e.cfg.Scope.WorkspaceID, "records", len(actual))
		if _, err := w.captureUntracked(actual, false); err != nil {
			return 0, err
		}
	case cursor.AppliedSeq == 0 && len(records) > 0 && e.cfg.JoinedWorkspace != nil && e.cfg.JoinedWorkspace():
		e.cfg.Logger.Info("v2 joined device: taking the server copy and replaying this device's commits", "workspace", e.cfg.Scope.WorkspaceID, "server", len(server), "queued", len(records))
		if err := e.adoptServerState(w, server, actual, ancestors(records), adoptQueuedOnly); err != nil {
			return 0, err
		}
	case cursor.AppliedSeq == 0 && cursor.LastSyncedHash == "" && legacy == nil && !hadWholeCopy:
		// A device that never synced this workspace clones it (rule 8). What
		// it held before is never uploaded: an untouched starting household
		// is dropped, and anything else is first kept as a downloadable copy.
		if err := e.keepPreCloneCopyLocked(ctx, server, actual); err != nil {
			return 0, err
		}
		e.cfg.Logger.Info("v2 new device: taking the server copy", "workspace", e.cfg.Scope.WorkspaceID, "records", len(server), "dropped queued", len(records), "dropped held", len(w.held))
		if len(w.held) > 0 {
			w.held = map[RecordKey]*HeldConflict{}
			w.changedHeld = true
		}
		dataset, err := store.RecordsDataset(server)
		if err != nil {
			return 0, err
		}
		if err := e.local.ApplyRemoteSnapshot(dataset); err != nil {
			return 0, fmt.Errorf("apply the server copy: %w", err)
		}
		// The applied copy is the server copy as this device stores it: with
		// its own preferences and the rows loading adds. The base keeps the
		// server's values; this device's view of them is noted beside it, so
		// none of those differences is ever pushed as an edit.
		applied, err := e.local.Records()
		if err != nil {
			return 0, fmt.Errorf("read the applied server copy: %w", err)
		}
		w.adoptAppliedCopy(server, applied)
	default:
		e.cfg.Logger.Info("v2 merging this device's data into the server copy", "workspace", e.cfg.Scope.WorkspaceID, "local", len(actual), "server", len(server), "queued", len(records))
		if err := e.adoptServerState(w, server, actual, ancestors(records), adoptMergeAll); err != nil {
			return 0, err
		}
	}
	cursor.SnapshotSeq, cursor.ChangesSinceSnapshot, cursor.Untracked, cursor.Replaced = 0, 0, false, false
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

// deviceStateTables hold what the app writes by itself (settings, stored
// preferences, bookkeeping, the activity log), never a person's household
// records; they alone never make a device's own copy worth keeping.
var deviceStateTables = map[string]bool{"settings": true, "settingskv": true, "appkv": true, "audit_log": true}

// keepPreCloneCopyLocked keeps this device's data as a downloadable copy
// before a clone replaces it, when it holds any household record the server
// copy lacks or holds differently. Without a way to keep it, the clone stops:
// nothing is replaced unprotected.
func (e *Engine) keepPreCloneCopyLocked(ctx context.Context, server, actual []store.RecordRow) error {
	if e.cfg.HasLocalDataset != nil && !e.cfg.HasLocalDataset() {
		return nil
	}
	have := make(map[RecordKey]json.RawMessage, len(server))
	for _, r := range server {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	own := 0
	for _, r := range actual {
		if deviceStateTables[r.Table] {
			continue
		}
		if theirs, ok := have[RecordKey{Table: r.Table, ID: r.ID}]; !ok || !syncmerge.Equal(theirs, r.Value) {
			own++
		}
	}
	if own == 0 {
		return nil
	}
	if e.cfg.KeepLocalCopy == nil {
		e.cfg.Logger.Warn("v2 new device: no way to keep this device's earlier copy; it is replaced", "workspace", e.cfg.Scope.WorkspaceID, "records", own)
		return nil
	}
	local, err := e.local.ExportRedactedJSON()
	if err != nil {
		return fmt.Errorf("read this device's data: %w", err)
	}
	serverJSON, err := store.RecordsDataset(server)
	if err != nil {
		return err
	}
	if err := e.cfg.KeepLocalCopy(ctx, local, serverJSON, KeptCopy{Records: own}); err != nil {
		return fmt.Errorf("keep this device's earlier copy before taking the server copy: %w", err)
	}
	e.cfg.Logger.Info("v2 new device: kept this device's earlier copy", "workspace", e.cfg.Scope.WorkspaceID, "records", own)
	return nil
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
		w.setBase(k, r.Value, theirs)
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
		if h, ok := w.held[k]; ok {
			// Still waiting for the person: refresh only the incoming side,
			// and merge again next cycle in case they now agree.
			h.Theirs, h.OursChanged = w.serverView(k), true
			w.changedHeld = true
			continue
		}
		ours, theirs := have[k], w.local(k)
		if syncmerge.Equal(ours, theirs) {
			continue
		}
		w.seen[k], w.start[k] = true, ours
		// Without a trusted ancestor a field only the server holds was not
		// removed here: an older build may have dropped it. Keep it.
		if _, known := anc[k]; !known {
			if ours = keepMissingFields(ours, theirs); syncmerge.Equal(ours, theirs) {
				continue
			}
		}
		ancestor, queued := anc[k]
		if mode == adoptQueuedOnly && !queued {
			// Not this device's work: the record becomes the server's.
			continue
		}
		if !queued && theirs == nil && ours != nil && !deviceStateTables[k.Table] {
			// A household record only this device holds, with nothing to say
			// whether it is new here or was deleted elsewhere since: sending
			// it would bring a deletion back. The person decides ("add this?").
			h := &HeldConflict{
				Table: k.Table, ID: k.ID, Kind: syncconflict.KindEditDelete,
				Ours: ours, OursChangedAt: w.now(), TheirsChangedAt: w.now(),
			}
			w.held[k] = h
			w.changedHeld = true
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
func (e *Engine) serverStateLocked(ctx context.Context) ([]store.RecordRow, int64, string, error) {
	w := e.newWorksetLocked(nil, nil, nil)
	w.localize, w.autoResolve = nil, nil
	page, err := e.transport.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: e.cfg.Scope.WorkspaceID, Since: 0, Limit: e.cfg.PageLimit})
	if err != nil {
		return nil, 0, "", fmt.Errorf("list v2 changes: %w", err)
	}
	if page.Head == 0 {
		return nil, 0, "", nil
	}
	if DetectLogTruncation(0, page.Head, page.Changes) {
		if page, err = e.bootstrapFromSnapshotLocked(ctx, w, 0); err != nil {
			return nil, 0, "", err
		}
	} else if snap, err := e.transport.GetSnapshot(ctx, backendrpc.GetSnapshotRequest{Workspace: e.cfg.Scope.WorkspaceID}); err == nil && snap.Found && snap.CoversSeq > 0 {
		// Starting from the newest snapshot keeps a clone fast.
		if page, err = e.bootstrapFromSnapshotLocked(ctx, w, 0); err != nil {
			return nil, 0, "", err
		}
	}
	// Whole copies in the log are the server state at their sequence; a
	// clone takes them as they are.
	if _, _, err := e.rebasePagesLocked(ctx, w, page, false); err != nil {
		return nil, 0, "", err
	}
	return w.baseCopy(BaseCopy{}).Records, w.baseSeq, w.baseChangeID, nil
}
