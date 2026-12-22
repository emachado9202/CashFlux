// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"
)

// Bank-feed storage (docs/BANK_FEED_PLAID.md). The server keeps, per shared
// workspace: the inbox public key the household's devices registered, each
// bank login with its Plaid access token encrypted under the master key and
// its sync cursor, the bank accounts it holds, and the login's ordered stream
// of sealed inbox items. It never stores a bank transaction it can read.
//
// Tables keep the generic names of the first provider on purpose: an
// "enrollment" is a bank login, which Plaid calls an Item, and enrollment_id
// holds Plaid's item_id.

// Enrollment states.
const (
	bankStatusActive      = "active"
	bankStatusNeedsSignin = "needs_signin"
	bankStatusRemoved     = "removed"
)

// errBankEnrollmentNotFound is returned for an enrollment that does not exist
// in the addressed workspace.
var errBankEnrollmentNotFound = errors.New("server store: bank enrollment not found")

// errBankSessionUsed is returned when another request completed the same Link
// session first.
var errBankSessionUsed = errors.New("server store: bank link session already used")

// errBankInboxStale is returned when an item sealed by a poll can no longer
// be stored as it is: the inbox key, the cursor or the stream moved on while
// the poll was fetching.
var errBankInboxStale = errors.New("server store: bank inbox moved on during the fetch")

// errBankInboxKeyLocked is returned for a different inbox key while the
// workspace has a bank login that could still be fetched.
var errBankInboxKeyLocked = errors.New("server store: bank inbox key is locked while a bank is connected")

// errBankInboxKeyMismatch is returned when a login would be linked or repaired
// by a device whose inbox key is not the registered one.
var errBankInboxKeyMismatch = errors.New("server store: the device's bank inbox key is not the registered one")

// errBankLinkRefusedNewLogin is errBankInboxKeyMismatch for a login that was
// just created at Plaid and that this server does not keep.
var errBankLinkRefusedNewLogin = fmt.Errorf("%w; the new login was not kept", errBankInboxKeyMismatch)

