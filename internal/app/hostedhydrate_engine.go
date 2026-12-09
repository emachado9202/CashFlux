// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/prefs"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/syncengine"
	"github.com/monstercameron/CashFlux/internal/syncstate"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// hostedV2Probe is what a look at the record-level log found, without
// decrypting anything: whether it holds records, and one sealed blob that the
// App Lock passcode prompt can check a passcode against.
type hostedV2Probe struct {
	HasRecords bool
	// LostHistory: the log once held records and holds none now.
	LostHistory bool
	Envelope    []byte
}

// hostedProbeV2RPC replaces the network look in wasm tests.
var hostedProbeV2RPC func(ctx context.Context, pr prefs.Prefs, workspaceID string) (hostedV2Probe, error)

func probeHostedV2(ctx context.Context, pr prefs.Prefs, workspaceID string) (hostedV2Probe, error) {
	if hostedProbeV2RPC != nil {
		return hostedProbeV2RPC(ctx, pr, workspaceID)
	}
	var out hostedV2Probe
	var snap backendrpc.GetSnapshotResponse
	if err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncGetSnapshot, backendrpc.GetSnapshotRequest{Workspace: workspaceID}, &snap); err != nil {
		return out, err
	}
	if snap.Found {
		out.HasRecords = true
		if cryptobox.IsEnvelope(snap.Blob) {
			out.Envelope = snap.Blob
		}
	}
	var page backendrpc.ListChangesResponse
	if err := invokeAuthed(ctx, pr, backendrpc.MethodBlobSyncListChanges, backendrpc.ListChangesRequest{Workspace: workspaceID, Since: 0, Limit: 1, ClientProtocol: backendrpc.ClientProtocolRecordSync}, &page); err != nil {
		return out, err
	}
	if len(page.Changes) > 0 {
		out.HasRecords = true
	}
	// A head past 0 with neither a change nor a snapshot left, or a server
	// that says the log once had records, means the history was lost.
	out.LostHistory = !out.HasRecords && (page.Head > 0 || page.HadRecords)
	if out.Envelope == nil && len(page.Changes) > 0 && cryptobox.IsEnvelope(page.Changes[0].Blob) {
		out.Envelope = page.Changes[0].Blob
	}
	return out, nil
}

// legacyEnvelopeForPasscodeCheck reads the account's older whole copy only to
// check a passcode against it. It is never applied.
func legacyEnvelopeForPasscodeCheck(ctx context.Context, pr prefs.Prefs, workspaceID string) []byte {
	var resp backendrpc.GetWorkspaceResponse
	pull := hostedPullWorkspaceRPC
	if pull == nil {
		pull = func(ctx context.Context, pr prefs.Prefs, req backendrpc.GetWorkspaceRequest, resp *backendrpc.GetWorkspaceResponse) error {
			return invokeAuthed(ctx, pr, backendrpc.MethodSyncGetWorkspace, req, resp)
		}
	}
	if err := pull(ctx, pr, backendrpc.GetWorkspaceRequest{ID: workspaceID}, &resp); err != nil || !resp.Found {
		return nil
	}
	if cryptobox.IsEnvelope(resp.Dataset) {
		return resp.Dataset
	}
	return nil
}

// hydrateHostedThroughEngine opens the account's household on a browser that
// has none of its own yet, through record-level sync: it clones the server's
// records instead of applying a whole copy. The hosted gate moves through the
// same phases as before (loading, locked, applying, ready, empty, error).
func hydrateHostedThroughEngine(pr prefs.Prefs, reloadOnApply bool) {
	if browserstore.Locked() {
		// Unlocking App Lock pulls again; until then nothing can be read.
		return
	}
	scope, ok := currentV2Scope()
	if !ok {
		markHostedHydrationError("CashFlux could not open this account's sync. Reload this page and retry.")
		return
	}
	pullMu.Lock()
	if pullInFlight {
		pullMu.Unlock()
		return
	}
	pullInFlight = true
	pullMu.Unlock()
	markHostedHydrationLoading()

	go func() {
		var next func()
		defer func() {
			pullMu.Lock()
			pullInFlight = false
			pullMu.Unlock()
			if next != nil {
				next()
			}
		}()
		yieldToBrowser()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		fallBack := func() {
			if noteBlobSyncMissing() {
				next = func() { pullActiveWorkspaceFromBackend(reloadOnApply) }
				return
			}
			markHostedHydrationError("The server no longer has this household's sync history. Nothing was changed.")
		}
		probe, err := probeHostedV2(ctx, pr, scope.WorkspaceID)
		if err != nil {
			if rpcprotocol.IsCode(err, "Unimplemented") {
				fallBack()
				return
			}
			logSyncError("hosted record-level look failed", err)
			markHostedHydrationError(customSyncErrorMessage(err, "CashFlux could not load your server data."))
			return
		}
		noteBlobSyncAvailable()
		route := syncstate.DecideHostedFirstOpen(syncstate.HostedFirstOpenProbe{
			Support:     syncstate.BlobSyncAvailable,
			HasRecords:  probe.HasRecords,
			LostHistory: probe.LostHistory,
			CanRead:     (v2WebCryptoCipher{}).Ready() == nil,
		})
		switch route {
		case syncstate.HostedOpenLegacyCopy:
			next = func() {
				r := loadRegistry()
				if w, ok := r.Active(); ok && w.ID == scope.WorkspaceID {
					pullLegacyWholeCopy(pr, r, w, reloadOnApply, true)
				}
			}
		case syncstate.HostedOpenHistoryLost:
			logSyncError("not seeding a record log that lost its history from the older copy", syncengine.ErrServerHistoryLost)
			markHostedHydrationError(uistate.T("sync.historyLost.freshDevice"))
		case syncstate.HostedOpenAskPasscode:
			envelope := probe.Envelope
			if envelope == nil {
				envelope = legacyEnvelopeForPasscodeCheck(ctx, pr, scope.WorkspaceID)
			}
			if envelope == nil {
				markHostedHydrationError("CashFlux could not find anything to check your App Lock passcode against. Retry, or open the household on a device that already has it.")
				return
			}
			markHostedHydrationLocked(envelope, "")
		default:
			eng, ok := ensureV2Engine()
			if !ok {
				markHostedHydrationError("CashFlux could not open this account's sync. Reload this page and retry.")
				return
			}
			markHostedHydrationApplying()
			if err := eng.RequestSync(ctx); err != nil {
				if rpcprotocol.IsCode(err, "Unimplemented") {
					fallBack()
					return
				}
				logSyncError("hosted record-level clone failed", err)
				markHostedHydrationError(customSyncErrorMessage(err, "CashFlux could not load your server data."))
				return
			}
			uistate.SetSampleActive(false)
			markHostedHydrationReady()
			uistate.BumpDataRevision()
			startV2Watch()
		}
	}()
}
