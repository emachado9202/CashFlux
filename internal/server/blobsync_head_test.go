// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/backendrpc/grpccodec"
	"github.com/monstercameron/CashFlux/internal/syncbridge"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// headTestChange builds a one-change batch with a recognizable ID.
func headTestChange(id string) []backendrpc.BlobChange {
	return []backendrpc.BlobChange{{ChangeID: id, DeviceID: "dev", Blob: []byte("ciphertext:" + id)}}
}

// seedHead appends n unconditional changes so the workspace head becomes n.
func seedHead(t *testing.T, svc *BlobSyncService, ctx context.Context, ws string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: ws, Changes: headTestChange(fmt.Sprintf("seed-%d", i))}); err != nil {
			t.Fatalf("seed append %d: %v", i, err)
		}
	}
}

// headOf returns the workspace head as clients observe it through ListChanges.
func headOf(t *testing.T, svc *BlobSyncService, ctx context.Context, ws, owner string) int64 {
	t.Helper()
	resp, err := svc.ListChanges(ctx, backendrpc.ListChangesRequest{Workspace: ws, Owner: owner, ClientProtocol: backendrpc.ClientProtocolRecordSync})
	if err != nil {
		t.Fatalf("ListChanges: %v", err)
	}
	return resp.Head
}

// assertHeadMoved checks err is FailedPrecondition "head-moved: head=<want>".
func assertHeadMoved(t *testing.T, err error, want int64) {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition {
		t.Fatalf("err = %v, want FailedPrecondition", err)
	}
	if wantMsg := fmt.Sprintf("head-moved: head=%d", want); st.Message() != wantMsg {
		t.Fatalf("message = %q, want %q", st.Message(), wantMsg)
	}
}

func TestBlobSyncAppendExpectedHead(t *testing.T) {
	cases := []struct {
		name        string
		seed        int
		expected    int64
		require     bool
		wantErr     bool
		wantSeq     int64
		wantHeadEnd int64
	}{
		{name: "old client, no condition, empty", seed: 0, wantSeq: 1, wantHeadEnd: 1},
		{name: "old client, no condition, non-empty", seed: 3, wantSeq: 4, wantHeadEnd: 4},
		{name: "expected head matches", seed: 3, expected: 3, wantSeq: 4, wantHeadEnd: 4},
		{name: "expected head behind", seed: 3, expected: 2, wantErr: true, wantHeadEnd: 3},
		{name: "expected head ahead", seed: 3, expected: 9, wantErr: true, wantHeadEnd: 3},
		{name: "require head 0 on empty workspace", seed: 0, require: true, wantSeq: 1, wantHeadEnd: 1},
		{name: "require head 0 on non-empty workspace", seed: 2, require: true, wantErr: true, wantHeadEnd: 2},
		{name: "require head with matching expected", seed: 2, expected: 2, require: true, wantSeq: 3, wantHeadEnd: 3},
		{name: "expected head 0 without require is unconditional", seed: 2, wantSeq: 3, wantHeadEnd: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewBlobSyncService(openTestStore(t), Config{})
			ctx := blobSyncContext("u")
			seedHead(t, svc, ctx, "default", tc.seed)
			resp, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: headTestChange("new"), ExpectedHead: tc.expected, RequireHead: tc.require})
			if tc.wantErr {
				assertHeadMoved(t, err, int64(tc.seed))
			} else if err != nil {
				t.Fatalf("AppendChanges: %v", err)
			} else if len(resp.Seqs) != 1 || resp.Seqs[0] != tc.wantSeq {
				t.Fatalf("seqs = %v, want [%d]", resp.Seqs, tc.wantSeq)
			}
			if got := headOf(t, svc, ctx, "default", ""); got != tc.wantHeadEnd {
				t.Fatalf("head after = %d, want %d", got, tc.wantHeadEnd)
			}
		})
	}
}

func TestBlobSyncAppendHeadMovedWritesNothing(t *testing.T) {
	store := openTestStore(t)
	svc := NewBlobSyncService(store, Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 2)
	batch := []backendrpc.BlobChange{
		{ChangeID: "a", DeviceID: "dev", Blob: []byte("a")},
		{ChangeID: "b", DeviceID: "dev", Blob: []byte("b")},
	}
	_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: batch, ExpectedHead: 1})
	assertHeadMoved(t, err, 2)
	var n int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM change_log WHERE user_id='u' AND workspace_id='default' AND change_id IN ('a','b')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejected batch left %d rows", n)
	}
	// A rejection on a workspace that had no head row must not create one.
	_, err = svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "fresh", Changes: batch, ExpectedHead: 5})
	assertHeadMoved(t, err, 0)
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM ws_head WHERE user_id='u' AND workspace_id='fresh'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rejected append created %d head rows", n)
	}
}

func TestBlobSyncAppendSameExpectedHeadExactlyOneWins(t *testing.T) {
	store := openTestStore(t)
	svc := NewBlobSyncService(store, Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 5)
	const racers = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, moved := 0, 0
	var others []error
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: headTestChange(fmt.Sprintf("racer-%d", i)), ExpectedHead: 5})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case status.Code(err) == codes.FailedPrecondition && strings.HasPrefix(status.Convert(err).Message(), "head-moved: head=6"):
				moved++
			default:
				others = append(others, err)
			}
		}(i)
	}
	wg.Wait()
	if len(others) > 0 {
		t.Fatalf("unexpected errors: %v", others)
	}
	if wins != 1 || moved != racers-1 {
		t.Fatalf("wins=%d moved=%d, want 1 and %d", wins, moved, racers-1)
	}
	if got := headOf(t, svc, ctx, "default", ""); got != 6 {
		t.Fatalf("head = %d, want 6", got)
	}
}

