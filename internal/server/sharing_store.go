// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// Shared-workspace store errors. Handlers map them to gRPC statuses; callers
// must never learn more than "not found" about a workspace they cannot reach.
var (
	// ErrWorkspaceAccessDenied means the caller is not a member of the
	// addressed shared workspace, or the workspace does not exist.
	ErrWorkspaceAccessDenied = errors.New("workspace not found")
	// ErrWorkspaceReadOnly means the caller is a member without write access.
	ErrWorkspaceReadOnly = errors.New("workspace is read-only for this member")
	// ErrInviteNotFound means no invite matches the token or token hash.
	ErrInviteNotFound = errors.New("invite not found")
	// ErrInviteUnavailable means the invite exists but is expired, revoked,
	// completed, or already accepted by someone else.
	ErrInviteUnavailable = errors.New("invite is no longer available")
	// ErrInviteOwnInvite means an owner tried to accept their own invite.
	ErrInviteOwnInvite = errors.New("owner cannot accept their own invite")
	// ErrAccountKeysMismatch means the invitee's published keys are missing or
	// differ from the keys presented with the acceptance.
	ErrAccountKeysMismatch = errors.New("account keys are missing or do not match")
	// ErrNotWorkspaceMember means a key wrap names an account that is neither
	// the owner nor a member of the workspace.
	ErrNotWorkspaceMember = errors.New("account is not a member of this workspace")
	// ErrInviteAlreadyExists means the token hash is already in use.
	ErrInviteAlreadyExists = errors.New("invite token is already in use")
	// ErrTooManyPendingInvites means the owner already has the maximum
	// number of outstanding invites.
	ErrTooManyPendingInvites = errors.New("too many outstanding invites")
	// ErrAccountKeysHistoryFull means the account has replaced its keys so
	// many times that keeping the previous version would exceed the cap.
	ErrAccountKeysHistoryFull = errors.New("account keys history is full")
)

const (
	// maxInviteTTL caps how long an invite stays usable.
	maxInviteTTL = 7 * 24 * time.Hour
	// maxPendingInvitesPerOwner caps an owner's outstanding (pending,
	// unexpired) invites across all their workspaces.
	maxPendingInvitesPerOwner = 20
	// maxAccountKeysHistory caps how many replaced key versions are kept per
	// account. Past it, further replacements are refused rather than the
	// oldest dropped, so a stolen session cannot flush the genuine bundle.
	maxAccountKeysHistory = 32
)

