// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"time"
)

// Bank-feed storage (docs/TELLER_BANK_FEED.md). The server keeps, per shared
// workspace: the inbox public key the household's devices registered, each
// bank login (enrollment) with its Teller access token encrypted under the
// master key, the bank accounts it holds, and at most one sealed inbox item per
// enrollment. It never stores a bank transaction it can read.

// Enrollment states.
const (
	bankStatusActive      = "active"
	bankStatusNeedsSignin = "needs_signin"
	bankStatusRemoved     = "removed"
)

// errBankEnrollmentNotFound is returned for an enrollment that does not exist
// in the addressed workspace.
var errBankEnrollmentNotFound = errors.New("server store: bank enrollment not found")

// migrateTo25 adds the bank-feed tables. Every change is additive.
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
  expires_at TEXT NOT NULL, used_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS bank_enrollments (
  enrollment_id TEXT PRIMARY KEY, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  institution TEXT NOT NULL DEFAULT '', token_ciphertext BLOB, token_nonce BLOB,
  status TEXT NOT NULL, status_reason TEXT NOT NULL DEFAULT '', created_by TEXT NOT NULL, created_at TEXT NOT NULL,
  import_floor TEXT NOT NULL DEFAULT '', last_polled_at TEXT NOT NULL DEFAULT '', last_success_at TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS bank_enrollments_ws ON bank_enrollments(owner_user_id, workspace_id)`,
		`CREATE TABLE IF NOT EXISTS bank_accounts (
  account_id TEXT PRIMARY KEY, enrollment_id TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
  type TEXT NOT NULL DEFAULT '', subtype TEXT NOT NULL DEFAULT '', currency TEXT NOT NULL DEFAULT '',
  last_four TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS bank_accounts_enrollment ON bank_accounts(enrollment_id)`,
		`CREATE TABLE IF NOT EXISTS bank_inbox (
  id INTEGER PRIMARY KEY AUTOINCREMENT, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  enrollment_id TEXT NOT NULL, encapsulated BLOB NOT NULL, ciphertext BLOB NOT NULL,
  window_from TEXT NOT NULL DEFAULT '', window_to TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS bank_inbox_ws ON bank_inbox(owner_user_id, workspace_id)`,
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
	Status        string
	StatusReason  string
	CreatedBy     string
	CreatedAt     time.Time
	ImportFloor   time.Time // zero: nothing imported yet, fetch the full history
	LastPolledAt  time.Time
	LastSuccessAt time.Time
}

// bankAccountRow is one bank account of an enrollment, as Teller describes it.
type bankAccountRow struct {
	AccountID    string
	EnrollmentID string
	Name         string
	Type         string
	Subtype      string
	Currency     string
	LastFour     string
	Status       string
}

// bankInboxItem is one sealed fetch waiting for a household device.
type bankInboxItem struct {
	ID           int64
	EnrollmentID string
	Encapsulated []byte
	Ciphertext   []byte
	WindowFrom   time.Time
	WindowTo     time.Time
	CreatedAt    time.Time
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

// putBankInboxKey records the public key a workspace's devices open inbox items with.
func (s *Store) putBankInboxKey(ctx context.Context, ownerID, workspaceID string, publicKey []byte, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO bank_inbox_keys(owner_user_id, workspace_id, public_key, updated_at) VALUES(?, ?, ?, ?)
ON CONFLICT(owner_user_id, workspace_id) DO UPDATE SET public_key = excluded.public_key, updated_at = excluded.updated_at`,
		ownerID, workspaceID, publicKey, formatBankTime(now))
	if err != nil {
		return fmt.Errorf("server store: put bank inbox key: %w", err)
	}
	return nil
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

// putBankLinkNonce stores a one-time nonce for a Teller Connect session.
func (s *Store) putBankLinkNonce(ctx context.Context, nonce, ownerID, workspaceID, userID string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO bank_link_nonces(nonce, owner_user_id, workspace_id, user_id, expires_at) VALUES(?, ?, ?, ?, ?)`,
		nonce, ownerID, workspaceID, userID, formatBankTime(expires)); err != nil {
		return fmt.Errorf("server store: put bank link nonce: %w", err)
	}
	return nil
}

// consumeBankLinkNonce marks a nonce used and reports whether it was issued to
// this user for this workspace, unused and unexpired.
func (s *Store) consumeBankLinkNonce(ctx context.Context, nonce, ownerID, workspaceID, userID string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE bank_link_nonces SET used_at = ?
WHERE nonce = ? AND owner_user_id = ? AND workspace_id = ? AND user_id = ? AND used_at IS NULL AND expires_at > ?`,
		formatBankTime(now), nonce, ownerID, workspaceID, userID, formatBankTime(now))
	if err != nil {
		return false, fmt.Errorf("server store: consume bank link nonce: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("server store: consume bank link nonce: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bank_link_nonces WHERE expires_at <= ?`, formatBankTime(now)); err != nil {
		return false, fmt.Errorf("server store: prune bank link nonces: %w", err)
	}
	return n == 1, nil
}

// sealBankToken encrypts a Teller access token under the master key, bound to
// its enrollment.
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

// putBankEnrollment stores a new enrollment, or restores one that was repaired
// or linked again, with its token and accounts.
func (s *Store) putBankEnrollment(ctx context.Context, e bankEnrollment, token string, masterKey []byte, accounts []bankAccountRow) error {
	ciphertext, nonce, err := sealBankToken(masterKey, e.EnrollmentID, token)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: put bank enrollment begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var owner, workspace string
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id, workspace_id FROM bank_enrollments WHERE enrollment_id = ?`, e.EnrollmentID).Scan(&owner, &workspace)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `
INSERT INTO bank_enrollments(enrollment_id, owner_user_id, workspace_id, institution, token_ciphertext, token_nonce, status, created_by, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`, e.EnrollmentID, e.OwnerID, e.WorkspaceID, e.Institution, ciphertext, nonce,
			bankStatusActive, e.CreatedBy, formatBankTime(e.CreatedAt)); err != nil {
			return fmt.Errorf("server store: insert bank enrollment: %w", err)
		}
	case err != nil:
		return fmt.Errorf("server store: read bank enrollment: %w", err)
	case owner != e.OwnerID || workspace != e.WorkspaceID:
		// An enrollment belongs to the workspace that first linked it.
		return errBankEnrollmentNotFound
	default:
		if _, err := tx.ExecContext(ctx, `
UPDATE bank_enrollments SET institution = ?, token_ciphertext = ?, token_nonce = ?, status = ?, status_reason = ''
WHERE enrollment_id = ?`, e.Institution, ciphertext, nonce, bankStatusActive, e.EnrollmentID); err != nil {
			return fmt.Errorf("server store: restore bank enrollment: %w", err)
		}
	}
	if err := replaceBankAccounts(ctx, tx, e.EnrollmentID, accounts); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: put bank enrollment commit: %w", err)
	}
	return nil
}

