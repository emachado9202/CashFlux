// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/prefs"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/sharing"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncengine"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// This file plugs shared workspaces into v2 sync without changing the
// engine: a transport decorator addresses the owner's workspace, and a
// cipher decorator seals with the workspace key (cf2) once a workspace is
// shared, including its attachments.

// v2RemoteAddress returns the owner and server workspace id a local scope
// syncs with: the owner's ids for a member workspace, else the local id.
func v2RemoteAddress(localID string) (owner, workspace string) {
	if b, ok := memberBindingFor(localID); ok {
		return b.OwnerUserID, b.WorkspaceID
	}
	return "", localID
}

// v2WatchRequest builds the Watch subscription for a scope.
func v2WatchRequest(scope conflictcheckpoint.Scope, since int64) backendrpc.WatchRequest {
	owner, ws := v2RemoteAddress(scope.WorkspaceID)
	return backendrpc.WatchRequest{Workspace: ws, Since: since, Owner: owner}
}

// v2WatchEventMatches reports whether a watch event is for scope.
func v2WatchEventMatches(scope conflictcheckpoint.Scope, ev backendrpc.WatchEvent) bool {
	_, ws := v2RemoteAddress(scope.WorkspaceID)
	return ev.Workspace == ws
}

// sharedV2Transport rewrites requests for member workspaces to the owner's
// address and records change authors for attribution.
type sharedV2Transport struct {
	base    syncengine.Transport
	localID string
}

func newV2Transport(scope conflictcheckpoint.Scope) syncengine.Transport {
	return sharedV2Transport{base: v2WorkerTransport{}, localID: scope.WorkspaceID}
}

func (t sharedV2Transport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	req.Owner, req.Workspace = v2RemoteAddress(t.localID)
	resp, err := t.base.AppendChanges(ctx, req)
	return resp, memberRemoteError(t.localID, err)
}

func (t sharedV2Transport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	req.Owner, req.Workspace = v2RemoteAddress(t.localID)
	resp, err := t.base.ListChanges(ctx, req)
	if err != nil {
		return resp, memberRemoteError(t.localID, err)
	}
	for _, ch := range resp.Changes {
		if err := checkLegacyPayload(t.localID, ch.Blob, ch.Seq); err != nil {
			return backendrpc.ListChangesResponse{}, err
		}
	}
	noteChangeAuthors(t.localID, resp.Changes)
	if req.Since > 0 && resp.Head <= req.Since {
		// Caught up with the server: one-time sharing flags can end.
		noteSharedSyncSettled(t.localID)
	}
	return resp, nil
}

// checkLegacyPayload enforces the legacy grace bound (WorkspaceMark.
// LegacyAllowed) on a payload at seq in a shared workspace. The engine's
// cipher never sees sequence numbers, so the bound is applied here, where
// they arrive. A payload sealed with the workspace key tightens the bound.
func checkLegacyPayload(localID string, blob []byte, seq int64) error {
	m, ok := sharingMark(localID)
	if !ok || !m.LegacyGrace {
		return nil
	}
	if sharing.IsSharedEnvelope(blob) {
		if m.NoteSharedSeq(seq) {
			saveLegacyBound(localID, seq)
		}
		return nil
	}
	if !m.LegacyAllowed(seq) {
		sharingLog().Warn("refused an older passcode-sealed payload placed after sharing began", "workspace", localID, "seq", seq)
		return sharedws.ErrDowngrade
	}
	return nil
}

// saveLegacyBound durably applies a shared payload seen at seq to the
// workspace's stored mark (re-read, so a concurrent change is kept).
func saveLegacyBound(localID string, seq int64) {
	forgetSharingCodec(localID)
	if err := updateSharingState(func(s *sharedws.LocalState) error {
		cur, ok := s.Mark(localID)
		if !ok || !cur.NoteSharedSeq(seq) {
			return nil
		}
		s.SetMark(cur)
		return nil
	}); err != nil {
		sharingLog().Warn("legacy bound not saved", "err", err)
	}
}

func (t sharedV2Transport) PutSnapshot(ctx context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error) {
	req.Owner, req.Workspace = v2RemoteAddress(t.localID)
	resp, err := t.base.PutSnapshot(ctx, req)
	return resp, memberRemoteError(t.localID, err)
}