// migrateTo23 adds shared-workspace membership: account keys, members,
// invites, per-member key wraps, and change attribution. Every change is
// additive; existing rows and single-user behavior are untouched.
func (s *Store) migrateTo23() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("server store: migrate v23 begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS account_keys (
  user_id TEXT PRIMARY KEY, sign_public BLOB NOT NULL, kem_public BLOB NOT NULL,
  private_bundle BLOB NOT NULL, version INTEGER NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS workspace_members (
  owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL, member_user_id TEXT NOT NULL,
  role TEXT NOT NULL CHECK(role IN ('owner','editor')), added_by TEXT, created_at TEXT,
  PRIMARY KEY(owner_user_id, workspace_id, member_user_id))`,
		`CREATE INDEX IF NOT EXISTS workspace_members_member ON workspace_members(member_user_id)`,
		`CREATE TABLE IF NOT EXISTS workspace_invites (
  token_hash TEXT PRIMARY KEY, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  created_by TEXT, created_at TEXT, expires_at TEXT NOT NULL, owner_proof BLOB,
  accepted_user_id TEXT, accepted_at TEXT, invitee_sign_public BLOB, invitee_kem_public BLOB,
  invitee_proof BLOB, completed_at TEXT, revoked_at TEXT, registered_user_id TEXT)`,
		`CREATE INDEX IF NOT EXISTS workspace_invites_owner ON workspace_invites(owner_user_id, workspace_id)`,
		`CREATE INDEX IF NOT EXISTS workspace_invites_accepted ON workspace_invites(accepted_user_id)`,
		`CREATE TABLE IF NOT EXISTS workspace_key_wraps (
  owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL, member_user_id TEXT NOT NULL,
  key_version INTEGER NOT NULL, wrapped BLOB NOT NULL, wrapped_by TEXT, created_at TEXT,
  PRIMARY KEY(owner_user_id, workspace_id, member_user_id, key_version))`,
		`CREATE INDEX IF NOT EXISTS workspace_key_wraps_member ON workspace_key_wraps(member_user_id)`,
		`CREATE TABLE IF NOT EXISTS account_keys_history (
  user_id TEXT NOT NULL, version INTEGER NOT NULL, sign_public BLOB NOT NULL, kem_public BLOB NOT NULL,
  private_bundle BLOB NOT NULL, updated_at TEXT NOT NULL, replaced_at TEXT NOT NULL,
  PRIMARY KEY(user_id, version))`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("server store: migrate v23 schema: %w", err)
		}
	}
	hasAuthor, err := tableHasColumn(tx, "change_log", "author_user_id")
	if err != nil {
		return fmt.Errorf("server store: migrate v23 inspect change_log: %w", err)
	}
	if !hasAuthor {
		if _, err := tx.Exec(`ALTER TABLE change_log ADD COLUMN author_user_id TEXT`); err != nil {
			return fmt.Errorf("server store: migrate v23 add author: %w", err)
		}
	}
	// registered_user_id binds an invite to the account RegisterWithInvite
	// created with it. Databases created by an earlier v23 build lack it.
	hasRegistered, err := tableHasColumn(tx, "workspace_invites", "registered_user_id")
	if err != nil {
		return fmt.Errorf("server store: migrate v23 inspect workspace_invites: %w", err)
	}
	if !hasRegistered {
		if _, err := tx.Exec(`ALTER TABLE workspace_invites ADD COLUMN registered_user_id TEXT`); err != nil {
			return fmt.Errorf("server store: migrate v23 add registered user: %w", err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO schema_meta(id, version) VALUES(1, 23) ON CONFLICT(id) DO UPDATE SET version = excluded.version`); err != nil {
		return fmt.Errorf("server store: migrate v23 version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: migrate v23 commit: %w", err)
	}
	return nil
}

// tableHasColumn reports whether table has a column named column.
func tableHasColumn(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			found = true
		}
	}
	return found, rows.Err()
}

