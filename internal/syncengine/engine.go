// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/backoff"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// Sentinel errors returned by platform adapters so the engine can classify
// attention-required states cleanly without string matching.
var (
	ErrDataProtectionRequired = errors.New("syncengine: data protection passcode is required")
	ErrDatasetLocked          = errors.New("syncengine: dataset is locked")
	ErrWrongPasscode          = errors.New("syncengine: dataset encrypted with a different passcode")
	ErrIdentityUnknown        = errors.New("syncengine: signed-in account is unknown")
	ErrWorkspaceDeleted       = errors.New("syncengine: remote workspace has been deleted")
	ErrOffline                = errors.New("syncengine: device is offline")
	// ErrHeadMoved means the server refused an append because another device
	// appended first; the device pulls, rebases and tries again.
	ErrHeadMoved = errors.New("syncengine: head-moved")
	// ErrServerHistoryLost means the server holds less than this device
	// already synced (it was emptied, or restored to an earlier point). Sync
	// stays paused, sending and changing nothing, until the person answers
	// ServerHistoryLostQuestion; yes is UploadAfterLostHistory.
	ErrServerHistoryLost = errors.New("syncengine: the server lost this workspace's history")
	// ErrNoSuchConflict means a resolution named a record that is not waiting
	// for a decision.
	ErrNoSuchConflict = errors.New("syncengine: that record is not waiting for a decision")
	// ErrLocalChangedDuringSync means this device's data changed while sync
	// was applying; nothing was overwritten and sync tries again.
	ErrLocalChangedDuringSync = errors.New("syncengine: this device's data changed during sync; trying again")
)

// StatusSnapshot is the observable sync status published to the UI after every
// state transition.
type StatusSnapshot struct {
	Phase        syncstate.SyncPhase `json:"state"`
	Pending      int                 `json:"pending"`
	Conflicts    int                 `json:"conflicts,omitempty"`
	AppliedSeq   int64               `json:"appliedSeq"`
	LastSyncedAt time.Time           `json:"lastSyncedAt,omitempty"`
	Message      string              `json:"message,omitempty"`
	NextRetryAt  time.Time           `json:"nextRetryAt,omitempty"`
	// HistoryLost is true while sync waits for the answer to
	// ServerHistoryLostQuestion.
	HistoryLost bool `json:"historyLost,omitempty"`
}

// ServerHistoryLostQuestion is the one decision a device asks for when the
// server lost the history it had synced.
const ServerHistoryLostQuestion = "The server lost its history. Upload everything from this device?"

// WorkspaceDeletedMessage is what a device shows after the server copy of its
// household was deleted, here or on another device.
const WorkspaceDeletedMessage = "The server copy of this household was deleted. Everything on this device is still here. Turn off sync on this device to stop seeing this."

// Transport abstracts the cashflux.v2.BlobSync RPC surface.
type Transport interface {
	AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error)
	ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error)
	PutSnapshot(ctx context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error)
	GetSnapshot(ctx context.Context, req backendrpc.GetSnapshotRequest) (backendrpc.GetSnapshotResponse, error)
}

// Cipher encrypts outbound v2 batches/snapshots and decrypts inbound blobs.
type Cipher interface {
	Ready() error
	Encrypt(ctx context.Context, plain []byte) ([]byte, error)
	Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error)
}

// LocalDataset abstracts the live local store. Applying never reloads the page
// and never records the applied data as this device's own edits.
type LocalDataset interface {
	// ExportRedactedJSON exports the dataset without device secrets.
	ExportRedactedJSON() ([]byte, error)
	// Records reads every synced record (see store.SQLiteStore.Records).
	Records() ([]store.RecordRow, error)
	// ApplyRemoteChanges writes changes atomically only if every record
	// still holds its Before; otherwise it returns store.ErrRecordChanged.
	ApplyRemoteChanges(changes []store.RecordChange) error
	// ApplyRemoteSnapshot replaces the whole dataset. The engine uses it only
	// for a device holding nothing of its own (a fresh install).
	ApplyRemoteSnapshot(snapshotJSON []byte) error
}

// StateStore persists, encrypted at rest, the per-workspace sync state: the
// cursor, the base copy, the outbox and the held conflicts.
type StateStore interface {
	LoadCursor(scope conflictcheckpoint.Scope) (WorkspaceCursor, error)
	SaveCursor(cursor WorkspaceCursor) error
	LoadOutbox() ([]OutboxEntry, error)
	SaveOutbox(entries []OutboxEntry) error
	// LoadBase returns nil when no base copy is stored.
	LoadBase(scope conflictcheckpoint.Scope) (*BaseCopy, error)
	LoadConflicts(scope conflictcheckpoint.Scope) ([]HeldConflict, error)
	// SaveSyncState writes the cursor, base (unless nil), the whole outbox and
	// the scope's held conflicts in one atomic write.
	SaveSyncState(scope conflictcheckpoint.Scope, state SyncState) error
	// LoadLegacyConflict returns a whole-copy conflict left by an older
	// version, or nil.
	LoadLegacyConflict(scope conflictcheckpoint.Scope) (*StoredConflict, error)
	ClearLegacyConflict(scope conflictcheckpoint.Scope) error
}

