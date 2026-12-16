// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/atrest"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/backoff"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/id"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncengine"
	"github.com/monstercameron/CashFlux/internal/syncstate"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

const (
	v2CursorKeyPrefix   = "cashflux:v2:cursor:"
	v2OutboxStoreKey    = "cashflux:v2:outbox"
	v2ConflictKeyPrefix = "cashflux:v2:conflict:"
	// v2BaseKeyPrefix holds the base copy: the server state this device last
	// synced, encrypted at rest like every protected record.
	v2BaseKeyPrefix = "cashflux:v2:base:"
	// v2HeldKeyPrefix holds the records waiting for the person's decision.
	v2HeldKeyPrefix = "cashflux:v2:held:"
)

func init() {
	// Capture durable local record transitions directly inside the IndexedDB
	// commit callback so closing or reloading the browser can never drop dirty
	// state between local commit and v2 outbox enqueue.
	onLocalDatasetCommitted = enqueueLocalCommitForV2Sync
}

var v2SyncCoord = struct {
	mu          sync.Mutex
	engine      *syncengine.Engine
	scope       conflictcheckpoint.Scope
	watchCancel context.CancelFunc
	watchWake   chan struct{}
	retryTimer  *time.Timer
}{}

func v2ScopeKey(prefix string, scope conflictcheckpoint.Scope) string {
	return prefix + scope.ServerID + ":" + scope.AccountID + ":" + scope.WorkspaceID
}

func currentV2Scope() (conflictcheckpoint.Scope, bool) {
	if browserstore.Locked() {
		return conflictcheckpoint.Scope{}, false
	}
	pr := uistate.LoadPrefs().Normalize()
	if !backendSessionReady() || !backendConnectionActive(pr) {
		return conflictcheckpoint.Scope{}, false
	}
	userID := strings.TrimSpace(signedInUserID())
	if userID == "" {
		return conflictcheckpoint.Scope{}, false
	}
	serverID := strings.TrimSpace(currentDatasetServerID())
	if serverID == "" {
		return conflictcheckpoint.Scope{}, false
	}
	wsID := strings.TrimSpace(activeWorkspaceID())
	if wsID == "" {
		wsID = defaultWSID
	}
	scope := conflictcheckpoint.Scope{
		ServerID:    serverID,
		AccountID:   userID,
		WorkspaceID: wsID,
	}
	return scope, scope.Validate() == nil
}

// v2WorkerTransport adapts cashflux.v2.BlobSync RPCs over services.wasm using
// invokeAuthed (which provides single-flight reactive token refresh and
// per-endpoint connection pooling).
type v2WorkerTransport struct{}

func (v2WorkerTransport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	pr := uistate.LoadPrefs().Normalize()
	var resp backendrpc.AppendChangesResponse
	err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncAppendChanges, req, &resp)
	return resp, err
}

func (v2WorkerTransport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	pr := uistate.LoadPrefs().Normalize()
	var resp backendrpc.ListChangesResponse
	err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncListChanges, req, &resp)
	return resp, err
}

func (v2WorkerTransport) PutSnapshot(ctx context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error) {
	pr := uistate.LoadPrefs().Normalize()
	var resp backendrpc.PutSnapshotResponse
	err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncPutSnapshot, req, &resp)
	return resp, err
}

func (v2WorkerTransport) GetSnapshot(ctx context.Context, req backendrpc.GetSnapshotRequest) (backendrpc.GetSnapshotResponse, error) {
	pr := uistate.LoadPrefs().Normalize()
	var resp backendrpc.GetSnapshotResponse
	err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncGetSnapshot, req, &resp)
	return resp, err
}

// v2WebCryptoCipher encrypts/decrypts v2 change batches and snapshots with the
// active App Lock passcode (using the cached session PBKDF2 key in
// datasetcrypto.go) and handles incremental attachment blob offloading.
type v2WebCryptoCipher struct {
	workspaceID string
}

func (v2WebCryptoCipher) Ready() error {
	if !loadAppLock().Active() {
		return syncengine.ErrDataProtectionRequired
	}
	if activePasscode == "" {
		return syncengine.ErrDatasetLocked
	}
	return nil
}

func (c v2WebCryptoCipher) Encrypt(ctx context.Context, plain []byte) ([]byte, error) {
	if err := c.Ready(); err != nil {
		return nil, err
	}
	// Full snapshots need the committed artifact bytes before offloading them.
	// Otherwise a record whose bytes only exist in IndexedDB can be published as
	// a fileless snapshot even though its local metadata looks complete.
	if looksLikeFullDatasetJSON(plain) {
		return c.prepareSnapshot(ctx, plain)
	}
	plain, err := mapV2SnapshotBatch(plain, func(snapshot []byte) ([]byte, error) {
		// Snapshot batches use the same attachment and device-secret policy as
		// compacted snapshots. The outer batch is encrypted separately below.
		prepared, err := c.prepareSnapshot(ctx, snapshot)
		if err != nil {
			return nil, err
		}
		return decryptEnvelopeSync(prepared, activePasscode)
	})
	if err != nil {
		return nil, err
	}
	env, err := encryptDatasetSync(plain, activePasscode)
	if err != nil {
		return nil, err
	}
	if len(env) == 0 || !cryptobox.IsEnvelope(env) {
		return nil, errSyncEncryptEmpty
	}
	return env, nil
}

