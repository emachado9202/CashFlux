// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"errors"
	"sync"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/syncstate"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// blobSyncSupport remembers, per server and for this session only, whether
// that server offers record-level sync. It is never persisted: a server that
// is upgraded must be noticed on the next start, not stuck on whole copies.
var blobSyncSupport = struct {
	sync.Mutex
	byServer map[string]syncstate.BlobSyncSupport
}{byServer: map[string]syncstate.BlobSyncSupport{}}

// blobSyncSupportOverride pins the answer in wasm tests that exercise the
// older-server (whole-copy) path. It is nil in the app.
var blobSyncSupportOverride *syncstate.BlobSyncSupport

// currentBlobSyncSupport is what is known about the connected server.
func currentBlobSyncSupport() syncstate.BlobSyncSupport {
	if blobSyncSupportOverride != nil {
		return *blobSyncSupportOverride
	}
	blobSyncSupport.Lock()
	defer blobSyncSupport.Unlock()
	return blobSyncSupport.byServer[currentDatasetServerID()]
}

func setBlobSyncSupport(server string, support syncstate.BlobSyncSupport) {
	blobSyncSupport.Lock()
	blobSyncSupport.byServer[server] = support
	blobSyncSupport.Unlock()
}

// noteBlobSyncAvailable records that the connected server answered a
// record-level sync call. Whole-copy sync stays off from then on.
func noteBlobSyncAvailable() {
	setBlobSyncSupport(currentDatasetServerID(), syncstate.BlobSyncAvailable)
}

// noteBlobSyncMissing is the only way whole-copy sync is ever switched on: the
// server answered a record-level sync call with "Unimplemented". It refuses
// when this workspace has already synced record by record, because then the
// answer means the server lost its history, not that it is an older server.
// It reports whether whole-copy sync may now run.
func noteBlobSyncMissing() bool {
	var applied int64
	if scope, ok := currentV2Scope(); ok {
		if cursor, err := (v2BrowserStateStore{}).LoadCursor(scope); err == nil {
			applied = cursor.AppliedSeq
		}
	}
	if !syncstate.AcceptMissingBlobSync(applied) {
		if app := appstate.Default; app != nil {
			app.Log().Error("record-level sync is missing on a server this workspace already synced with; nothing was uploaded",
				"appliedSeq", applied)
		}
		setSyncStatus(syncStatus{State: "error", Message: uistate.T("inherited.syncHistoryMissing")})
		return false
	}
	setBlobSyncSupport(currentDatasetServerID(), syncstate.BlobSyncMissing)
	return true
}

// wholeCopySyncAllowed is the single gate in front of every whole-copy upload,
// download-and-apply and reconcile. See syncstate.WholeCopyAllowed.
func wholeCopySyncAllowed() bool {
	return syncstate.WholeCopyAllowed(currentBlobSyncSupport(), activeWorkspaceIsMemberShared())
}

// retireWholeCopyQueue drops the active workspace's queued whole copies once
// record-level sync is in charge, and asks the engine to compare this device
// with its base copy instead. Every queued copy was taken from this device's
// own data, which is still here, so the comparison finds the same edits and
// sends them as record changes. Entries for other workspaces or accounts stay
// queued until they are the active one. It reports whether it retired any.
func retireWholeCopyQueue() bool {
	scope, ok := currentV2Scope()
	if !ok {
		return false
	}
	queue := loadSyncQueue()
	kept := make([]queuedSyncMutation, 0, len(queue))
	for _, item := range queue {
		if item.WorkspaceID == scope.WorkspaceID && item.UserID == scope.AccountID {
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == len(queue) {
		return false
	}
	saveSyncQueue(kept)
	if app := appstate.Default; app != nil {
		app.Log().Info("retired queued whole copies; record-level sync will send these edits",
			"workspace", scope.WorkspaceID, "retired", len(queue)-len(kept))
	}
	untrackedLocalChange = true
	if eng, ok := ensureV2Engine(); ok {
		markV2Untracked(eng)
	}
	return true
}

// retireWholeCopyQueueAfterRecordSync runs once a record-level sync cycle has
// succeeded. Until then only flushBackendSyncQueue retired queued whole copies,
// and in record-level mode nothing calls it, so a copy queued before the switch
// stayed counted as "1 change waiting to upload" forever. When it retires one,
// it asks for another cycle so the comparison it requested runs now.
func retireWholeCopyQueueAfterRecordSync() {
	if wholeCopySyncAllowed() {
		return
	}
	if retireWholeCopyQueue() {
		requestV2Sync()
	}
}

// errWholeCopyOff explains why a whole-copy replace or merge is unavailable.
var errWholeCopyOff = errors.New("this server syncs record by record; changes from this device are sent as individual records, and any clash is shown for you to decide")
