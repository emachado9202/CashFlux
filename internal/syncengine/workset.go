// SPDX-License-Identifier: MIT

package syncengine

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/monstercameron/CashFlux/internal/datasetguard"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncmerge"
)

// remoteMeta describes where an incoming change came from.
type remoteMeta struct {
	Seq      int64
	DeviceID string
	AuthorID string
	At       time.Time
}

// workset is the in-memory model of one sync step. It keeps the invariant
//
//	local == base ⊕ outbox ⊕ held(ours)
//
// for every record, where base is the server state at baseSeq, the outbox
// holds local commits not yet on the server, and held conflicts hold this
// device's version of records waiting for a decision. Remote changes are
// rebased under the local commits here, without touching the local store; the
// caller then applies localChanges to the store and saves the rest together.
type workset struct {
	baseSeq int64
	// baseChangeID is the ID of the change at baseSeq when this step moved
	// the base to a logged change ("" after a snapshot).
	baseChangeID string
	base         map[RecordKey]json.RawMessage
	outbox       []OutboxEntry
	held         map[RecordKey]*HeldConflict

	// shown holds, for base records whose device-only parts differ on this
	// device, the value this device shows. base itself keeps the server's
	// values exactly, so a snapshot built from it never carries this
	// device's own settings.
	shown map[RecordKey]json.RawMessage

	// start holds the local value of every record this step may change, as it
	// was before the step, so the store update can be guarded against edits
	// made meanwhile.
	start map[RecordKey]json.RawMessage
	seen  map[RecordKey]bool

	rebasedIndex int // index in outbox of this step's rebased-commit entry, or -1
	entryTmpl    OutboxEntry
	now          func() time.Time
	newID        func() string
	localize     func(key RecordKey, incoming, local json.RawMessage) (json.RawMessage, error)
	// captured lists the records captureUntracked found changed on this
	// device, for the log line that reports them.
	captured    []RecordKey
	autoResolve func(h HeldConflict) (syncconflict.Resolution, bool)
	changedHeld bool
}

func newWorkset(base *BaseCopy, outbox []OutboxEntry, held []HeldConflict, tmpl OutboxEntry, now func() time.Time, newID func() string) *workset {
	w := &workset{
		base:         map[RecordKey]json.RawMessage{},
		held:         map[RecordKey]*HeldConflict{},
		shown:        map[RecordKey]json.RawMessage{},
		start:        map[RecordKey]json.RawMessage{},
		seen:         map[RecordKey]bool{},
		rebasedIndex: -1,
		entryTmpl:    tmpl,
		now:          now,
		newID:        newID,
	}
	if base != nil {
		w.baseSeq = base.Seq
		for _, r := range base.Records {
			w.base[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
		}
		for _, r := range base.Shown {
			v := r.Value
			if string(v) == "null" {
				v = nil
			}
			w.shown[RecordKey{Table: r.Table, ID: r.ID}] = v
		}
	}
	w.outbox = append([]OutboxEntry(nil), outbox...)
	for i := range held {
		h := held[i]
		w.held[h.Key()] = &h
	}
	return w
}

// baseCopy returns the base as a stored copy.
func (w *workset) baseCopy(tmpl BaseCopy) *BaseCopy {
	out := tmpl
	out.Seq = w.baseSeq
	out.Records = make([]store.RecordRow, 0, len(w.base))
	for k, v := range w.base {
		out.Records = append(out.Records, store.RecordRow{Table: k.Table, ID: k.ID, Value: v})
	}
	store.SortRecords(out.Records)
	out.Shown = nil
	for k, v := range w.shown {
		out.Shown = append(out.Shown, store.RecordRow{Table: k.Table, ID: k.ID, Value: v})
	}
	store.SortRecords(out.Shown)
	return &out
}

// heldList returns the held conflicts sorted by key.
func (w *workset) heldList() []HeldConflict {
	out := make([]HeldConflict, 0, len(w.held))
	for _, h := range w.held {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return keyLess(out[i].Key(), out[j].Key()) })
	return out
}

