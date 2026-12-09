// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncmerge"
)

// Engine implements the conflicts screen's contract.
var _ syncconflict.Resolver = (*Engine)(nil)

// Conflicts returns every record waiting for a decision, sorted by table and
// ID. It never blocks behind a running sync.
func (e *Engine) Conflicts() []syncconflict.Item {
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		e.cfg.Logger.Warn("v2 held conflicts unreadable", "workspace", e.cfg.Scope.WorkspaceID, "err", err)
		return nil
	}
	items := make([]syncconflict.Item, 0, len(held))
	for _, h := range held {
		items = append(items, e.conflictItem(h))
	}
	return items
}

func (e *Engine) conflictItem(h HeldConflict) syncconflict.Item {
	shown := h.Ours
	if shown == nil {
		shown = h.Theirs
	}
	if shown == nil {
		shown = h.Base
	}
	name := ""
	if e.cfg.DisplayName != nil {
		name = e.cfg.DisplayName(h.Table, shown)
	}
	if name == "" {
		name = DefaultDisplayName(h.Table, h.ID, shown)
	}
	device := h.TheirsDevice
	if e.cfg.DeviceName != nil && device != "" {
		if label := e.cfg.DeviceName(device); label != "" {
			device = label
		}
	}
	author := h.TheirsAuthorID
	if e.cfg.AuthorName != nil && author != "" {
		if n := e.cfg.AuthorName(author); n != "" {
			author = n
		}
	}
	return syncconflict.Item{
		Table:             h.Table,
		ID:                h.ID,
		DisplayName:       name,
		Kind:              h.Kind,
		Base:              h.Base,
		Ours:              h.Ours,
		Theirs:            h.Theirs,
		AutoMerged:        h.AutoMerged,
		ConflictingFields: append([]string(nil), h.ConflictingFields...),
		OursChangedAt:     h.OursChangedAt,
		TheirsChangedAt:   h.TheirsChangedAt,
		TheirsSeq:         h.TheirsSeq,
		TheirsDevice:      device,
		TheirsAuthor:      author,
	}
}

// DefaultDisplayName names a record from its usual name-like fields, falling
// back to its ID (key-value settings are named by their key).
func DefaultDisplayName(table, id string, record json.RawMessage) string {
	for _, field := range []string{"name", "Name", "title", "Title", "payee", "Payee", "desc", "Desc", "description", "Summary", "label"} {
		raw, ok := syncmerge.Field(record, field)
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return id
}

// Resolve applies the person's decisions. It checks every resolution first and
// applies none if any is invalid. Each result becomes a local commit whose
// before-image is the incoming version, so it applies cleanly on top of the
// server, and a push is scheduled.
func (e *Engine) Resolve(ctx context.Context, resolutions []syncconflict.Resolution) error {
	if len(resolutions) == 0 {
		return nil
	}
	e.opMu.Lock()
	defer e.opMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	cursor, err := e.loadCursor()
	if err != nil {
		return err
	}
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return err
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return err
	}
	byKey := make(map[RecordKey]HeldConflict, len(held))
	for _, h := range held {
		byKey[h.Key()] = h
	}
	seen := make(map[RecordKey]bool, len(resolutions))
	for _, res := range resolutions {
		k := RecordKey{Table: res.Table, ID: res.ID}
		h, ok := byKey[k]
		if !ok {
			return fmt.Errorf("%w: %s", ErrNoSuchConflict, k)
		}
		if seen[k] {
			return fmt.Errorf("syncengine: %s was decided twice", k)
		}
		seen[k] = true
		if _, _, err := resolutionResult(h, res, func() string { return "check" }); err != nil {
			return err
		}
	}
	w := e.newWorksetLocked(base, outbox, held)
	w.baseSeq = cursor.AppliedSeq
	for _, res := range resolutions {
		if err := w.resolve(byKey[RecordKey{Table: res.Table, ID: res.ID}], res); err != nil {
			return err
		}
	}
	if err := e.commitWorksetLocked(w, &cursor, base); err != nil {
		if errors.Is(err, ErrLocalChangedDuringSync) {
			cursor.Untracked = true
			_ = e.state.SaveCursor(cursor)
			return errors.New("this device's copy of these items changed while you were deciding; please review them again")
		}
		return err
	}
	status := e.Status()
	status.Conflicts = len(w.held)
	status.Message = ConflictsMessage(len(w.held))
	e.setStatus(status, true)
	if e.cfg.SchedulePush != nil {
		e.cfg.SchedulePush()
	}
	return nil
}
