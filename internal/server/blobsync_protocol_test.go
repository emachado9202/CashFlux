// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// syncTablesDigest sums up everything a refused request must leave alone.
func syncTablesDigest(t *testing.T, s *Store) string {
	t.Helper()
	var digest string
	if err := s.db.QueryRow(`SELECT
  (SELECT COALESCE(group_concat(workspace_id||':'||next_seq||':'||head_checked),'') FROM ws_head) || '|' ||
  (SELECT COUNT(*) FROM change_log) || '|' ||
  (SELECT COALESCE(group_concat(covers_seq||':'||client_protocol),'') FROM ws_snapshot) || '|' ||
  (SELECT COUNT(*) FROM workspaces) || '|' || (SELECT COUNT(*) FROM snapshots)`).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	return digest
}

// TestUnknownClientProtocolIsRefusedEverywhere sends a protocol this server
// does not know to every call that takes one: each refuses it before storing
// anything, on a new workspace and on an existing one, and real clients keep
// working afterwards.
func TestUnknownClientProtocolIsRefusedEverywhere(t *testing.T) {
	store := openTestStore(t)
	svc := NewBlobSyncService(store, Config{})
	sync := NewSyncService(store)
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 2)
	entries := map[string]func(ctx context.Context, ws string, protocol int) error{
		"append": func(ctx context.Context, ws string, p int) error {
			_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: ws, Changes: headTestChange("x"), ClientProtocol: p})
			return err
		},
		"list": func(ctx context.Context, ws string, p int) error {
			_, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: ws, ClientProtocol: p})
			return err
		},
		"snapshot": func(ctx context.Context, ws string, p int) error {
			_, err := svc.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{Workspace: ws, CoversSeq: 1, Blob: []byte("s"), ClientProtocol: p})
			return err
		},
		"whole copy": func(ctx context.Context, ws string, p int) error {
			_, err := sync.PutWorkspaceRPC(ctx, backendrpc.PutWorkspaceRequest{Workspace: backendrpc.Workspace{ID: ws, Name: "W"}, ClientProtocol: p})
			return err
		},
	}
	for name, call := range entries {
		for _, tc := range []struct {
			protocol int
			want     codes.Code
		}{
			{backendrpc.ClientProtocolCurrent + 1, codes.FailedPrecondition},
			{math.MaxInt32, codes.FailedPrecondition},
			{math.MaxInt, codes.FailedPrecondition},
			{-1, codes.InvalidArgument},
			{math.MinInt, codes.InvalidArgument},
		} {
			for _, ws := range []string{"default", "brand-new"} {
				before := syncTablesDigest(t, store)
				err := call(ctx, ws, tc.protocol)
				if status.Code(err) != tc.want {
					t.Errorf("%s with protocol %d on %s: %v, want %v", name, tc.protocol, ws, err, tc.want)
				}
				if tc.want == codes.FailedPrecondition {
					msg := status.Convert(err).Message()
					// The sync engine retries at once whatever says head-moved.
					if !strings.HasPrefix(msg, "server-upgrade-required") || strings.Contains(msg, "head-moved") {
						t.Errorf("%s: message %q", name, msg)
					}
				}
				if after := syncTablesDigest(t, store); after != before {
					t.Errorf("%s with protocol %d on %s changed the stored state: %q → %q", name, tc.protocol, ws, before, after)
				}
			}
		}
	}
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("real"), ExpectedHead: 2,
		ClientProtocol: backendrpc.ClientProtocolCurrent}); err != nil {
		t.Fatalf("a real client after the refusals: %v", err)
	}
}

// TestAStoredHigherProtocolIsNeverLowered is a server rolled back below the
// level a newer one stored: every client it knows stays out, and the current
// one is told the server is what needs updating.
func TestAStoredHigherProtocolIsNeverLowered(t *testing.T) {
	for _, stored := range []int64{backendrpc.ClientProtocolCurrent + 1, 1 << 32, math.MaxInt64} {
		store := openTestStore(t)
		svc := NewBlobSyncService(store, Config{})
		ctx := blobSyncContext("u")
		seedHead(t, svc, ctx, "default", 1)
		if _, err := store.db.Exec(`UPDATE ws_head SET head_checked = ?`, stored); err != nil {
			t.Fatal(err)
		}
		before := syncTablesDigest(t, store)
		for protocol, prefix := range map[int]string{
			0:                                    "client-upgrade-required",
			backendrpc.ClientProtocolRecordSync:  "client-upgrade-required",
			backendrpc.ClientProtocolKeepsFields: "server-upgrade-required",
		} {
			_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("x"), ExpectedHead: 1, ClientProtocol: protocol})
			if status.Code(err) != codes.FailedPrecondition || !strings.HasPrefix(status.Convert(err).Message(), prefix) {
				t.Errorf("stored %d, client %d: %v, want %s", stored, protocol, err, prefix)
			}
		}
		if after := syncTablesDigest(t, store); after != before {
			t.Errorf("stored %d: state changed %q → %q", stored, before, after)
		}
	}
}

func TestRequiredProtocolIsNotNarrowed(t *testing.T) {
	for stored, want := range map[int64]int64{0: 0, 1: backendrpc.ClientProtocolRecordSync, 3: 3, 1<<32 + 1: 1<<32 + 1, math.MaxInt64: math.MaxInt64} {
		if got := requiredProtocol(stored); got != want {
			t.Errorf("requiredProtocol(%d) = %d, want %d", stored, got, want)
		}
	}
}
