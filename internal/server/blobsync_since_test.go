// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// TestBlobSyncListReportsTheChangeAtSince pins H3's server side: ListChanges
// names the change it holds at the requested Since, so a client can tell a
// rolled-back or restored log from the one it applied.
func TestBlobSyncListReportsTheChangeAtSince(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 3)
	cases := []struct {
		since int64
		want  string
	}{{0, ""}, {1, "seed-0"}, {3, "seed-2"}, {4, ""}, {99, ""}}
	for _, tc := range cases {
		resp, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "default", Since: tc.since})
		if err != nil {
			t.Fatalf("since %d: %v", tc.since, err)
		}
		if resp.SinceChangeID != tc.want || resp.Head != 3 {
			t.Fatalf("since %d: change %q head %d, want %q head 3", tc.since, resp.SinceChangeID, resp.Head, tc.want)
		}
	}
}