// inviteTokenHash is the stored form of an invite token: lowercase hex
// sha256 of the token string with surrounding whitespace removed.
func inviteTokenHash(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// ResolveWorkspaceAccess is the single authorization choke point for
// workspace-scoped requests. An empty ownerID, or one equal to callerID,
// addresses the caller's own workspace and is always allowed (the caller is
// the owner). Otherwise the caller must be a member of (ownerID, workspaceID);
// write additionally requires a writing role. It returns the account whose
// storage, quota, entitlement and watch key the request uses, and the
// caller's role there. Non-members get ErrWorkspaceAccessDenied whether or
// not the workspace exists.
func (s *Store) ResolveWorkspaceAccess(ctx context.Context, callerID, ownerID, workspaceID string, write bool) (string, string, error) {
	callerID = strings.TrimSpace(callerID)
	ownerID = strings.TrimSpace(ownerID)
	workspaceID = strings.TrimSpace(workspaceID)
	if callerID == "" {
		return "", "", ErrWorkspaceAccessDenied
	}
	if ownerID == "" || ownerID == callerID {
		return callerID, backendrpc.WorkspaceRoleOwner, nil
	}
	if workspaceID == "" {
		return "", "", ErrWorkspaceAccessDenied
	}
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM workspace_members WHERE owner_user_id=? AND workspace_id=? AND member_user_id=?`, ownerID, workspaceID, callerID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrWorkspaceAccessDenied
	}
	if err != nil {
		return "", "", fmt.Errorf("server store: resolve workspace access: %w", err)
	}
	if write && role != backendrpc.WorkspaceRoleEditor && role != backendrpc.WorkspaceRoleOwner {
		return "", "", ErrWorkspaceReadOnly
	}
	return ownerID, role, nil
}

// blobWorkspaceLive reports whether (userID, workspaceID) has a v2 head that
// is not tombstoned.
func (s *Store) blobWorkspaceLive(ctx context.Context, userID, workspaceID string) (bool, error) {
	var deleted string
	err := s.db.QueryRowContext(ctx, `SELECT deleted_at FROM ws_head WHERE user_id=? AND workspace_id=?`, userID, workspaceID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("server store: read workspace head: %w", err)
	}
	return deleted == "", nil
}

// accountKeys is one account's published key material.
type accountKeys struct {
	UserID        string
	Username      string
	SignPublic    []byte
	KEMPublic     []byte
	PrivateBundle []byte
	Version       int64
}

// putAccountKeys replaces the caller's keys with compare-and-swap on version.
// It returns the stored version and whether it advanced. A replaced version
// is first copied to account_keys_history, so a stolen session cannot
// silently destroy the account's private bundle; once the history holds
// maxAccountKeysHistory versions, further replacements fail with
// ErrAccountKeysHistoryFull until an operator intervenes.
func (s *Store) putAccountKeys(ctx context.Context, userID string, signPublic, kemPublic, bundle []byte, expected int64, now time.Time) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("server store: begin account keys: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT version FROM account_keys WHERE user_id=?`, userID).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("server store: read account keys version: %w", err)
	}
	if current != expected {
		return current, false, nil
	}
	next := current + 1
	stamp := formatSortableTime(now)
	var res sql.Result
	if current == 0 {
		res, err = tx.ExecContext(ctx, `INSERT INTO account_keys(user_id,sign_public,kem_public,private_bundle,version,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO NOTHING`, userID, signPublic, kemPublic, bundle, next, stamp)
	} else {
		var kept int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_keys_history WHERE user_id=?`, userID).Scan(&kept); err != nil {
			return 0, false, fmt.Errorf("server store: count account keys history: %w", err)
		}
		if kept >= maxAccountKeysHistory {
			return current, false, ErrAccountKeysHistoryFull
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO account_keys_history(user_id,version,sign_public,kem_public,private_bundle,updated_at,replaced_at)
SELECT user_id, version, sign_public, kem_public, private_bundle, updated_at, ? FROM account_keys WHERE user_id=? AND version=?`, stamp, userID, current); err != nil {
			return 0, false, fmt.Errorf("server store: keep previous account keys: %w", err)
		}
		res, err = tx.ExecContext(ctx, `UPDATE account_keys SET sign_public=?,kem_public=?,private_bundle=?,version=?,updated_at=? WHERE user_id=? AND version=?`, signPublic, kemPublic, bundle, next, stamp, userID, current)
	}
	if err != nil {
		return 0, false, fmt.Errorf("server store: write account keys: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, false, fmt.Errorf("server store: write account keys result: %w", err)
	} else if n != 1 {
		// Another writer got there first (for example a concurrent first
		// publish): report the version that won, exactly like a CAS miss.
		var won int64
		if err := tx.QueryRowContext(ctx, `SELECT version FROM account_keys WHERE user_id=?`, userID).Scan(&won); err != nil {
			return 0, false, fmt.Errorf("server store: reread account keys version: %w", err)
		}
		return won, false, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("server store: commit account keys: %w", err)
	}
	return next, true, nil
}

// getAccountKeys returns an account's keys and username, if published.
func (s *Store) getAccountKeys(ctx context.Context, userID string) (accountKeys, bool, error) {
	var k accountKeys
	err := s.db.QueryRowContext(ctx, `SELECT k.user_id, COALESCE(u.username,''), k.sign_public, k.kem_public, k.private_bundle, k.version
FROM account_keys k LEFT JOIN users u ON u.id = k.user_id WHERE k.user_id=?`, userID).Scan(&k.UserID, &k.Username, &k.SignPublic, &k.KEMPublic, &k.PrivateBundle, &k.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return accountKeys{}, false, nil
	}
	if err != nil {
		return accountKeys{}, false, fmt.Errorf("server store: read account keys: %w", err)
	}
	return k, true, nil
}

