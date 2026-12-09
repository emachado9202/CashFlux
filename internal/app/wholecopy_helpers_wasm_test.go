// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/syncstate"
)

// useWholeCopyServer makes the test run against an older server without
// record-level sync, the only place whole-copy sync is allowed.
func useWholeCopyServer(t *testing.T) {
	t.Helper()
	setBlobSyncSupportForTest(t, syncstate.BlobSyncMissing)
}

func setBlobSyncSupportForTest(t *testing.T, support syncstate.BlobSyncSupport) {
	t.Helper()
	prev := blobSyncSupportOverride
	blobSyncSupportOverride = &support
	t.Cleanup(func() { blobSyncSupportOverride = prev })
}
