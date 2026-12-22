// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/webpush"
)

// pushKeysSecretName is server_secrets' key for the VAPID private key.
const pushKeysSecretName = "push_vapid_private_key"

// pushSubscription is one browser registered for a workspace's notifications.
type pushSubscription struct {
	Endpoint    string
	UserID      string
	OwnerID     string
	WorkspaceID string
	P256DH      string
	Auth        string
	Label       string
}

// migrateTo26 adds the push subscriptions table. A browser has one endpoint,
// so the endpoint is the key: subscribing again, or another person signing in
// on the same browser, replaces the row.
func (s *Store) migrateTo26() error {
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS push_subscriptions (
  endpoint TEXT PRIMARY KEY, user_id TEXT NOT NULL, owner_user_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  p256dh TEXT NOT NULL, auth TEXT NOT NULL, label TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS push_subscriptions_ws ON push_subscriptions(owner_user_id, workspace_id)`,
		`CREATE INDEX IF NOT EXISTS push_subscriptions_user ON push_subscriptions(user_id)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			return fmt.Errorf("server store: migrate v26: %w", err)
		}
	}
	return nil
}

// EnsurePushKeys returns the server's VAPID key pair, generating and storing
// it on first use. Browsers subscribe with its public half, so it is created
// once and kept: a new key would end every subscription.
func (s *Store) EnsurePushKeys(now time.Time) (webpush.Keys, error) {
	if s == nil || s.db == nil {
		return webpush.Keys{}, fmt.Errorf("server store: not configured")
	}
	defer s.observeDB("EnsurePushKeys", time.Now())
	var private string
	err := s.db.QueryRow(`SELECT secret FROM server_secrets WHERE name = ?`, pushKeysSecretName).Scan(&private)
	if err == nil && strings.TrimSpace(private) != "" {
		return webpush.ParseKeys(private)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return webpush.Keys{}, fmt.Errorf("server store: read push keys: %w", err)
	}
	generated, err := webpush.GenerateKeys()
	if err != nil {
		return webpush.Keys{}, err
	}
	encoded, err := generated.Private()
	if err != nil {
		return webpush.Keys{}, err
	}
	// INSERT OR IGNORE, then re-read, so two processes opening one store end
	// up with the same key (as EnsureServerSessionSecret does).
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO server_secrets(name, secret, created_at) VALUES(?, ?, ?)`,
		pushKeysSecretName, encoded, formatTime(now)); err != nil {
		return webpush.Keys{}, fmt.Errorf("server store: store push keys: %w", err)
	}
	if err := s.db.QueryRow(`SELECT secret FROM server_secrets WHERE name = ?`, pushKeysSecretName).Scan(&private); err != nil {
		return webpush.Keys{}, fmt.Errorf("server store: reread push keys: %w", err)
	}
	return webpush.ParseKeys(private)
}

// putPushSubscription registers sub, replacing any row for its endpoint.
func (s *Store) putPushSubscription(ctx context.Context, sub pushSubscription, now time.Time) error {
	defer s.observeDB("putPushSubscription", time.Now())
	at := formatTime(now)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO push_subscriptions(endpoint, user_id, owner_user_id, workspace_id, p256dh, auth, label, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(endpoint) DO UPDATE SET user_id = excluded.user_id, owner_user_id = excluded.owner_user_id,
  workspace_id = excluded.workspace_id, p256dh = excluded.p256dh, auth = excluded.auth, label = excluded.label, updated_at = excluded.updated_at`,
		sub.Endpoint, sub.UserID, sub.OwnerID, sub.WorkspaceID, sub.P256DH, sub.Auth, sub.Label, at, at); err != nil {
		return fmt.Errorf("server store: put push subscription: %w", err)
	}
	return nil
}

// deletePushSubscription removes the row for endpoint. With userID set it
// removes it only when it belongs to that user.
func (s *Store) deletePushSubscription(ctx context.Context, endpoint, userID string) error {
	defer s.observeDB("deletePushSubscription", time.Now())
	query, args := `DELETE FROM push_subscriptions WHERE endpoint = ?`, []any{endpoint}
	if userID != "" {
		query += ` AND user_id = ?`
		args = append(args, userID)
	}
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("server store: delete push subscription: %w", err)
	}
	return nil
}

// pushSubscriptions lists the subscriptions of a workspace, oldest first.
func (s *Store) pushSubscriptions(ctx context.Context, ownerID, workspaceID string) ([]pushSubscription, error) {
	defer s.observeDB("pushSubscriptions", time.Now())
	rows, err := s.db.QueryContext(ctx, `SELECT endpoint, user_id, owner_user_id, workspace_id, p256dh, auth, label
FROM push_subscriptions WHERE owner_user_id = ? AND workspace_id = ? ORDER BY created_at, endpoint`, ownerID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list push subscriptions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []pushSubscription
	for rows.Next() {
		var p pushSubscription
		if err := rows.Scan(&p.Endpoint, &p.UserID, &p.OwnerID, &p.WorkspaceID, &p.P256DH, &p.Auth, &p.Label); err != nil {
			return nil, fmt.Errorf("server store: scan push subscription: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list push subscriptions: %w", err)
	}
	return out, nil
}

// pushSubscription returns the row for endpoint, and false when there is none.
func (s *Store) pushSubscription(ctx context.Context, endpoint string) (pushSubscription, bool, error) {
	defer s.observeDB("pushSubscription", time.Now())
	var p pushSubscription
	err := s.db.QueryRowContext(ctx, `SELECT endpoint, user_id, owner_user_id, workspace_id, p256dh, auth, label
FROM push_subscriptions WHERE endpoint = ?`, endpoint).Scan(&p.Endpoint, &p.UserID, &p.OwnerID, &p.WorkspaceID, &p.P256DH, &p.Auth, &p.Label)
	if errors.Is(err, sql.ErrNoRows) {
		return pushSubscription{}, false, nil
	}
	if err != nil {
		return pushSubscription{}, false, fmt.Errorf("server store: read push subscription: %w", err)
	}
	return p, true, nil
}