// usersShareWorkspaceOrInvite reports whether a and b are related through a
// shared workspace (either owns one the other belongs to, or both belong to
// the same one) or through an unrevoked invite one created and the other
// accepted. RemoveMember revokes the removed member's accepted invites, so a
// removed member stops being related through them.
func (s *Store) usersShareWorkspaceOrInvite(ctx context.Context, a, b string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM workspace_members
  WHERE (owner_user_id=? AND member_user_id=?) OR (owner_user_id=? AND member_user_id=?)
UNION ALL
SELECT 1 FROM workspace_members x JOIN workspace_members y
  ON x.owner_user_id=y.owner_user_id AND x.workspace_id=y.workspace_id
  WHERE x.member_user_id=? AND y.member_user_id=?
UNION ALL
SELECT 1 FROM workspace_invites
  WHERE revoked_at IS NULL AND ((owner_user_id=? AND accepted_user_id=?) OR (owner_user_id=? AND accepted_user_id=?))
LIMIT 1`, a, b, b, a, a, b, a, b, b, a).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("server store: check sharing relation: %w", err)
	}
	return true, nil
}

// workspaceInvite is one stored invite.
type workspaceInvite struct {
	TokenHash         string
	OwnerUserID       string
	OwnerUsername     string
	WorkspaceID       string
	ExpiresAt         string
	OwnerProof        []byte
	AcceptedUserID    string
	InviteeSignPublic []byte
	InviteeKEMPublic  []byte
	InviteeProof      []byte
	CompletedAt       string
	RevokedAt         string
	RegisteredUserID  string
}

// status reports the invite's state at now. Precedence: revoked, completed,
// accepted, expired, pending — so an accepted invite awaiting its wrap stays
// "accepted" after its expiry passes.
func (i workspaceInvite) status(now time.Time) string {
	switch {
	case i.RevokedAt != "":
		return backendrpc.InviteStatusRevoked
	case i.CompletedAt != "":
		return backendrpc.InviteStatusCompleted
	case i.AcceptedUserID != "":
		return backendrpc.InviteStatusAccepted
	case i.ExpiresAt <= formatSortableTime(now):
		return backendrpc.InviteStatusExpired
	default:
		return backendrpc.InviteStatusPending
	}
}

const workspaceInviteColumns = `i.token_hash, i.owner_user_id, COALESCE(u.username,''), i.workspace_id, i.expires_at,
 i.owner_proof, COALESCE(i.accepted_user_id,''), i.invitee_sign_public, i.invitee_kem_public, i.invitee_proof,
 COALESCE(i.completed_at,''), COALESCE(i.revoked_at,''), COALESCE(i.registered_user_id,'')`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkspaceInvite(row rowScanner) (workspaceInvite, error) {
	var i workspaceInvite
	err := row.Scan(&i.TokenHash, &i.OwnerUserID, &i.OwnerUsername, &i.WorkspaceID, &i.ExpiresAt, &i.OwnerProof, &i.AcceptedUserID, &i.InviteeSignPublic, &i.InviteeKEMPublic, &i.InviteeProof, &i.CompletedAt, &i.RevokedAt, &i.RegisteredUserID)
	return i, err
}

// createWorkspaceInvite stores a new invite keyed by its token hash. It
// fails with ErrInviteAlreadyExists when the hash is taken and with
// ErrTooManyPendingInvites when the owner already has
// maxPendingInvitesPerOwner pending invites; the count and the insert are
// one statement, so concurrent creates cannot overshoot the cap.
func (s *Store) createWorkspaceInvite(ctx context.Context, ownerID, workspaceID, tokenHash string, ownerProof []byte, now, expires time.Time) error {
	stamp := formatSortableTime(now)
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO workspace_invites(token_hash,owner_user_id,workspace_id,created_by,created_at,expires_at,owner_proof)
SELECT ?,?,?,?,?,?,?
WHERE (SELECT COUNT(*) FROM workspace_invites WHERE owner_user_id=? AND accepted_user_id IS NULL AND revoked_at IS NULL AND completed_at IS NULL AND expires_at > ?) < ?`,
		tokenHash, ownerID, workspaceID, ownerID, stamp, formatSortableTime(expires), ownerProof,
		ownerID, stamp, maxPendingInvitesPerOwner)
	if err != nil {
		return fmt.Errorf("server store: create invite: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("server store: create invite result: %w", err)
	}
	if n == 1 {
		return nil
	}
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM workspace_invites WHERE token_hash=?`, tokenHash).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTooManyPendingInvites
	}
	if err != nil {
		return fmt.Errorf("server store: check invite token: %w", err)
	}
	return ErrInviteAlreadyExists
}

// getWorkspaceInvite returns the invite with tokenHash.
func (s *Store) getWorkspaceInvite(ctx context.Context, tokenHash string) (workspaceInvite, bool, error) {
	inv, err := scanWorkspaceInvite(s.db.QueryRowContext(ctx, `SELECT `+workspaceInviteColumns+` FROM workspace_invites i LEFT JOIN users u ON u.id = i.owner_user_id WHERE i.token_hash=?`, tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return workspaceInvite{}, false, nil
	}
	if err != nil {
		return workspaceInvite{}, false, fmt.Errorf("server store: read invite: %w", err)
	}
	return inv, true, nil
}

// acceptWorkspaceInvite records userID's acceptance and creates their
// editor membership atomically. The invitee's published account keys must
// match signPublic/kemPublic. A repeat by the same account succeeds without
// changing anything.
func (s *Store) acceptWorkspaceInvite(ctx context.Context, tokenHash, userID string, signPublic, kemPublic, proof []byte, now time.Time) (workspaceInvite, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: begin accept invite: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	inv, err := scanWorkspaceInvite(tx.QueryRowContext(ctx, `SELECT `+workspaceInviteColumns+` FROM workspace_invites i LEFT JOIN users u ON u.id = i.owner_user_id WHERE i.token_hash=?`, tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return workspaceInvite{}, ErrInviteNotFound
	}
	if err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: read invite: %w", err)
	}
	if inv.OwnerUserID == userID {
		return workspaceInvite{}, ErrInviteOwnInvite
	}
	if inv.RevokedAt == "" && inv.AcceptedUserID == userID {
		// A retry by the same account succeeds only while the membership the
		// first acceptance created still exists; a removed member stays out.
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM workspace_members WHERE owner_user_id=? AND workspace_id=? AND member_user_id=?`, inv.OwnerUserID, inv.WorkspaceID, userID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return workspaceInvite{}, ErrInviteUnavailable
		}
		if err != nil {
			return workspaceInvite{}, fmt.Errorf("server store: check accepted membership: %w", err)
		}
		return inv, nil
	}
	if inv.status(now) != backendrpc.InviteStatusPending {
		return workspaceInvite{}, ErrInviteUnavailable
	}
	// An invite used to create an account belongs to that account alone.
	if inv.RegisteredUserID != "" && inv.RegisteredUserID != userID {
		return workspaceInvite{}, ErrInviteUnavailable
	}
	var storedSign, storedKEM []byte
	err = tx.QueryRowContext(ctx, `SELECT sign_public, kem_public FROM account_keys WHERE user_id=?`, userID).Scan(&storedSign, &storedKEM)
	if errors.Is(err, sql.ErrNoRows) {
		return workspaceInvite{}, ErrAccountKeysMismatch
	}
	if err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: read invitee keys: %w", err)
	}
	if !bytesEqual(storedSign, signPublic) || !bytesEqual(storedKEM, kemPublic) {
		return workspaceInvite{}, ErrAccountKeysMismatch
	}
	stamp := formatSortableTime(now)
	res, err := tx.ExecContext(ctx, `UPDATE workspace_invites SET accepted_user_id=?, accepted_at=?, invitee_sign_public=?, invitee_kem_public=?, invitee_proof=?
WHERE token_hash=? AND accepted_user_id IS NULL AND revoked_at IS NULL AND completed_at IS NULL AND expires_at > ?
  AND (registered_user_id IS NULL OR registered_user_id = ?)`,
		userID, stamp, signPublic, kemPublic, proof, tokenHash, stamp, userID)
	if err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: accept invite: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: accept invite result: %w", err)
	} else if n != 1 {
		return workspaceInvite{}, ErrInviteUnavailable
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO workspace_members(owner_user_id,workspace_id,member_user_id,role,added_by,created_at) VALUES(?,?,?,?,?,?)`,
		inv.OwnerUserID, inv.WorkspaceID, userID, backendrpc.WorkspaceRoleEditor, inv.OwnerUserID, stamp); err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: add member: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return workspaceInvite{}, fmt.Errorf("server store: commit accept invite: %w", err)
	}
	inv.AcceptedUserID = userID
	return inv, nil
}

func bytesEqual(a, b []byte) bool {
	return len(a) == len(b) && string(a) == string(b)
}

// listPendingAcceptances lists accepted, uncompleted, unrevoked invites of
// (ownerID, workspaceID) whose invitee is still a member.
func (s *Store) listPendingAcceptances(ctx context.Context, ownerID, workspaceID string) ([]backendrpc.PendingAcceptance, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT i.token_hash, i.accepted_user_id, COALESCE(u.username,''), i.invitee_sign_public, i.invitee_kem_public, i.invitee_proof
FROM workspace_invites i
JOIN workspace_members m ON m.owner_user_id=i.owner_user_id AND m.workspace_id=i.workspace_id AND m.member_user_id=i.accepted_user_id
LEFT JOIN users u ON u.id = i.accepted_user_id
WHERE i.owner_user_id=? AND i.workspace_id=? AND i.accepted_user_id IS NOT NULL AND i.completed_at IS NULL AND i.revoked_at IS NULL
ORDER BY i.accepted_at, i.token_hash`, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list pending acceptances: %w", err)
	}
	defer rows.Close()
	out := []backendrpc.PendingAcceptance{}
	for rows.Next() {
		var p backendrpc.PendingAcceptance
		if err := rows.Scan(&p.TokenHash, &p.MemberUserID, &p.MemberUsername, &p.InviteeSignPublic, &p.InviteeKEMPublic, &p.InviteeProof); err != nil {
			return nil, fmt.Errorf("server store: scan pending acceptance: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: iterate pending acceptances: %w", err)
	}
	return out, nil
}

