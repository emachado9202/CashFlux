// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/datasetmerge"
)

func TestTransferWorkspaceMovesSealedSyncRows(t *testing.T) {
	store := openTestStore(t)
	migrateTestUsers(t, store, "user-old", "user-new")
	seedWorkspace(t, store, "user-old", "ws-sealed", "Household", nil)
	seedWorkspace(t, store, "user-new", "ws-target", "Other", []byte(`{"txns":[]}`))
	now := time.Now().UTC()
	stamp := formatTime(now)

	// Populate all sealed sync tables on user-old.
	stmts := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO ws_head(user_id, workspace_id, next_seq, had_records) VALUES(?, ?, ?, 1)`, []any{"user-old", "ws-sealed", 3}},
		{`INSERT INTO change_log(user_id, workspace_id, seq, change_id, device_id, size, created_at, blob) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, []any{"user-old", "ws-sealed", 1, "c1", "d1", 10, stamp, []byte("sealed-ch1")}},
		{`INSERT INTO ws_snapshot(user_id, workspace_id, covers_seq, created_at, blob) VALUES(?, ?, ?, ?, ?)`, []any{"user-old", "ws-sealed", 2, stamp, []byte("sealed-snap-bytes")}},
		{`INSERT INTO keyring(user_id, workspace_id, version, blob) VALUES(?, ?, ?, ?)`, []any{"user-old", "ws-sealed", 1, []byte("sealed-key")}},
	}
	for _, st := range stmts {
		if _, err := store.db.Exec(st.query, st.args...); err != nil {
			t.Fatalf("seed sealed table: %v", err)
		}
	}

	preview, err := store.PreviewMigration(MigrateTransfer, "user-old", "user-new", "ws-sealed")
	if err != nil {
		t.Fatalf("PreviewMigration: %v", err)
	}
	if preview.Blocked || preview.SourceBytes == 0 {
		t.Fatalf("preview = %+v, want unblocked with sealed bytes", preview)
	}
	if preview.SourceVersion != 2 {
		t.Fatalf("SourceVersion = %d, want 2", preview.SourceVersion)
	}
	for _, w := range preview.Warnings {
		if strings.Contains(w, "empty workspace") {
			t.Fatalf("unexpected empty-workspace warning for sealed household: %q", w)
		}
	}

	// Plaintext replace and merge must refuse sealed workspaces.
	repPrev, err := store.PreviewReplace("user-old", "ws-sealed", "user-new", "ws-target")
	if err != nil || !repPrev.Blocked {
		t.Fatalf("PreviewReplace should block sealed workspace: prev=%+v err=%v", repPrev, err)
	}
	if _, err := store.ReplaceWorkspaceSnapshot("user-old", "ws-sealed", "user-new", "ws-target", now, false); !errors.Is(err, ErrMigrationSealedUnsupported) {
		t.Fatalf("ReplaceWorkspaceSnapshot err = %v, want ErrMigrationSealedUnsupported", err)
	}
	mergePrev, err := store.PreviewMerge("user-old", "ws-sealed", "user-new", "ws-target", datasetmerge.PreferTarget)
	if err != nil || !mergePrev.Blocked {
		t.Fatalf("PreviewMerge should block sealed workspace: prev=%+v err=%v", mergePrev, err)
	}
	if _, _, err := store.MergeWorkspaceSnapshot("user-old", "ws-sealed", "user-new", "ws-target", datasetmerge.PreferTarget, now, false); !errors.Is(err, ErrMigrationSealedUnsupported) {
		t.Fatalf("MergeWorkspaceSnapshot err = %v, want ErrMigrationSealedUnsupported", err)
	}

	suspendAll(t, store, "user-old", "user-new")
	if _, err := store.TransferWorkspace("user-old", "user-new", "ws-sealed", now, true); err != nil {
		t.Fatalf("TransferWorkspace: %v", err)
	}
	for _, table := range sealedWorkspaceTables {
		var oldCount, newCount int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE user_id = ? AND workspace_id = ?`, "user-old", "ws-sealed").Scan(&oldCount); err != nil {
			t.Fatalf("count old %s: %v", table, err)
		}
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE user_id = ? AND workspace_id = ?`, "user-new", "ws-sealed").Scan(&newCount); err != nil {
			t.Fatalf("count new %s: %v", table, err)
		}
		if oldCount != 0 || newCount != 1 {
			t.Fatalf("table %s: old=%d new=%d, want old=0 new=1", table, oldCount, newCount)
		}
	}
}