// Config configures an Engine instance.
type Config struct {
	Scope            conflictcheckpoint.Scope
	DeviceID         string
	DeviceLabel      string
	SnapshotInterval int
	PageLimit        int
	BaseBackoff      time.Duration
	MaxBackoff       time.Duration
	// PushRetries bounds how often one cycle pulls again after another device
	// appended first (default 5); PushRetryDelay is the first wait between
	// those attempts, doubling each time (default 250ms).
	PushRetries    int
	PushRetryDelay time.Duration
	Now            func() time.Time
	NewID          func() string
	Logger         *slog.Logger
	OnStatus       func(StatusSnapshot)
	// OnConflictsChanged is called with the number of held records whenever
	// the conflict set changes.
	OnConflictsChanged func(count int)
	// SchedulePush asks the host to run a sync cycle soon (after a resolution).
	SchedulePush func()
	// HasLocalDataset reports whether this device holds data of its own. A
	// device without (a fresh install, sample data, a just-joined shared
	// workspace) takes the server copy as it is when it first syncs.
	HasLocalDataset func() bool
	// JoinedWorkspace reports that the local workspace was created empty to
	// receive a household that already exists on the server (a member's copy
	// of a shared workspace). Until this device has taken a server copy, only
	// its queued commits are its own work: it clones the server copy and
	// replays them on top, and nothing else it holds is offered.
	JoinedWorkspace func() bool
	// LocalizeRecord returns an incoming record with every device-local part
	// (fields that describe this device, not the workspace) taken from this
	// device's current value. Nil keeps incoming records unchanged.
	LocalizeRecord func(table, id string, incoming, local json.RawMessage) (json.RawMessage, error)
	// DisplayName names a record for the conflicts screen.
	DisplayName func(table string, record json.RawMessage) string
	// AuthorName turns a change author's account ID into a person's name.
	AuthorName func(userID string) string
	// DeviceName turns a device ID into its label.
	DeviceName func(deviceID string) string
	// ArchiveLegacyConflict keeps a whole-copy conflict from an older version
	// downloadable before the engine discards it on upgrade.
	ArchiveLegacyConflict func(context.Context, StoredConflict) error
	// KeepLocalCopy keeps this device's data (localJSON) beside the server
	// copy it is about to take (serverJSON), downloadable, before a device
	// with no record of syncing the workspace (never synced, or its sync
	// record was cleared) clones it. Nothing is uploaded. kept says what the
	// copy holds, so the person can be told plainly.
	KeepLocalCopy func(ctx context.Context, localJSON, serverJSON []byte, kept KeptCopy) error
	// AppBookkeeping reports the rows the app keeps for itself that no
	// person would judge (a "last seen" marker, say). A clash on one takes
	// the incoming value without asking. Nil means none: every clash
	// outside the activity log waits for the person.
	AppBookkeeping func(table, id string) bool
	// AppBookkeepingFields lists, for a row that mixes a person's choices
	// with values the app writes by itself (when a job last ran, say), the
	// top-level fields that are pure bookkeeping. A clash confined to those
	// fields takes their incoming values; the person's fields still merge as
	// usual, and a clash on one of them waits. Nil means no such rows.
	AppBookkeepingFields func(table, id string) []string
}

// KeptCopy describes a device's earlier data saved before a clone.
type KeptCopy struct {
	// Records counts the household records the server lacks or holds
	// differently: what the person may want to look at in the saved copy.
	Records int
}

// Engine is the single serialized git-like sync coordinator for one workspace
// scope. Pull, push, resolutions and local enqueues all pass through opMu.
type Engine struct {
	cfg       Config
	transport Transport
	cipher    Cipher
	local     LocalDataset
	state     StateStore

	opMu sync.Mutex

	runMu               sync.Mutex
	running             bool
	pendingRun          bool
	offline             bool
	runningCancel       context.CancelFunc
	consecutiveFailures int
	status              StatusSnapshot
	idCounter           uint64
}

// New constructs a validated v2 sync Engine.
func New(cfg Config, transport Transport, cipher Cipher, local LocalDataset, state StateStore) (*Engine, error) {
	if err := cfg.Scope.Validate(); err != nil {
		return nil, fmt.Errorf("syncengine: invalid scope: %w", err)
	}
	if cfg.DeviceID == "" {
		return nil, errors.New("syncengine: device ID is required")
	}
	if transport == nil || cipher == nil || local == nil || state == nil {
		return nil, errors.New("syncengine: transport, cipher, local dataset, and state store are required")
	}
	if cfg.SnapshotInterval <= 0 {
		cfg.SnapshotInterval = DefaultSnapshotInterval
	}
	if cfg.PageLimit <= 0 || cfg.PageLimit > 1000 {
		cfg.PageLimit = 250
	}
	if cfg.BaseBackoff <= 0 {
		cfg.BaseBackoff = 2 * time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 2 * time.Minute
	}
	if cfg.PushRetries <= 0 {
		cfg.PushRetries = 5
	}
	if cfg.PushRetryDelay < 0 {
		cfg.PushRetryDelay = 0
	} else if cfg.PushRetryDelay == 0 {
		cfg.PushRetryDelay = 250 * time.Millisecond
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	status := StatusSnapshot{Phase: syncstate.PhaseLocal}
	if held, err := state.LoadConflicts(cfg.Scope); err == nil {
		// Records already waiting for a decision stay counted from the first
		// status on, not only after the first sync.
		status.Conflicts = len(held)
	}
	return &Engine{
		cfg:       cfg,
		transport: currentClientTransport{transport},
		cipher:    cipher,
		local:     local,
		state:     state,
		status:    status,
	}, nil
}

// Status returns the latest published StatusSnapshot.
func (e *Engine) Status() StatusSnapshot {
	e.runMu.Lock()
	defer e.runMu.Unlock()
	return e.status
}

func (e *Engine) setStatus(next StatusSnapshot, force bool) {
	e.runMu.Lock()
	if !force && !e.status.Phase.CanRoutineTransitionTo(next.Phase) {
		e.runMu.Unlock()
		return
	}
	e.status = next
	cb := e.cfg.OnStatus
	e.runMu.Unlock()
	if cb != nil {
		cb(next)
	}
}

// MarkUntracked records that the local dataset changed without the change
// reaching the outbox (an import, a restore, or an edit made while sync could
// not queue it). The next cycle diffs the dataset against the base copy and
// turns each difference into a record commit; nothing is uploaded whole.
func (e *Engine) MarkUntracked() error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	cursor, err := e.loadCursor()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	if cursor.Untracked {
		return nil
	}
	cursor.Untracked = true
	return e.state.SaveCursor(cursor)
}

