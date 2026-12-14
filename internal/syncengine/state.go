// SPDX-License-Identifier: MIT

package syncengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// DefaultSnapshotInterval is the number of applied v2 log entries after which
// a client uploads a fresh compacted snapshot to keep bootstrap fast.
const DefaultSnapshotInterval = 64

// maxAckedChangeIDs caps the per-workspace deduplication ring so old change
// IDs never grow bookmark storage unboundedly.
const maxAckedChangeIDs = 256

// WorkspaceCursor is the durable per-workspace v2 sync bookmark persisted in
// browser storage. Every field is scoped to an exact (ServerID, AccountID,
// WorkspaceID) triple so account or server switches can never cross-contaminate.
type WorkspaceCursor struct {
	ServerID             string `json:"serverId"`
	AccountID            string `json:"accountId"`
	WorkspaceID          string `json:"workspaceId"`
	AppliedSeq           int64  `json:"appliedSeq"`
	SnapshotSeq          int64  `json:"snapshotSeq"`
	ChangesSinceSnapshot int    `json:"changesSinceSnapshot"`
	// LastSyncedHash is the hash of the dataset export this device last held
	// in step with the server. The git-like engine reads it only once, to
	// decide whether a device upgrading from whole-copy sync is clean.
	LastSyncedHash string `json:"lastSyncedHash,omitempty"`
	// Untracked records that the local dataset changed without the change
	// reaching the outbox (an import, or an edit while sync could not queue
	// it). The next cycle turns the difference into record commits.
	Untracked bool `json:"untracked,omitempty"`
	// Replaced records that the whole local dataset was replaced (an import
	// or a restore). The next comparison sends its new and changed records,
	// but a record it lacks is held for the user to decide: an older copy
	// lacking a record is no proof that anyone deleted it.
	Replaced bool `json:"replaced,omitempty"`
	// AppliedChangeID is the ID of the change at AppliedSeq, when known. The
	// server reports the ID it holds there; a different one means its log
	// was rolled back or restored under this device.
	AppliedChangeID string   `json:"appliedChangeId,omitempty"`
	AckedChangeIDs  []string `json:"ackedChangeIds,omitempty"`
	// HistoryLost pauses sync after the server was found holding less than
	// this device had synced, until the person decides (see
	// Engine.UploadAfterLostHistory).
	HistoryLost bool `json:"historyLost,omitempty"`
}

// Scope returns the conflictcheckpoint.Scope corresponding to this cursor.
func (c WorkspaceCursor) Scope() conflictcheckpoint.Scope {
	return conflictcheckpoint.Scope{
		ServerID:    c.ServerID,
		AccountID:   c.AccountID,
		WorkspaceID: c.WorkspaceID,
	}
}

// HasAcked reports whether changeID was already appended by this device.
func (c WorkspaceCursor) HasAcked(changeID string) bool {
	for _, id := range c.AckedChangeIDs {
		if id == changeID {
			return true
		}
	}
	return false
}

// rememberAck keeps changeID in the bounded ring of appended change IDs.
func (c *WorkspaceCursor) rememberAck(changeID string) {
	changeID = strings.TrimSpace(changeID)
	if changeID == "" || c.HasAcked(changeID) {
		return
	}
	c.AckedChangeIDs = append(c.AckedChangeIDs, changeID)
	if len(c.AckedChangeIDs) > maxAckedChangeIDs {
		c.AckedChangeIDs = c.AckedChangeIDs[len(c.AckedChangeIDs)-maxAckedChangeIDs:]
	}
}

