// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// bankFeedServer is the part of the cashflux.v2.BankFeed service the import
// routine calls.
type bankFeedServer interface {
	Status(ctx context.Context, req backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error)
	SetInboxKey(ctx context.Context, req backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error)
	PullInbox(ctx context.Context, req backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error)
	AckInbox(ctx context.Context, req backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error)
}

// bankFeedLedger is the household data the import routine reads and writes;
// *appstate.App implements it.
type bankFeedLedger interface {
	EnsureBankInboxKey() (bankfeed.InboxKeyPair, error)
	ApplyBankPayload(p bankfeed.InboxPayload) (appstate.BankImportResult, error)
}

// bankFeedRun is one pass of the bank import: it registers the household's
// inbox key when the server seals to another (or none), opens what waits in the
// inbox, writes it into the household's data, and acknowledges an item only
// once the changes it caused are on the server. Until then the server keeps the
// item, and importing it again changes nothing, so a pass cut short loses
// nothing.
type bankFeedRun struct {
	server bankFeedServer
	ledger bankFeedLedger
	// workspace addresses the workspace on the server. sealOwner is the user id
	// of its owner, which, with the workspace id, every item is sealed to.
	workspace backendrpc.BankWorkspace
	sealOwner string
	// saved waits until the local dataset is saved. A new inbox key is saved on
	// its own, before anything is imported, so undoing an import never takes
	// the key with it.
	saved func(context.Context) error
	// pushed waits until every local change, the import included, is on the
	// server.
	pushed func(context.Context) error
	log    *slog.Logger
}

// bankFeedOutcome is what one pass did.
type bankFeedOutcome struct {
	Imports []appstate.BankImportResult
	Acked   int
}

// run does one pass. A workspace with no bank connections, or a server without
// the bank feed, is left alone: no key is made for a household that never links
// a bank.
func (r bankFeedRun) run(ctx context.Context) (bankFeedOutcome, error) {
	var out bankFeedOutcome
	status, err := r.server.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: r.workspace})
	if err != nil {
		return out, fmt.Errorf("read bank connections: %w", err)
	}
	if !status.Enabled || len(status.Connections) == 0 {
		return out, nil
	}
	key, err := r.ledger.EnsureBankInboxKey()
	if err != nil {
		return out, err
	}
	if err := r.saved(ctx); err != nil {
		return out, fmt.Errorf("save the bank inbox key: %w", err)
	}
	if !status.HasInboxKey || !bytes.Equal(status.InboxPublicKey, key.Public) {
		// The server then drops what it sealed to another key and fetches
		// again, so the items below may still be sealed to the old one.
		if _, err := r.server.SetInboxKey(ctx, backendrpc.SetBankInboxKeyRequest{BankWorkspace: r.workspace, PublicKey: key.Public}); err != nil {
			return out, fmt.Errorf("register the bank inbox key: %w", err)
		}
		r.log.Info("bank inbox key registered")
	}
	pulled, err := r.server.PullInbox(ctx, backendrpc.PullBankInboxRequest{BankWorkspace: r.workspace})
	if err != nil {
		return out, fmt.Errorf("read the bank inbox: %w", err)
	}
	var done []int64
	var applyErr error
	for _, item := range pulled.Items {
		p, err := bankfeed.OpenInbox(key.Private, r.sealOwner, r.workspace.Workspace, item.Encapsulated, item.Ciphertext)
		if err != nil {
			r.log.Warn("bank inbox item could not be opened", "item", item.ID, "err", err)
			continue
		}
		res, err := r.ledger.ApplyBankPayload(p)
		if err != nil {
			applyErr = fmt.Errorf("import bank item %d: %w", item.ID, err)
			break
		}
		out.Imports = append(out.Imports, res)
		// An item that fed no linked account stays: acknowledging it would move
		// the server past history an account linked later still needs.
		if len(res.Accounts) > 0 {
			done = append(done, item.ID)
		}
	}
	if len(done) == 0 {
		return out, applyErr
	}
	if err := r.pushed(ctx); err != nil {
		return out, errors.Join(applyErr, fmt.Errorf("bank items kept until this device's changes reach the server: %w", err))
	}
	acked, err := r.server.AckInbox(ctx, backendrpc.AckBankInboxRequest{BankWorkspace: r.workspace, IDs: done})
	if err != nil {
		return out, errors.Join(applyErr, fmt.Errorf("acknowledge bank items: %w", err))
	}
	out.Acked = acked.Acked
	r.log.Info("bank feed pass done", "items", len(pulled.Items), "imported", len(out.Imports), "acked", out.Acked)
	return out, applyErr
}