// MarkReplaced records that the whole local dataset was replaced (an import,
// a restore, or any other whole-copy apply). Like MarkUntracked, the next
// cycle diffs the dataset against the base copy and sends its new and changed
// records as commits; unlike it, a record the replacement lacks is not
// deleted on the server but held for the user to decide.
func (e *Engine) MarkReplaced() error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	cursor, err := e.loadCursor()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	if cursor.Untracked && cursor.Replaced {
		return nil
	}
	cursor.Untracked, cursor.Replaced = true, true
	return e.state.SaveCursor(cursor)
}

// EnqueueRecords durably appends local record changes as one commit. A change
// to a record waiting for a decision updates this device's version of it
// instead: it is never pushed over the incoming version.
func (e *Engine) EnqueueRecords(changeID string, changes []store.RecordChange) error {
	changes = store.CoalesceChanges(changes)
	if len(changes) == 0 {
		return nil
	}
	e.opMu.Lock()
	defer e.opMu.Unlock()

	cursor, err := e.loadCursor()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	heldIndex := make(map[RecordKey]int, len(held))
	for i, h := range held {
		heldIndex[h.Key()] = i
	}
	// A change's before-image must be what this device was expected to hold.
	// An edit read before a pull landed and queued after it carries the old
	// value; queued as is, it would merge against the wrong ancestor. Such a
	// change is left to the next cycle's comparison of the store with the
	// base copy, which sees the edit against the right value.
	var expected *workset
	if base != nil {
		expected = e.newWorksetLocked(base, outbox, held)
	}
	var queued []store.RecordChange
	heldChanged := false
	var stale []RecordKey
	for _, c := range changes {
		k := RecordKey{Table: c.Table, ID: c.ID}
		if i, ok := heldIndex[k]; ok {
			held[i].Ours = c.After
			held[i].OursChangedAt = e.cfg.Now()
			held[i].OursChanged = true
			heldChanged = true
			continue
		}
		if expected != nil && !expected.sameOnThisDevice(k, expected.local(k), c.Before) {
			stale = append(stale, k)
			continue
		}
		queued = append(queued, c)
	}
	if len(stale) > 0 && !cursor.Untracked {
		e.cfg.Logger.Info("v2 local change read before the last pull; comparing the store instead", "workspace", e.cfg.Scope.WorkspaceID, "records", recordKeyList(stale))
		cursor.Untracked = true
		heldChanged = true // saves the cursor with the rest
	}
	if len(queued) > 0 {
		outbox = EnqueueOutbox(outbox, OutboxEntry{
			ChangeID:    changeID,
			ServerID:    e.cfg.Scope.ServerID,
			AccountID:   e.cfg.Scope.AccountID,
			WorkspaceID: e.cfg.Scope.WorkspaceID,
			DeviceID:    e.cfg.DeviceID,
			BaseSeq:     cursor.AppliedSeq,
			Kind:        BatchKindRecords,
			Changes:     queued,
			QueuedAt:    e.cfg.Now(),
		})
	}
	if heldChanged {
		if err := e.state.SaveSyncState(e.cfg.Scope, SyncState{Cursor: cursor, Outbox: outbox, Conflicts: held}); err != nil {
			return err
		}
	} else if err := e.state.SaveOutbox(outbox); err != nil {
		return err
	}
	cur := e.Status()
	cur.Pending = pendingCount(OutboxForScope(outbox, e.cfg.Scope))
	cur.Conflicts = len(held)
	e.setStatus(cur, true)
	return nil
}

// NotifyOffline marks the device offline without clobbering attention states.
func (e *Engine) NotifyOffline() {
	e.runMu.Lock()
	e.offline = true
	cur := e.status
	cancel := e.runningCancel
	e.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
	cur.Phase = syncstate.PhaseOffline
	e.setStatus(cur, false)
}

// NotifyOnline clears the offline flag and resets backoff so the next sync
// attempt runs immediately.
func (e *Engine) NotifyOnline() {
	e.runMu.Lock()
	e.offline = false
	e.consecutiveFailures = 0
	e.runMu.Unlock()
}

// NextRetryDelay returns the exponential backoff delay for the current failure
// streak, or 0 when healthy.
func (e *Engine) NextRetryDelay() time.Duration {
	e.runMu.Lock()
	failures := e.consecutiveFailures
	e.runMu.Unlock()
	if failures <= 0 {
		return 0
	}
	return backoff.Delay(failures-1, e.cfg.BaseBackoff, e.cfg.MaxBackoff)
}

// RequestSync runs SyncOnce and coalesces any concurrent requests that arrive
// while a cycle is already running (guaranteeing watch events and edits are
// never silently dropped).
func (e *Engine) RequestSync(ctx context.Context) error {
	e.runMu.Lock()
	if e.running {
		e.pendingRun = true
		e.runMu.Unlock()
		return nil
	}
	e.running = true
	e.pendingRun = false
	runCtx, cancel := context.WithCancel(ctx)
	e.runningCancel = cancel
	e.runMu.Unlock()

	defer func() {
		cancel()
		e.runMu.Lock()
		e.running = false
		e.runningCancel = nil
		e.runMu.Unlock()
	}()

	var lastErr error
	for {
		lastErr = e.SyncOnce(runCtx)
		e.runMu.Lock()
		again := e.pendingRun && ctx.Err() == nil && (lastErr == nil || (errors.Is(lastErr, context.Canceled) && !e.offline))
		e.pendingRun = false
		if again && runCtx.Err() != nil {
			cancel()
			runCtx, cancel = context.WithCancel(ctx)
			e.runningCancel = cancel
		}
		e.runMu.Unlock()
		if !again {
			return lastErr
		}
	}
}