func (t sharedV2Transport) GetSnapshot(ctx context.Context, req backendrpc.GetSnapshotRequest) (backendrpc.GetSnapshotResponse, error) {
	req.Owner, req.Workspace = v2RemoteAddress(t.localID)
	resp, err := t.base.GetSnapshot(ctx, req)
	if err != nil {
		return resp, memberRemoteError(t.localID, err)
	}
	if resp.Found {
		if err := checkLegacyPayload(t.localID, resp.Blob, resp.CoversSeq); err != nil {
			return backendrpc.GetSnapshotResponse{}, err
		}
	}
	return resp, err
}

// sharedV2Cipher chooses between the passcode cipher and the workspace key.
type sharedV2Cipher struct {
	base  v2WebCryptoCipher
	scope conflictcheckpoint.Scope
}

func newV2Cipher(scope conflictcheckpoint.Scope) syncengine.Cipher {
	return sharedV2Cipher{base: v2WebCryptoCipher{workspaceID: scope.WorkspaceID}, scope: scope}
}

// errSharingAwaiting is shown while a member waits for the owner's approval.
var errSharingAwaiting = errors.New("waiting for the owner to finish adding you to this workspace")

// sharingCodecs memoizes, for a few seconds (one sync cycle), what each
// workspace's codec is built from, so sealing and opening every payload does
// not decode the sharing state again or ask the server. Anything that
// changes sharing for a workspace (a new key chain, a new mark, the session
// ending) forgets it. Each call still gets its own Codec, since a codec
// updates itself when it learns of a new key version.
var sharingCodecs = struct {
	sync.Mutex
	entries map[string]sharingCodecEntry
}{entries: map[string]sharingCodecEntry{}}

type sharingCodecEntry struct {
	mark   sharedws.WorkspaceMark
	shared bool
	until  time.Time
}

// sharingCodecTTL bounds how long a resolved workspace state is reused.
const sharingCodecTTL = 5 * time.Second

func forgetSharingCodec(localID string) {
	sharingCodecs.Lock()
	delete(sharingCodecs.entries, localID)
	sharingCodecs.Unlock()
}

func forgetSharingCodecs() {
	sharingCodecs.Lock()
	sharingCodecs.entries = map[string]sharingCodecEntry{}
	sharingCodecs.Unlock()
}

// sharingStateFor reports whether a workspace is shared and its mark. It
// fails closed: when this device cannot tell whether one of its own
// workspaces is shared it returns an error (sync retries later) rather than
// "not shared", because sealing with the passcode envelope there would stop
// every device of a shared workspace from syncing.
func sharingStateFor(ctx context.Context, localID string) (sharedws.WorkspaceMark, bool, error) {
	sharingCodecs.Lock()
	if e, ok := sharingCodecs.entries[localID]; ok && time.Now().Before(e.until) {
		sharingCodecs.Unlock()
		return e.mark, e.shared, nil
	}
	sharingCodecs.Unlock()
	mark, shared := sharingMark(localID)
	if !shared {
		if _, member := memberBindingFor(localID); member {
			return sharedws.WorkspaceMark{}, false, errors.New("shared workspace binding is missing")
		}
		var err error
		mark, shared, err = discoverOwnerSharing(ctx, localID)
		if err != nil {
			sharingLog().Warn("could not check whether this workspace is shared; sync will retry", "err", err)
			return sharedws.WorkspaceMark{}, false, fmt.Errorf("%w: %v", errSharingCheckPending, err)
		}
	}
	sharingCodecs.Lock()
	sharingCodecs.entries[localID] = sharingCodecEntry{mark: mark, shared: shared, until: time.Now().Add(sharingCodecTTL)}
	sharingCodecs.Unlock()
	return mark, shared, nil
}

// codec resolves the codec for this workspace: shared (with its key chain)
// or the legacy passcode envelope. It may call the server, so it runs only
// on sync goroutines.
func (c sharedV2Cipher) codec(ctx context.Context) (*sharedws.Codec, error) {
	localID := c.scope.WorkspaceID
	mark, shared, err := sharingStateFor(ctx, localID)
	if err != nil {
		return nil, err
	}
	codec := &sharedws.Codec{Legacy: currentPasscodeSealer()}
	if !shared {
		// Unshared: cf1 for writes, but a cf2 payload from the server means
		// another device has just shared it; load keys then.
		codec.Refresh = func() (*sharedws.KeyChain, error) {
			sharingDiscovery.Forget(localID)
			forgetSharingCodec(localID)
			m, ok, err := discoverOwnerSharing(ctx, localID)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, sharedws.ErrNotShared
			}
			codec.Binding, codec.Shared, codec.AllowLegacy = m.Binding, true, m.LegacyGrace
			return loadChain(ctx, m)
		}
		return codec, nil
	}
	if !mark.Binding.IsOwner() && mark.AccessEnded {
		// The server already said this account can no longer reach the
		// workspace; do not ask again until the person joins again.
		return nil, sharedws.ErrAccessEnded
	}
	if mark.Binding.ServerID != "" {
		if id, err := sharingServerID(); err == nil && id != mark.Binding.ServerID {
			return nil, errors.New("this shared workspace belongs to a different server")
		}
	}
	chain := cachedChain(localID)
	if chain.Len() == 0 {
		chain, err = loadChain(ctx, mark)
		if errors.Is(err, sharedws.ErrAwaitingApproval) {
			return nil, errSharingAwaiting
		}
		if err != nil {
			return nil, memberRemoteError(localID, err)
		}
	}
	codec.Binding, codec.Chain, codec.Shared = mark.Binding, chain, true
	codec.AllowLegacy = mark.Binding.IsOwner() && mark.LegacyGrace
	if !mark.Binding.IsOwner() {
		codec.Legacy = nil
	}
	codec.Refresh = func() (*sharedws.KeyChain, error) { return loadChain(ctx, mark) }
	return codec, nil
}

