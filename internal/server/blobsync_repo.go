// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// formatSortableTime formats UTC timestamps with fixed-width nanoseconds so
// SQLite TEXT < / <= comparisons always match chronological order (unlike
// time.RFC3339Nano, which omits fractional digits on whole seconds and sorts
// ".5Z" before "Z").
const blobSyncTimeFormat = "2006-01-02T15:04:05.000000000Z"

func formatSortableTime(t time.Time) string {
	return t.UTC().Format(blobSyncTimeFormat)
}

type storedChange struct {
	ChangeID, DeviceID string
	Seq                int64
	Blob               []byte
	AuthorUserID       string
}

// headCondition makes an append conditional on the workspace head. The zero
// value (Enforce false) appends unconditionally, as old clients expect.
type headCondition struct {
	// Enforce turns the check on.
	Enforce bool
	// Expected is the head (last assigned seq, 0 for an empty log) the
	// caller based its batch on.
	Expected int64
	// Protocol is the client's backendrpc.ClientProtocol marker (0 from the
	// oldest clients).
	Protocol int
}

// current reports whether the request comes from a record-sync client.
func (c headCondition) current() bool { return c.Protocol >= backendrpc.ClientProtocolRecordSync }

// requiredProtocol is the lowest client protocol a workspace accepts record
// changes from, read from ws_head.head_checked: 0 accepts any client, 1 (the
// flag set before protocol levels were stored) means record sync, and a higher
// value is that protocol.
//
// It stays an int64: narrowing it to int on a 32-bit server could turn a high
// level into a low one and let in the clients it keeps out.
func requiredProtocol(headChecked int64) int64 {
	if headChecked == 1 {
		return backendrpc.ClientProtocolRecordSync
	}
	return headChecked
}

// errServerUpgradeRequired refuses a client protocol above the one this server
// knows, or a workspace a newer server closed to every client it knows. The
// level is never lowered to fit: after a server rollback that would let in
// older clients, which drop the fields the higher level protects.
var errServerUpgradeRequired = errors.New("server-upgrade-required: this app is newer than the sync server; update the server. Your changes stay on this device until then")

// checkClientProtocol refuses a client protocol this server does not know. The
// level comes from the client and ends up in ws_head.head_checked, where a
// made-up high one would lock every real client out of the workspace for good.
func checkClientProtocol(protocol int) error {
	switch {
	case protocol < 0:
		return status.Error(codes.InvalidArgument, "client protocol must not be negative")
	case protocol > backendrpc.ClientProtocolCurrent:
		return status.Error(codes.FailedPrecondition, errServerUpgradeRequired.Error())
	}
	return nil
}

// errHeadMoved reports that a conditional append found the workspace head
// at Head instead of the caller's expected value; nothing was appended.
type errHeadMoved struct {
	Head int64
}

func (e errHeadMoved) Error() string {
	return fmt.Sprintf("head-moved: head=%d", e.Head)
}

// errClientUpgradeRequired refuses a write from an older app version (a
// request without the ClientProtocolRecordSync marker) to a workspace flagged
// head_checked. Such a client uploads its whole copy without knowing what is
// on the server: exactly how a stale device erased other devices' work.
var errClientUpgradeRequired = errors.New("client-upgrade-required: this workspace is synced by a newer CashFlux; update the app on this device")