// migrateTo25 adds the bank-feed tables. Every change is additive. It was
// rewritten in place for Plaid before any release; a database that ran the
// earlier, unreleased bank-feed version must be recreated.
func (s *Store) migrateTo25() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("server store: migrate v25 begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS bank_inbox_keys (
  owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL, public_key BLOB NOT NULL, updated_at TEXT NOT NULL,
  PRIMARY KEY(owner_user_id, workspace_id))`,
		`CREATE TABLE IF NOT EXISTS bank_link_nonces (
  nonce TEXT PRIMARY KEY, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL, user_id TEXT NOT NULL,
  repair_enrollment_id TEXT NOT NULL DEFAULT '', enrollment_id TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL, used_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS bank_enrollments (
  enrollment_id TEXT PRIMARY KEY, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  institution TEXT NOT NULL DEFAULT '', institution_id TEXT NOT NULL DEFAULT '', token_ciphertext BLOB, token_nonce BLOB,
  status TEXT NOT NULL, status_reason TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL, created_at TEXT NOT NULL,
  sync_cursor TEXT NOT NULL DEFAULT '', inbox_seq INTEGER NOT NULL DEFAULT 0, accounts_digest TEXT NOT NULL DEFAULT '',
  update_status TEXT NOT NULL DEFAULT '', last_polled_at TEXT NOT NULL DEFAULT '', last_success_at TEXT NOT NULL DEFAULT '',
  last_item_at TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS bank_enrollments_ws ON bank_enrollments(owner_user_id, workspace_id)`,
		`CREATE TABLE IF NOT EXISTS bank_accounts (
  account_id TEXT PRIMARY KEY, enrollment_id TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT '', subtype TEXT NOT NULL DEFAULT '', currency TEXT NOT NULL DEFAULT '',
  last_four TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS bank_accounts_enrollment ON bank_accounts(enrollment_id)`,
		`CREATE TABLE IF NOT EXISTS bank_inbox (
  id INTEGER PRIMARY KEY AUTOINCREMENT, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  enrollment_id TEXT NOT NULL, seq INTEGER NOT NULL, is_full INTEGER NOT NULL DEFAULT 0,
  encapsulated BLOB NOT NULL, ciphertext BLOB NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS bank_inbox_ws ON bank_inbox(owner_user_id, workspace_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS bank_inbox_stream ON bank_inbox(enrollment_id, seq)`,
	} {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("server store: migrate v25 schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: migrate v25 commit: %w", err)
	}
	return nil
}

// bankEnrollment is one stored bank login.
type bankEnrollment struct {
	EnrollmentID  string
	OwnerID       string
	WorkspaceID   string
	Institution   string
	InstitutionID string
	Status        string
	StatusReason  string
	CreatedBy     string
	CreatedAt     time.Time
	// SyncCursor is where the next /transactions/sync starts; empty means the
	// whole history.
	SyncCursor string
	// InboxSeq is the Seq of the last item stored for the login.
	InboxSeq int64
	// AccountsDigest fingerprints the accounts and balances last sealed, keyed
	// by the master key, so an unchanged poll stores nothing without keeping
	// balances readable at rest.
	AccountsDigest string
	// UpdateStatus is Plaid's last transactions_update_status.
	UpdateStatus  string
	LastPolledAt  time.Time
	LastSuccessAt time.Time
	// LastItemAt is when the last item was stored for the login. A poll that
	// finds nothing new still stores one once this is bankHeartbeatEvery old,
	// so the household sees each balance confirmed.
	LastItemAt time.Time
}

// bankAccountRow is one bank account of an enrollment, as Plaid describes it.
type bankAccountRow struct {
	AccountID    string
	EnrollmentID string
	Name         string
	Type         string
	Subtype      string
	Currency     string
	// LastFour is Plaid's mask.
	LastFour string
}

// bankInboxItem is one sealed item waiting for a household device.
type bankInboxItem struct {
	ID           int64
	EnrollmentID string
	Seq          int64
	Full         bool
	Encapsulated []byte
	Ciphertext   []byte
	CreatedAt    time.Time
}

// bankLinkSession is a Link session the server started.
type bankLinkSession struct {
	// RepairEnrollmentID is the login a repair session may only resolve to.
	RepairEnrollmentID string
	// EnrollmentID is the login the session completed with, once used.
	EnrollmentID string
	Used         bool
}

func formatBankTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseBankTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// getBankInboxKey reads a workspace's inbox public key.
func (s *Store) getBankInboxKey(ctx context.Context, ownerID, workspaceID string) ([]byte, bool, error) {
	var key []byte
	err := s.db.QueryRowContext(ctx, `SELECT public_key FROM bank_inbox_keys WHERE owner_user_id = ? AND workspace_id = ?`,
		ownerID, workspaceID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("server store: get bank inbox key: %w", err)
	}
	return key, true, nil
}

// bankQuerier is what the bank feed's transaction steps need; *sql.Conn and
// *sql.Tx implement it.
type bankQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// bankWriteTx runs fn in a transaction that holds SQLite's write lock from the
// start. What fn reads therefore cannot change before it writes, neither by
// another request nor by the operator's command in another process. fn must use
// only the querier it is given: the store has a single connection.
func (s *Store) bankWriteTx(ctx context.Context, what string, fn func(bankQuerier) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("server store: %s connection: %w", what, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("server store: %s begin: %w", what, err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	if err := fn(conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return fmt.Errorf("server store: %s commit: %w", what, err)
	}
	committed = true
	return nil
}

// registeredBankKey reads a workspace's inbox public key inside a transaction;
// nil means none is registered.
func registeredBankKey(ctx context.Context, q bankQuerier, ownerID, workspaceID string) ([]byte, error) {
	var key []byte
	err := q.QueryRowContext(ctx, `SELECT public_key FROM bank_inbox_keys WHERE owner_user_id = ? AND workspace_id = ?`,
		ownerID, workspaceID).Scan(&key)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("server store: read bank inbox key: %w", err)
	}
	return key, nil
}

// requireBankKey returns errBankInboxKeyMismatch unless publicKey is the
// workspace's registered inbox key.
func requireBankKey(ctx context.Context, q bankQuerier, ownerID, workspaceID string, publicKey []byte) error {
	registered, err := registeredBankKey(ctx, q, ownerID, workspaceID)
	if err != nil {
		return err
	}
	if len(registered) == 0 || !bytes.Equal(registered, publicKey) {
		return errBankInboxKeyMismatch
	}
	return nil
}

// countLiveBankLogins is how many logins of a workspace could still be
// fetched. One waiting for its person to sign in counts: a repair resumes it.
func countLiveBankLogins(ctx context.Context, q bankQuerier, ownerID, workspaceID string) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_enrollments WHERE owner_user_id = ? AND workspace_id = ? AND status != ?`,
		ownerID, workspaceID, bankStatusRemoved).Scan(&n); err != nil {
		return 0, fmt.Errorf("server store: count live bank logins: %w", err)
	}
	return n, nil
}

// installBankInboxKey writes a workspace's inbox key inside a transaction. It
// drops every waiting item, which no device can open any more, resets every
// login's cursor and fingerprint, so the next fetch of each is its whole
// history (the changes those items held would otherwise be lost), and makes
// every login due now.
func installBankInboxKey(ctx context.Context, q bankQuerier, ownerID, workspaceID string, publicKey []byte, now time.Time) error {
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO bank_inbox_keys(owner_user_id, workspace_id, public_key, updated_at) VALUES(?, ?, ?, ?)
ON CONFLICT(owner_user_id, workspace_id) DO UPDATE SET public_key = excluded.public_key, updated_at = excluded.updated_at`,
			[]any{ownerID, workspaceID, publicKey, formatBankTime(now)}},
		{`DELETE FROM bank_inbox WHERE owner_user_id = ? AND workspace_id = ?`, []any{ownerID, workspaceID}},
		{`UPDATE bank_enrollments SET sync_cursor = '', accounts_digest = '', last_polled_at = '' WHERE owner_user_id = ? AND workspace_id = ?`,
			[]any{ownerID, workspaceID}},
	} {
		if _, err := q.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			return fmt.Errorf("server store: set bank inbox key: %w", err)
		}
	}
	return nil
}

// setBankInboxKey records the public key a workspace's devices open inbox
// items with and reports whether it changed. The registered key again changes
// nothing; a different one is refused with errBankInboxKeyLocked while the
// workspace has a login that could still be fetched. The check and the write
// are one transaction, so neither a second caller nor a login linked at the
// same moment slips between them.
func (s *Store) setBankInboxKey(ctx context.Context, ownerID, workspaceID string, publicKey []byte, now time.Time) (bool, error) {
	changed := false
	err := s.bankWriteTx(ctx, "set bank inbox key", func(q bankQuerier) error {
		current, err := registeredBankKey(ctx, q, ownerID, workspaceID)
		if err != nil || bytes.Equal(current, publicKey) {
			return err
		}
		if len(current) > 0 {
			live, err := countLiveBankLogins(ctx, q, ownerID, workspaceID)
			if err != nil {
				return err
			}
			if live > 0 {
				return errBankInboxKeyLocked
			}
		}
		changed = true
		return installBankInboxKey(ctx, q, ownerID, workspaceID, publicKey, now)
	})
	return changed && err == nil, err
}

// putBankLinkSession stores a single-use Link session for a user of a
// workspace; repairEnrollmentID names the login a repair session is for.
func (s *Store) putBankLinkSession(ctx context.Context, id, ownerID, workspaceID, userID, repairEnrollmentID string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO bank_link_nonces(nonce, owner_user_id, workspace_id, user_id, repair_enrollment_id, expires_at) VALUES(?, ?, ?, ?, ?, ?)`,
		id, ownerID, workspaceID, userID, repairEnrollmentID, formatBankTime(expires)); err != nil {
		return fmt.Errorf("server store: put bank link session: %w", err)
	}
	return nil
}

// getBankLinkSession reads a session issued to this user for this workspace
// that has not expired. Expired sessions are pruned on the way.
func (s *Store) getBankLinkSession(ctx context.Context, id, ownerID, workspaceID, userID string, now time.Time) (bankLinkSession, bool, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bank_link_nonces WHERE expires_at <= ?`, formatBankTime(now)); err != nil {
		return bankLinkSession{}, false, fmt.Errorf("server store: prune bank link sessions: %w", err)
	}
	var sess bankLinkSession
	var used sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT repair_enrollment_id, enrollment_id, used_at FROM bank_link_nonces
WHERE nonce = ? AND owner_user_id = ? AND workspace_id = ? AND user_id = ? AND expires_at > ?`,
		id, ownerID, workspaceID, userID, formatBankTime(now)).Scan(&sess.RepairEnrollmentID, &sess.EnrollmentID, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return bankLinkSession{}, false, nil
	}
	if err != nil {
		return bankLinkSession{}, false, fmt.Errorf("server store: get bank link session: %w", err)
	}
	sess.Used = used.Valid
	return sess, true, nil
}

// useBankLinkSession marks an unused session used by enrollmentID inside a
// transaction,
// reporting false when another request used it first.
func useBankLinkSession(ctx context.Context, q bankQuerier, id, enrollmentID string, now time.Time) (bool, error) {
	res, err := q.ExecContext(ctx, `UPDATE bank_link_nonces SET used_at = ?, enrollment_id = ? WHERE nonce = ? AND used_at IS NULL`,
		formatBankTime(now), enrollmentID, id)
	if err != nil {
		return false, fmt.Errorf("server store: use bank link session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("server store: use bank link session: %w", err)
	}
	return n == 1, nil
}

// spendBankLinkSession is useBankLinkSession returning errBankSessionUsed when
// another request used the session first.
func spendBankLinkSession(ctx context.Context, q bankQuerier, id, enrollmentID string, now time.Time) error {
	ok, err := useBankLinkSession(ctx, q, id, enrollmentID, now)
	if err == nil && !ok {
		return errBankSessionUsed
	}
	return err
}

// sealBankToken encrypts a Plaid access token under the master key, bound to
// its login.
func sealBankToken(masterKey []byte, enrollmentID, token string) (ciphertext, nonce []byte, err error) {
	gcm, err := aesGCM(masterKey)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, fmt.Errorf("server store: bank token nonce: %w", err)
	}
	return gcm.Seal(nil, nonce, []byte(token), []byte("bankfeed|"+enrollmentID)), nonce, nil
}

// putBankEnrollment stores a new login with its token, and marks the Link
// session it came from used by it, in one transaction: a login is never
// stored without its session knowing it, nor a session used without its
// login. A login already stored for another workspace is refused.
//
// The same transaction checks publicKey, the linking device's inbox key,
// against the registered one. A new login that fails it is kept only as a
// removed row with no token, because Plaid counts it against the plan's limit,
// and errBankLinkRefusedNewLogin tells the caller to remove it at Plaid. A
// login the workspace already holds is left as it was.
func (s *Store) putBankEnrollment(ctx context.Context, e bankEnrollment, token string, masterKey []byte, sessionID string, publicKey []byte, now time.Time) error {
	ciphertext, nonce, err := sealBankToken(masterKey, e.EnrollmentID, token)
	if err != nil {
		return err
	}
	insert := func(q bankQuerier, status string, ciphertext, nonce []byte) error {
		if _, err := q.ExecContext(ctx, `
INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, institution, institution_id, token_ciphertext, token_nonce,
  status, created_by, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, e.EnrollmentID, e.OwnerID, e.WorkspaceID, e.Institution, e.InstitutionID, ciphertext, nonce,
			status, e.CreatedBy, formatBankTime(e.CreatedAt)); err != nil {
			return fmt.Errorf("server store: insert bank enrollment: %w", err)
		}
		return nil
	}
	refusedNewLogin := false
	err = s.bankWriteTx(ctx, "put bank enrollment", func(q bankQuerier) error {
		var owner, workspace, stored string
		err := q.QueryRowContext(ctx, `SELECT owner_user_id, workspace_id, status FROM bank_enrollments WHERE enrollment_id = ?`,
			e.EnrollmentID).Scan(&owner, &workspace, &stored)
		known := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("server store: read bank enrollment: %w", err)
		}
		if known && (owner != e.OwnerID || workspace != e.WorkspaceID) {
			// A login belongs to the workspace that first linked it.
			return errBankEnrollmentNotFound
		}
		if err := requireBankKey(ctx, q, e.OwnerID, e.WorkspaceID, publicKey); err != nil {
			if !errors.Is(err, errBankInboxKeyMismatch) || (known && stored != bankStatusRemoved) {
				return err
			}
			refusedNewLogin = true
			if known {
				return nil
			}
			return insert(q, bankStatusRemoved, nil, nil)
		}
		if !known {
			if err := insert(q, bankStatusActive, ciphertext, nonce); err != nil {
				return err
			}
		} else if _, err := q.ExecContext(ctx, `
UPDATE bank_enrollments SET institution = ?, institution_id = ?, token_ciphertext = ?, token_nonce = ?, status = ?, status_reason = ''
WHERE enrollment_id = ?`, e.Institution, e.InstitutionID, ciphertext, nonce, bankStatusActive, e.EnrollmentID); err != nil {
			return fmt.Errorf("server store: restore bank enrollment: %w", err)
		}
		return spendBankLinkSession(ctx, q, sessionID, e.EnrollmentID, now)
	})
	if err == nil && refusedNewLogin {
		return errBankLinkRefusedNewLogin
	}
	return err
}

// completeBankRepair marks a repair session used and its login active again,
// when publicKey is the workspace's registered inbox key. The login keeps its
// token: Plaid's update mode does not change it.
func (s *Store) completeBankRepair(ctx context.Context, sessionID, enrollmentID string, publicKey []byte, now time.Time) error {
	return s.bankWriteTx(ctx, "complete bank repair", func(q bankQuerier) error {
		var owner, workspace string
		err := q.QueryRowContext(ctx, `SELECT owner_user_id, workspace_id FROM bank_enrollments WHERE enrollment_id = ? AND status != ?`,
			enrollmentID, bankStatusRemoved).Scan(&owner, &workspace)
		if errors.Is(err, sql.ErrNoRows) {
			return errBankEnrollmentNotFound
		}
		if err != nil {
			return fmt.Errorf("server store: read bank enrollment: %w", err)
		}
		if err := requireBankKey(ctx, q, owner, workspace, publicKey); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE bank_enrollments SET status = ?, status_reason = '' WHERE enrollment_id = ?`,
			bankStatusActive, enrollmentID); err != nil {
			return fmt.Errorf("server store: complete bank repair: %w", err)
		}
		return spendBankLinkSession(ctx, q, sessionID, enrollmentID, now)
	})
}