// errSharingCheckPending is the sync error while this device cannot tell
// whether its workspace is shared.
var errSharingCheckPending = errors.New("checking whether this workspace is shared")

func (c sharedV2Cipher) Ready() error {
	if _, member := memberBindingFor(c.scope.WorkspaceID); !member {
		return c.base.Ready()
	}
	if !loadAppLock().Active() {
		return syncengine.ErrDataProtectionRequired
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := c.codec(ctx)
	return err
}

func (c sharedV2Cipher) Encrypt(ctx context.Context, plain []byte) ([]byte, error) {
	codec, err := c.codec(ctx)
	if err != nil {
		return nil, err
	}
	if !codec.Shared {
		return c.base.Encrypt(ctx, plain)
	}
	if looksLikeFullDatasetJSON(plain) {
		prepared, err := c.prepareSnapshot(ctx, codec, plain)
		if err != nil {
			return nil, err
		}
		return codec.Seal(sharing.PurposeSnapshot, prepared)
	}
	batch, err := mapV2SnapshotBatch(plain, func(snapshot []byte) ([]byte, error) {
		return c.prepareSnapshot(ctx, codec, snapshot)
	})
	if err != nil {
		return nil, err
	}
	return codec.Seal(sharing.PurposeBatch, batch)
}

func (c sharedV2Cipher) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	codec, err := c.codec(ctx)
	if err != nil {
		return nil, err
	}
	if !sharing.IsSharedEnvelope(ciphertext) {
		if codec.Shared && !codec.AllowLegacy {
			return nil, sharedws.ErrDowngrade
		}
		return c.base.Decrypt(ctx, ciphertext)
	}
	plain, err := codec.Open(ciphertext, sharing.PurposeBatch, sharing.PurposeSnapshot)
	if err != nil {
		return nil, fmt.Errorf("shared workspace payload: %w", err)
	}
	// Another person's copy carries their device preferences (server,
	// sync and AI switches). This device keeps its own, so take them now:
	// otherwise the received copy never matches what this device holds
	// after applying it, and both devices keep republishing their copies.
	local, err := localPrefsJSON()
	if err != nil {
		return nil, err
	}
	localize := sharedws.LocalizeBatchDevicePrefs
	var hydrated []byte
	if looksLikeFullDatasetJSON(plain) {
		localize = sharedws.LocalizeDatasetDevicePrefs
		hydrated, err = hydrateSharedDataset(ctx, codec, plain)
	} else {
		hydrated, err = mapV2SnapshotBatch(plain, func(snapshot []byte) ([]byte, error) {
			return hydrateSharedDataset(ctx, codec, snapshot)
		})
	}
	if err != nil {
		return nil, err
	}
	// An unreadable preferences record in the copy is replaced by this
	// device's own (sharedws.LocalizeDevicePrefs); an error here means the
	// copy itself could not be read, and applying it unlocalized could
	// install another person's server and sign-in on this device.
	out, err := localize(hydrated, local)
	if err != nil {
		return nil, fmt.Errorf("match received preferences to this device: %w", err)
	}
	return out, nil
}

// localPrefsJSON is this device's preferences in their stored form.
func localPrefsJSON() (string, error) {
	raw, err := json.Marshal(uistate.LoadPrefs().Normalize())
	if err != nil {
		return "", fmt.Errorf("read this device's preferences: %w", err)
	}
	return string(raw), nil
}