func keyLess(a, b RecordKey) bool {
	if a.Table != b.Table {
		return a.Table < b.Table
	}
	return a.ID < b.ID
}

// pending returns the coalesced outbox change for k.
func (w *workset) pending(k RecordKey) (before, after json.RawMessage, at time.Time, ok bool) {
	for _, e := range w.outbox {
		for _, c := range e.Changes {
			if c.Table != k.Table || c.ID != k.ID {
				continue
			}
			if !ok {
				before, ok = c.Before, true
			}
			after, at = c.After, e.QueuedAt
		}
	}
	return before, after, at, ok
}

// local returns the value this device shows for k.
func (w *workset) local(k RecordKey) json.RawMessage {
	if h, ok := w.held[k]; ok {
		return h.Ours
	}
	if _, after, _, ok := w.pending(k); ok {
		return after
	}
	if v, ok := w.shown[k]; ok {
		return v
	}
	return w.base[k]
}

// serverView is the server's value for k as this device shows it.
func (w *workset) serverView(k RecordKey) json.RawMessage {
	if v, ok := w.shown[k]; ok {
		return v
	}
	return w.base[k]
}

// setBase records the server's value for k, and what this device shows for
// it when that differs.
func (w *workset) setBase(k RecordKey, raw, shown json.RawMessage) {
	if raw == nil {
		delete(w.base, k)
	} else {
		w.base[k] = raw
	}
	if syncmerge.Equal(raw, shown) {
		delete(w.shown, k)
	} else {
		w.shown[k] = shown
	}
}

// sameOnThisDevice reports whether a record this device holds (have) is the
// expected one once device-only parts are taken from have: a difference in
// those parts alone is not a change to send.
func (w *workset) sameOnThisDevice(k RecordKey, expected, have json.RawMessage) bool {
	if syncmerge.Equal(expected, have) {
		return true
	}
	if w.localize == nil || expected == nil || have == nil {
		return false
	}
	shown, err := w.localize(k, expected, have)
	return err == nil && syncmerge.Equal(shown, have)
}

