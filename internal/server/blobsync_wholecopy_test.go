// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// flagWorkspace makes ws closed to older clients the way production does: a
// current client writes to it.
func flagWorkspace(t *testing.T, svc *BlobSyncService, ctx context.Context, ws string) {
	t.Helper()
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: ws, Changes: headTestChange("current-" + ws), RequireHead: true, ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil {
		t.Fatalf("current client's append: %v", err)
	}
}

func refusedWith(t *testing.T, err error, prefix string) {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition || !strings.HasPrefix(st.Message(), prefix) {
		t.Fatalf("err = %v, want FailedPrecondition %s", err, prefix)
	}
}

// An older client's snapshot never lands on a workspace closed to it; a
// current client's does, and an older client may still snapshot a workspace
// only older clients use.
func TestBlobSyncSnapshotFromAnOlderClientIsRefused(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	flagWorkspace(t, svc, ctx, "closed")
	_, err := svc.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{Workspace: "closed", CoversSeq: 1, Blob: []byte("older copy")})
	refusedWith(t, err, "client-upgrade-required")
	if got, err := svc.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{Workspace: "closed", CoversSeq: 1, Blob: []byte("current"), ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil || !got.Accepted {
		t.Fatalf("current client's snapshot = %+v, %v", got, err)
	}
	seedHead(t, svc, ctx, "open", 1)
	if got, err := svc.PutSnapshot(ctx, backendrpc.PutSnapshotRequest{Workspace: "open", CoversSeq: 1, Blob: []byte("older copy")}); err != nil || !got.Accepted {
		t.Fatalf("older client's snapshot on its own workspace = %+v, %v", got, err)
	}
}

// A whole-copy (v1) push never lands on a workspace closed to older clients:
// without the marker the app is told to update; with it, only the
// workspace's details may change, never its dataset.
func TestWholeCopyPushOverRecordSyncIsRefused(t *testing.T) {
	store := openTestStore(t)
	blob := NewBlobSyncService(store, Config{})
	sync := NewSyncService(store)
	ctx := blobSyncContext("u")
	flagWorkspace(t, blob, ctx, "home")
	ws := backendrpc.Workspace{ID: "home", Name: "Home"}
	cases := []struct {
		name    string
		req     backendrpc.PutWorkspaceRequest
		wantErr string
	}{
		{name: "older client with its whole copy", req: backendrpc.PutWorkspaceRequest{Workspace: ws, Dataset: []byte(`{"accounts":[]}`)}, wantErr: "client-upgrade-required"},
		{name: "older client renaming the workspace", req: backendrpc.PutWorkspaceRequest{Workspace: ws}, wantErr: "client-upgrade-required"},
		{name: "current client with a whole copy", req: backendrpc.PutWorkspaceRequest{Workspace: ws, Dataset: []byte(`{"accounts":[]}`), ClientProtocol: backendrpc.ClientProtocolRecordSync}, wantErr: "whole-copy-refused"},
		{name: "current client with the workspace's details only", req: backendrpc.PutWorkspaceRequest{Workspace: ws, ClientProtocol: backendrpc.ClientProtocolRecordSync}},
		{name: "older client on a workspace with no record log", req: backendrpc.PutWorkspaceRequest{Workspace: backendrpc.Workspace{ID: "other", Name: "Other"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := sync.PutWorkspaceRPC(ctx, tc.req)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("PutWorkspaceRPC: %v", err)
				}
				return
			}
			refusedWith(t, err, tc.wantErr)
			if _, ok, _ := store.GetSnapshotForUser("u", "home"); ok {
				t.Fatal("a refused push stored a dataset")
			}
		})
	}
}

// Log pruning trusts only snapshots a current client wrote: an older
// client's snapshot never lets the log entries it claims to cover go.
func TestBlobSyncPruningKeepsTheLogAboveTheNewestCurrentSnapshot(t *testing.T) {
	s := openTestStore(t)
	svc := NewBlobSyncService(s, Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "w", 4)
	later := time.Now().UTC().Add(90 * 24 * time.Hour)
	logLen := func() int {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE user_id='u' AND workspace_id='w'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if ok, err := s.putBlobSnapshot(context.Background(), "u", "w", 3, []byte("older"), false, 30*24*time.Hour, later); err != nil || !ok {
		t.Fatalf("older client's snapshot: %v, %v", ok, err)
	}
	if got := logLen(); got != 4 {
		t.Fatalf("an older client's snapshot pruned the log to %d entries, want 4", got)
	}
	if ok, err := s.putBlobSnapshot(context.Background(), "u", "w", 4, []byte("current"), true, 30*24*time.Hour, later); err != nil || !ok {
		t.Fatalf("current client's snapshot: %v, %v", ok, err)
	}
	if got := logLen(); got != 0 {
		t.Fatalf("a current client's snapshot left %d old entries, want 0", got)
	}
}

// The server tells a record log that lost its history from a new one: once a
// change was appended, ListChanges reports HadRecords even after the log is
// emptied and its head reset.
func TestBlobSyncReportsALogThatOnceHadRecords(t *testing.T) {
	s := openTestStore(t)
	svc := NewBlobSyncService(s, Config{})
	ctx := blobSyncContext("u")
	fresh, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "w"})
	if err != nil || fresh.HadRecords {
		t.Fatalf("new workspace: %+v, %v; want no record history", fresh, err)
	}
	seedHead(t, svc, ctx, "w", 2)
	for _, stmt := range []string{
		`DELETE FROM change_log WHERE user_id='u' AND workspace_id='w'`,
		`UPDATE ws_head SET next_seq = 1 WHERE user_id='u' AND workspace_id='w'`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	emptied, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "w"})
	if err != nil || emptied.Head != 0 || len(emptied.Changes) != 0 || !emptied.HadRecords {
		t.Fatalf("emptied log: %+v, %v; want head 0, no changes, HadRecords", emptied, err)
	}
}

// An older app cannot read a workspace closed to it: it would take every
// other device's change as a conflict with its whole copy on each read. It is
// told to update; a current client reads, and an older app still reads a
// workspace only older apps use.
func TestBlobSyncOlderClientCannotReadAClosedWorkspace(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	flagWorkspace(t, svc, ctx, "closed")
	_, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "closed"})
	refusedWith(t, err, "client-upgrade-required")
	if page, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "closed", ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil || page.Head != 1 {
		t.Fatalf("current client's read = %+v, %v", page, err)
	}
	seedHead(t, svc, ctx, "open", 1)
	if page, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: "open"}); err != nil || page.Head != 1 {
		t.Fatalf("older client's read of its own workspace = %+v, %v", page, err)
	}
}