// OutboxEntry is one durable, idempotent local commit waiting to be appended
// to the server. Entries are keyed by ChangeID so a retried append is
// recognized; a failed push attempt never overwrites a newer queued entry.
type OutboxEntry struct {
	ChangeID    string    `json:"changeId"`
	ServerID    string    `json:"serverId"`
	AccountID   string    `json:"accountId"`
	WorkspaceID string    `json:"workspaceId"`
	DeviceID    string    `json:"deviceId"`
	BaseSeq     int64     `json:"baseSeq"`
	Kind        BatchKind `json:"kind"`
	// Changes are the record transitions, each with the before-image this
	// device saw and its after-image.
	Changes []store.RecordChange `json:"changes,omitempty"`
	// SnapshotJSON exists only in whole-copy entries queued by older versions;
	// the git-like engine never queues one and discards them on upgrade.
	SnapshotJSON json.RawMessage `json:"snapshotJson,omitempty"`
	QueuedAt     time.Time       `json:"queuedAt"`
	Attempts     int             `json:"attempts,omitempty"`
	LastError    string          `json:"lastError,omitempty"`
	// AckedSeq is set when the server accepted the entry at a sequence this
	// device has not pulled up to yet; the entry then waits for the pull that
	// folds it into the base copy and is never appended again.
	AckedSeq int64 `json:"ackedSeq,omitempty"`
}

// MatchesScope reports whether the outbox entry belongs to the exact scope.
func (e OutboxEntry) MatchesScope(scope conflictcheckpoint.Scope) bool {
	return e.ServerID == scope.ServerID &&
		e.AccountID == scope.AccountID &&
		e.WorkspaceID == scope.WorkspaceID
}

// ToBatch constructs the wire ChangeBatch for this outbox entry.
func (e OutboxEntry) ToBatch() ChangeBatch {
	return ChangeBatch{
		Version:      BatchFormatVersion,
		ChangeID:     e.ChangeID,
		WorkspaceID:  e.WorkspaceID,
		DeviceID:     e.DeviceID,
		BaseSeq:      e.BaseSeq,
		Kind:         e.Kind,
		Changes:      e.Changes,
		SnapshotJSON: e.SnapshotJSON,
		CreatedAt:    e.QueuedAt,
	}
}

// OutboxForScope returns only the entries belonging to scope, preserving FIFO
// append order. Entries belonging to other accounts/servers/workspaces remain
// untouched (fail-closed isolation).
func OutboxForScope(entries []OutboxEntry, scope conflictcheckpoint.Scope) []OutboxEntry {
	if scope.Validate() != nil {
		return nil
	}
	var out []OutboxEntry
	for _, e := range entries {
		if e.MatchesScope(scope) {
			out = append(out, e)
		}
	}
	return out
}

// EnqueueOutbox appends entry to the outbox without ever overwriting an
// existing newer entry. If an entry with the exact same ChangeID is already
// queued, it is kept as-is (idempotent).
func EnqueueOutbox(entries []OutboxEntry, entry OutboxEntry) []OutboxEntry {
	for _, existing := range entries {
		if existing.ChangeID == entry.ChangeID {
			return entries
		}
	}
	if entry.Kind == BatchKindRecords {
		entry.Changes = store.CoalesceChanges(entry.Changes)
		if len(entry.Changes) == 0 {
			return entries
		}
	}
	parts := SplitOutboxEntry(entry)
	out := make([]OutboxEntry, len(entries), len(entries)+len(parts))
	copy(out, entries)
	return append(out, parts...)
}

// MaxRecordBatchBytes is the most record JSON one outbox entry carries. The
// server refuses a change blob over its size limit (1 MiB by default) and
// encryption makes a blob larger than its plain text, so a big edit such as a
// bank's full history is sent as several entries of at most this size.
const MaxRecordBatchBytes = 256 << 10