// updateBankAccounts replaces a login's account list.
func (s *Store) updateBankAccounts(ctx context.Context, enrollmentID string, accounts []bankAccountRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: update bank accounts begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM bank_accounts WHERE enrollment_id = ?`, enrollmentID); err != nil {
		return fmt.Errorf("server store: clear bank accounts: %w", err)
	}
	for _, a := range accounts {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO bank_accounts(account_id, enrollment_id, name, type, subtype, currency, last_four) VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET enrollment_id = excluded.enrollment_id, name = excluded.name, type = excluded.type,
  subtype = excluded.subtype, currency = excluded.currency, last_four = excluded.last_four`,
			a.AccountID, enrollmentID, a.Name, a.Type, a.Subtype, a.Currency, a.LastFour); err != nil {
			return fmt.Errorf("server store: put bank account: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: update bank accounts commit: %w", err)
	}
	return nil
}

const bankEnrollmentColumns = `enrollment_id, owner_user_id, workspace_id, institution, institution_id, status, status_reason, created_by,
  created_at, sync_cursor, inbox_seq, accounts_digest, update_status, last_polled_at, last_success_at, last_item_at`

func scanBankEnrollment(row interface{ Scan(...any) error }) (bankEnrollment, error) {
	var e bankEnrollment
	var created, polled, success, lastItem string
	if err := row.Scan(&e.EnrollmentID, &e.OwnerID, &e.WorkspaceID, &e.Institution, &e.InstitutionID, &e.Status, &e.StatusReason,
		&e.CreatedBy, &created, &e.SyncCursor, &e.InboxSeq, &e.AccountsDigest, &e.UpdateStatus, &polled, &success, &lastItem); err != nil {
		return bankEnrollment{}, err
	}
	e.CreatedAt, e.LastPolledAt, e.LastSuccessAt = parseBankTime(created), parseBankTime(polled), parseBankTime(success)
	e.LastItemAt = parseBankTime(lastItem)
	return e, nil
}

