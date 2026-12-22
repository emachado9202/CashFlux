// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// errBankResetNoWorkspace is returned for a workspace with neither a
// registered inbox key nor a connected bank.
var errBankResetNoWorkspace = errors.New("no bank feed for that owner and workspace")

// ErrBankResetIncomplete is returned when reset-bank-inbox-key is run without
// everything it needs; it has printed what is missing by then.
var ErrBankResetIncomplete = errors.New("nothing was changed: -owner, -workspace and -code are all required")

// bankResetResult is what replacing a workspace's inbox key did.
type bankResetResult struct {
	Changed bool
	// Dropped is how many waiting items, sealed to the old key, were removed.
	Dropped int
	// Logins is how many connected banks will be fetched again from the start.
	Logins int
}

// resetBankInboxKey replaces a workspace's inbox key on the operator's word,
// which the API never does while a bank is connected. The new key goes in with
// the same transaction that takes the old one out, so there is no moment
// without a key in which a stolen session could register its own.
func (s *Store) resetBankInboxKey(ctx context.Context, ownerID, workspaceID string, publicKey []byte, now time.Time) (bankResetResult, error) {
	var out bankResetResult
	err := s.bankWriteTx(ctx, "reset bank inbox key", func(q bankQuerier) error {
		current, err := registeredBankKey(ctx, q, ownerID, workspaceID)
		if err != nil {
			return err
		}
		if out.Logins, err = countLiveBankLogins(ctx, q, ownerID, workspaceID); err != nil {
			return err
		}
		if len(current) == 0 && out.Logins == 0 {
			return errBankResetNoWorkspace
		}
		if bytes.Equal(current, publicKey) {
			return nil
		}
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM bank_inbox WHERE owner_user_id = ? AND workspace_id = ?`,
			ownerID, workspaceID).Scan(&out.Dropped); err != nil {
			return fmt.Errorf("server store: count bank inbox: %w", err)
		}
		out.Changed = true
		return installBankInboxKey(ctx, q, ownerID, workspaceID, publicKey, now)
	})
	if err != nil {
		return bankResetResult{}, err
	}
	return out, nil
}

// bankFeedWorkspace is one row of the list reset-bank-inbox-key prints.
type bankFeedWorkspace struct {
	Owner, Username, Workspace, Name string
	Logins                           int
	HasKey                           bool
}

// listBankFeedWorkspaces lists the workspaces with an inbox key or a connected
// bank, narrowed by owner and workspace when they are not empty.
func (s *Store) listBankFeedWorkspaces(ctx context.Context, ownerID, workspaceID string) ([]bankFeedWorkspace, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT f.owner_user_id, COALESCE(u.username, ''), f.workspace_id, COALESCE(w.name, ''),
  (SELECT COUNT(*) FROM bank_enrollments e WHERE e.owner_user_id = f.owner_user_id AND e.workspace_id = f.workspace_id AND e.status != ?),
  EXISTS(SELECT 1 FROM bank_inbox_keys k WHERE k.owner_user_id = f.owner_user_id AND k.workspace_id = f.workspace_id)
FROM (SELECT owner_user_id, workspace_id FROM bank_inbox_keys
  UNION SELECT owner_user_id, workspace_id FROM bank_enrollments WHERE status != ?) f
LEFT JOIN users u ON u.id = f.owner_user_id
LEFT JOIN workspaces w ON w.user_id = f.owner_user_id AND w.id = f.workspace_id
WHERE (? = '' OR f.owner_user_id = ?) AND (? = '' OR f.workspace_id = ?)
ORDER BY f.owner_user_id, f.workspace_id`, bankStatusRemoved, bankStatusRemoved, ownerID, ownerID, workspaceID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("server store: list bank feed workspaces: %w", err)
	}
	defer rows.Close()
	var out []bankFeedWorkspace
	for rows.Next() {
		var w bankFeedWorkspace
		if err := rows.Scan(&w.Owner, &w.Username, &w.Workspace, &w.Name, &w.Logins, &w.HasKey); err != nil {
			return nil, fmt.Errorf("server store: scan bank feed workspace: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("server store: list bank feed workspaces: %w", err)
	}
	return out, nil
}

// RunResetBankInboxKey is the operator's `reset-bank-inbox-key` command
// (docs/BANK_FEED_PLAID.md, "The inbox key"). args are the command's flags. It
// may run while the server does.
func RunResetBankInboxKey(ctx context.Context, store *Store, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("reset-bank-inbox-key", flag.ContinueOnError)
	flags.SetOutput(out)
	owner := flags.String("owner", "", "id of the account that owns the workspace")
	workspace := flags.String("workspace", "", "id of the workspace")
	code := flags.String("code", "", "recovery code the app shows in Settings, Cloud, Bank connections")
	if err := flags.Parse(args); err != nil {
		return err
	}
	*owner, *workspace = strings.TrimSpace(*owner), strings.TrimSpace(*workspace)
	if *owner == "" || *workspace == "" || strings.TrimSpace(*code) == "" {
		flags.Usage()
		if err := printBankFeedWorkspaces(ctx, store, *owner, *workspace, out); err != nil {
			return err
		}
		return ErrBankResetIncomplete
	}
	publicKey, err := bankfeed.ParseKeyCode(*code)
	if err != nil {
		return err
	}
	// The same trial seal the API does: a key nothing can be sealed to would
	// stop the feed.
	if _, _, err := bankfeed.SealInbox(publicKey, *owner, *workspace, bankfeed.InboxPayload{}); err != nil {
		return fmt.Errorf("the recovery code holds no usable key: %w", err)
	}
	res, err := store.resetBankInboxKey(ctx, *owner, *workspace, publicKey, time.Now())
	if errors.Is(err, errBankResetNoWorkspace) {
		if err := printBankFeedWorkspaces(ctx, store, "", "", out); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if !res.Changed {
		fmt.Fprintln(out, "That key is already registered; nothing was changed.")
		return nil
	}
	fmt.Fprintf(out, "bank_inbox_key_reset=1 banks=%d dropped_items=%d\n", res.Logins, res.Dropped)
	fmt.Fprintln(out, "The server fetches each bank's whole history again soon. In the app, press Check now to fetch it at once.")
	if _, err := store.AppendAuditEvent(AuditEvent{ActorID: "operator", Action: "bankfeed.inbox_key.reset", TargetType: "workspace",
		TargetID: bankAuditTarget(*owner, *workspace)}); err != nil {
		// The key is already replaced; saying the command failed would be wrong.
		fmt.Fprintf(out, "warning: the reset was not written to the audit log: %v\n", err)
	}
	return nil
}

func printBankFeedWorkspaces(ctx context.Context, store *Store, owner, workspace string, out io.Writer) error {
	found, err := store.listBankFeedWorkspaces(ctx, owner, workspace)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Fprintln(out, "No matching workspace has a bank feed.")
		return nil
	}
	fmt.Fprintln(out, "Workspaces with a bank feed:")
	for _, w := range found {
		fmt.Fprintf(out, "  -owner %q -workspace %q  (user %q, name %q, banks connected: %d, key registered: %t)\n",
			w.Owner, w.Workspace, w.Username, w.Name, w.Logins, w.HasKey)
	}
	return nil
}