func (c v2WebCryptoCipher) prepareSnapshot(ctx context.Context, data []byte) ([]byte, error) {
	scope, ok := currentV2Scope()
	app := appstate.Default
	if !ok || scope.WorkspaceID != c.workspaceID || app == nil || tabSuperseded() {
		return nil, errors.New("sync snapshot: active workspace changed")
	}
	complete, err := app.CompleteArtifactSnapshotWithResolver(data, syncArtifactResolver(ctx, app, scope))
	if err != nil {
		return nil, fmt.Errorf("sync snapshot: %w", err)
	}
	pr := uistate.LoadPrefs().Normalize()
	prepared, err := prepareBackendSyncDataset(ctx, normalizedBackendEndpoint(pr.ServerURL), effectiveServerToken(pr), c.workspaceID, complete)
	current, valid := currentV2Scope()
	if !valid || !current.Same(scope) || appstate.Default != app || tabSuperseded() {
		return nil, errors.New("sync snapshot: active workspace changed")
	}
	return prepared, err
}

func (c v2WebCryptoCipher) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	if err := c.Ready(); err != nil {
		return nil, err
	}
	if !cryptobox.IsEnvelope(ciphertext) {
		return nil, errors.New("syncengine: server returned unencrypted bytes while data protection is active")
	}
	plain, err := decryptEnvelopeSync(ciphertext, activePasscode)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", syncengine.ErrWrongPasscode, err)
	}
	if looksLikeFullDatasetJSON(plain) {
		pr := uistate.LoadPrefs().Normalize()
		return hydrateBackendSyncDataset(ctx, normalizedBackendEndpoint(pr.ServerURL), effectiveServerToken(pr), c.workspaceID, plain)
	}
	return mapV2SnapshotBatch(plain, func(snapshot []byte) ([]byte, error) {
		pr := uistate.LoadPrefs().Normalize()
		return hydrateBackendSyncDataset(ctx, normalizedBackendEndpoint(pr.ServerURL), effectiveServerToken(pr), c.workspaceID, snapshot)
	})
}

// mapV2SnapshotBatch transforms only the nested snapshot; ordinary record
// batches retain their original bytes and an error never yields a partial batch.
func mapV2SnapshotBatch(plain []byte, transform func([]byte) ([]byte, error)) ([]byte, error) {
	batch, err := syncengine.DecodeChangeBatch(plain)
	if err != nil {
		return nil, err
	}
	if batch.Kind != syncengine.BatchKindSnapshot {
		return plain, nil
	}
	batch.SnapshotJSON, err = transform(batch.SnapshotJSON)
	if err != nil {
		return nil, err
	}
	return batch.Encode()
}

func looksLikeFullDatasetJSON(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var probe struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	return json.Unmarshal(raw, &probe) == nil && probe.SchemaVersion > 0
}

// v2LocalDatasetAdapter applies v2 remote changes and snapshots LIVE IN PLACE
// without reloading the browser, committing unified record checkpoints and
// always clearing syncApplyPaused via defer on every path.
type v2LocalDatasetAdapter struct {
	scope conflictcheckpoint.Scope
}

// errTabSuperseded stops a sync cycle in a tab whose in-memory copy is older
// than the data another tab has since saved on this device.
var errTabSuperseded = errors.New("sync stopped: another tab has saved newer data")

// tabSuperseded reports whether another tab has saved newer data than this tab
// holds. Such a tab must not sync: it would upload an outdated dataset as a
// snapshot that claims to cover newer changes, or apply server changes onto it
// and be left read-only.
func tabSuperseded() bool {
	return staleDatasetBlocked || readDatasetGen() != datasetMyGen
}

func (v2LocalDatasetAdapter) ExportRedactedJSON() ([]byte, error) {
	if tabSuperseded() {
		return nil, errTabSuperseded
	}
	a := appstate.Default
	if a == nil {
		return nil, errors.New("app state unavailable")
	}
	return a.ExportJSONRedacted()
}

func (v2LocalDatasetAdapter) Records() ([]store.RecordRow, error) {
	if tabSuperseded() {
		return nil, errTabSuperseded
	}
	a := appstate.Default
	if a == nil {
		return nil, errors.New("app state unavailable")
	}
	return a.Store().Records()
}

// ApplyRemoteChanges writes pulled changes only where each record still holds
// the value the engine expects, so an edit made during sync is never
// overwritten (the engine captures and merges it instead).
func (a v2LocalDatasetAdapter) ApplyRemoteChanges(changes []store.RecordChange) error {
	if len(changes) == 0 {
		return nil
	}
	if tabSuperseded() {
		return errTabSuperseded
	}
	app := appstate.Default
	if app == nil {
		return errors.New("app state unavailable")
	}
	syncApplyPaused = true
	defer func() { syncApplyPaused = false }()

	if err := withoutCapturingRemoteApply(func() error { return app.Store().ReplayChangesIfCurrent(changes) }); err != nil {
		return err
	}
	if err := commitLiveAppliedCheckpoint(app, a.scope); err != nil {
		return err
	}
	uistate.BumpDataRevision()
	markHostedHydrationReady()
	return nil
}