// getBankEnrollment reads one login of a workspace.
func (s *Store) getBankEnrollment(ctx context.Context, ownerID, workspaceID, enrollmentID string) (bankEnrollment, error) {
	e, err := scanBankEnrollment(s.db.QueryRowContext(ctx, `SELECT `+bankEnrollmentColumns+`
FROM bank_enrollments WHERE enrollment_id = ? AND owner_user_id = ? AND workspace_id = ? AND status != ?`,
		enrollmentID, ownerID, workspaceID, bankStatusRemoved))
	if errors.Is(err, sql.ErrNoRows) {
		return bankEnrollment{}, errBankEnrollmentNotFound
	}
	if err != nil {
		return bankEnrollment{}, fmt.Errorf("server store: get bank enrollment: %w", err)
	}
	return e, nil
}

// bankEnrollmentByID finds a login by its id alone, for webhooks and polls.
func (s *Store) bankEnrollmentByID(ctx context.Context, enrollmentID string) (bankEnrollment, error) {
	e, err := scanBankEnrollment(s.db.QueryRowContext(ctx, `SELECT `+bankEnrollmentColumns+`
FROM bank_enrollments WHERE enrollment_id = ? AND status != ?`, enrollmentID, bankStatusRemoved))
	if errors.Is(err, sql.ErrNoRows) {
		return bankEnrollment{}, errBankEnrollmentNotFound
	}
	if err != nil {
		return bankEnrollment{}, fmt.Errorf("server store: bank enrollment by id: %w", err)
	}
	return e, nil
}