// expectedLocal returns every record this device should hold.
func (w *workset) expectedLocal() map[RecordKey]json.RawMessage {
	out := make(map[RecordKey]json.RawMessage, len(w.base))
	for k, v := range w.base {
		out[k] = v
	}
	for k, v := range w.shown {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	for _, e := range w.outbox {
		for _, c := range e.Changes {
			k := RecordKey{Table: c.Table, ID: c.ID}
			if c.After == nil {
				delete(out, k)
			} else {
				out[k] = c.After
			}
		}
	}
	for k, h := range w.held {
		if h.Ours == nil {
			delete(out, k)
		} else {
			out[k] = h.Ours
		}
	}
	return out
}

func (w *workset) markStart(k RecordKey) {
	if w.seen[k] {
		return
	}
	w.seen[k] = true
	w.start[k] = w.local(k)
}

// removeKey drops every outbox change for k, and entries left empty.
func (w *workset) removeKey(k RecordKey) {
	out := w.outbox[:0]
	rebased := -1
	for i, e := range w.outbox {
		kept := e.Changes[:0:0]
		for _, c := range e.Changes {
			if c.Table != k.Table || c.ID != k.ID {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 && i != w.rebasedIndex {
			continue
		}
		e.Changes = kept
		if i == w.rebasedIndex {
			rebased = len(out)
		}
		out = append(out, e)
	}
	w.outbox = out
	w.rebasedIndex = rebased
}

// setPending makes before→after the only outbox change for k, in this step's
// rebased commit. An unchanged record leaves no outbox change.
func (w *workset) setPending(k RecordKey, before, after json.RawMessage) {
	w.removeKey(k)
	if syncmerge.Equal(before, after) {
		return
	}
	if w.rebasedIndex < 0 {
		entry := w.entryTmpl
		entry.ChangeID = w.newID()
		entry.Kind = BatchKindRecords
		entry.QueuedAt = w.now()
		entry.Changes = nil
		w.outbox = append(w.outbox, entry)
		w.rebasedIndex = len(w.outbox) - 1
	}
	e := &w.outbox[w.rebasedIndex]
	e.Changes = append(e.Changes, store.RecordChange{Table: k.Table, ID: k.ID, Before: before, After: after})
}

// dropEmptyRebased removes this step's rebased entry if nothing stayed in it.
func (w *workset) dropEmptyRebased() {
	if w.rebasedIndex >= 0 && len(w.outbox[w.rebasedIndex].Changes) == 0 {
		w.outbox = append(w.outbox[:w.rebasedIndex], w.outbox[w.rebasedIndex+1:]...)
	}
	w.rebasedIndex = -1
}

// applyRemote rebases one server change under this device's local work.
func (w *workset) applyRemote(k RecordKey, theirs json.RawMessage, meta remoteMeta) error {
	w.markStart(k)
	raw := theirs
	if w.localize != nil {
		localized, err := w.localize(k, theirs, w.local(k))
		if err != nil {
			return fmt.Errorf("match incoming %s to this device: %w", k, err)
		}
		theirs = localized
	}
	w.setBase(k, raw, theirs)
	if h, ok := w.held[k]; ok {
		h.Theirs, h.TheirsSeq, h.TheirsDevice, h.TheirsAuthorID, h.TheirsChangedAt = theirs, meta.Seq, meta.DeviceID, meta.AuthorID, meta.At
		w.changedHeld = true
		return w.remerge(h)
	}
	before, after, at, ok := w.pending(k)
	if !ok {
		return nil
	}
	r := syncmerge.Merge(before, after, theirs)
	if r.OK {
		w.setPending(k, theirs, r.Merged)
		return nil
	}
	w.removeKey(k)
	h := &HeldConflict{
		Table: k.Table, ID: k.ID, Kind: r.Kind,
		Base: before, Ours: after, Theirs: theirs,
		AutoMerged: r.Merged, ConflictingFields: r.Conflicting,
		OursChangedAt: at, TheirsChangedAt: meta.At, TheirsSeq: meta.Seq,
		TheirsDevice: meta.DeviceID, TheirsAuthorID: meta.AuthorID,
	}
	w.held[k] = h
	w.changedHeld = true
	return w.autoResolveHeld(h)
}

// remerge re-runs the merge of a held record; it leaves the conflict set when
// the two sides no longer disagree.
func (w *workset) remerge(h *HeldConflict) error {
	r := syncmerge.Merge(h.Base, h.Ours, h.Theirs)
	if r.OK {
		k := h.Key()
		w.markStart(k)
		delete(w.held, k)
		w.changedHeld = true
		w.setPending(k, h.Theirs, r.Merged)
		return nil
	}
	h.Kind, h.AutoMerged, h.ConflictingFields = r.Kind, r.Merged, r.Conflicting
	return w.autoResolveHeld(h)
}

// autoResolveHeld settles a held record that policy decides without asking
// (Activity rows: keep both, or take the incoming one).
func (w *workset) autoResolveHeld(h *HeldConflict) error {
	if w.autoResolve == nil {
		return nil
	}
	res, ok := w.autoResolve(*h)
	if !ok {
		return nil
	}
	return w.resolve(*h, res)
}

// resolve turns a decision into the record's final value: a local commit
// whose before-image is the incoming version.
func (w *workset) resolve(h HeldConflict, res syncconflict.Resolution) error {
	result, extra, err := resolutionResult(h, res, w.newID)
	if err != nil {
		return err
	}
	k := h.Key()
	w.markStart(k)
	delete(w.held, k)
	w.changedHeld = true
	w.setPending(k, h.Theirs, result)
	if extra != nil {
		w.markStart(extra.key)
		w.setPending(extra.key, nil, extra.value)
	}
	return nil
}

// copyRecord is the extra record "keep both" creates.
type copyRecord struct {
	key   RecordKey
	value json.RawMessage
}

// resolutionResult computes a held record's final value for a decision and,
// for "keep both", this device's record under a new ID.
func resolutionResult(h HeldConflict, res syncconflict.Resolution, newID func() string) (json.RawMessage, *copyRecord, error) {
	wholeOurs := h.Kind == syncconflict.KindDeleteEdit || h.Kind == syncconflict.KindEditDelete || len(h.ConflictingFields) == 0
	all := func(side syncconflict.Side) map[string]syncconflict.Side {
		m := make(map[string]syncconflict.Side, len(h.ConflictingFields))
		for _, f := range h.ConflictingFields {
			m[f] = side
		}
		return m
	}
	switch res.Choice {
	case syncconflict.ChoiceOurs:
		if wholeOurs {
			return h.Ours, nil, nil
		}
		v, err := syncmerge.ResolveFields(h.AutoMerged, h.Ours, h.Theirs, h.ConflictingFields, all(syncconflict.SideOurs))
		return v, nil, err
	case syncconflict.ChoiceTheirs:
		if wholeOurs {
			return h.Theirs, nil, nil
		}
		v, err := syncmerge.ResolveFields(h.AutoMerged, h.Ours, h.Theirs, h.ConflictingFields, all(syncconflict.SideTheirs))
		return v, nil, err
	case syncconflict.ChoiceFields:
		if wholeOurs {
			return nil, nil, fmt.Errorf("%s/%s cannot be decided field by field; keep one version", h.Table, h.ID)
		}
		v, err := syncmerge.ResolveFields(h.AutoMerged, h.Ours, h.Theirs, h.ConflictingFields, res.Fields)
		return v, nil, err
	case syncconflict.ChoiceBoth:
		if h.Kind != syncconflict.KindCreateCreate {
			return nil, nil, fmt.Errorf("%s/%s can only keep both versions when both devices created it", h.Table, h.ID)
		}
		copyID := newID()
		renamed, err := renameRecord(h.Ours, copyID)
		if err != nil {
			return nil, nil, fmt.Errorf("keep both %s/%s: %w", h.Table, h.ID, err)
		}
		return h.Theirs, &copyRecord{key: RecordKey{Table: h.Table, ID: copyID}, value: renamed}, nil
	default:
		return nil, nil, fmt.Errorf("unknown choice %q for %s/%s", res.Choice, h.Table, h.ID)
	}
}

// renameRecord sets a record's own ID field ("id", or "ID" for rows stored
// without JSON tags).
func renameRecord(record json.RawMessage, id string) (json.RawMessage, error) {
	encoded, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	field := "id"
	if _, ok := syncmerge.Field(record, "id"); !ok {
		if _, upper := syncmerge.Field(record, "ID"); upper {
			field = "ID"
		}
	}
	return syncmerge.WithField(record, field, encoded)
}

// foldOwn takes one of this device's own commits that the server has
// accepted into the base copy, and removes it from the outbox.
func (w *workset) foldOwn(changeID string, changes []store.RecordChange, meta remoteMeta) error {
	for _, c := range changes {
		w.markStart(RecordKey{Table: c.Table, ID: c.ID})
	}
	out := w.outbox[:0]
	rebased := -1
	for i, e := range w.outbox {
		if e.ChangeID == changeID {
			continue
		}
		if i == w.rebasedIndex {
			rebased = len(out)
		}
		out = append(out, e)
	}
	w.outbox, w.rebasedIndex = out, rebased
	// These values were written on this device: their device-local parts are
	// already this device's own, and localizing them against the older base
	// would put stale device fields back.
	localize := w.localize
	w.localize = nil
	defer func() { w.localize = localize }()
	for _, c := range store.CoalesceChanges(changes) {
		if err := w.applyRemote(RecordKey{Table: c.Table, ID: c.ID}, c.After, meta); err != nil {
			return err
		}
	}
	return nil
}

// serverStateMode says how a whole server copy's missing records are treated.
type serverStateMode int

const (
	// serverStateExact takes the copy as the server state: a record it lacks
	// is deleted. Used for a clone, which has nothing of its own to lose.
	serverStateExact serverStateMode = iota
	// serverStateGuarded is exact, but refuses a copy that would remove most
	// of the workspace. Used for a compacted snapshot.
	serverStateGuarded
	// serverStateHoldDifferences applies only the copy's new records, and
	// holds every other difference for the user to decide: a record it lacks
	// (a delete) and a record it holds differently (an edit). Used for a whole
	// copy in the change log: an older app version uploads its entire view of
	// the household without knowing what is on the server, so a missing record
	// says only that the device had not seen it, and a different value may be
	// an older one overwriting newer work.
	serverStateHoldDifferences
)

// applyServerState treats a whole server copy (a snapshot batch or a
// downloaded snapshot) as the server state at that point: every record that
// differs from the base copy becomes an incoming change, except as mode says
// for records the copy lacks.
func (w *workset) applyServerState(rows []store.RecordRow, meta remoteMeta, mode serverStateMode) error {
	next := make(map[RecordKey]json.RawMessage, len(rows))
	for _, r := range rows {
		next[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	if mode == serverStateGuarded {
		if err := checkRowLoss(w.base, next); err != nil {
			return err
		}
	}
	keys := make([]RecordKey, 0, len(next)+len(w.base))
	for k := range next {
		keys = append(keys, k)
	}
	for k := range w.base {
		if _, ok := next[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keyLess(keys[i], keys[j]) })
	for _, k := range keys {
		theirs, present := next[k]
		if !present && mode == serverStateHoldDifferences {
			if err := w.holdIncomingDelete(k, meta); err != nil {
				return err
			}
			continue
		}
		if syncmerge.Equal(theirs, w.base[k]) {
			continue
		}
		if mode == serverStateHoldDifferences {
			if err := w.holdIncomingEdit(k, theirs, meta); err != nil {
				return err
			}
			continue
		}
		if err := w.applyRemote(k, theirs, meta); err != nil {
			return err
		}
	}
	return nil
}

// holdIncomingDelete takes a deletion implied by a whole copy into the base
// copy without deleting this device's record: it becomes a held edit-delete
// conflict ("the other side removed it; keep it?"). A record this device is
// itself changing goes through the normal merge, which holds it as well
// unless this device deleted it too.
func (w *workset) holdIncomingDelete(k RecordKey, meta remoteMeta) error {
	if _, held := w.held[k]; held {
		return w.applyRemote(k, nil, meta)
	}
	if _, _, _, pending := w.pending(k); pending {
		return w.applyRemote(k, nil, meta)
	}
	ours := w.local(k)
	if ours == nil {
		w.setBase(k, nil, nil)
		return nil
	}
	w.markStart(k)
	w.setBase(k, nil, nil)
	w.held[k] = &HeldConflict{
		Table: k.Table, ID: k.ID, Kind: syncconflict.KindEditDelete,
		Base: ours, Ours: ours, Theirs: nil, AutoMerged: ours,
		TheirsChangedAt: meta.At, TheirsSeq: meta.Seq,
		TheirsDevice: meta.DeviceID, TheirsAuthorID: meta.AuthorID,
	}
	w.changedHeld = true
	return w.autoResolveHeld(w.held[k])
}

// holdIncomingEdit takes a whole copy's different value for an existing
// record into the base copy without changing this device's record: it becomes
// a held edit-edit conflict naming the fields that differ. A record the copy
// adds (one the base lacks) arrives as usual, and a record this device is
// itself changing, or that already waits for a decision, goes through the
// normal merge.
func (w *workset) holdIncomingEdit(k RecordKey, theirs json.RawMessage, meta remoteMeta) error {
	_, held := w.held[k]
	_, _, _, pending := w.pending(k)
	before := w.local(k)
	if held || pending || before == nil || w.base[k] == nil {
		return w.applyRemote(k, theirs, meta)
	}
	if err := w.applyRemote(k, theirs, meta); err != nil {
		return err
	}
	shown := w.serverView(k)
	if syncmerge.Equal(shown, before) {
		return nil
	}
	w.held[k] = &HeldConflict{
		Table: k.Table, ID: k.ID, Kind: syncconflict.KindEditEdit,
		Base: before, Ours: before, Theirs: shown, AutoMerged: before,
		ConflictingFields: differingFields(before, shown),
		TheirsChangedAt:   meta.At, TheirsSeq: meta.Seq,
		TheirsDevice: meta.DeviceID, TheirsAuthorID: meta.AuthorID,
	}
	w.changedHeld = true
	return w.autoResolveHeld(w.held[k])
}

// differingFields lists, sorted, the top-level fields whose values differ
// between two records (nil when either is not a JSON object).
func differingFields(a, b json.RawMessage) []string {
	var am, bm map[string]json.RawMessage
	if json.Unmarshal(a, &am) != nil || json.Unmarshal(b, &bm) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]json.RawMessage{am, bm} {
		for f := range m {
			if seen[f] {
				continue
			}
			seen[f] = true
			if !syncmerge.Equal(am[f], bm[f]) {
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

// checkRowLoss refuses a whole server copy that would delete a large share of
// the main records, the shape of a stale device publishing an old copy.
func checkRowLoss(prev, next map[RecordKey]json.RawMessage) error {
	verdict := datasetguard.Check(rowCounts(prev), rowCounts(next), datasetguard.DefaultPolicy)
	if verdict.Destructive {
		return fmt.Errorf("syncengine: a whole copy from another device would remove most of this workspace (%s); it was not applied", verdict.Reason)
	}
	return nil
}

func rowCounts(rows map[RecordKey]json.RawMessage) datasetguard.Counts {
	var c datasetguard.Counts
	for k := range rows {
		switch k.Table {
		case "transactions":
			c.Transactions++
		case "accounts":
			c.Accounts++
		case "categories":
			c.Categories++
		case "budgets":
			c.Budgets++
		case "goals":
			c.Goals++
		}
	}
	return c
}

// localChanges lists, in key order, what the local store must change to
// match the step: before is the value it held when the step began.
func (w *workset) localChanges() []store.RecordChange {
	keys := make([]RecordKey, 0, len(w.seen))
	for k := range w.seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keyLess(keys[i], keys[j]) })
	var out []store.RecordChange
	for _, k := range keys {
		after := w.local(k)
		if syncmerge.Equal(w.start[k], after) {
			continue
		}
		out = append(out, store.RecordChange{Table: k.Table, ID: k.ID, Before: w.start[k], After: after})
	}
	return out
}

// captureUntracked compares the local store with what the device should hold
// and turns each difference into a local commit (or this device's new
// version of a held record), and reports how many records differed. before
// is the expected value, the trusted
// ancestor, so a record missing locally really was deleted here, unless
// replaced says the whole dataset was swapped for another copy: then a record
// on the server that the copy lacks is held as a decision instead of deleted.
func (w *workset) captureUntracked(actual []store.RecordRow, replaced bool) (int, error) {
	expected := w.expectedLocal()
	have := make(map[RecordKey]json.RawMessage, len(actual))
	for _, r := range actual {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	keys := make([]RecordKey, 0, len(have)+len(expected))
	for k := range have {
		keys = append(keys, k)
	}
	for k := range expected {
		if _, ok := have[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keyLess(keys[i], keys[j]) })
	n := 0
	for _, k := range keys {
		if filled := keepMissingFields(k, have[k], expected[k]); !syncmerge.Equal(filled, have[k]) {
			// The store lost fields an older build drops. That is not an
			// edit: the store gets them back, and only a real difference is
			// sent.
			w.healStore(k, have[k])
			have[k] = filled
		}
		if w.sameOnThisDevice(k, expected[k], have[k]) {
			continue
		}
		n++
		w.captured = append(w.captured, k)
		if replaced && have[k] == nil {
			if err := w.holdImpliedDelete(k); err != nil {
				return n, err
			}
			continue
		}
		if h, ok := w.held[k]; ok {
			h.Ours = have[k]
			h.OursChangedAt = w.now()
			h.OursChanged = true
			w.changedHeld = true
			continue
		}
		before, _, _, ok := w.pending(k)
		if !ok {
			before = w.base[k]
		}
		w.setPending(k, before, have[k])
	}
	return n, nil
}

// healStore notes that the store holds stored for k, so the step writes the
// device's value back over it.
func (w *workset) healStore(k RecordKey, stored json.RawMessage) {
	if w.seen[k] {
		return
	}
	w.seen[k], w.start[k] = true, stored
}

// fieldsOlderBuildsDrop names, per table, the fields older app builds did not
// know and drop when they save a record (bank-feed fields arrived in 2.5.0).
// Such a build's saved copy lacks them without anyone having removed them, so
// a comparison without the outbox restores them instead of sending their
// removal. People never clear these by hand (Unlink is an outbox edit), so
// restoring them cannot undo someone's change. Add a field here, and raise
// backendrpc.ClientProtocolCurrent, whenever a synced record gains one.
var fieldsOlderBuildsDrop = map[string][]string{
	"accounts":     {"bankLink"},
	"transactions": {"externalId", "pending"},
}

// keepMissingFields fills in the fields an older build may have dropped from
// a stored record from the value the device should hold. A record missing on
// either side is left alone.
func keepMissingFields(k RecordKey, stored, expected json.RawMessage) json.RawMessage {
	if stored == nil || expected == nil {
		return stored
	}
	return syncmerge.KeepMissingFields(stored, expected, fieldsOlderBuildsDrop[k.Table])
}

// adoptAppliedCopy makes server the base after it was applied to the local
// store as applied: every difference loading made (device settings, rows it
// adds or leaves out) is noted as this device's view, not as an edit.
func (w *workset) adoptAppliedCopy(server, applied []store.RecordRow) {
	have := make(map[RecordKey]json.RawMessage, len(applied))
	for _, r := range applied {
		have[RecordKey{Table: r.Table, ID: r.ID}] = r.Value
	}
	for _, r := range server {
		k := RecordKey{Table: r.Table, ID: r.ID}
		w.setBase(k, r.Value, have[k])
		delete(have, k)
	}
	for k, v := range have {
		w.shown[k] = v
	}
}

// holdImpliedDelete holds a record that a replacing copy (an import or a
// restore) lacks. It is not deleted on the server: the person decides whether
// to remove it everywhere or bring it back here. A record that exists only in
// this device's unsent commits has nothing on the server to keep, so its
// commits are simply dropped.
func (w *workset) holdImpliedDelete(k RecordKey) error {
	w.markStart(k)
	server := w.base[k]
	if v, ok := w.shown[k]; ok {
		server = v
	}
	w.removeKey(k)
	if server == nil {
		delete(w.held, k)
		w.changedHeld = true
		return nil
	}
	at := w.now()
	if h, ok := w.held[k]; ok {
		h.Ours, h.OursChangedAt, h.OursChanged = nil, at, false
		h.Kind, h.ConflictingFields = syncconflict.KindDeleteEdit, nil
		w.changedHeld = true
		return nil
	}
	h := &HeldConflict{
		Table: k.Table, ID: k.ID, Kind: syncconflict.KindDeleteEdit,
		Base: server, Ours: nil, Theirs: server, AutoMerged: server,
		OursChangedAt: at, TheirsChangedAt: at, TheirsSeq: w.baseSeq,
	}
	w.held[k] = h
	w.changedHeld = true
	return w.autoResolveHeld(h)
}