func (a v2LocalDatasetAdapter) ApplyRemoteSnapshot(snapshotJSON []byte) error {
	if tabSuperseded() {
		return errTabSuperseded
	}
	app := appstate.Default
	if app == nil {
		return errors.New("app state unavailable")
	}
	syncApplyPaused = true
	defer func() { syncApplyPaused = false }()

	if _, err := importRemoteDataset(app, snapshotJSON); err != nil {
		return err
	}
	if err := commitLiveAppliedCheckpoint(app, a.scope); err != nil {
		return err
	}
	uistate.BumpDataRevision()
	markHostedHydrationReady()
	return nil
}

// commitLiveAppliedCheckpoint durably persists the current live SQLite state
// as a unified record-checkpoint + backup in browserstore (never a legacy raw
// cryptobox.Envelope) so subsequent incremental record autosaves chain cleanly
// without requiring a page reload.
func commitLiveAppliedCheckpoint(app *appstate.App, scope conflictcheckpoint.Scope) error {
	data, err := localDatasetExport(app)
	if err != nil {
		return err
	}
	ownerRaw := ""
	if scope.ServerID != "" && scope.AccountID != "" {
		if encoded, mErr := json.Marshal(syncstate.DatasetOwner{ServerID: scope.ServerID, UserID: scope.AccountID}); mErr == nil {
			ownerRaw = string(encoded)
		}
	}
	var lastErr error
	generation := datasetMyGen
	for retries := 0; retries < 3; retries++ {
		nextGen := id.New()
		checkpoint := encodeRecordCheckpointGeneration(data, nextGen)
		updates := map[string]string{
			datasetStoreKey:            checkpoint,
			datasetHeadKey:             "",
			datasetCheckpointBackupKey: encodeCheckpointBackup(scope.WorkspaceID, checkpoint, ownerRaw),
		}
		if ownerRaw != "" {
			updates[datasetOwnerKey] = ownerRaw
		}
		values, expected := prepareWorkspaceCommit(updates, generation)
		values[datasetGenKey] = nextGen
		done := make(chan error, 1)
		browserstore.SetSecureBatch(values, expected, func(err error) { done <- err })
		err := <-done
		if err == nil {
			datasetMyGen = nextGen
			hadLocalDataset = true
			hydratedRecordApp = app
			hydratedRecordCursor, _ = app.Store().ChangeCursor()
			hydratedRecordRevision = app.Rev()
			if ownerRaw != "" {
				lastAcceptedOwnerClaim = acceptedOwnerClaim{app: app, workspace: scope.WorkspaceID, value: ownerRaw}
			}
			return nil
		}
		lastErr = err
		if errors.Is(err, atrest.ErrRecordChanged) && datasetMyGen != generation && datasetMyGen == readDatasetGen() {
			generation = datasetMyGen
			continue
		}
		break
	}
	return lastErr
}

// v2BrowserStateStore persists v2 cursors, durable outbox, and scoped conflict
// checkpoints in CashFlux's encrypted browserstore.
type v2BrowserStateStore struct{}

// V2 state transitions must not acknowledge a write while it is merely queued
// in the browser cache. These functions run on sync goroutines; IndexedDB's
// completion callback runs outside its serial writer.
var v2SecureWrite = browserstore.SetSecure
var v2SecureRemove = browserstore.RemoveSecure
var v2SecureBatchWrite = browserstore.SetSecureBatch

func awaitV2Write(key, value string) error {
	done := make(chan error, 1)
	v2SecureWrite(key, value, func(err error) { done <- err })
	return <-done
}

func awaitV2Remove(key string) error {
	done := make(chan error, 1)
	v2SecureRemove(key, func(err error) { done <- err })
	return <-done
}

func (v2BrowserStateStore) LoadCursor(scope conflictcheckpoint.Scope) (syncengine.WorkspaceCursor, error) {
	if browserstore.Locked() {
		return syncengine.WorkspaceCursor{}, atrest.ErrLocked
	}
	raw := lsGet(v2ScopeKey(v2CursorKeyPrefix, scope))
	if strings.TrimSpace(raw) == "" {
		return syncengine.WorkspaceCursor{
			ServerID:    scope.ServerID,
			AccountID:   scope.AccountID,
			WorkspaceID: scope.WorkspaceID,
		}, nil
	}
	var c syncengine.WorkspaceCursor
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return syncengine.WorkspaceCursor{}, fmt.Errorf("sync cursor is unreadable: %w", err)
	}
	if !c.Scope().Same(scope) || c.AppliedSeq < 0 || c.SnapshotSeq < 0 {
		return syncengine.WorkspaceCursor{}, errors.New("sync cursor has an invalid scope or sequence")
	}
	return c, nil
}