// listBankEnrollments lists a workspace's logins that are not removed.
func (s *Store) listBankEnrollments(ctx context.Context, ownerID, workspaceID string) ([]bankEnrollment, error) {
	return s.queryBankEnrollments(ctx, `SELECT `+bankEnrollmentColumns+` FROM bank_enrollments
WHERE owner_user_id = ? AND workspace_id = ? AND status != ? ORDER BY created_at, enrollment_id`, ownerID, workspaceID, bankStatusRemoved)
}

// listActiveBankEnrollments lists every login the poller should fetch.
func (s *Store) listActiveBankEnrollments(ctx context.Context) ([]bankEnrollment, error) {
	return s.queryBankEnrollments(ctx, `SELECT `+bankEnrollmentColumns+` FROM bank_enrollments
WHERE status = ? ORDER BY last_polled_at, enrollment_id`, bankStatusActive)
}

func (s *Store) queryBankEnrollments(ctx context.Context, query string, args ...any) ([]bankEnrollment, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank enrollments: %w", err)
	}
	defer rows.Close()
	var out []bankEnrollment
	for rows.Next() {
		e, err := scanBankEnrollment(rows)
		if err != nil {
			return nil, fmt.Errorf("server store: scan bank enrollment: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank enrollments: %w", err)
	}
	return out, nil
}