// migrateTo24 adds ws_head.head_checked and flags EVERY existing workspace,
// including one that so far exists only as a whole-copy (v1) workspace: from
// this version on only current clients may write to them, and an older app
// is told to update. A workspace created later starts flagged when a current
// client creates it. ws_snapshot.client_protocol records which snapshots a
// current client wrote, so log pruning never trusts an older client's one.
// ws_head.had_records, never cleared, records that the log ever held a
// change, so a log that is empty now can be told apart from a new one.
func (s *Store) migrateTo24() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("server store: migrate v24 begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var present int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ws_head') WHERE name='head_checked'`).Scan(&present); err != nil {
		return fmt.Errorf("server store: migrate v24 inspect ws_head: %w", err)
	}
	if present == 0 {
		if _, err := tx.Exec(`ALTER TABLE ws_head ADD COLUMN head_checked INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("server store: migrate v24 add head_checked: %w", err)
		}
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ws_snapshot') WHERE name='client_protocol'`).Scan(&present); err != nil {
		return fmt.Errorf("server store: migrate v24 inspect ws_snapshot: %w", err)
	}
	if present == 0 {
		if _, err := tx.Exec(`ALTER TABLE ws_snapshot ADD COLUMN client_protocol INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("server store: migrate v24 add client_protocol: %w", err)
		}
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('ws_head') WHERE name='had_records'`).Scan(&present); err != nil {
		return fmt.Errorf("server store: migrate v24 inspect had_records: %w", err)
	}
	if present == 0 {
		if _, err := tx.Exec(`ALTER TABLE ws_head ADD COLUMN had_records INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("server store: migrate v24 add had_records: %w", err)
		}
	}
	for _, stmt := range []string{
		`UPDATE ws_head SET head_checked = 1`,
		`UPDATE ws_head SET had_records = 1 WHERE next_seq > 1`,
		`INSERT INTO ws_head(user_id, workspace_id, next_seq, head_checked)
		 SELECT w.user_id, w.id, 1, 1 FROM workspaces w
		 WHERE w.deleted = 0 AND NOT EXISTS (SELECT 1 FROM ws_head h WHERE h.user_id = w.user_id AND h.workspace_id = w.id)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("server store: migrate v24 flag workspaces: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: migrate v24 commit: %w", err)
	}
	return nil
}

// appendBlobChanges appends changes to userID's workspace log, recording
// authorID (the authenticated caller) as each new change's author.
//
// When cond.Enforce is set, the head check runs in the same IMMEDIATE
// transaction as the insert, so of several appends based on the same head
// exactly one succeeds. Idempotency wins over the check: change IDs already
// in the log always resolve to their existing seqs, and a batch made only of
// such re-sent IDs succeeds whatever the head is. The check applies only
// when the batch would append at least one new change; if it fails, the
// whole batch is rejected with errHeadMoved and nothing is written.
func (s *Store) appendBlobChanges(ctx context.Context, userID, workspaceID, authorID string, changes []storedChange, cond headCondition, now time.Time) ([]int64, error) {
	if err := checkClientProtocol(cond.Protocol); err != nil {
		return nil, err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("blob sync: acquire connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return nil, fmt.Errorf("blob sync: begin append: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	var deleted string
	err = conn.QueryRowContext(ctx, `SELECT deleted_at FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&deleted)
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("blob sync: read workspace head: %w", err)
	}
	if deleted != "" {
		return nil, errWorkspaceDeleted
	}
	if err == sql.ErrNoRows {
		// A current client's new workspace is flagged from its first write.
		created := 0
		if cond.current() || cond.Enforce {
			created = 1
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO ws_head(user_id,workspace_id,next_seq,head_checked) VALUES(?,?,1,?)`, userID, workspaceID, created); err != nil {
			return nil, fmt.Errorf("blob sync: create workspace head: %w", err)
		}
	}
	var nextSeq, headChecked int64
	if err := conn.QueryRowContext(ctx, `SELECT next_seq, head_checked FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&nextSeq, &headChecked); err != nil {
		return nil, fmt.Errorf("blob sync: read next sequence: %w", err)
	}
	seqs := make([]int64, len(changes))
	fresh := make([]bool, len(changes))
	anyFresh := false
	for i, change := range changes {
		var seq int64
		err := conn.QueryRowContext(ctx, `SELECT seq FROM change_log WHERE user_id=? AND workspace_id=? AND change_id=?`, userID, workspaceID, change.ChangeID).Scan(&seq)
		if err == nil {
			seqs[i] = seq
			continue
		}
		if err != sql.ErrNoRows {
			return nil, fmt.Errorf("blob sync: check idempotency key: %w", err)
		}
		fresh[i] = true
		anyFresh = true
	}
	if anyFresh && headChecked != 0 && int64(cond.Protocol) < requiredProtocol(headChecked) {
		if cond.Protocol == backendrpc.ClientProtocolCurrent {
			// Only a newer server can have stored a level above this one's.
			return nil, errServerUpgradeRequired
		}
		return nil, errClientUpgradeRequired
	}
	if anyFresh && cond.Enforce && nextSeq-1 != cond.Expected {
		return nil, errHeadMoved{Head: nextSeq - 1}
	}
	advanced := false
	for i, change := range changes {
		if !fresh[i] {
			continue
		}
		seq := nextSeq
		if _, err := conn.ExecContext(ctx, `INSERT INTO change_log(user_id,workspace_id,seq,change_id,device_id,size,created_at,blob,author_user_id) VALUES(?,?,?,?,?,?,?,?,?)`, userID, workspaceID, seq, change.ChangeID, change.DeviceID, len(change.Blob), formatSortableTime(now), change.Blob, authorID); err != nil {
			return nil, fmt.Errorf("blob sync: append change: %w", err)
		}
		nextSeq++
		advanced = true
		seqs[i] = seq
	}
	if advanced {
		checked := headChecked
		if (cond.Enforce || cond.current()) && checked == 0 {
			checked = 1
		}
		// A client that keeps fields closes the workspace to clients that
		// might drop them.
		if cond.Protocol >= backendrpc.ClientProtocolKeepsFields && int64(cond.Protocol) > checked {
			checked = int64(cond.Protocol)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE ws_head SET next_seq=?, head_checked=?, had_records=1 WHERE user_id=? AND workspace_id=?`, nextSeq, checked, userID, workspaceID); err != nil {
			return nil, fmt.Errorf("blob sync: advance sequence: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return nil, fmt.Errorf("blob sync: commit append: %w", err)
	}
	committed = true
	return seqs, nil
}

var errWorkspaceDeleted = fmt.Errorf("workspace has been deleted")

func (s *Store) listBlobChanges(ctx context.Context, userID, workspaceID string, since int64, limit int) ([]storedChange, int64, error) {
	var head int64
	var deleted string
	err := s.db.QueryRowContext(ctx, `SELECT next_seq-1,deleted_at FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&head, &deleted)
	if err == sql.ErrNoRows {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("blob sync: read head: %w", err)
	}
	if deleted != "" {
		return nil, head, errWorkspaceDeleted
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq,change_id,device_id,blob,COALESCE(author_user_id,'') FROM change_log WHERE user_id=? AND workspace_id=? AND seq>? ORDER BY seq LIMIT ?`, userID, workspaceID, since, limit)
	if err != nil {
		return nil, head, fmt.Errorf("blob sync: list changes: %w", err)
	}
	defer rows.Close()
	var out []storedChange
	for rows.Next() {
		var c storedChange
		if err := rows.Scan(&c.Seq, &c.ChangeID, &c.DeviceID, &c.Blob, &c.AuthorUserID); err != nil {
			return nil, head, fmt.Errorf("blob sync: scan change: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, head, fmt.Errorf("blob sync: iterate changes: %w", err)
	}
	return out, head, nil
}

// blobChangeIDAt returns the ID of the change stored at seq, or "" when the
// log no longer (or never) holds that sequence.
func (s *Store) blobChangeIDAt(ctx context.Context, userID, workspaceID string, seq int64) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT change_id FROM change_log WHERE user_id=? AND workspace_id=? AND seq=?`, userID, workspaceID, seq).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("blob sync: read change at sequence: %w", err)
	}
	return id, nil
}

// blobWorkspaceHadRecords reports whether userID's workspace log has ever
// held a change.
func (s *Store) blobWorkspaceHadRecords(ctx context.Context, userID, workspaceID string) (bool, error) {
	var had int
	err := s.db.QueryRowContext(ctx, `SELECT had_records FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&had)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("blob sync: read record history: %w", err)
	}
	return had != 0, nil
}

// workspaceRequiresCurrentClient reports whether userID's workspace is closed
// to older clients (head_checked); a workspace with no record log is not.
func (s *Store) workspaceRequiresCurrentClient(ctx context.Context, userID, workspaceID string) (bool, error) {
	var checked int
	err := s.db.QueryRowContext(ctx, `SELECT head_checked FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&checked)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("blob sync: read upgrade flag: %w", err)
	}
	return checked != 0, nil
}

// putBlobSnapshot stores a snapshot and prunes old log entries. A snapshot
// without the current-client marker is refused on a workspace closed to
// older clients. Pruning never drops a log entry above the newest snapshot a
// current client wrote, so an older client's snapshot (accepted only on a
// workspace still open to it) can never stand in for the log.
func (s *Store) putBlobSnapshot(ctx context.Context, userID, workspaceID string, covers int64, blob []byte, current bool, retention time.Duration, now time.Time) (bool, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("blob sync: acquire snapshot connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return false, fmt.Errorf("blob sync: begin snapshot: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	var head, headChecked int64
	var deleted string
	err = conn.QueryRowContext(ctx, `SELECT next_seq-1,deleted_at,head_checked FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&head, &deleted, &headChecked)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("blob sync: read snapshot head: %w", err)
	}
	if deleted != "" {
		return false, errWorkspaceDeleted
	}
	if headChecked != 0 && !current {
		return false, errClientUpgradeRequired
	}
	var max int64
	err = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(covers_seq),0) FROM ws_snapshot WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&max)
	if err != nil {
		return false, fmt.Errorf("blob sync: read snapshot cursor: %w", err)
	}
	if covers <= max || covers > head {
		return false, nil
	}
	protocol := 0
	if current {
		protocol = backendrpc.ClientProtocolRecordSync
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO ws_snapshot(user_id,workspace_id,covers_seq,created_at,blob,client_protocol) VALUES(?,?,?,?,?,?)`, userID, workspaceID, covers, formatSortableTime(now), blob, protocol); err != nil {
		return false, fmt.Errorf("blob sync: put snapshot: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM ws_snapshot WHERE user_id=? AND workspace_id=? AND covers_seq NOT IN (SELECT covers_seq FROM ws_snapshot WHERE user_id=? AND workspace_id=? ORDER BY covers_seq DESC LIMIT 3)`, userID, workspaceID, userID, workspaceID); err != nil {
		return false, fmt.Errorf("blob sync: prune snapshots: %w", err)
	}
	var trusted int64
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(covers_seq),0) FROM ws_snapshot WHERE user_id=? AND workspace_id=? AND client_protocol>=?`, userID, workspaceID, backendrpc.ClientProtocolRecordSync).Scan(&trusted); err != nil {
		return false, fmt.Errorf("blob sync: read trusted snapshot: %w", err)
	}
	if retention > 0 && trusted > 0 {
		cutoff := formatSortableTime(now.Add(-retention))
		if _, err := conn.ExecContext(ctx, `DELETE FROM change_log WHERE user_id=? AND workspace_id=? AND seq<=? AND created_at<?`, userID, workspaceID, min(covers, trusted), cutoff); err != nil {
			return false, fmt.Errorf("blob sync: prune changes: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return false, fmt.Errorf("blob sync: commit snapshot: %w", err)
	}
	committed = true
	return true, nil
}

func (s *Store) getBlobSnapshot(ctx context.Context, userID, workspaceID string) (int64, []byte, bool, error) {
	var n int64
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT covers_seq,blob FROM ws_snapshot WHERE user_id=? AND workspace_id=? ORDER BY covers_seq DESC LIMIT 1`, userID, workspaceID).Scan(&n, &b)
	if err == sql.ErrNoRows {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, fmt.Errorf("blob sync: get snapshot: %w", err)
	}
	return n, b, true, nil
}