func replaceBankAccounts(ctx context.Context, tx *sql.Tx, enrollmentID string, accounts []bankAccountRow) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM bank_accounts WHERE enrollment_id = ?`, enrollmentID); err != nil {
		return fmt.Errorf("server store: clear bank accounts: %w", err)
	}
	for _, a := range accounts {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO bank_accounts(account_id, enrollment_id, name, type, subtype, currency, last_four, status)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET enrollment_id = excluded.enrollment_id, name = excluded.name, type = excluded.type,
  subtype = excluded.subtype, currency = excluded.currency, last_four = excluded.last_four, status = excluded.status`,
			a.AccountID, enrollmentID, a.Name, a.Type, a.Subtype, a.Currency, a.LastFour, a.Status); err != nil {
			return fmt.Errorf("server store: put bank account: %w", err)
		}
	}
	return nil
}

// updateBankAccounts refreshes an enrollment's account list after a fetch.
func (s *Store) updateBankAccounts(ctx context.Context, enrollmentID string, accounts []bankAccountRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: update bank accounts begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := replaceBankAccounts(ctx, tx, enrollmentID, accounts); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("server store: update bank accounts commit: %w", err)
	}
	return nil
}

const bankEnrollmentColumns = `enrollment_id, owner_user_id, workspace_id, institution, status, status_reason, created_by, created_at,
  import_floor, last_polled_at, last_success_at`

func scanBankEnrollment(row interface{ Scan(...any) error }) (bankEnrollment, error) {
	var e bankEnrollment
	var created, floor, polled, success string
	if err := row.Scan(&e.EnrollmentID, &e.OwnerID, &e.WorkspaceID, &e.Institution, &e.Status, &e.StatusReason, &e.CreatedBy,
		&created, &floor, &polled, &success); err != nil {
		return bankEnrollment{}, err
	}
	e.CreatedAt, e.ImportFloor, e.LastPolledAt, e.LastSuccessAt = parseBankTime(created), parseBankTime(floor), parseBankTime(polled), parseBankTime(success)
	return e, nil
}

// getBankEnrollment reads one enrollment of a workspace.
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