// listBankAccounts lists a login's accounts.
func (s *Store) listBankAccounts(ctx context.Context, enrollmentID string) ([]bankAccountRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, enrollment_id, name, type, subtype, currency, last_four
FROM bank_accounts WHERE enrollment_id = ? ORDER BY name, account_id`, enrollmentID)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank accounts: %w", err)
	}
	defer rows.Close()
	var out []bankAccountRow
	for rows.Next() {
		var a bankAccountRow
		if err := rows.Scan(&a.AccountID, &a.EnrollmentID, &a.Name, &a.Type, &a.Subtype, &a.Currency, &a.LastFour); err != nil {
			return nil, fmt.Errorf("server store: scan bank account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank accounts: %w", err)
	}
	return out, nil
}

// bankToken decrypts a login's Plaid access token.
func (s *Store) bankToken(ctx context.Context, enrollmentID string, masterKey []byte) (string, error) {
	gcm, err := aesGCM(masterKey)
	if err != nil {
		return "", err
	}
	var ciphertext, nonce []byte
	err = s.db.QueryRowContext(ctx, `SELECT token_ciphertext, token_nonce FROM bank_enrollments WHERE enrollment_id = ? AND status != ?`,
		enrollmentID, bankStatusRemoved).Scan(&ciphertext, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errBankEnrollmentNotFound
	}
	if err != nil {
		return "", fmt.Errorf("server store: read bank token: %w", err)
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte("bankfeed|"+enrollmentID))
	if err != nil {
		return "", fmt.Errorf("server store: open bank token: %w", err)
	}
	return string(plain), nil
}

// setBankEnrollmentStatus records a connection state, such as a bank asking
// for the person to sign in again.
func (s *Store) setBankEnrollmentStatus(ctx context.Context, enrollmentID, status, reason string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE bank_enrollments SET status = ?, status_reason = ? WHERE enrollment_id = ? AND status != ?`,
		status, reason, enrollmentID, bankStatusRemoved); err != nil {
		return fmt.Errorf("server store: set bank enrollment status: %w", err)
	}
	return nil
}

