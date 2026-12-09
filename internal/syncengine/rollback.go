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

// HistoryLost reports whether the server holds less than this device has
// already synced: its head is behind the applied sequence (an emptied server,
// head 0, or one restored to an earlier point). That takes one decision from
// the person, not one per record.
func HistoryLost(cursor WorkspaceCursor, page backendrpc.ListChangesResponse) bool {
	return cursor.AppliedSeq > 0 && page.Head < cursor.AppliedSeq
}

// UploadAfterLostHistory is the "yes" to ServerHistoryLostQuestion: this
// device's data becomes the server's again. The base is rebuilt from what the
// server holds now, and every record this device holds differently is sent
// through the normal path as a commit (all creates on an emptied server). A
// record only the server holds is never deleted: it is held for a decision.
// Earlier unsent commits and held decisions are folded in, since this device's
// data already contains them. It does nothing unless sync is paused for this
// decision.
func (e *Engine) UploadAfterLostHistory(ctx context.Context) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	cursor, err := e.loadCursor()
	if err != nil {
		return err
	}
	if !cursor.HistoryLost {
		return nil
	}
	server, head, headChangeID, err := e.serverStateLocked(ctx)
	if err != nil {
		return err
	}
	actual, err := e.local.Records()
	if err != nil {
		return fmt.Errorf("read this device's data: %w", err)
	}
	w := e.newWorksetLocked(nil, nil, nil)
	w.baseSeq, w.baseChangeID = head, headChangeID
	have := make(map[RecordKey]json.RawMessage, len(actual))
	for _, r := range actual {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	w.takeServerAsBase(server, have)
	n, err := w.captureUntracked(actual, true)
	if err != nil {
		return err
	}
	e.cfg.Logger.Warn("v2 uploading this device's data after the server lost its history",
		"workspace", e.cfg.Scope.WorkspaceID, "head", head, "records", n)
	cursor.HistoryLost = false
	cursor.AppliedSeq, cursor.AppliedChangeID = head, headChangeID
	cursor.SnapshotSeq, cursor.ChangesSinceSnapshot = 0, 0
	cursor.Untracked, cursor.Replaced, cursor.AckedChangeIDs = false, false, nil
	w.changedHeld = true
	if err := e.commitWorksetLocked(w, &cursor, nil); err != nil {
		return err
	}
	return e.syncOnceLocked(ctx)
}

// LogRolledBack reports whether the server's change log no longer contains
// what this device last applied: its head is behind the applied sequence (an
// emptied or restored server), or the change it holds at that sequence is a
// different one (a restore after which other devices wrote again).
func LogRolledBack(cursor WorkspaceCursor, page backendrpc.ListChangesResponse) bool {
	if cursor.AppliedSeq <= 0 {
		return false
	}
	if page.Head < cursor.AppliedSeq {
		return true
	}
	return page.SinceChangeID != "" && cursor.AppliedChangeID != "" && page.SinceChangeID != cursor.AppliedChangeID
}

// recloneAfterRollbackLocked starts again from what the server holds now,
// after its log went back in time. Nothing from before is pushed: neither the
// base copy (it describes a history the server lost) nor unsent commits (their
// ancestors are gone). Every record where this device differs from the server
// is held for the person to decide, with no assumed ancestor, so neither copy
// wins silently.
func (e *Engine) recloneAfterRollbackLocked(ctx context.Context, cursor *WorkspaceCursor) (int64, error) {
	e.cfg.Logger.Warn("v2 server history no longer matches this device; holding every difference for a decision",
		"workspace", e.cfg.Scope.WorkspaceID, "appliedSeq", cursor.AppliedSeq)
	server, head, headChangeID, err := e.serverStateLocked(ctx)
	if err != nil {
		return 0, err
	}
	actual, err := e.local.Records()
	if err != nil {
		return 0, fmt.Errorf("read this device's data: %w", err)
	}
	w := e.newWorksetLocked(nil, nil, nil)
	w.baseSeq, w.baseChangeID = head, headChangeID
	if err := w.holdEveryDifference(server, actual); err != nil {
		return 0, err
	}
	cursor.SnapshotSeq, cursor.ChangesSinceSnapshot = 0, 0
	cursor.Untracked, cursor.Replaced, cursor.AckedChangeIDs = false, false, nil
	cursor.AppliedChangeID = headChangeID
	if err := e.commitWorksetLocked(w, cursor, nil); err != nil {
		return head, err
	}
	return head, nil
}

// holdEveryDifference makes server the base and holds each record this
// device holds differently (including ones it lacks or only it has). Rows the
// app keeps for itself follow the usual automatic policy.
func (w *workset) holdEveryDifference(server, actual []store.RecordRow) error {
	have := make(map[RecordKey]json.RawMessage, len(actual))
	for _, r := range actual {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	w.takeServerAsBase(server, have)
	keys := make(map[RecordKey]bool, len(have)+len(w.base))
	for k := range have {
		keys[k] = true
	}
	for k := range w.base {
		keys[k] = true
	}
	for k := range keys {
		ours, theirs := have[k], w.local(k)
		if w.sameOnThisDevice(k, theirs, ours) {
			continue
		}
		w.seen[k], w.start[k] = true, ours
		kind := syncmerge.Merge(nil, ours, theirs).Kind
		switch {
		case ours == nil:
			kind = syncconflict.KindDeleteEdit
		case theirs == nil:
			kind = syncconflict.KindEditDelete
		case kind == "":
			kind = syncconflict.KindCreateCreate
		}
		h := &HeldConflict{
			Table: k.Table, ID: k.ID, Kind: kind,
			Ours: ours, Theirs: theirs, AutoMerged: theirs,
			OursChangedAt: w.now(), TheirsChangedAt: w.now(), TheirsSeq: w.baseSeq,
		}
		if kind == syncconflict.KindCreateCreate {
			r := syncmerge.Merge(nil, ours, theirs)
			h.AutoMerged, h.ConflictingFields = r.Merged, r.Conflicting
		}
		w.held[k] = h
		w.changedHeld = true
		if err := w.autoResolveHeld(h); err != nil {
			return err
		}
	}
	return nil
}

// takeServerAsBase makes the server's records the base copy, each shown the
// way this device shows it (have holds this device's records).
func (w *workset) takeServerAsBase(server []store.RecordRow, have map[RecordKey]json.RawMessage) {
	for _, r := range server {
		k := RecordKey{Table: r.Table, ID: r.ID}
		shown := r.Value
		if w.localize != nil {
			if v, err := w.localize(k, r.Value, have[k]); err == nil {
				shown = v
			}
		}
		w.setBase(k, r.Value, shown)
	}
}