func (v2BrowserStateStore) SaveCursor(c syncengine.WorkspaceCursor) error {
	if browserstore.Locked() {
		return atrest.ErrLocked
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return awaitV2Write(v2ScopeKey(v2CursorKeyPrefix, c.Scope()), string(raw))
}

func (v2BrowserStateStore) LoadOutbox() ([]syncengine.OutboxEntry, error) {
	if browserstore.Locked() {
		return nil, atrest.ErrLocked
	}
	raw := lsGet(v2OutboxStoreKey)
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []syncengine.OutboxEntry
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("sync queue is unreadable: %w", err)
	}
	if out == nil {
		return nil, errors.New("sync queue is invalid")
	}
	seen := make(map[string]bool, len(out))
	for _, entry := range out {
		if entry.ServerID == "" || entry.AccountID == "" || entry.WorkspaceID == "" || seen[entry.ChangeID] {
			return nil, errors.New("sync queue contains an invalid scope or duplicate change")
		}
		if err := entry.ToBatch().Validate(); err != nil {
			return nil, fmt.Errorf("sync queue contains an invalid change: %w", err)
		}
		seen[entry.ChangeID] = true
	}
	return out, nil
}

func (v2BrowserStateStore) SaveOutbox(entries []syncengine.OutboxEntry) error {
	if browserstore.Locked() {
		return atrest.ErrLocked
	}
	if len(entries) == 0 {
		return awaitV2Remove(v2OutboxStoreKey)
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return awaitV2Write(v2OutboxStoreKey, string(raw))
}

func (v2BrowserStateStore) LoadBase(scope conflictcheckpoint.Scope) (*syncengine.BaseCopy, error) {
	if browserstore.Locked() {
		return nil, atrest.ErrLocked
	}
	raw := lsGet(v2ScopeKey(v2BaseKeyPrefix, scope))
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var b syncengine.BaseCopy
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		return nil, fmt.Errorf("sync base copy is unreadable: %w", err)
	}
	if !b.Scope().Same(scope) || b.Seq < 0 {
		return nil, errors.New("sync base copy has an invalid scope or sequence")
	}
	return &b, nil
}

func (v2BrowserStateStore) LoadConflicts(scope conflictcheckpoint.Scope) ([]syncengine.HeldConflict, error) {
	if browserstore.Locked() {
		return nil, atrest.ErrLocked
	}
	raw := lsGet(v2ScopeKey(v2HeldKeyPrefix, scope))
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var held []syncengine.HeldConflict
	if err := json.Unmarshal([]byte(raw), &held); err != nil {
		return nil, fmt.Errorf("records waiting for a decision are unreadable: %w", err)
	}
	if held == nil {
		return nil, errors.New("records waiting for a decision are invalid")
	}
	for _, h := range held {
		if h.Table == "" || (h.ID == "" && h.Table != "appkv" && h.Table != "settingskv") {
			return nil, errors.New("records waiting for a decision are invalid")
		}
	}
	return held, nil
}

// SaveSyncState commits the cursor, base copy, outbox and held records in one
// IndexedDB transaction, so a crash can never leave them describing
// different moments.
func (v2BrowserStateStore) SaveSyncState(scope conflictcheckpoint.Scope, st syncengine.SyncState) error {
	if browserstore.Locked() {
		return atrest.ErrLocked
	}
	values := make(map[string]string, 4)
	cursor, err := json.Marshal(st.Cursor)
	if err != nil {
		return err
	}
	values[v2ScopeKey(v2CursorKeyPrefix, scope)] = string(cursor)
	if st.Base != nil {
		base, err := json.Marshal(st.Base)
		if err != nil {
			return err
		}
		values[v2ScopeKey(v2BaseKeyPrefix, scope)] = string(base)
	}
	values[v2OutboxStoreKey] = ""
	if len(st.Outbox) > 0 {
		outbox, err := json.Marshal(st.Outbox)
		if err != nil {
			return err
		}
		values[v2OutboxStoreKey] = string(outbox)
	}
	values[v2ScopeKey(v2HeldKeyPrefix, scope)] = ""
	if len(st.Conflicts) > 0 {
		held, err := json.Marshal(st.Conflicts)
		if err != nil {
			return err
		}
		values[v2ScopeKey(v2HeldKeyPrefix, scope)] = string(held)
	}
	done := make(chan error, 1)
	v2SecureBatchWrite(values, nil, func(err error) { done <- err })
	return <-done
}

// LoadLegacyConflict reads a whole-copy conflict an older version saved; the
// engine archives it and clears it when it upgrades.
func (v2BrowserStateStore) LoadLegacyConflict(scope conflictcheckpoint.Scope) (*syncengine.StoredConflict, error) {
	if browserstore.Locked() {
		return nil, atrest.ErrLocked
	}
	raw := lsGet(v2ScopeKey(v2ConflictKeyPrefix, scope))
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var c syncengine.StoredConflict
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return nil, fmt.Errorf("sync conflict is unreadable: %w", err)
	}
	if !c.Checkpoint.Scope.Same(scope) || c.Checkpoint.ID == "" || c.Checkpoint.State != conflictcheckpoint.StateKept || c.ServerHeadSeq < 0 || !json.Valid(c.LocalJSON) || !json.Valid(c.ServerJSON) {
		return nil, errors.New("sync conflict has invalid scope or contents")
	}
	return &c, nil
}