// markBankPolled records a poll attempt, its success when ok, and Plaid's
// update status when it gave one.
func (s *Store) markBankPolled(ctx context.Context, enrollmentID string, at time.Time, ok bool, updateStatus string) error {
	query := `UPDATE bank_enrollments SET last_polled_at = ?,
  last_success_at = CASE WHEN ? THEN ? ELSE last_success_at END,
  update_status = CASE WHEN ? != '' THEN ? ELSE update_status END
WHERE enrollment_id = ?`
	if _, err := s.db.ExecContext(ctx, query, formatBankTime(at), ok, formatBankTime(at), updateStatus, updateStatus, enrollmentID); err != nil {
		return fmt.Errorf("server store: mark bank polled: %w", err)
	}
	return nil
}

// bankInboxBacklog is how many items of a login are waiting and how old the
// oldest is.
func (s *Store) bankInboxBacklog(ctx context.Context, enrollmentID string) (int, time.Time, error) {
	var n int
	var oldest sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(created_at) FROM bank_inbox WHERE enrollment_id = ?`, enrollmentID).Scan(&n, &oldest); err != nil {
		return 0, time.Time{}, fmt.Errorf("server store: bank inbox backlog: %w", err)
	}
	return n, parseBankTime(oldest.String), nil
}

// bankStreamUpdate is what one poll stores for a login.
type bankStreamUpdate struct {
	EnrollmentID string
	// ExpectCursor and ExpectSeq are the cursor and seq the poll read when it
	// started; the update is refused when either moved since.
	ExpectCursor string
	ExpectSeq    int64
	// SealedTo is the inbox key the item was sealed to; the update is refused
	// when the workspace's key changed since.
	SealedTo []byte
	// Item is the sealed item to append, or nil when the poll found nothing
	// worth showing and only the cursor moves.
	Item       *bankInboxItem
	NextCursor string
	Digest     string
}

// appendBankStream stores a poll's result in one transaction: the sealed item
// (a Full one replacing every older waiting item of the login), then the new
// cursor, seq and fingerprint. The cursor is stored only together with the
// item that holds its changes, so a failed store never skips changes. It
// returns errBankInboxStale when the inbox key, the cursor or the seq moved
// on while the poll was fetching.
func (s *Store) appendBankStream(ctx context.Context, ownerID, workspaceID string, u bankStreamUpdate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: append bank stream begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var key []byte
	err = tx.QueryRowContext(ctx, `SELECT public_key FROM bank_inbox_keys WHERE owner_user_id = ? AND workspace_id = ?`, ownerID, workspaceID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && string(key) != string(u.SealedTo)) {
		return errBankInboxStale
	}
	if err != nil {
		return fmt.Errorf("server store: read bank inbox key: %w", err)
	}
	seq := u.ExpectSeq
	if u.Item != nil {
		seq = u.Item.Seq
	}
	stored, storedAt := false, ""
	if u.Item != nil {
		stored, storedAt = true, formatBankTime(u.Item.CreatedAt)
	}
	res, err := tx.ExecContext(ctx, `UPDATE bank_enrollments SET sync_cursor = ?, inbox_seq = ?, accounts_digest = ?,
  last_item_at = CASE WHEN ? THEN ? ELSE last_item_at END
WHERE enrollment_id = ? AND owner_user_id = ? AND workspace_id = ? AND status = ? AND sync_cursor = ? AND inbox_seq = ?`,
		u.NextCursor, seq, u.Digest, stored, storedAt, u.EnrollmentID, ownerID, workspaceID, bankStatusActive, u.ExpectCursor, u.ExpectSeq)
	if err != nil {
		return fmt.Errorf("server store: advance bank cursor: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBankInboxStale
	}
	if it := u.Item; it != nil {
		if it.Full {
			if _, err := tx.ExecContext(ctx, `DELETE FROM bank_inbox WHERE enrollment_id = ?`, u.EnrollmentID); err != nil {
				return fmt.Errorf("server store: drop superseded bank inbox items: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO bank_inbox(owner_user_id, workspace_id, enrollment_id, seq, is_full, encapsulated, ciphertext, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, ownerID, workspaceID, u.EnrollmentID, it.Seq, it.Full, it.Encapsulated, it.Ciphertext,
			formatBankTime(it.CreatedAt)); err != nil {
			return fmt.Errorf("server store: put bank inbox item: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: append bank stream commit: %w", err)
	}
	return nil
}

// listBankInbox lists a workspace's waiting items, by login then seq.
func (s *Store) listBankInbox(ctx context.Context, ownerID, workspaceID string) ([]bankInboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, enrollment_id, seq, is_full, encapsulated, ciphertext, created_at
FROM bank_inbox WHERE owner_user_id = ? AND workspace_id = ? ORDER BY enrollment_id, seq`, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank inbox: %w", err)
	}
	defer rows.Close()
	var out []bankInboxItem
	for rows.Next() {
		var it bankInboxItem
		var created string
		if err := rows.Scan(&it.ID, &it.EnrollmentID, &it.Seq, &it.Full, &it.Encapsulated, &it.Ciphertext, &created); err != nil {
			return nil, fmt.Errorf("server store: scan bank inbox: %w", err)
		}
		it.CreatedAt = parseBankTime(created)
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank inbox: %w", err)
	}
	return out, nil
}