// putKeyWraps stores wraps for the owner or members of (ownerID,
// workspaceID) and optionally completes one accepted invite, atomically.
// A wrap for an existing (member, version) is replaced.
func (s *Store) putKeyWraps(ctx context.Context, ownerID, workspaceID string, wraps []backendrpc.KeyWrap, completeTokenHash string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: begin key wraps: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stamp := formatSortableTime(now)
	for _, w := range wraps {
		member := strings.TrimSpace(w.MemberUserID)
		if member != ownerID {
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM workspace_members WHERE owner_user_id=? AND workspace_id=? AND member_user_id=?`, ownerID, workspaceID, member).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotWorkspaceMember
			}
			if err != nil {
				return fmt.Errorf("server store: check wrap member: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO workspace_key_wraps(owner_user_id,workspace_id,member_user_id,key_version,wrapped,wrapped_by,created_at) VALUES(?,?,?,?,?,?,?)
ON CONFLICT(owner_user_id,workspace_id,member_user_id,key_version) DO UPDATE SET wrapped=excluded.wrapped, wrapped_by=excluded.wrapped_by, created_at=excluded.created_at`,
			ownerID, workspaceID, member, w.KeyVersion, w.Wrapped, ownerID, stamp); err != nil {
			return fmt.Errorf("server store: write key wrap: %w", err)
		}
	}
	if completeTokenHash != "" {
		var accepted, completed, revoked string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(accepted_user_id,''), COALESCE(completed_at,''), COALESCE(revoked_at,'') FROM workspace_invites WHERE token_hash=? AND owner_user_id=? AND workspace_id=?`,
			completeTokenHash, ownerID, workspaceID).Scan(&accepted, &completed, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInviteNotFound
		}
		if err != nil {
			return fmt.Errorf("server store: read invite to complete: %w", err)
		}
		if accepted == "" || revoked != "" {
			return ErrInviteUnavailable
		}
		if completed == "" {
			if _, err := tx.ExecContext(ctx, `UPDATE workspace_invites SET completed_at=? WHERE token_hash=?`, stamp, completeTokenHash); err != nil {
				return fmt.Errorf("server store: complete invite: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: commit key wraps: %w", err)
	}
	return nil
}

// getMemberKeyWraps returns memberID's wraps for (ownerID, workspaceID),
// oldest key version first.
func (s *Store) getMemberKeyWraps(ctx context.Context, ownerID, workspaceID, memberID string) ([]backendrpc.KeyWrap, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key_version, wrapped, COALESCE(wrapped_by,'') FROM workspace_key_wraps WHERE owner_user_id=? AND workspace_id=? AND member_user_id=? ORDER BY key_version`, ownerID, workspaceID, memberID)
	if err != nil {
		return nil, fmt.Errorf("server store: list key wraps: %w", err)
	}
	defer rows.Close()
	out := []backendrpc.KeyWrap{}
	for rows.Next() {
		var w backendrpc.KeyWrap
		if err := rows.Scan(&w.KeyVersion, &w.Wrapped, &w.WrappedBy); err != nil {
			return nil, fmt.Errorf("server store: scan key wrap: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: iterate key wraps: %w", err)
	}
	return out, nil
}

// listWorkspaceMembers lists the owner (implicit) followed by every member of
// (ownerID, workspaceID) in join order. HasCurrentWrap is true when the
// account holds a wrap at the workspace's newest key version.
func (s *Store) listWorkspaceMembers(ctx context.Context, ownerID, workspaceID string) ([]backendrpc.WorkspaceMember, error) {
	rows, err := s.db.QueryContext(ctx, `
WITH current(v) AS (SELECT MAX(key_version) FROM workspace_key_wraps WHERE owner_user_id=?1 AND workspace_id=?2),
people(user_id, role, ord, created_at) AS (
  SELECT ?1, 'owner', 0, ''
  UNION ALL
  SELECT member_user_id, role, 1, COALESCE(created_at,'') FROM workspace_members WHERE owner_user_id=?1 AND workspace_id=?2 AND member_user_id<>?1
)
SELECT p.user_id, COALESCE(u.username,''), p.role,
  EXISTS(SELECT 1 FROM workspace_key_wraps w, current c WHERE w.owner_user_id=?1 AND w.workspace_id=?2 AND w.member_user_id=p.user_id AND w.key_version=c.v)
FROM people p LEFT JOIN users u ON u.id = p.user_id
ORDER BY p.ord, p.created_at, p.user_id`, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list members: %w", err)
	}
	defer rows.Close()
	out := []backendrpc.WorkspaceMember{}
	for rows.Next() {
		var m backendrpc.WorkspaceMember
		if err := rows.Scan(&m.UserID, &m.Username, &m.Role, &m.HasCurrentWrap); err != nil {
			return nil, fmt.Errorf("server store: scan member: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: iterate members: %w", err)
	}
	return out, nil
}

// removeWorkspaceMember deletes memberID's membership and wraps in
// (ownerID, workspaceID) and revokes the invites they accepted there, so the
// removed member is no longer related to the owner through them. It reports
// whether a membership existed.
func (s *Store) removeWorkspaceMember(ctx context.Context, ownerID, workspaceID, memberID string, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("server store: begin remove member: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM workspace_members WHERE owner_user_id=? AND workspace_id=? AND member_user_id=?`, ownerID, workspaceID, memberID)
	if err != nil {
		return false, fmt.Errorf("server store: remove member: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("server store: remove member result: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspace_key_wraps WHERE owner_user_id=? AND workspace_id=? AND member_user_id=?`, ownerID, workspaceID, memberID); err != nil {
		return false, fmt.Errorf("server store: remove member wraps: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspace_invites SET revoked_at=? WHERE owner_user_id=? AND workspace_id=? AND accepted_user_id=? AND revoked_at IS NULL`, formatSortableTime(now), ownerID, workspaceID, memberID); err != nil {
		return false, fmt.Errorf("server store: revoke removed member invites: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("server store: commit remove member: %w", err)
	}
	return n > 0, nil
}

// revokeWorkspaceInvite revokes a not-yet-accepted invite of (ownerID,
// workspaceID). Revoking an already revoked invite succeeds.
func (s *Store) revokeWorkspaceInvite(ctx context.Context, ownerID, workspaceID, tokenHash string, now time.Time) error {
	var accepted, revoked string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(accepted_user_id,''), COALESCE(revoked_at,'') FROM workspace_invites WHERE token_hash=? AND owner_user_id=? AND workspace_id=?`, tokenHash, ownerID, workspaceID).Scan(&accepted, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInviteNotFound
	}
	if err != nil {
		return fmt.Errorf("server store: read invite to revoke: %w", err)
	}
	if revoked != "" {
		return nil
	}
	if accepted != "" {
		return ErrInviteUnavailable
	}
	res, err := s.db.ExecContext(ctx, `UPDATE workspace_invites SET revoked_at=? WHERE token_hash=? AND accepted_user_id IS NULL AND revoked_at IS NULL`, formatSortableTime(now), tokenHash)
	if err != nil {
		return fmt.Errorf("server store: revoke invite: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("server store: revoke invite result: %w", err)
	} else if n == 0 {
		// An acceptance landed between the read and the update.
		return ErrInviteUnavailable
	}
	return nil
}

// listSharedWorkspaces lists workspaces memberID belongs to but does not own.
func (s *Store) listSharedWorkspaces(ctx context.Context, memberID string) ([]backendrpc.SharedWorkspace, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT m.owner_user_id, COALESCE(u.username,''), m.workspace_id, m.role
FROM workspace_members m LEFT JOIN users u ON u.id = m.owner_user_id
WHERE m.member_user_id=? AND m.owner_user_id<>m.member_user_id
ORDER BY m.created_at, m.owner_user_id, m.workspace_id`, memberID)
	if err != nil {
		return nil, fmt.Errorf("server store: list shared workspaces: %w", err)
	}
	defer rows.Close()
	out := []backendrpc.SharedWorkspace{}
	for rows.Next() {
		var w backendrpc.SharedWorkspace
		if err := rows.Scan(&w.OwnerUserID, &w.OwnerUsername, &w.Workspace, &w.Role); err != nil {
			return nil, fmt.Errorf("server store: scan shared workspace: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: iterate shared workspaces: %w", err)
	}
	return out, nil
}

// registrableInviteExists reports whether token names an invite that is
// pending (not accepted, revoked, completed or expired) at now and has not
// already been used to create an account. It is RegisterWithInvite's cheap
// pre-check; bindInviteRegistrationTx is the authoritative one.
func (s *Store) registrableInviteExists(ctx context.Context, token string, now time.Time) (bool, error) {
	inv, ok, err := s.getWorkspaceInvite(ctx, inviteTokenHash(token))
	if err != nil || !ok {
		return false, err
	}
	return inv.status(now) == backendrpc.InviteStatusPending && inv.RegisteredUserID == "", nil
}

// bindInviteRegistrationTx binds the pending, unregistered invite with
// tokenHash to userID inside tx. It fails with ErrInviteUnavailable when the
// invite is not pending or was already used to create an account, so the
// caller's transaction (which creates userID) must roll back.
func bindInviteRegistrationTx(tx *sql.Tx, tokenHash, userID string, now time.Time) error {
	res, err := tx.Exec(`UPDATE workspace_invites SET registered_user_id=?
WHERE token_hash=? AND registered_user_id IS NULL AND accepted_user_id IS NULL AND revoked_at IS NULL AND completed_at IS NULL AND expires_at > ?`,
		userID, tokenHash, formatSortableTime(now))
	if err != nil {
		return fmt.Errorf("server store: bind invite registration: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("server store: bind invite registration result: %w", err)
	}
	if n != 1 {
		return ErrInviteUnavailable
	}
	return nil
}

// deleteWorkspaceSharingTx removes every membership, invite and key wrap of
// (ownerID, workspaceID) inside tx.
func deleteWorkspaceSharingTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string) error {
	for _, stmt := range []string{
		`DELETE FROM workspace_members WHERE owner_user_id=? AND workspace_id=?`,
		`DELETE FROM workspace_invites WHERE owner_user_id=? AND workspace_id=?`,
		`DELETE FROM workspace_key_wraps WHERE owner_user_id=? AND workspace_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, ownerID, workspaceID); err != nil {
			return fmt.Errorf("server store: delete workspace sharing rows: %w", err)
		}
	}
	return nil
}