// SyncOnce executes one serialized cycle: pull and rebase, push (pulling
// again when another device appended first), then compaction.
func (e *Engine) SyncOnce(ctx context.Context) error {
	e.opMu.Lock()
	defer e.opMu.Unlock()
	return e.syncOnceLocked(ctx)
}

func (e *Engine) syncOnceLocked(ctx context.Context) error {
	e.runMu.Lock()
	isOffline := e.offline
	e.runMu.Unlock()

	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	pending := pendingCount(OutboxForScope(outbox, e.cfg.Scope))
	cursor, err := e.loadCursor()
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return e.recordStateReadFailure(err)
	}
	if err := e.cipher.Ready(); err != nil {
		e.setStatus(StatusSnapshot{Phase: classifyCipherError(err), Pending: pending, Conflicts: len(held), AppliedSeq: cursor.AppliedSeq, Message: err.Error()}, true)
		return err
	}
	if isOffline {
		e.setStatus(StatusSnapshot{Phase: syncstate.PhaseOffline, Pending: pending, Conflicts: len(held), AppliedSeq: cursor.AppliedSeq, Message: ConflictsMessage(len(held))}, false)
		return ErrOffline
	}
	if cursor.HistoryLost {
		// Paused until the person answers; nothing is read or sent.
		return e.recordFailureLocked(cursor, ErrServerHistoryLost)
	}
	// Records still waiting for a decision keep saying so while a cycle runs.
	e.setStatus(StatusSnapshot{Phase: syncstate.PhaseSyncing, Pending: pending, Conflicts: len(held), AppliedSeq: cursor.AppliedSeq, Message: ConflictsMessage(len(held))}, true)

	head, err := e.ensureBaseLocked(ctx, &cursor)
	if err != nil {
		return e.recordFailureLocked(cursor, err)
	}
	delay := e.cfg.PushRetryDelay
	for attempt := 0; ; attempt++ {
		if head, err = e.pullLocked(ctx, &cursor); err != nil {
			return e.recordFailureLocked(cursor, err)
		}
		again, err := e.pushLocked(ctx, &cursor)
		if err == nil && !again {
			break
		}
		if err != nil && !errors.Is(err, ErrHeadMoved) {
			return e.recordFailureLocked(cursor, err)
		}
		if attempt >= e.cfg.PushRetries {
			if err == nil {
				err = ErrHeadMoved
			}
			return e.recordFailureLocked(cursor, fmt.Errorf("other devices kept changing this workspace; will try again: %w", err))
		}
		e.cfg.Logger.Info("v2 push raced another device; pulling again", "workspace", e.cfg.Scope.WorkspaceID, "attempt", attempt+1)
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return e.recordFailureLocked(cursor, ctx.Err())
			case <-timer.C:
			}
			delay *= 2
		}
	}
	if cursor.AppliedSeq > head {
		// This cycle's own commits moved the head, appended exactly on top of
		// the head it pulled.
		head = cursor.AppliedSeq
	}
	if err := e.maybeUploadSnapshotLocked(ctx, &cursor, head); err != nil {
		// Compaction failure is non-fatal to already-appended changes.
		e.cfg.Logger.Warn("v2 snapshot compaction skipped", "workspace", e.cfg.Scope.WorkspaceID, "err", err)
	}
	outbox, _ = e.state.LoadOutbox()
	held, _ = e.state.LoadConflicts(e.cfg.Scope)
	e.runMu.Lock()
	e.consecutiveFailures = 0
	e.runMu.Unlock()
	e.setStatus(StatusSnapshot{
		Phase:        syncstate.PhaseSynced,
		Pending:      pendingCount(OutboxForScope(outbox, e.cfg.Scope)),
		Conflicts:    len(held),
		AppliedSeq:   cursor.AppliedSeq,
		LastSyncedAt: e.cfg.Now(),
		Message:      ConflictsMessage(len(held)),
	}, true)
	return nil
}

// ConflictsMessage is the plain-English status for held records, or "" when
// there are none.
func ConflictsMessage(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return "1 item needs your decision"
	default:
		return fmt.Sprintf("%d items need your decision", n)
	}
}

func pendingCount(entries []OutboxEntry) int {
	n := 0
	for _, e := range entries {
		if e.AckedSeq == 0 {
			n++
		}
	}
	return n
}

func (e *Engine) loadCursor() (WorkspaceCursor, error) {
	cursor, err := e.state.LoadCursor(e.cfg.Scope)
	if err != nil {
		return cursor, err
	}
	if cursor.ServerID == "" {
		cursor.ServerID = e.cfg.Scope.ServerID
		cursor.AccountID = e.cfg.Scope.AccountID
		cursor.WorkspaceID = e.cfg.Scope.WorkspaceID
	}
	return cursor, nil
}

// Preserve the last known pending count when protected sync state cannot be
// read. Reporting zero or synced would hide work that has not been recovered.
func (e *Engine) recordStateReadFailure(err error) error {
	status := e.Status()
	status.Phase = syncstate.PhaseError
	status.Message = err.Error()
	e.setStatus(status, true)
	return err
}