// listBankEnrollments lists a workspace's enrollments that are not removed.
func (s *Store) listBankEnrollments(ctx context.Context, ownerID, workspaceID string) ([]bankEnrollment, error) {
	return s.queryBankEnrollments(ctx, `SELECT `+bankEnrollmentColumns+` FROM bank_enrollments
WHERE owner_user_id = ? AND workspace_id = ? AND status != ? ORDER BY created_at, enrollment_id`, ownerID, workspaceID, bankStatusRemoved)
}

// listActiveBankEnrollments lists every enrollment the poller should fetch.
func (s *Store) listActiveBankEnrollments(ctx context.Context) ([]bankEnrollment, error) {
	return s.queryBankEnrollments(ctx, `SELECT `+bankEnrollmentColumns+` FROM bank_enrollments
WHERE status = ? ORDER BY last_polled_at, enrollment_id`, bankStatusActive)
}

// bankEnrollmentForAccount finds the enrollment that holds a Teller account.
func (s *Store) bankEnrollmentForAccount(ctx context.Context, accountID string) (bankEnrollment, error) {
	e, err := scanBankEnrollment(s.db.QueryRowContext(ctx, `SELECT `+prefixColumns("e.", bankEnrollmentColumns)+`
FROM bank_enrollments e JOIN bank_accounts a ON a.enrollment_id = e.enrollment_id WHERE a.account_id = ? AND e.status != ?`,
		accountID, bankStatusRemoved))
	if errors.Is(err, sql.ErrNoRows) {
		return bankEnrollment{}, errBankEnrollmentNotFound
	}
	if err != nil {
		return bankEnrollment{}, fmt.Errorf("server store: bank enrollment for account: %w", err)
	}
	return e, nil
}

// bankEnrollmentByID finds an enrollment by its id alone, for webhooks.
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