// ackBankInboxItem deletes an item a household device imported. An id that
// is not waiting in the workspace (already acknowledged, or superseded by a
// Full item) changes nothing.
func (s *Store) ackBankInboxItem(ctx context.Context, ownerID, workspaceID string, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM bank_inbox WHERE id = ? AND owner_user_id = ? AND workspace_id = ?`, id, ownerID, workspaceID)
	if err != nil {
		return false, fmt.Errorf("server store: ack bank inbox item: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("server store: ack bank inbox item: %w", err)
	}
	return n == 1, nil
}

// removeBankEnrollment forgets a login's token, cursor, accounts and inbox.
// The row stays, marked removed, because Plaid counts every Item ever created
// against the plan's limit and the count must survive.
func (s *Store) removeBankEnrollment(ctx context.Context, enrollmentID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: remove bank enrollment begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
UPDATE bank_enrollments SET status = ?, status_reason = '', token_ciphertext = NULL, token_nonce = NULL, sync_cursor = '', accounts_digest = ''
WHERE enrollment_id = ? AND status != ?`, bankStatusRemoved, enrollmentID, bankStatusRemoved)
	if err != nil {
		return fmt.Errorf("server store: remove bank enrollment: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errBankEnrollmentNotFound
	}
	for _, q := range []string{`DELETE FROM bank_accounts WHERE enrollment_id = ?`, `DELETE FROM bank_inbox WHERE enrollment_id = ?`} {
		if _, err := tx.ExecContext(ctx, q, enrollmentID); err != nil {
			return fmt.Errorf("server store: remove bank enrollment data: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: remove bank enrollment commit: %w", err)
	}
	return nil
}

// countBankEnrollments is how many logins this server has ever created,
// removed ones included: the figure Plaid's limit counts.
func (s *Store) countBankEnrollments(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_enrollments`).Scan(&n); err != nil {
		return 0, fmt.Errorf("server store: count bank enrollments: %w", err)
	}
	return n, nil
}

// deleteWorkspaceBankFeedTx removes a deleted workspace's bank feed inside tx.
// Its logins lose their tokens but stay counted against Plaid's limit.
func deleteWorkspaceBankFeedTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string) error {
	for _, stmt := range []string{
		`DELETE FROM bank_accounts WHERE enrollment_id IN (SELECT enrollment_id FROM bank_enrollments WHERE owner_user_id=? AND workspace_id=?)`,
		`UPDATE bank_enrollments SET status = 'removed', token_ciphertext = NULL, token_nonce = NULL, sync_cursor = '', accounts_digest = ''
WHERE owner_user_id=? AND workspace_id=?`,
		`DELETE FROM bank_inbox WHERE owner_user_id=? AND workspace_id=?`,
		`DELETE FROM bank_inbox_keys WHERE owner_user_id=? AND workspace_id=?`,
		`DELETE FROM bank_link_nonces WHERE owner_user_id=? AND workspace_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, ownerID, workspaceID); err != nil {
			return fmt.Errorf("server store: delete workspace bank feed: %w", err)
		}
	}
	return nil
}