func (e *Engine) recordFailureLocked(cursor WorkspaceCursor, err error) error {
	outbox, _ := e.state.LoadOutbox()
	held, _ := e.state.LoadConflicts(e.cfg.Scope)
	phase := classifySyncError(err)
	e.runMu.Lock()
	isOffline := e.offline
	e.runMu.Unlock()
	if isOffline && errors.Is(err, context.Canceled) {
		phase = syncstate.PhaseOffline
	}
	var nextRetry time.Time
	if phase == syncstate.PhaseError || phase == syncstate.PhaseOffline {
		e.runMu.Lock()
		e.consecutiveFailures++
		delay := backoff.Delay(e.consecutiveFailures-1, e.cfg.BaseBackoff, e.cfg.MaxBackoff)
		e.runMu.Unlock()
		nextRetry = e.cfg.Now().Add(delay)
	}
	status := StatusSnapshot{
		Phase:       phase,
		Pending:     pendingCount(OutboxForScope(outbox, e.cfg.Scope)),
		Conflicts:   len(held),
		AppliedSeq:  cursor.AppliedSeq,
		Message:     err.Error(),
		NextRetryAt: nextRetry,
	}
	if errors.Is(err, ErrServerHistoryLost) {
		status.Message, status.HistoryLost = ServerHistoryLostQuestion, true
	}
	if isWorkspaceDeleted(err) {
		// The server never takes this workspace back, so trying again is no use.
		status.Message, status.NextRetryAt = WorkspaceDeletedMessage, time.Time{}
	}
	e.setStatus(status, true)
	return err
}

func classifyCipherError(err error) syncstate.SyncPhase {
	switch {
	case errors.Is(err, ErrDataProtectionRequired):
		return syncstate.PhaseNeedsDataProtection
	case errors.Is(err, ErrWrongPasscode):
		return syncstate.PhaseLockedDifferentPasscode
	case errors.Is(err, ErrDatasetLocked):
		return syncstate.PhaseLocked
	default:
		return syncstate.PhaseError
	}
}

func classifySyncError(err error) syncstate.SyncPhase {
	switch {
	case errors.Is(err, ErrDataProtectionRequired):
		return syncstate.PhaseNeedsDataProtection
	case errors.Is(err, ErrWrongPasscode):
		return syncstate.PhaseLockedDifferentPasscode
	case errors.Is(err, ErrDatasetLocked):
		return syncstate.PhaseLocked
	case errors.Is(err, ErrIdentityUnknown):
		return syncstate.PhaseIdentityUnknown
	case errors.Is(err, ErrOffline):
		return syncstate.PhaseOffline
	case errors.Is(err, ErrServerHistoryLost):
		return syncstate.PhaseConflict
	default:
		return syncstate.PhaseError
	}
}

// isWorkspaceDeleted recognizes the server's refusal of a workspace whose
// server copy was deleted.
func isWorkspaceDeleted(err error) bool {
	return err != nil && (errors.Is(err, ErrWorkspaceDeleted) || strings.Contains(err.Error(), "workspace has been deleted"))
}

// isHeadMoved recognizes the server's refusal of a conditional append.
func isHeadMoved(err error) bool {
	return err != nil && (errors.Is(err, ErrHeadMoved) || strings.Contains(err.Error(), "head-moved"))
}

// newWorksetLocked builds the step model from the stored state.
func (e *Engine) newWorksetLocked(base *BaseCopy, outbox []OutboxEntry, held []HeldConflict) *workset {
	w := newWorkset(base, OutboxForScope(outbox, e.cfg.Scope), held, OutboxEntry{
		ServerID:    e.cfg.Scope.ServerID,
		AccountID:   e.cfg.Scope.AccountID,
		WorkspaceID: e.cfg.Scope.WorkspaceID,
		DeviceID:    e.cfg.DeviceID,
	}, e.cfg.Now, e.nextID)
	if base == nil {
		w.baseSeq = 0
	}
	if e.cfg.LocalizeRecord != nil {
		w.localize = func(k RecordKey, incoming, local json.RawMessage) (json.RawMessage, error) {
			if incoming == nil || local == nil {
				return incoming, nil
			}
			return e.cfg.LocalizeRecord(k.Table, k.ID, incoming, local)
		}
	}
	w.autoResolve = func(h HeldConflict) (syncconflict.Resolution, bool) {
		return autoResolvePolicy(h, e.cfg.AppBookkeeping, e.cfg.AppBookkeepingFields)
	}
	return w
}

// autoResolvePolicy settles, without asking, conflicts on rows the app writes
// by itself, which no person could judge:
//   - Activity rows are this device's own history, so a same-ID clash keeps
//     both and anything else takes the incoming row;
//   - rows bookkeeping says are pure app bookkeeping (a "last seen" marker,
//     say) take the incoming value;
//   - a clash confined to fields bookkeepingFields names takes the incoming
//     value of each such field, keeping the merge of every other field.
//
// Everything else waits for the person: household records, household
// settings, and every stored preference or per-person setting, whose loss
// someone would notice.
func autoResolvePolicy(h HeldConflict, bookkeeping func(table, id string) bool, bookkeepingFields func(table, id string) []string) (syncconflict.Resolution, bool) {
	settle := func(choice syncconflict.Choice) (syncconflict.Resolution, bool) {
		return syncconflict.Resolution{Table: h.Table, ID: h.ID, Choice: choice}, true
	}
	if h.Table == "audit_log" {
		if h.Kind == syncconflict.KindCreateCreate {
			return settle(syncconflict.ChoiceBoth)
		}
		return settle(syncconflict.ChoiceTheirs)
	}
	if bookkeeping != nil && bookkeeping(h.Table, h.ID) {
		return settle(syncconflict.ChoiceTheirs)
	}
	if bookkeepingFields == nil || h.Kind != syncconflict.KindEditEdit || len(h.ConflictingFields) == 0 {
		return syncconflict.Resolution{}, false
	}
	allowed := map[string]bool{}
	for _, f := range bookkeepingFields(h.Table, h.ID) {
		allowed[f] = true
	}
	fields := make(map[string]syncconflict.Side, len(h.ConflictingFields))
	for _, f := range h.ConflictingFields {
		if !allowed[f] {
			return syncconflict.Resolution{}, false
		}
		fields[f] = syncconflict.SideTheirs
	}
	return syncconflict.Resolution{Table: h.Table, ID: h.ID, Choice: syncconflict.ChoiceFields, Fields: fields}, true
}

