// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// refusedAsOlderClient checks err is the "update the app" refusal.
func refusedAsOlderClient(t *testing.T, err error) {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.FailedPrecondition || !strings.HasPrefix(st.Message(), "client-upgrade-required") {
		t.Fatalf("err = %v, want FailedPrecondition client-upgrade-required", err)
	}
}

// TestBlobSyncOlderClientRefusedOnceACurrentClientWrote pins the upgrade
// rule: once a current client (marked ClientProtocolRecordSync) has written
// to a workspace, a write without the marker (an older app uploading its
// whole copy) is refused, head check or not, while re-sends stay idempotent.
func TestBlobSyncOlderClientRefusedOnceACurrentClientWrote(t *testing.T) {
	current := backendrpc.ClientProtocolRecordSync
	cases := []struct {
		name     string
		current  bool // a current client appended first
		expected int64
		protocol int
		resend   bool // the batch only re-sends a known change
		wantErr  bool
	}{
		{name: "older client on a workspace only older clients wrote"},
		{name: "older client after a current one", current: true, wantErr: true},
		{name: "older client with a head check after a current one", current: true, expected: 3, wantErr: true},
		{name: "older client re-sending a change already in the log", current: true, resend: true},
		{name: "current client after a current one", current: true, expected: 3, protocol: current},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewBlobSyncService(openTestStore(t), Config{})
			ctx := blobSyncContext("u")
			seedHead(t, svc, ctx, "default", 2)
			if tc.current {
				if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("current"), ExpectedHead: 2, ClientProtocol: current}); err != nil {
					t.Fatalf("current append: %v", err)
				}
			}
			id := "next"
			if tc.resend {
				id = "current"
			}
			_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange(id), ExpectedHead: tc.expected, ClientProtocol: tc.protocol})
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("AppendChanges: %v", err)
				}
				return
			}
			refusedAsOlderClient(t, err)
			if got := headOf(t, svc, ctx, "default", ""); got != 3 {
				t.Fatalf("a refused append moved the head to %d", got)
			}
		})
	}
}

// A workspace a current client creates is closed to older clients from its
// very first write; one an older client creates stays open until a current
// client writes to it.
func TestBlobSyncWorkspaceCreatedByACurrentClientStartsFlagged(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "new", Changes: headTestChange("first"), RequireHead: true, ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil {
		t.Fatalf("current client's first append: %v", err)
	}
	_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "new", Changes: headTestChange("older")})
	refusedAsOlderClient(t, err)
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "old-made", Changes: headTestChange("older-first")}); err != nil {
		t.Fatalf("an older client could not create its own workspace: %v", err)
	}
}

// TestBlobSyncMigrationFromV23FlagsEveryWorkspace opens a v23 database
// holding a record-level workspace and a whole-copy-only (v1) one, and checks
// v24 flags both: an older client is told to update, a current one writes.
func TestBlobSyncMigrationFromV23FlagsEveryWorkspace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cashflux.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	if err := s.UpsertUser(User{ID: "u", Provider: "password", Subject: "u", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkspace(Workspace{ID: "legacy", UserID: "u", Name: "Home", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	svc := NewBlobSyncService(s, Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 2)
	for _, stmt := range []string{
		`ALTER TABLE ws_head DROP COLUMN head_checked`,
		`ALTER TABLE ws_snapshot DROP COLUMN client_protocol`,
		`ALTER TABLE ws_head DROP COLUMN had_records`,
		`DELETE FROM ws_head WHERE workspace_id = 'legacy'`,
		`UPDATE schema_meta SET version = 23 WHERE id = 1`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("rewind to v23 (%s): %v", stmt, err)
		}
	}
	_ = s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatalf("reopen from v23: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if v, err := s.SchemaVersion(); err != nil || v != CurrentServerSchemaVersion {
		t.Fatalf("schema = %d, %v; want %d", v, err, CurrentServerSchemaVersion)
	}
	for ws, want := range map[string]int{"default": 1, "legacy": 0} {
		var had int
		if err := s.db.QueryRow(`SELECT had_records FROM ws_head WHERE user_id='u' AND workspace_id=?`, ws).Scan(&had); err != nil || had != want {
			t.Fatalf("%s: had_records = %d, %v; want %d", ws, had, err, want)
		}
	}
	svc = NewBlobSyncService(s, Config{})
	for _, ws := range []string{"default", "legacy"} {
		var checked int
		if err := s.db.QueryRow(`SELECT head_checked FROM ws_head WHERE user_id='u' AND workspace_id=?`, ws).Scan(&checked); err != nil || checked != 1 {
			t.Fatalf("%s: head_checked = %d, %v; want 1 after v24", ws, checked, err)
		}
		_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: ws, Changes: headTestChange("older-" + ws)})
		refusedAsOlderClient(t, err)
	}
	if got := headOf(t, svc, ctx, "legacy", ""); got != 0 {
		t.Fatalf("the whole-copy workspace's new record log starts at head %d, want 0", got)
	}
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("current"), ExpectedHead: 2, ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil {
		t.Fatalf("a current client was refused after the migration: %v", err)
	}
	var present int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ws_snapshot') WHERE name='client_protocol'`).Scan(&present); err != nil || present != 1 {
		t.Fatalf("ws_snapshot.client_protocol present = %d, %v", present, err)
	}
}

// TestBlobSyncFieldDroppingClientRefusedOnceAFieldKeepingClientWrote pins the
// protocol-3 rule: record-sync clients older than ClientProtocolKeepsFields
// could send a field their saved copy lost (an account's bank link) as a
// removal, so once a field-keeping client has written, their record changes
// are refused; before that they are accepted.
func TestBlobSyncFieldDroppingClientRefusedOnceAFieldKeepingClientWrote(t *testing.T) {
	svc := NewBlobSyncService(openTestStore(t), Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 2)
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("v2-before"), ExpectedHead: 2, ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil {
		t.Fatalf("a record-sync client was refused before any field-keeping client wrote: %v", err)
	}
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("v3"), ExpectedHead: 3, ClientProtocol: backendrpc.ClientProtocolKeepsFields}); err != nil {
		t.Fatalf("field-keeping append: %v", err)
	}
	_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("v2-after"), ExpectedHead: 4, ClientProtocol: backendrpc.ClientProtocolRecordSync})
	refusedAsOlderClient(t, err)
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("v2-before"), ClientProtocol: backendrpc.ClientProtocolRecordSync}); err != nil {
		t.Fatalf("re-sending a change already in the log was refused: %v", err)
	}
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("v3-again"), ExpectedHead: 4, ClientProtocol: backendrpc.ClientProtocolKeepsFields}); err != nil {
		t.Fatalf("a field-keeping client was refused: %v", err)
	}
}