// prepareSnapshot completes local file bytes and uploads every attachment
// under the workspace key, returning plaintext dataset JSON with blob refs.
func (c sharedV2Cipher) prepareSnapshot(ctx context.Context, codec *sharedws.Codec, data []byte) ([]byte, error) {
	scope, ok := currentV2Scope()
	app := appstate.Default
	if !ok || scope.WorkspaceID != c.scope.WorkspaceID || app == nil || tabSuperseded() {
		return nil, errors.New("sync snapshot: active workspace changed")
	}
	complete, err := app.CompleteArtifactSnapshotWithResolver(data, func(art domain.Artifact) ([]byte, error) {
		if art.BlobRef == nil || strings.TrimSpace(art.BlobRef.Hash) == "" {
			return nil, errors.New("no server copy is recorded for this file")
		}
		return downloadSharedBlob(ctx, codec, art.BlobRef.Hash)
	})
	if err != nil {
		return nil, fmt.Errorf("sync snapshot: %w", err)
	}
	ds, err := store.Import(complete)
	if err != nil {
		return nil, err
	}
	changed := stripDatasetDeviceSecrets(&ds)
	for i := range ds.Artifacts {
		if len(ds.Artifacts[i].Bytes) == 0 {
			continue
		}
		maybeYield()
		ref, err := uploadSharedBlob(ctx, codec, ds.Artifacts[i])
		if err != nil {
			return nil, err
		}
		ds.Artifacts[i].BlobRef = &ref
		ds.Artifacts[i].Bytes = nil
		changed = true
	}
	if current, valid := currentV2Scope(); !valid || !current.Same(scope) || appstate.Default != app || tabSuperseded() {
		return nil, errors.New("sync snapshot: active workspace changed")
	}
	if !changed {
		return complete, nil
	}
	return store.Export(ds)
}

// hydrateSharedDataset downloads and opens the attachments a shared
// snapshot references.
func hydrateSharedDataset(ctx context.Context, codec *sharedws.Codec, data []byte) ([]byte, error) {
	ds, err := store.Import(data)
	if err != nil {
		return nil, err
	}
	changed := false
	for i := range ds.Artifacts {
		ref := ds.Artifacts[i].BlobRef
		if len(ds.Artifacts[i].Bytes) > 0 || ref == nil || strings.TrimSpace(ref.Hash) == "" {
			continue
		}
		if cached, ok := cachedSharedArtifactBytes(codec, ds.Artifacts[i].ID, ref.Hash); ok {
			ds.Artifacts[i].Bytes = cached
		} else {
			maybeYield()
			raw, err := downloadSharedBlob(ctx, codec, ref.Hash)
			if err != nil {
				return nil, err
			}
			ds.Artifacts[i].Bytes = raw
		}
		if ds.Artifacts[i].Size == 0 {
			ds.Artifacts[i].Size = len(ds.Artifacts[i].Bytes)
		}
		changed = true
	}
	if !changed {
		return data, nil
	}
	return store.Export(ds)
}

// cachedSharedArtifactBytes reuses local bytes when sealing them reproduces
// the referenced content address (blob sealing is deterministic).
func cachedSharedArtifactBytes(codec *sharedws.Codec, artifactID, expectedHash string) ([]byte, bool) {
	if artifactID == "" || localEncryptedArtifactStore.Raw == nil {
		return nil, false
	}
	_, raw, ok, err := localEncryptedArtifactStore.Get(artifactID)
	if err != nil || !ok || len(raw) == 0 {
		return nil, false
	}
	enc, err := codec.Seal(sharing.PurposeBlob, raw)
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(enc)
	return raw, strings.EqualFold(hex.EncodeToString(sum[:]), strings.TrimSpace(expectedHash))
}

// uploadSharedBlob seals an attachment under the workspace key and uploads
// it to the owner's workspace.
func uploadSharedBlob(ctx context.Context, codec *sharedws.Codec, art domain.Artifact) (domain.BlobRef, error) {
	enc, err := codec.Seal(sharing.PurposeBlob, art.Bytes)
	if err != nil {
		return domain.BlobRef{}, fmt.Errorf("blob upload: %w", err)
	}
	sum := sha256.Sum256(enc)
	hash := hex.EncodeToString(sum[:])
	b := codec.Binding
	pr := uistate.LoadPrefs().Normalize()
	cacheKey := normalizedBackendEndpoint(pr.ServerURL) + "\x00" + b.OwnerUserID + "\x00" + b.WorkspaceID + "\x00" + hash
	uploadedBlobCache.Lock()
	size, done := uploadedBlobCache.sizes[cacheKey]
	uploadedBlobCache.Unlock()
	if done {
		return domain.BlobRef{Hash: hash, MIME: art.MIME, Size: size}, nil
	}
	header := &backendrpc.UploadBlobHeader{Hash: hash, DeclaredSizeBytes: int64(len(enc)), Mime: "application/octet-stream", WorkspaceID: b.WorkspaceID, Owner: b.RequestOwner()}
	var resp backendrpc.UploadBlobResponse
	err = withAuthRetry(ctx, func(pr prefs.Prefs) error {
		return uploadWorkerBlob(ctx, pr.ServerURL, effectiveServerToken(pr), backendrpc.MethodBlobUploadBlob, header, &resp, enc)
	})
	if err != nil {
		return domain.BlobRef{}, err
	}
	uploadedBlobCache.Lock()
	uploadedBlobCache.sizes[cacheKey] = int(resp.Size)
	uploadedBlobCache.Unlock()
	return domain.BlobRef{Hash: hash, MIME: art.MIME, Size: int(resp.Size)}, nil
}