func (v2BrowserStateStore) ClearLegacyConflict(scope conflictcheckpoint.Scope) error {
	if browserstore.Locked() {
		return atrest.ErrLocked
	}
	return awaitV2Remove(v2ScopeKey(v2ConflictKeyPrefix, scope))
}

// keepV2LocalCopy saves this device's data beside the server copy as a
// downloadable archive (Settings, Data) before a never-synced device takes the
// server copy. It stays on this device, encrypted, and is never published, so
// unlike a conflict archive it needs no verified dataset owner: a device that
// never synced has not been claimed by any account yet.
func keepV2LocalCopy(ctx context.Context, scope conflictcheckpoint.Scope, local, server []byte, kept syncengine.KeptCopy) error {
	app := appstate.Default
	if current, ok := currentV2Scope(); !ok || !current.Same(scope) || app == nil || tabSuperseded() {
		return errors.New("workspace changed before this device's copy was kept")
	}
	complete, err := app.CompleteArtifactSnapshotWithResolver(local, syncArtifactResolver(ctx, app, scope))
	if err != nil {
		return fmt.Errorf("this device's copy is missing an attachment: %w", err)
	}
	clean := func(raw []byte) ([]byte, error) {
		ds, err := store.Import(raw)
		if err != nil {
			return nil, err
		}
		stripDatasetDeviceSecrets(&ds)
		return store.Export(ds)
	}
	if complete, err = clean(complete); err != nil {
		return err
	}
	preview, err := clean(server)
	if err != nil {
		return err
	}
	if err := saveV2ConflictArchive(ctx, scope, complete, preview); err != nil {
		return err
	}
	uistate.PostNotice(uistate.TN("sync.keptLocalCopy.one", "sync.keptLocalCopy.other", kept.Records), false)
	return nil
}

// syncConflictResolver is the conflicts screen's way in: it lists the records
// waiting for a decision and applies the person's choices. It is nil while
// this browser has no sync engine (signed out, locked, local only).
func syncConflictResolver() syncconflict.Resolver {
	eng, ok := ensureV2Engine()
	if !ok {
		return nil
	}
	return eng
}

// syncConflictsHeld is how many records wait for a decision in the active
// workspace's engine. It lives outside syncStatus, which many callers rebuild
// from scratch.
var syncConflictsHeld atomic.Int64

// syncConflictCount is how many records wait for a decision in the active
// workspace. Screens re-read it when the sync revision (syncRevAtomID)
// changes, which happens every time the count does. It never blocks.
func syncConflictCount() int {
	return int(syncConflictsHeld.Load())
}

// noteSyncConflictsChanged records a new held-record count and wakes every
// screen watching the sync revision.
func noteSyncConflictsChanged(n int) {
	defer notifySyncConflictsChanged()
	old := syncConflictsHeld.Swap(int64(n))
	st := loadSyncStatus()
	st.Conflicts = n
	switch {
	case n > 0:
		st.Message = syncengine.ConflictsMessage(n)
	case old > 0 && st.Message == syncengine.ConflictsMessage(int(old)):
		st.Message = ""
	}
	setSyncStatus(st)
}