// SplitOutboxEntry splits a records entry whose changes add up to more than
// MaxRecordBatchBytes into several entries, in order, each under the limit
// (a single change larger than the limit travels alone). The first part keeps
// the entry's ChangeID and the others add "~2", "~3"…, so splitting the same
// entry again gives the same IDs and a retried append stays idempotent. Other
// entries are returned unchanged.
func SplitOutboxEntry(entry OutboxEntry) []OutboxEntry {
	if entry.Kind != BatchKindRecords || entry.AckedSeq != 0 || len(entry.Changes) < 2 {
		return []OutboxEntry{entry}
	}
	var groups [][]store.RecordChange
	var cur []store.RecordChange
	size := 0
	for _, c := range entry.Changes {
		n := recordChangeSize(c)
		if len(cur) > 0 && size+n > MaxRecordBatchBytes {
			groups = append(groups, cur)
			cur, size = nil, 0
		}
		cur = append(cur, c)
		size += n
	}
	groups = append(groups, cur)
	if len(groups) == 1 {
		return []OutboxEntry{entry}
	}
	parts := make([]OutboxEntry, len(groups))
	for i, g := range groups {
		part := entry
		part.Changes = g
		if i > 0 {
			part.ChangeID = fmt.Sprintf("%s~%d", entry.ChangeID, i+1)
		}
		parts[i] = part
	}
	return parts
}

// SplitOversizedOutbox applies SplitOutboxEntry to every entry, keeping their
// order, and reports whether any entry was split. It moves entries queued
// before the split existed, which the server would refuse forever, out of the
// way.
func SplitOversizedOutbox(entries []OutboxEntry) ([]OutboxEntry, bool) {
	out := make([]OutboxEntry, 0, len(entries))
	split := false
	for _, e := range entries {
		parts := SplitOutboxEntry(e)
		split = split || len(parts) > 1
		out = append(out, parts...)
	}
	return out, split
}

// recordChangeSize is the size of a change's JSON; a change that cannot be
// encoded counts as nothing here and fails later, at encoding.
func recordChangeSize(c store.RecordChange) int {
	raw, err := json.Marshal(c)
	if err != nil {
		return 0
	}
	return len(raw)
}

// RemoveOutboxByIDs drops acknowledged entries by ChangeID while leaving any
// newer entries that arrived concurrently completely intact.
func RemoveOutboxByIDs(entries []OutboxEntry, changeIDs map[string]bool) []OutboxEntry {
	if len(entries) == 0 || len(changeIDs) == 0 {
		return entries
	}
	out := make([]OutboxEntry, 0, len(entries))
	for _, e := range entries {
		if !changeIDs[e.ChangeID] {
			out = append(out, e)
		}
	}
	return out
}

// MarkOutboxAttempt records a failed attempt on the matching ChangeIDs without
// dropping or reverting any newer entries that arrived while the push ran.
func MarkOutboxAttempt(entries []OutboxEntry, changeIDs map[string]bool, errMsg string) []OutboxEntry {
	out := make([]OutboxEntry, len(entries))
	copy(out, entries)
	for i := range out {
		if changeIDs[out[i].ChangeID] {
			out[i].Attempts++
			out[i].LastError = errMsg
		}
	}
	return out
}

// ClearOutboxForScope removes all outbox entries belonging to scope (used when
// a workspace's sync state is discarded, for example when it is deleted).
func ClearOutboxForScope(entries []OutboxEntry, scope conflictcheckpoint.Scope) []OutboxEntry {
	out := make([]OutboxEntry, 0, len(entries))
	for _, e := range entries {
		if !e.MatchesScope(scope) {
			out = append(out, e)
		}
	}
	return out
}

// replaceScopeOutbox swaps the scope's entries in a shared outbox for scoped,
// keeping every other scope's entries in place.
func replaceScopeOutbox(all []OutboxEntry, scope conflictcheckpoint.Scope, scoped []OutboxEntry) []OutboxEntry {
	out := ClearOutboxForScope(all, scope)
	return append(out, scoped...)
}

// DetectLogTruncation reports whether server-side retention pruning has removed
// log entries between the client's applied cursor (since) and the returned page.
// Because v2 BlobSync sequences are strictly gap-free (1, 2, 3, ...), any gap
// after since+1 (or an empty page while since < head) means the client must
// bootstrap from GetSnapshot before replaying the tail.
func DetectLogTruncation(since, head int64, changes []backendrpc.BlobChange) bool {
	if head <= since {
		return false
	}
	if len(changes) == 0 {
		return true
	}
	return changes[0].Seq > since+1
}

