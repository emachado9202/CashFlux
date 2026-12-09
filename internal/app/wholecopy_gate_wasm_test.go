// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/prefs"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// wholeCopyCalls counts every whole-copy download and upload.
type wholeCopyCalls struct{ gets, puts int }

func stubWholeCopyRPCs(t *testing.T, found bool) *wholeCopyCalls {
	t.Helper()
	calls := &wholeCopyCalls{}
	oldPull, oldPush := hostedPullWorkspaceRPC, hostedPushWorkspaceRPC
	t.Cleanup(func() { hostedPullWorkspaceRPC, hostedPushWorkspaceRPC = oldPull, oldPush })
	hostedPullWorkspaceRPC = func(_ context.Context, _ prefs.Prefs, req backendrpc.GetWorkspaceRequest, out *backendrpc.GetWorkspaceResponse) error {
		calls.gets++
		if found {
			out.Found, out.Workspace.ID, out.Dataset = true, req.ID, hostgateEnvelope()
			out.Workspace.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		return nil
	}
	hostedPushWorkspaceRPC = func(context.Context, prefs.Prefs, backendrpc.PutWorkspaceRequest, *backendrpc.PutWorkspaceResponse) error {
		calls.puts++
		return nil
	}
	return calls
}

func stubHostedProbe(t *testing.T, probe hostedV2Probe, err error) {
	t.Helper()
	old := hostedProbeV2RPC
	t.Cleanup(func() { hostedProbeV2RPC = old })
	hostedProbeV2RPC = func(context.Context, prefs.Prefs, string) (hostedV2Probe, error) { return probe, err }
}

func TestWholeCopyUploadsNeverRunUnlessTheServerLacksRecordSync(t *testing.T) {
	for _, support := range []syncstate.BlobSyncSupport{syncstate.BlobSyncUnknown, syncstate.BlobSyncAvailable} {
		fixpullImportApp(t)
		fixpullFixture(t)
		setBlobSyncSupportForTest(t, support)
		calls := stubWholeCopyRPCs(t, true)
		pushActiveWorkspaceToBackend([]byte(`{"accounts":[]}`), time.Now())
		enqueueSyncMutation(queuedSyncMutation{UserID: "fixpull-account", WorkspaceID: "fixpull-workspace", Name: "Household", Dataset: `{}`, Hash: "h"})
		if n := pendingSyncCount(); n != 0 {
			t.Fatalf("support %v: %d whole copies were queued", support, n)
		}
		flushBackendSyncQueue()
		forceBackendResyncActiveWorkspace()
		hostgateWaitPull(t)
		if calls.puts != 0 {
			t.Fatalf("support %v: %d whole copies were uploaded", support, calls.puts)
		}
		if err := pushDatasetToWorkspace("fixpull-workspace", []byte(`{}`), 1, true); err == nil {
			t.Fatalf("support %v: a whole-copy replace was allowed", support)
		}
	}
}

func TestHostedFirstOpenWithRecordsAsksThePasscodeFromTheRecordLog(t *testing.T) {
	fixpullImportApp(t)
	fixpullFixture(t)
	hadLocalDataset = false
	envelope := hostgateEnvelope()
	calls := stubWholeCopyRPCs(t, true)
	stubHostedProbe(t, hostedV2Probe{HasRecords: true, Envelope: envelope}, nil)
	pullActiveWorkspaceFromBackend(false)
	hostgateWaitPull(t)
	got := currentHostedHydration()
	if got.Phase != hostedHydrationLocked || !bytes.Equal(got.EncryptedSnapshot, envelope) {
		t.Fatalf("hydration = %#v, want the passcode prompt over the record log's envelope", got)
	}
	if calls.gets != 0 || calls.puts != 0 {
		t.Fatalf("a hosted open with records read %d / wrote %d whole copies", calls.gets, calls.puts)
	}
	if currentBlobSyncSupport() != syncstate.BlobSyncAvailable {
		t.Fatal("a record-log answer did not mark record-level sync as available")
	}
}

func TestHostedFirstOpenWithAnEmptyRecordLogReadsTheOlderCopyOnce(t *testing.T) {
	fixpullImportApp(t)
	fixpullFixture(t)
	hadLocalDataset = false
	calls := stubWholeCopyRPCs(t, true)
	stubHostedProbe(t, hostedV2Probe{}, nil)
	pullActiveWorkspaceFromBackend(false)
	hostgateWaitPull(t)
	if calls.gets != 1 || calls.puts != 0 {
		t.Fatalf("empty record log: %d whole-copy reads, %d uploads; want one read and no upload", calls.gets, calls.puts)
	}
	if got := currentHostedHydration(); got.Phase != hostedHydrationLocked {
		t.Fatalf("hydration = %#v, want the passcode prompt over the older copy", got)
	}
}

func TestHostedFirstOpenOnAnEmptyAccountShowsTheStartChoice(t *testing.T) {
	fixpullImportApp(t)
	fixpullFixture(t)
	hadLocalDataset = false
	stubWholeCopyRPCs(t, false)
	stubHostedProbe(t, hostedV2Probe{}, nil)
	pullActiveWorkspaceFromBackend(false)
	hostgateWaitPull(t)
	if got := currentHostedHydration(); got.Phase != hostedHydrationEmpty {
		t.Fatalf("hydration = %#v, want the empty-account choice", got)
	}
}

// A fresh browser never seeds a record log that lost its history from the
// older whole copy: it reads and sends nothing and tells the person what to do.
func TestHostedFirstOpenNeverSeedsALogThatLostItsHistory(t *testing.T) {
	fixpullImportApp(t)
	fixpullFixture(t)
	hadLocalDataset = false
	calls := stubWholeCopyRPCs(t, true)
	stubHostedProbe(t, hostedV2Probe{LostHistory: true}, nil)
	pullActiveWorkspaceFromBackend(false)
	hostgateWaitPull(t)
	if calls.gets != 0 || calls.puts != 0 {
		t.Fatalf("lost history: %d whole-copy reads, %d uploads; want none", calls.gets, calls.puts)
	}
	got := currentHostedHydration()
	if got.Phase != hostedHydrationError || !strings.Contains(got.Message, "lost this household's sync history") {
		t.Fatalf("hydration = %#v, want the lost-history explanation", got)
	}
}