// listBankAccounts lists the accounts of the given enrollments.
func (s *Store) listBankAccounts(ctx context.Context, enrollmentID string) ([]bankAccountRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account_id, enrollment_id, name, type, subtype, currency, last_four, status
FROM bank_accounts WHERE enrollment_id = ? ORDER BY name, account_id`, enrollmentID)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank accounts: %w", err)
	}
	defer rows.Close()
	var out []bankAccountRow
	for rows.Next() {
		var a bankAccountRow
		if err := rows.Scan(&a.AccountID, &a.EnrollmentID, &a.Name, &a.Type, &a.Subtype, &a.Currency, &a.LastFour, &a.Status); err != nil {
			return nil, fmt.Errorf("server store: scan bank account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank accounts: %w", err)
	}
	return out, nil
}

// bankToken decrypts an enrollment's Teller access token.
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

// markBankPolled records a poll attempt, and its success when ok.
func (s *Store) markBankPolled(ctx context.Context, enrollmentID string, at time.Time, ok bool) error {
	query := `UPDATE bank_enrollments SET last_polled_at = ? WHERE enrollment_id = ?`
	args := []any{formatBankTime(at), enrollmentID}
	if ok {
		query = `UPDATE bank_enrollments SET last_polled_at = ?, last_success_at = ? WHERE enrollment_id = ?`
		args = []any{formatBankTime(at), formatBankTime(at), enrollmentID}
	}
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("server store: mark bank polled: %w", err)
	}
	return nil
}

// replaceBankInboxItem stores a sealed fetch for an enrollment and drops the
// older one it covers: each fetch spans everything since the household last
// imported, so only the newest is ever needed.
func (s *Store) replaceBankInboxItem(ctx context.Context, ownerID, workspaceID string, item bankInboxItem) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("server store: put bank inbox begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM bank_inbox WHERE enrollment_id = ?`, item.EnrollmentID); err != nil {
		return 0, fmt.Errorf("server store: drop covered bank inbox item: %w", err)
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO bank_inbox(owner_user_id, workspace_id, enrollment_id, encapsulated, ciphertext, window_from, window_to, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, ownerID, workspaceID, item.EnrollmentID, item.Encapsulated, item.Ciphertext,
		formatBankTime(item.WindowFrom), formatBankTime(item.WindowTo), formatBankTime(item.CreatedAt))
	if err != nil {
		return 0, fmt.Errorf("server store: put bank inbox item: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("server store: put bank inbox item id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("server store: put bank inbox commit: %w", err)
	}
	return id, nil
}

// listBankInbox lists a workspace's waiting items.
func (s *Store) listBankInbox(ctx context.Context, ownerID, workspaceID string) ([]bankInboxItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, enrollment_id, encapsulated, ciphertext, window_from, window_to, created_at
FROM bank_inbox WHERE owner_user_id = ? AND workspace_id = ? ORDER BY id`, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank inbox: %w", err)
	}
	defer rows.Close()
	var out []bankInboxItem
	for rows.Next() {
		var it bankInboxItem
		var from, to, created string
		if err := rows.Scan(&it.ID, &it.EnrollmentID, &it.Encapsulated, &it.Ciphertext, &from, &to, &created); err != nil {
			return nil, fmt.Errorf("server store: scan bank inbox: %w", err)
		}
		it.WindowFrom, it.WindowTo, it.CreatedAt = parseBankTime(from), parseBankTime(to), parseBankTime(created)
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank inbox: %w", err)
	}
	return out, nil
}

// ackBankInboxItem records that a household device imported an item: the
// enrollment's import floor moves to the end of the item's window, so later
// fetches start from there, and the item is deleted. Acknowledging an item
// already replaced by a newer fetch changes nothing, because the newer one
// covers it.
func (s *Store) ackBankInboxItem(ctx context.Context, ownerID, workspaceID string, id int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("server store: ack bank inbox begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var enrollmentID, to string
	err = tx.QueryRowContext(ctx, `SELECT enrollment_id, window_to FROM bank_inbox WHERE id = ? AND owner_user_id = ? AND workspace_id = ?`,
		id, ownerID, workspaceID).Scan(&enrollmentID, &to)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("server store: read bank inbox item: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE bank_enrollments SET import_floor = ? WHERE enrollment_id = ?`, to, enrollmentID); err != nil {
		return false, fmt.Errorf("server store: move bank import floor: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM bank_inbox WHERE id = ?`, id); err != nil {
		return false, fmt.Errorf("server store: delete bank inbox item: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("server store: ack bank inbox commit: %w", err)
	}
	return true, nil
}

// clearBankInbox drops a workspace's waiting items, sealed to a key its
// devices no longer hold.
func (s *Store) clearBankInbox(ctx context.Context, ownerID, workspaceID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bank_inbox WHERE owner_user_id = ? AND workspace_id = ?`, ownerID, workspaceID); err != nil {
		return fmt.Errorf("server store: clear bank inbox: %w", err)
	}
	return nil
}

// resetBankImportFloor makes the next fetch of an enrollment cover the bank's
// whole history again.
func (s *Store) resetBankImportFloor(ctx context.Context, enrollmentID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE bank_enrollments SET import_floor = '' WHERE enrollment_id = ?`, enrollmentID); err != nil {
		return fmt.Errorf("server store: reset bank import floor: %w", err)
	}
	return nil
}

// removeBankEnrollment forgets an enrollment's token, accounts and inbox. The
// row stays, marked removed, because Teller counts every enrollment ever
// created against the development limit and the count must survive.
func (s *Store) removeBankEnrollment(ctx context.Context, ownerID, workspaceID, enrollmentID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("server store: remove bank enrollment begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
UPDATE bank_enrollments SET status = ?, status_reason = '', token_ciphertext = NULL, token_nonce = NULL
WHERE enrollment_id = ? AND owner_user_id = ? AND workspace_id = ? AND status != ?`,
		bankStatusRemoved, enrollmentID, ownerID, workspaceID, bankStatusRemoved)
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

// countBankEnrollments is how many enrollments this server has ever created,
// removed ones included: the figure Teller's development limit counts.
func (s *Store) countBankEnrollments(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_enrollments`).Scan(&n); err != nil {
		return 0, fmt.Errorf("server store: count bank enrollments: %w", err)
	}
	return n, nil
}

// deleteWorkspaceBankFeedTx removes a deleted workspace's bank feed inside tx.
// Its enrollments lose their tokens but stay counted against Teller's
// development limit.
func deleteWorkspaceBankFeedTx(ctx context.Context, tx *sql.Tx, ownerID, workspaceID string) error {
	for _, stmt := range []string{
		`DELETE FROM bank_accounts WHERE enrollment_id IN (SELECT enrollment_id FROM bank_enrollments WHERE owner_user_id=? AND workspace_id=?)`,
		`UPDATE bank_enrollments SET status = 'removed', token_ciphertext = NULL, token_nonce = NULL WHERE owner_user_id=? AND workspace_id=?`,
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

func prefixColumns(prefix, columns string) string {
	out := make([]byte, 0, len(columns)+64)
	start := true
	for i := 0; i < len(columns); i++ {
		c := columns[i]
		if start && c != ' ' && c != '\n' {
			out = append(out, prefix...)
			start = false
		}
		out = append(out, c)
		if c == ',' {
			start = true
		}
	}
	return string(out)
}