// downloadSharedBlob downloads an attachment from the owner's workspace,
// checks its content address and opens it. An owner device may still meet
// one of its own passcode-sealed attachments from before sharing began.
func downloadSharedBlob(ctx context.Context, codec *sharedws.Codec, hash string) ([]byte, error) {
	b := codec.Binding
	req := &backendrpc.DownloadBlobRequest{Hash: strings.TrimSpace(hash), WorkspaceID: b.WorkspaceID, Owner: b.RequestOwner()}
	var raw []byte
	err := withAuthRetry(ctx, func(pr prefs.Prefs) error {
		var err error
		raw, err = downloadWorkerBlob(ctx, pr.ServerURL, effectiveServerToken(pr), backendrpc.MethodBlobDownloadBlob, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := verifyDownloadedBlob(hash, raw); err != nil {
		return nil, err
	}
	if sharing.IsSharedEnvelope(raw) {
		return codec.Open(raw, sharing.PurposeBlob)
	}
	if b.IsOwner() && cryptobox.IsEnvelope(raw) {
		return decryptArtifactSync(raw)
	}
	return nil, errors.New("blob download: this file is not protected with the workspace key")
}

// withAuthRetry runs call and, on an expired session, refreshes once and
// retries with the refreshed credentials.
func withAuthRetry(ctx context.Context, call func(prefs.Prefs) error) error {
	pr := uistate.LoadPrefs().Normalize()
	err := call(pr)
	if err != nil && isAuthError(err) && refreshAccessToken(ctx, pr) {
		return call(uistate.LoadPrefs().Normalize())
	}
	return err
}

// sharedWorkspaceFresh reports whether a member workspace has never received
// data, so its empty local copy must not be defended as local work.
func sharedWorkspaceFresh(scope conflictcheckpoint.Scope) bool {
	m, ok := sharingMark(scope.WorkspaceID)
	if !ok || m.Binding.IsOwner() || !m.Fresh {
		return false
	}
	if _, ended := sharedFreshEnded.Load(scope.WorkspaceID); ended {
		return false
	}
	cursor, err := (v2BrowserStateStore{}).LoadCursor(scope)
	return err == nil && cursor.AppliedSeq == 0
}

// endSharedWorkspaceFresh ends a member workspace's fresh state at once (in
// memory and durably), because the person edited the household before its
// first copy arrived.
func endSharedWorkspaceFresh(localID string) {
	sharedFreshEnded.Store(localID, true)
	go func() {
		if err := updateSharingState(func(s *sharedws.LocalState) error {
			cur, ok := s.Mark(localID)
			if !ok || !cur.Fresh {
				return nil
			}
			cur.Fresh = false
			s.SetMark(cur)
			return nil
		}); err != nil {
			sharingLog().Warn("fresh state not saved as ended", "err", err)
		}
	}()
}

// sharedFreshEnded records, before the durable write lands, workspaces
// whose fresh state ended this session.
var sharedFreshEnded sync.Map

// noteSharedSyncSettled clears one-time sharing flags after a sync cycle
// completes: the owner's legacy grace and a member workspace's fresh mark.
func noteSharedSyncSettled(localID string) {
	m, ok := sharingMark(localID)
	if !ok || !(m.LegacyGrace || m.Fresh) {
		return
	}
	go func() {
		_ = updateSharingState(func(s *sharedws.LocalState) error {
			cur, ok := s.Mark(localID)
			if !ok {
				return nil
			}
			cur.LegacyGrace = false
			cur.Fresh = false
			s.SetMark(cur)
			return nil
		})
		forgetSharingCodec(localID)
	}()
}