// commitWorksetLocked applies the step to the local store (guarded against
// edits made meanwhile), then saves the base copy, cursor, outbox and held
// conflicts together. The store goes first: a crash in between leaves the
// store ahead of the base, which the next cycle reconciles as identical
// changes on both sides.
func (e *Engine) commitWorksetLocked(w *workset, cursor *WorkspaceCursor, base *BaseCopy) error {
	w.dropEmptyRebased()
	if changes := w.localChanges(); len(changes) > 0 {
		if err := e.local.ApplyRemoteChanges(changes); err != nil {
			if errors.Is(err, store.ErrRecordChanged) {
				return ErrLocalChangedDuringSync
			}
			return fmt.Errorf("apply synced changes: %w", err)
		}
	}
	tmpl := BaseCopy{ServerID: e.cfg.Scope.ServerID, AccountID: e.cfg.Scope.AccountID, WorkspaceID: e.cfg.Scope.WorkspaceID}
	if base != nil {
		tmpl = *base
	}
	all, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	if w.baseSeq != cursor.AppliedSeq {
		cursor.AppliedChangeID = w.baseChangeID
	}
	cursor.AppliedSeq = w.baseSeq
	if err := e.state.SaveSyncState(e.cfg.Scope, SyncState{
		Cursor:    *cursor,
		Base:      w.baseCopy(tmpl),
		Outbox:    replaceScopeOutbox(all, e.cfg.Scope, w.outbox),
		Conflicts: w.heldList(),
	}); err != nil {
		return fmt.Errorf("save sync state: %w", err)
	}
	if w.changedHeld && e.cfg.OnConflictsChanged != nil {
		e.cfg.OnConflictsChanged(len(w.held))
	}
	return nil
}

// pullLocked fetches the server changes after the base copy and rebases them
// under this device's local commits. It returns the server head.
func (e *Engine) pullLocked(ctx context.Context, cursor *WorkspaceCursor) (int64, error) {
	var head int64
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		head, err = e.pullOnceLocked(ctx, cursor)
		if !errors.Is(err, ErrLocalChangedDuringSync) {
			return head, err
		}
		// An edit landed while the changes were prepared. Capture it as a
		// local commit and rebase again; nothing was overwritten.
		e.cfg.Logger.Info("v2 local data changed during sync; capturing it and retrying", "workspace", e.cfg.Scope.WorkspaceID)
		cursor.Untracked = true
		if saveErr := e.state.SaveCursor(*cursor); saveErr != nil {
			return head, saveErr
		}
	}
	return head, err
}

func (e *Engine) pullOnceLocked(ctx context.Context, cursor *WorkspaceCursor) (int64, error) {
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return 0, err
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return 0, err
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return 0, err
	}
	firstPage, err := e.transport.ListChanges(ctx, backendrpc.ListChangesRequest{
		Workspace: e.cfg.Scope.WorkspaceID,
		Since:     cursor.AppliedSeq,
		Limit:     e.cfg.PageLimit,
	})
	if err != nil {
		return 0, fmt.Errorf("list v2 changes: %w", err)
	}
	if HistoryLost(*cursor, firstPage) {
		e.cfg.Logger.Warn("v2 server holds less than this device synced; pausing for the person's decision",
			"workspace", e.cfg.Scope.WorkspaceID, "appliedSeq", cursor.AppliedSeq, "head", firstPage.Head)
		cursor.HistoryLost = true
		if err := e.state.SaveCursor(*cursor); err != nil {
			return 0, err
		}
		return 0, ErrServerHistoryLost
	}
	if LogRolledBack(*cursor, firstPage) {
		return e.recloneAfterRollbackLocked(ctx, cursor)
	}
	head := firstPage.Head
	if head <= cursor.AppliedSeq && !cursor.Untracked && !heldNeedsRemerge(held) {
		return head, nil
	}
	w := e.newWorksetLocked(base, outbox, held)
	if cursor.Untracked {
		rows, err := e.local.Records()
		if err != nil {
			return head, fmt.Errorf("read this device's data: %w", err)
		}
		n, err := w.captureUntracked(rows, cursor.Replaced)
		if err != nil {
			return head, err
		}
		if n > 0 {
			e.cfg.Logger.Info("v2 untracked local changes turned into commits", "workspace", e.cfg.Scope.WorkspaceID, "records", n, "replaced", cursor.Replaced, "keys", recordKeyList(w.captured))
		}
	}
	for _, h := range w.heldList() {
		if !h.OursChanged {
			continue
		}
		cur := w.held[h.Key()]
		cur.OursChanged = false
		w.changedHeld = true
		w.markStart(h.Key())
		if err := w.remerge(cur); err != nil {
			return head, err
		}
	}
	batches := 0
	if head > cursor.AppliedSeq {
		if DetectLogTruncation(cursor.AppliedSeq, head, firstPage.Changes) {
			if firstPage, err = e.bootstrapFromSnapshotLocked(ctx, w, cursor.AppliedSeq); err != nil {
				return head, err
			}
		}
		n, newHead, err := e.rebasePagesLocked(ctx, w, firstPage, true)
		if err != nil {
			return head, err
		}
		batches, head = n, newHead
	}
	cursor.ChangesSinceSnapshot += batches
	cursor.Untracked, cursor.Replaced = false, false
	if err := e.commitWorksetLocked(w, cursor, base); err != nil {
		return head, err
	}
	return head, nil
}