func TestBlobSyncAppendConditionalResendIsIdempotent(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 1)
	batch := []backendrpc.BlobChange{
		{ChangeID: "x", DeviceID: "dev", Blob: []byte("x")},
		{ChangeID: "y", DeviceID: "dev", Blob: []byte("y")},
	}
	first, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: batch, ExpectedHead: 1})
	if err != nil {
		t.Fatalf("first append: %v", err)
	}
	// Another writer moves the head past the original batch.
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: headTestChange("other"), ExpectedHead: 3}); err != nil {
		t.Fatal(err)
	}
	// The client never saw the first response and re-sends with the stale head.
	again, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: batch, ExpectedHead: 1})
	if err != nil {
		t.Fatalf("idempotent resend: %v", err)
	}
	if fmt.Sprint(again.Seqs) != fmt.Sprint(first.Seqs) {
		t.Fatalf("resend seqs = %v, want %v", again.Seqs, first.Seqs)
	}
	// A batch mixing a re-sent ID with a new one is checked like any new append.
	mixed := append([]backendrpc.BlobChange{batch[0]}, headTestChange("z")...)
	_, err = svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: mixed, ExpectedHead: 1})
	assertHeadMoved(t, err, 4)
	resp, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: mixed, ExpectedHead: 4})
	if err != nil {
		t.Fatalf("mixed append at head: %v", err)
	}
	if resp.Seqs[0] != first.Seqs[0] || resp.Seqs[1] != 5 {
		t.Fatalf("mixed seqs = %v, want [%d 5]", resp.Seqs, first.Seqs[0])
	}
}

func TestBlobSyncAppendExpectedHeadSharedEditor(t *testing.T) {
	f := newSharingFixture(t, Config{}, true)
	editor := authCtx(f.editor)
	// The fixture's owner already appended one change, so the shared head is 1.
	if got := headOf(t, f.sync, editor, sharingTestWorkspace, f.owner); got != 1 {
		t.Fatalf("shared head = %d, want 1", got)
	}
	resp, err := f.sync.AppendChanges(editor, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: sharingTestWorkspace, Owner: f.owner, Changes: headTestChange("editor-1"), ExpectedHead: 1})
	if err != nil {
		t.Fatalf("editor append at head: %v", err)
	}
	if len(resp.Seqs) != 1 || resp.Seqs[0] != 2 {
		t.Fatalf("editor seqs = %v, want [2]", resp.Seqs)
	}
	// The owner, based on the old head, is now rejected against the same log.
	_, err = f.sync.AppendChanges(authCtx(f.owner), backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: sharingTestWorkspace, Changes: headTestChange("owner-1"), ExpectedHead: 1})
	assertHeadMoved(t, err, 2)
	// The editor's own (unshared) workspace of the same name is a separate log.
	_, err = f.sync.AppendChanges(editor, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: sharingTestWorkspace, Changes: headTestChange("own-1"), RequireHead: true})
	if err != nil {
		t.Fatalf("editor append to own empty workspace: %v", err)
	}
	if got := headOf(t, f.sync, editor, sharingTestWorkspace, f.owner); got != 2 {
		t.Fatalf("shared head after = %d, want 2", got)
	}
}

func TestBlobSyncAppendRejectsNegativeExpectedHead(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	_, err := svc.AppendChanges(blobSyncContext("u"), backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "default", Changes: headTestChange("n"), ExpectedHead: -1})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
}

// TestBlobSyncAppendExpectedHeadOverBridge proves the fields survive the JSON
// codec and the head-moved rejection reaches a real client intact.
func TestBlobSyncAppendExpectedHeadOverBridge(t *testing.T) {
	cfg := Config{AuthMode: "token", Token: "head-secret-token", AppOrigin: "*"}
	srv := httptest.NewServer(NewGRPCBridgeHandler(cfg, openTestStore(t)))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: cfg.Token})
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer conn.Close()
	appendAt := func(id string, expected int64, require bool) (backendrpc.AppendChangesResponse, error) {
		var resp backendrpc.AppendChangesResponse
		err := conn.Invoke(ctx, backendrpc.MethodBlobSyncAppendChanges, backendrpc.AppendChangesRequest{ClientProtocol: backendrpc.ClientProtocolRecordSync, Workspace: "ws", Changes: headTestChange(id), ExpectedHead: expected, RequireHead: require}, &resp, grpccodec.CallOptions()...)
		return resp, err
	}
	if resp, err := appendAt("first", 0, true); err != nil || len(resp.Seqs) != 1 || resp.Seqs[0] != 1 {
		t.Fatalf("require-head append on empty = %v, %v", resp.Seqs, err)
	}
	_, err = appendAt("stale", 0, true)
	assertHeadMoved(t, err, 1)
	if resp, err := appendAt("second", 1, false); err != nil || resp.Seqs[0] != 2 {
		t.Fatalf("append at head 1 = %v, %v", resp.Seqs, err)
	}
	_, err = appendAt("third", 1, false)
	assertHeadMoved(t, err, 2)
}