// HashBytes returns the lowercase hex SHA-256 digest of b.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// BaseCopy is this device's copy of the server state at Seq: every record as
// the change log left it. It is the common ancestor for rebasing local commits
// and the reference that untracked local changes are diffed against. It is
// stored encrypted at rest with the rest of the sync state.
type BaseCopy struct {
	ServerID    string            `json:"serverId"`
	AccountID   string            `json:"accountId"`
	WorkspaceID string            `json:"workspaceId"`
	Seq         int64             `json:"seq"`
	Records     []store.RecordRow `json:"records"`
	// Shown is this device's own view of base records that differ here:
	// device-only settings, rows the app adds when it loads a copy, or (a
	// null value) rows loading leaves out. Records stays the server's values
	// exactly; Shown never leaves the device.
	Shown []store.RecordRow `json:"shown,omitempty"`
}

// Scope returns the scope the base copy belongs to.
func (b BaseCopy) Scope() conflictcheckpoint.Scope {
	return conflictcheckpoint.Scope{ServerID: b.ServerID, AccountID: b.AccountID, WorkspaceID: b.WorkspaceID}
}

// HeldConflict is one record changed differently on this device and on the
// server, held until the person decides. Ours stays visible locally; nothing
// for the record is pushed meanwhile. See docs/GIT_LIKE_SYNC.md rule 5.
type HeldConflict struct {
	Table             string            `json:"table"`
	ID                string            `json:"id"`
	Kind              syncconflict.Kind `json:"kind"`
	Base              json.RawMessage   `json:"base,omitempty"`
	Ours              json.RawMessage   `json:"ours,omitempty"`
	Theirs            json.RawMessage   `json:"theirs,omitempty"`
	AutoMerged        json.RawMessage   `json:"autoMerged,omitempty"`
	ConflictingFields []string          `json:"conflictingFields,omitempty"`
	OursChangedAt     time.Time         `json:"oursChangedAt"`
	TheirsChangedAt   time.Time         `json:"theirsChangedAt"`
	TheirsSeq         int64             `json:"theirsSeq"`
	TheirsDevice      string            `json:"theirsDevice,omitempty"`
	TheirsAuthorID    string            `json:"theirsAuthorId,omitempty"`
	// OursChanged is set when this device edits the record again while it is
	// held, so the next cycle merges it again.
	OursChanged bool `json:"oursChanged,omitempty"`
}

// Key returns the record key of the held conflict.
func (h HeldConflict) Key() RecordKey { return RecordKey{Table: h.Table, ID: h.ID} }

// SyncState is everything one sync step changes, written together so the base
// copy, cursor, outbox and held conflicts never disagree after a crash.
type SyncState struct {
	Cursor    WorkspaceCursor
	Base      *BaseCopy
	Outbox    []OutboxEntry
	Conflicts []HeldConflict
}

// StoredConflict is the whole-copy conflict checkpoint written by versions
// before git-like sync. The engine only reads it once, on upgrade, to decide
// that the device's copy is not known to be clean; the archived copies stay
// downloadable from the app.
type StoredConflict struct {
	Checkpoint     conflictcheckpoint.Checkpoint `json:"checkpoint"`
	LocalJSON      json.RawMessage               `json:"localJson"`
	ServerJSON     json.RawMessage               `json:"serverJson"`
	ServerHeadSeq  int64                         `json:"serverHeadSeq"`
	RequiresReview bool                          `json:"requiresReview,omitempty"`
	CollidingKeys  []RecordKey                   `json:"collidingKeys,omitempty"`
	PendingChanges []store.RecordChange          `json:"pendingChanges,omitempty"`
}