// heldNeedsRemerge reports whether a held record's version on this device
// changed since it was last merged, so it may no longer conflict.
func heldNeedsRemerge(held []HeldConflict) bool {
	for _, h := range held {
		if h.OursChanged {
			return true
		}
	}
	return false
}

// bootstrapFromSnapshotLocked rebases onto the server's compacted snapshot
// when the log no longer reaches back to the base copy, and returns the first
// page of changes after it.
func (e *Engine) bootstrapFromSnapshotLocked(ctx context.Context, w *workset, since int64) (backendrpc.ListChangesResponse, error) {
	snap, err := e.transport.GetSnapshot(ctx, backendrpc.GetSnapshotRequest{Workspace: e.cfg.Scope.WorkspaceID})
	if err != nil {
		return backendrpc.ListChangesResponse{}, fmt.Errorf("get v2 snapshot: %w", err)
	}
	if !snap.Found || snap.CoversSeq <= since {
		return backendrpc.ListChangesResponse{}, errors.New("syncengine: remote change log was pruned and no snapshot is available")
	}
	rows, err := e.decryptSnapshotRows(ctx, snap.Blob)
	if err != nil {
		return backendrpc.ListChangesResponse{}, err
	}
	mode := serverStateExact
	if since > 0 {
		mode = serverStateGuarded
	}
	if err := w.applyServerState(rows, remoteMeta{Seq: snap.CoversSeq}, mode); err != nil {
		return backendrpc.ListChangesResponse{}, err
	}
	w.baseSeq, w.baseChangeID = snap.CoversSeq, ""
	page, err := e.transport.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: e.cfg.Scope.WorkspaceID, Since: snap.CoversSeq, Limit: e.cfg.PageLimit})
	if err != nil {
		return backendrpc.ListChangesResponse{}, fmt.Errorf("list v2 changes after snapshot: %w", err)
	}
	return page, nil
}

func (e *Engine) decryptSnapshotRows(ctx context.Context, blob []byte) ([]store.RecordRow, error) {
	plain, err := e.cipher.Decrypt(ctx, blob)
	if err != nil {
		return nil, fmt.Errorf("decrypt v2 snapshot: %w", err)
	}
	rows, err := store.DatasetRecords(plain)
	if err != nil {
		return nil, fmt.Errorf("read v2 snapshot: %w", err)
	}
	return rows, nil
}

// rebasePagesLocked walks the log from page onward, in order, folding this
// device's own accepted commits and rebasing everyone else's. With
// holdWholeCopies a whole copy in the log never deletes or overwrites a
// record: what it lacks or holds differently waits for the user to decide
// (the shape of a stale device, or an older app version, publishing its
// entire copy); only the records it adds arrive.
func (e *Engine) rebasePagesLocked(ctx context.Context, w *workset, page backendrpc.ListChangesResponse, holdWholeCopies bool) (int, int64, error) {
	wholeCopyMode := serverStateExact
	if holdWholeCopies {
		wholeCopyMode = serverStateHoldDifferences
	}
	head := page.Head
	pos := w.baseSeq
	batches := 0
	own := map[string]bool{}
	for _, entry := range w.outbox {
		own[entry.ChangeID] = true
	}
	for {
		for _, ch := range page.Changes {
			if ch.Seq <= pos {
				continue
			}
			pos = ch.Seq
			plain, err := e.cipher.Decrypt(ctx, ch.Blob)
			if err != nil {
				return batches, head, fmt.Errorf("decrypt v2 change seq %d: %w", ch.Seq, err)
			}
			batch, err := DecodeChangeBatch(plain)
			if err != nil {
				return batches, head, fmt.Errorf("decode v2 change seq %d: %w", ch.Seq, err)
			}
			meta := remoteMeta{Seq: ch.Seq, DeviceID: firstNonEmpty(ch.DeviceID, batch.DeviceID), AuthorID: ch.AuthorUserID, At: batch.CreatedAt}
			switch {
			case own[batch.ChangeID] && batch.Kind == BatchKindRecords:
				err = w.foldOwn(batch.ChangeID, batch.Changes, meta)
			case batch.Kind == BatchKindSnapshot:
				var rows []store.RecordRow
				if rows, err = store.DatasetRecords(batch.SnapshotJSON); err == nil {
					err = w.applyServerState(rows, meta, wholeCopyMode)
				}
			default:
				for _, c := range store.CoalesceChanges(batch.Changes) {
					if err = w.applyRemote(RecordKey{Table: c.Table, ID: c.ID}, c.After, meta); err != nil {
						break
					}
				}
			}
			if err != nil {
				return batches, head, fmt.Errorf("rebase v2 change seq %d: %w", ch.Seq, err)
			}
			w.baseSeq, w.baseChangeID = ch.Seq, ch.ChangeID
			batches++
		}
		if pos >= head || len(page.Changes) == 0 {
			break
		}
		var err error
		page, err = e.transport.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: e.cfg.Scope.WorkspaceID, Since: pos, Limit: e.cfg.PageLimit})
		if err != nil {
			return batches, head, fmt.Errorf("list next v2 change page: %w", err)
		}
		if page.Head > head {
			head = page.Head
		}
	}
	return batches, head, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// pushLocked appends the outbox on top of the base copy's sequence. It