func (s *Store) getBlobKeyring(ctx context.Context, userID, workspaceID string) (int64, []byte, bool, error) {
	var v int64
	var b []byte
	err := s.db.QueryRowContext(ctx, `SELECT version,blob FROM keyring WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&v, &b)
	if err == sql.ErrNoRows {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, fmt.Errorf("blob sync: get keyring: %w", err)
	}
	return v, b, true, nil
}

func (s *Store) putBlobKeyring(ctx context.Context, userID, workspaceID string, expected int64, blob []byte) (int64, bool, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("blob sync: acquire keyring connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, false, fmt.Errorf("blob sync: begin keyring: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	var current int64
	err = conn.QueryRowContext(ctx, `SELECT version FROM keyring WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&current)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, fmt.Errorf("blob sync: read keyring version: %w", err)
	}
	if err == sql.ErrNoRows {
		current = 0
	}
	if current != expected {
		return current, false, nil
	}
	next := current + 1
	if current == 0 {
		_, err = conn.ExecContext(ctx, `INSERT INTO keyring(user_id,workspace_id,version,blob) VALUES(?,?,?,?)`, userID, workspaceID, next, blob)
	} else {
		_, err = conn.ExecContext(ctx, `UPDATE keyring SET version=?,blob=? WHERE user_id=? AND workspace_id=? AND version=?`, next, blob, userID, workspaceID, current)
	}
	if err != nil {
		return 0, false, fmt.Errorf("blob sync: update keyring: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, false, fmt.Errorf("blob sync: commit keyring: %w", err)
	}
	committed = true
	return next, true, nil
}

// deleteBlobWorkspace tombstones (userID, workspaceID) and removes its
// sharing rows in one transaction. It reports whether a live head was
// tombstoned.
func (s *Store) deleteBlobWorkspace(ctx context.Context, userID, workspaceID string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("blob sync: begin delete workspace: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE ws_head SET deleted_at=? WHERE user_id=? AND workspace_id=? AND deleted_at=''`, formatSortableTime(now), userID, workspaceID)
	if err != nil {
		return false, fmt.Errorf("blob sync: tombstone workspace: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("blob sync: tombstone workspace result: %w", err)
	}
	// A deleted workspace keeps no members, invites or key wraps: nobody can
	// join it, and a later workspace with the same id starts unshared.
	if err := deleteWorkspaceSharingTx(ctx, tx, userID, workspaceID); err != nil {
		return false, err
	}
	if err := deleteWorkspaceBankFeedTx(ctx, tx, userID, workspaceID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("blob sync: commit delete workspace: %w", err)
	}
	return n > 0, nil
}

func (s *Store) sweepPairingRelay(ctx context.Context, now time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pairing_relay WHERE expires_at<=?`, formatSortableTime(now)); err != nil {
		return fmt.Errorf("blob sync: sweep pairings: %w", err)
	}
	return nil
}