// localizeDevicePrefs keeps this device's own preference fields (server, sync
// and AI switches) in a preferences record changed on another device, in
// every workspace: those fields describe a device, not the household.
func localizeDevicePrefs() func(table, id string, incoming, local json.RawMessage) (json.RawMessage, error) {
	return func(table, id string, incoming, local json.RawMessage) (json.RawMessage, error) {
		if table != "settingskv" || id != prefsKey || len(incoming) == 0 {
			return incoming, nil
		}
		var remote, mine string
		if err := json.Unmarshal(incoming, &remote); err != nil {
			return nil, fmt.Errorf("read received preferences: %w", err)
		}
		if len(local) > 0 {
			if err := json.Unmarshal(local, &mine); err != nil {
				return nil, fmt.Errorf("read this device's preferences: %w", err)
			}
		}
		if mine == "" {
			cur, err := localPrefsJSON()
			if err != nil {
				return nil, err
			}
			mine = cur
		}
		out, err := sharedws.LocalizeDevicePrefs(remote, mine)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
}

func ensureV2Engine() (*syncengine.Engine, bool) {
	scope, ok := currentV2Scope()
	if !ok {
		return nil, false
	}
	v2SyncCoord.mu.Lock()
	defer v2SyncCoord.mu.Unlock()
	if v2SyncCoord.engine != nil && v2SyncCoord.scope == scope {
		return v2SyncCoord.engine, true
	}
	deviceID := syncDeviceID()
	eng, err := syncengine.New(syncengine.Config{
		Scope:              scope,
		DeviceID:           deviceID,
		DeviceLabel:        "This browser",
		NewID:              id.New,
		OnStatus:           publishV2SyncStatus,
		OnConflictsChanged: noteSyncConflictsChanged,
		SchedulePush:       requestV2Sync,
		HasLocalDataset:    func() bool { return hadLocalDataset && !uistate.SampleActive() && !sharedWorkspaceFresh(scope) },
		JoinedWorkspace: func() bool {
			_, member := memberBindingFor(scope.WorkspaceID)
			return member
		},
		LocalizeRecord: localizeDevicePrefs(),
		AuthorName:     sharingAuthorName,
		DeviceName: func(id string) string {
			if id == deviceID {
				return "This browser"
			}
			return ""
		},
		ArchiveLegacyConflict: func(ctx context.Context, c syncengine.StoredConflict) error {
			return preserveV2Conflict(ctx, c, c.LocalJSON)
		},
		AppBookkeeping:       sharedws.AppBookkeeping,
		AppBookkeepingFields: sharedws.AppBookkeepingFields,
		KeepLocalCopy: func(ctx context.Context, local, server []byte, kept syncengine.KeptCopy) error {
			return keepV2LocalCopy(ctx, scope, local, server, kept)
		},
	}, newV2Transport(scope), newV2Cipher(scope), v2LocalDatasetAdapter{scope: scope}, v2BrowserStateStore{})
	if err != nil {
		return nil, false
	}
	v2SyncCoord.engine = eng
	currentConflictResolver = func() syncconflict.Resolver { return eng }
	v2SyncCoord.scope = scope
	syncConflictsHeld.Store(int64(len(eng.Conflicts())))
	if untrackedLocalReplace {
		markV2Replaced(eng)
	} else if untrackedLocalChange {
		markV2Untracked(eng)
	}
	return eng, true
}

// The "the server lost its history" question is asked once per page while
// sync waits for it (historyLostPending), never twice at a time
// (historyLostOpen), and again when the person opens the sync status.
var historyLostAsked, historyLostOpen, historyLostPending atomic.Bool

// askAboutLostHistory asks the one question a device needs answered after
// the server lost the history it had synced. Yes uploads everything from this
// device through the normal path; no keeps this device's data and leaves sync
// paused, sending nothing. again asks even if it was answered before.
func askAboutLostHistory(again bool) {
	if !again && historyLostAsked.Load() {
		return
	}
	if !historyLostOpen.CompareAndSwap(false, true) {
		return
	}
	historyLostAsked.Store(true)
	confirmModal(uistate.T("sync.historyLost.question"), false, func(yes bool) {
		historyLostOpen.Store(false)
		if !yes {
			logSyncError("sync stays paused: the person kept this device's data after the server lost its history", syncengine.ErrServerHistoryLost)
			return
		}
		eng, ok := ensureV2Engine()
		if !ok {
			historyLostAsked.Store(false)
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := eng.UploadAfterLostHistory(ctx); err != nil {
				// Asked again from the sync status, not on every retry.
				logSyncError("uploading this device's data after the server lost its history failed", err)
				return
			}
			// A later loss on this page is asked about again.
			historyLostAsked.Store(false)
		}()
	})
}

func publishV2SyncStatus(snap syncengine.StatusSnapshot) {
	historyLostPending.Store(snap.HistoryLost)
	if snap.HistoryLost {
		askAboutLostHistory(false)
	}
	cur := loadSyncStatus()
	next := syncStatus{
		State:     string(snap.Phase),
		Pending:   snap.Pending,
		Message:   snap.Message,
		Conflicts: snap.Conflicts,
	}
	syncConflictsHeld.Store(int64(snap.Conflicts))
	notifySyncConflictsChanged()
	if !snap.LastSyncedAt.IsZero() {
		next.LastSyncedAt = snap.LastSyncedAt.UTC().Format(time.RFC3339Nano)
	} else {
		next.LastSyncedAt = cur.LastSyncedAt
	}
	// A queued upload that only the user can place (C696) outlives any cycle of
	// this engine, which never reads that queue. Reporting the cycle's result
	// over it would say "Synced" while that work is still stranded.
	if uploadDecision() == syncstate.UploadRebind {
		next.State, next.Message, next.Pending = syncStateRebind, uistate.T("sync.rebindReason"), pendingSyncCount()
	}
	if next.State == string(syncstate.PhaseSynced) && pendingSyncCount() > 0 {
		next.State, next.Pending = "syncing", pendingSyncCount()
	}
	if cur.LegacyConflict && cur.State == "conflict" && snap.Phase == syncstate.PhaseSynced && next.State != syncStateRebind {
		next.State, next.Message, next.Pending, next.LegacyConflict = cur.State, cur.Message, pendingSyncCount(), true
	}
	if next.State == string(syncstate.PhaseSynced) {
		noteSyncActivity()
	}
	setSyncStatus(next)
	if snap.Phase == syncstate.PhaseError && !snap.NextRetryAt.IsZero() {
		scheduleV2Retry(time.Until(snap.NextRetryAt))
	} else if snap.Phase == syncstate.PhaseSynced || snap.Phase == syncstate.PhaseConflict {
		cancelV2Retry()
	}
}

func scheduleV2Retry(delay time.Duration) {
	if delay < time.Second {
		delay = time.Second
	}
	v2SyncCoord.mu.Lock()
	if v2SyncCoord.retryTimer != nil {
		v2SyncCoord.retryTimer.Stop()
	}
	v2SyncCoord.retryTimer = time.AfterFunc(delay, func() {
		requestV2Sync()
	})
	v2SyncCoord.mu.Unlock()
}

func cancelV2Retry() {
	v2SyncCoord.mu.Lock()
	if v2SyncCoord.retryTimer != nil {
		v2SyncCoord.retryTimer.Stop()
		v2SyncCoord.retryTimer = nil
	}
	v2SyncCoord.mu.Unlock()
}

func enqueueLocalCommitForV2Sync(workspace string, full bool, changes []store.RecordChange, fullDataset []byte) error {
	if browserstore.Locked() || syncApplyPaused {
		return nil
	}
	eng, ok := ensureV2Engine()
	if !ok {
		untrackedLocalChange = true
		return nil
	}
	if pushBlockedReason() != "" || workspace != activeWorkspaceID() {
		markV2Untracked(eng)
		return nil
	}
	if scope, ok := currentV2Scope(); ok && sharedWorkspaceFresh(scope) {
		// A just-joined shared workspace has nothing of its own to publish
		// until its first copy arrives: device state the app writes by
		// itself is not queued. A household edit is the person's work, so it
		// ends the fresh state and is queued; the first sync then keeps it
		// (as a conflict to settle) instead of replacing it.
		if !sharedws.HouseholdEdit(changes) {
			return nil
		}
		endSharedWorkspaceFresh(scope.WorkspaceID)
	}
	if len(changes) > 0 {
		if err := eng.EnqueueRecords(id.New(), changes); err != nil {
			logSyncError("enqueue v2 record batch failed", err)
			return err
		}
	} else if full && len(fullDataset) > 0 {
		// A whole-dataset write is never uploaded as a copy: the next sync
		// compares it with the base copy and sends the records that differ.
		// An import or restore has already said so (noteLocalDatasetReplaced),
		// which makes that comparison hold the records the copy lacks.
		markV2Untracked(eng)
	} else {
		return nil
	}
	requestV2Sync()
	return nil
}

// untrackedLocalChange notes a local commit made while no sync engine could
// queue it, so the next engine created looks for it. untrackedLocalReplace
// says that commit replaced the whole dataset (see markV2Replaced).
var untrackedLocalChange, untrackedLocalReplace bool

// markV2Untracked tells the engine a local change bypassed its outbox; the
// next sync finds it by comparing this device's data with the base copy and
// sends it as record changes.
func markV2Untracked(eng *syncengine.Engine) {
	if err := eng.MarkUntracked(); err != nil {
		logSyncError("v2 untracked change could not be noted", err)
		return
	}
	untrackedLocalChange = false
}

// noteLocalDatasetReplaced is called after the person replaces the whole
// dataset (an import or a restore), or the app loads an older-server copy.
// See markV2Replaced.
func noteLocalDatasetReplaced() {
	if eng, ok := ensureV2Engine(); ok {
		markV2Replaced(eng)
		return
	}
	untrackedLocalChange, untrackedLocalReplace = true, true
}

// markV2Replaced tells the engine the whole dataset was replaced (an import,
// a restore or an older-server copy). The next sync sends the records it adds
// or changes; records it lacks are held for the person to decide, never
// deleted on the server.
func markV2Replaced(eng *syncengine.Engine) {
	if err := eng.MarkReplaced(); err != nil {
		logSyncError("v2 replaced dataset could not be noted", err)
		return
	}
	untrackedLocalChange, untrackedLocalReplace = false, false
}

func requestV2Sync() {
	if browserstore.Locked() || syncApplyPaused || tabSuperseded() {
		return
	}
	if st, ended := sharedAccessEndedStatus(); ended {
		// A removed member's household cannot sync; asking again would only
		// repeat the server's refusal.
		setSyncStatus(st)
		return
	}
	eng, ok := ensureV2Engine()
	if !ok {
		return
	}
	if pushBlockedReason() != "" {
		if uistate.SampleActive() && !hostedHydrationRequired() {
			replaceSampleThroughEngine(eng)
			return
		}
		settleSampleSyncStatus()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := eng.RequestSync(ctx); err != nil {
			if rpcprotocol.IsCode(err, "Unimplemented") && !activeWorkspaceIsMemberShared() {
				// The only door to whole-copy sync: an older server without
				// record-level sync. Refused for a workspace already synced
				// record by record (see noteBlobSyncMissing).
				if noteBlobSyncMissing() {
					flushBackendSyncQueue()
					pullActiveWorkspaceFromBackend(true)
				}
				return
			}
			logSyncError("v2 sync cycle failed", err)
			return
		}
		noteBlobSyncAvailable()
		retireWholeCopyQueueAfterRecordSync()
	}()
}

// sampleReplaceRunning keeps one sample replacement in flight at a time.
var sampleReplaceRunning atomic.Bool

// replaceSampleThroughEngine is how a device still showing the seeded sample
// takes the account's household once it signs in to a server with
// record-level sync (see syncstate.DecideSampleDevice). The sample is never
// uploaded: the device clones the server's records, or takes the account's
// older whole copy once while the record log is still empty, and otherwise
// keeps the sample and sends nothing.
func replaceSampleThroughEngine(eng *syncengine.Engine) {
	scope, ok := currentV2Scope()
	if !ok || !sampleReplaceRunning.CompareAndSwap(false, true) {
		return
	}
	pr := uistate.LoadPrefs().Normalize()
	go func() {
		defer sampleReplaceRunning.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cursor, err := (v2BrowserStateStore{}).LoadCursor(scope)
		if err != nil {
			logSyncError("sample replacement could not read the sync record", err)
			settleSampleSyncStatus()
			return
		}
		probe, err := probeHostedV2(ctx, pr, scope.WorkspaceID)
		if err != nil {
			if rpcprotocol.IsCode(err, "Unimplemented") && !activeWorkspaceIsMemberShared() {
				if noteBlobSyncMissing() {
					pullActiveWorkspaceFromBackend(true)
				}
				return
			}
			logSyncError("sample replacement could not look at the server", err)
			settleSampleSyncStatus()
			return
		}
		noteBlobSyncAvailable()
		switch syncstate.DecideSampleDevice(cursor.AppliedSeq, probe.HasRecords, probe.LostHistory) {
		case syncstate.SampleClonesServer:
			if err := eng.RequestSync(ctx); err != nil {
				logSyncError("sample replacement clone failed", err)
				return
			}
			uistate.SetSampleActive(false)
			uistate.BumpDataRevision()
			startV2Watch()
		case syncstate.SampleTakesLegacyCopy:
			r := loadRegistry()
			if w, ok := r.Active(); ok && w.ID == scope.WorkspaceID {
				pullLegacyWholeCopy(pr, r, w, true, true)
			}
		default:
			settleSampleSyncStatus()
		}
	}()
}

func startV2Watch() {
	scope, ok := currentV2Scope()
	if !ok || sharedAccessEnded(scope.WorkspaceID) {
		return
	}
	stopV2Watch()
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	v2SyncCoord.mu.Lock()
	v2SyncCoord.watchCancel = cancel
	v2SyncCoord.watchWake = wake
	v2SyncCoord.mu.Unlock()
	go runV2WatchLoop(ctx, scope, wake)
}

func stopV2Watch() {
	v2SyncCoord.mu.Lock()
	cancel := v2SyncCoord.watchCancel
	v2SyncCoord.watchCancel = nil
	v2SyncCoord.watchWake = nil
	v2SyncCoord.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func wakeV2Watch() {
	v2SyncCoord.mu.Lock()
	wake := v2SyncCoord.watchWake
	v2SyncCoord.mu.Unlock()
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func runV2WatchLoop(ctx context.Context, scope conflictcheckpoint.Scope, wake <-chan struct{}) {
	attempt := 0
	for {
		if ctx.Err() != nil || browserstore.Locked() {
			return
		}
		pr := uistate.LoadPrefs().Normalize()
		if !backendSessionReady() || !backendConnectionActive(pr) || sharedAccessEnded(scope.WorkspaceID) {
			return
		}
		cursor, _ := (v2BrowserStateStore{}).LoadCursor(scope)
		stream, err := openWorkerRPCStream(ctx, normalizedBackendEndpoint(pr.ServerURL), effectiveServerToken(pr),
			backendrpc.MethodBlobSyncWatch, v2WatchRequest(scope, cursor.AppliedSeq))
		if err != nil {
			if isAuthError(err) && refreshAccessToken(ctx, pr) {
				continue
			}
			if rpcprotocol.IsCode(err, "Unimplemented") {
				// Older server without v2 BlobSync; stop v2 watch cleanly.
				return
			}
		} else {
			attempt = 0
			for {
				var ev backendrpc.WatchEvent
				recvErr := stream.Recv(&ev)
				if recvErr != nil {
					stream.Cancel()
					if isAuthError(recvErr) && refreshAccessToken(ctx, pr) {
						attempt = 0
					}
					break
				}
				if v2WatchEventMatches(scope, ev) {
					requestV2Sync()
				}
			}
		}
		delay := backoff.Delay(attempt, 2*time.Second, 2*time.Minute)
		attempt++
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
			attempt = 0
		case <-timer.C:
		}
	}
}

func clearV2ScopeState(workspaceID string) {
	scope, ok := currentV2Scope()
	if !ok {
		return
	}
	scope.WorkspaceID = strings.TrimSpace(workspaceID)
	if scope.Validate() != nil {
		return
	}
	lsRemove(v2ScopeKey(v2CursorKeyPrefix, scope))
	lsRemove(v2ScopeKey(v2ConflictKeyPrefix, scope))
	lsRemove(v2ScopeKey(v2BaseKeyPrefix, scope))
	lsRemove(v2ScopeKey(v2HeldKeyPrefix, scope))
	st := v2BrowserStateStore{}
	if outbox, err := st.LoadOutbox(); err == nil {
		_ = st.SaveOutbox(syncengine.ClearOutboxForScope(outbox, scope))
	}
}