// Schema v24 gave every older workspace an empty head, which is not sealed data.
func TestEmptyHeadDoesNotBlockPlainMigrations(t *testing.T) {
	store := openTestStore(t)
	migrateTestUsers(t, store, "user-old", "user-new")
	seedWorkspace(t, store, "user-old", "ws-a", "Household", []byte(`{"txns":[]}`))
	seedWorkspace(t, store, "user-new", "ws-b", "Other", []byte(`{"txns":[]}`))
	for _, row := range [][2]string{{"user-old", "ws-a"}, {"user-new", "ws-b"}, {"user-new", "ws-a"}} {
		if _, err := store.db.Exec(`INSERT INTO ws_head(user_id, workspace_id, next_seq, head_checked) VALUES(?, ?, 1, 1)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	if _, err := store.ReplaceWorkspaceSnapshot("user-old", "ws-a", "user-new", "ws-b", now, false); err != nil {
		t.Fatalf("replace with empty heads: %v", err)
	}
	if _, err := store.TransferWorkspace("user-old", "user-new", "ws-a", now, false); err != nil {
		t.Fatalf("transfer with empty heads: %v", err)
	}
}

func TestRollbackRefusesSealedWorkspace(t *testing.T) {
	store := openTestStore(t)
	migrateTestUsers(t, store, "user-old")
	seedWorkspace(t, store, "user-old", "ws-a", "Household", []byte(`{"txns":[]}`))
	if _, err := store.db.Exec(`INSERT INTO keyring(user_id, workspace_id, version, blob) VALUES('user-old', 'ws-a', 1, x'01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.rollbackWorkspaceSnapshot("user-old", "ws-a", 1, time.Now().UTC(), nil); !errors.Is(err, ErrMigrationSealedUnsupported) {
		t.Fatalf("rollback err = %v, want ErrMigrationSealedUnsupported", err)
	}
}

func TestTransferRefusesOwnerBoundWorkspace(t *testing.T) {
	stamp := formatTime(time.Now().UTC())
	for name, insert := range map[string]string{
		"member": `INSERT INTO workspace_members(owner_user_id, workspace_id, member_user_id, role) VALUES('user-old', 'ws-a', 'user-new', 'editor')`,
		"invite": `INSERT INTO workspace_invites(token_hash, owner_user_id, workspace_id, expires_at) VALUES('h', 'user-old', 'ws-a', '` + stamp + `')`,
		"bank":   `INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, status, created_by, created_at) VALUES('e', 'user-old', 'ws-a', 'active', 'user-old', '` + stamp + `')`,
	} {
		t.Run(name, func(t *testing.T) {
			store := openTestStore(t)
			migrateTestUsers(t, store, "user-old", "user-new")
			seedWorkspace(t, store, "user-old", "ws-a", "Household", []byte(`{"txns":[]}`))
			if _, err := store.db.Exec(insert); err != nil {
				t.Fatal(err)
			}
			preview, err := store.PreviewMigration(MigrateTransfer, "user-old", "user-new", "ws-a")
			if err != nil || !preview.Blocked {
				t.Fatalf("preview = %+v, %v; want blocked", preview, err)
			}
			if _, err := store.TransferWorkspace("user-old", "user-new", "ws-a", time.Now().UTC(), false); !errors.Is(err, ErrMigrationSharedUnsupported) {
				t.Fatalf("transfer err = %v, want ErrMigrationSharedUnsupported", err)
			}
		})
	}
}