// reports again when the cycle must pull before it is done: the server
// accepted the commits after changes this device has not pulled yet.
func (e *Engine) pushLocked(ctx context.Context, cursor *WorkspaceCursor) (bool, error) {
	all, err := e.state.LoadOutbox()
	if err != nil {
		return false, err
	}
	if resized, split := SplitOversizedOutbox(all); split {
		if err := e.state.SaveOutbox(resized); err != nil {
			return false, err
		}
		all = resized
	}
	var mine []OutboxEntry
	for _, entry := range OutboxForScope(all, e.cfg.Scope) {
		if entry.AckedSeq == 0 && entry.Kind == BatchKindRecords {
			mine = append(mine, entry)
		}
	}
	if len(mine) == 0 {
		return false, nil
	}
	wire := make([]backendrpc.BlobChange, 0, len(mine))
	attempted := make(map[string]bool, len(mine))
	for _, entry := range mine {
		entry.BaseSeq = cursor.AppliedSeq
		plain, err := entry.ToBatch().Encode()
		if err != nil {
			return false, err
		}
		enc, err := e.cipher.Encrypt(ctx, plain)
		if err != nil {
			return false, fmt.Errorf("encrypt v2 change batch %s: %w", entry.ChangeID, err)
		}
		wire = append(wire, backendrpc.BlobChange{ChangeID: entry.ChangeID, DeviceID: entry.DeviceID, Blob: enc})
		attempted[entry.ChangeID] = true
	}
	resp, err := e.transport.AppendChanges(ctx, backendrpc.AppendChangesRequest{
		Workspace:    e.cfg.Scope.WorkspaceID,
		Changes:      wire,
		ExpectedHead: cursor.AppliedSeq,
		RequireHead:  true,
	})
	if err != nil {
		if isHeadMoved(err) {
			return true, ErrHeadMoved
		}
		if latest, loadErr := e.state.LoadOutbox(); loadErr == nil {
			_ = e.state.SaveOutbox(MarkOutboxAttempt(latest, attempted, err.Error()))
		}
		return false, fmt.Errorf("append v2 changes: %w", err)
	}
	if len(resp.Seqs) != len(mine) {
		return false, fmt.Errorf("append v2 changes: server returned %d seqs for %d changes", len(resp.Seqs), len(mine))
	}
	contiguous := true
	for i, seq := range resp.Seqs {
		cursor.rememberAck(mine[i].ChangeID)
		if seq != cursor.AppliedSeq+int64(i)+1 {
			contiguous = false
		}
	}
	if !contiguous {
		// The server placed the commits after changes this device has not
		// seen (it did not check the expected head). Keep them, marked as
		// accepted, until the pull that folds them in.
		e.cfg.Logger.Warn("v2 server appended without checking the expected head", "workspace", e.cfg.Scope.WorkspaceID)
		for i := range all {
			for j, entry := range mine {
				if all[i].ChangeID == entry.ChangeID {
					all[i].AckedSeq = resp.Seqs[j]
				}
			}
		}
		if err := e.state.SaveOutbox(all); err != nil {
			return false, err
		}
		return true, e.state.SaveCursor(*cursor)
	}
	base, err := e.state.LoadBase(e.cfg.Scope)
	if err != nil {
		return false, err
	}
	held, err := e.state.LoadConflicts(e.cfg.Scope)
	if err != nil {
		return false, err
	}
	w := e.newWorksetLocked(base, all, held)
	for i, entry := range mine {
		if err := w.foldOwn(entry.ChangeID, entry.Changes, remoteMeta{Seq: resp.Seqs[i], DeviceID: e.cfg.DeviceID}); err != nil {
			return false, err
		}
		w.baseSeq, w.baseChangeID = resp.Seqs[i], entry.ChangeID
	}
	cursor.ChangesSinceSnapshot += len(mine)
	return false, e.commitWorksetLocked(w, cursor, base)
}

// maybeUploadSnapshotLocked uploads a compacted snapshot built from the base
// copy, which is the server state at its sequence by construction, so held
// records and unpushed commits never leak into it. It runs only when this
// device is at the head with nothing left to push.
func (e *Engine) maybeUploadSnapshotLocked(ctx context.Context, cursor *WorkspaceCursor, head int64) error {
	if cursor.AppliedSeq <= cursor.SnapshotSeq || cursor.AppliedSeq != head {
		return nil
	}
	if cursor.SnapshotSeq > 0 && cursor.ChangesSinceSnapshot < e.cfg.SnapshotInterval {
		return nil
	}
	outbox, err := e.state.LoadOutbox()
	if err != nil {
		return err
	}
	if len(OutboxForScope(outbox, e.cfg.Scope)) > 0 {
		return nil
	}
	err = e.putBaseSnapshotLocked(ctx, cursor)
	if errors.Is(err, ErrSnapshotNotCurrent) {
		// Another device already compacted at or past this head.
		cursor.SnapshotSeq, cursor.ChangesSinceSnapshot = cursor.AppliedSeq, 0
		return e.state.SaveCursor(*cursor)
	}
	return err
}

func (e *Engine) putBaseSnapshotLocked(ctx context.Context, cursor *WorkspaceCursor) error {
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
	enc, err := e.cipher.Encrypt(ctx, dataset)
	if err != nil {
		return err
	}
	resp, err := e.transport.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{
		Workspace: e.cfg.Scope.WorkspaceID,
		CoversSeq: base.Seq,
		Blob:      enc,
	})
	if err != nil {
		return err
	}
	if !resp.Accepted {
		return ErrSnapshotNotCurrent
	}
	cursor.SnapshotSeq = base.Seq
	cursor.ChangesSinceSnapshot = 0
	return e.state.SaveCursor(*cursor)
}

func (e *Engine) nextID() string {
	if e.cfg.NewID != nil {
		return e.cfg.NewID()
	}
	e.idCounter++
	return fmt.Sprintf("%s-%d-%d", e.cfg.DeviceID, e.cfg.Now().UnixNano(), e.idCounter)
}
