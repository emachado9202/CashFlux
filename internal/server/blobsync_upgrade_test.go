// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestBlobSyncOlderClientRefusedOnceANewerClientWrote pins B2: after the
// first append carrying a head check, an unconditional append (an older app
// uploading its whole copy) is refused, while re-sends stay idempotent.
func TestBlobSyncOlderClientRefusedOnceANewerClientWrote(t *testing.T) {
	cases := []struct {
		name     string
		newer    bool // a head-checked append happened first
		expected int64
		require  bool
		resend   bool // the unconditional batch only re-sends a known change
		wantErr  bool
	}{
		{name: "older client on a workspace only older clients wrote", wantErr: false},
		{name: "older client after a newer one", newer: true, wantErr: true},
		{name: "older client re-sending a change already in the log", newer: true, resend: true},
		{name: "newer client after a newer one", newer: true, expected: 3, wantErr: false},
		{name: "newer client requiring an empty log", require: true, expected: 2, wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewBlobSyncService(openTestStore(t), Config{})
			ctx := blobSyncContext("u")
			seedHead(t, svc, ctx, "default", 2)
			if tc.newer {
				if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("newer"), ExpectedHead: 2}); err != nil {
					t.Fatalf("newer append: %v", err)
				}
			}
			id := "next"
			if tc.resend {
				id = "newer"
			}
			_, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange(id), ExpectedHead: tc.expected, RequireHead: tc.require})
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("AppendChanges: %v", err)
				}
				return
			}
			st, ok := status.FromError(err)
			if !ok || st.Code() != codes.FailedPrecondition || !strings.HasPrefix(st.Message(), "client-upgrade-required") {
				t.Fatalf("err = %v, want FailedPrecondition client-upgrade-required", err)
			}
			if got := headOf(t, svc, ctx, "default", ""); got != 3 {
				t.Fatalf("a refused append moved the head to %d", got)
			}
		})
	}
}

// TestBlobSyncMigrationFromV23AddsTheUpgradeFlag opens a v23 database that
// already holds a workspace log and checks the column arrives, defaults to
// "older clients still allowed", and the schema reads as current.
func TestBlobSyncMigrationFromV23AddsTheUpgradeFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cashflux.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewBlobSyncService(s, Config{})
	ctx := blobSyncContext("u")
	seedHead(t, svc, ctx, "default", 2)
	for _, stmt := range []string{
		`ALTER TABLE ws_head DROP COLUMN head_checked`,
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
	var checked int
	if err := s.db.QueryRow(`SELECT head_checked FROM ws_head WHERE user_id='u' AND workspace_id='default'`).Scan(&checked); err != nil || checked != 0 {
		t.Fatalf("head_checked = %d, %v; want 0 for a workspace written before v24", checked, err)
	}
	svc = NewBlobSyncService(s, Config{})
	if _, err := svc.AppendChanges(ctx, backendrpc.AppendChangesRequest{Workspace: "default", Changes: headTestChange("older")}); err != nil {
		t.Fatalf("an older client was refused on a migrated workspace no newer client wrote: %v", err)
	}
}
