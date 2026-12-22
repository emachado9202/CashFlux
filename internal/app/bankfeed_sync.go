// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/bankfeedview"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/screens"
	"github.com/monstercameron/CashFlux/internal/syncengine"
	"github.com/monstercameron/CashFlux/internal/syncstate"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// The bank feed is checked shortly after the app opens (giving sync time to
// bring what other devices did), at every unlock, every bankFeedInterval while
// the app is open, and when the person asks (RefreshBankNow).
const (
	bankFeedInterval   = 15 * time.Minute
	bankFeedFirstDelay = 10 * time.Second
	bankFeedPassLimit  = 3 * time.Minute
)

var (
	// bankFeedBackfills are bank logins waiting for their whole history to be
	// fetched again; they are retried on every pass until the server confirms.
	bankFeedBackfills bankBackfills
	// bankFeedGaps are bank logins whose stream had a gap and whose whole
	// history was asked for.
	bankFeedGaps bankGapRequests
	// bankFeedKeys keeps the registered key pair across a restore.
	bankFeedKeys        bankKeyMemory
	bankFeedLoopStarted atomic.Bool
	bankFeedRunning     atomic.Bool
	bankFeedAgain       atomic.Bool
)

// errBankImportNotPushed means this device still holds changes the server has
// not received, so the bank items that caused them are kept.
var errBankImportNotPushed = errors.New("this device's changes have not all reached the server yet")

// startBankFeedLoop starts the timer that checks the bank feed while the app is
// open. It is safe to call more than once.
func startBankFeedLoop() {
	if !bankFeedLoopStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		time.Sleep(bankFeedFirstDelay)
		requestBankFeedSync()
		ticker := time.NewTicker(bankFeedInterval)
		defer ticker.Stop()
		for range ticker.C {
			requestBankFeedSync()
		}
	}()
}

// requestBankFeedSync runs one bank feed pass in the background. A request made
// while a pass runs makes it run once more afterwards.
func requestBankFeedSync() {
	if !bankFeedRunning.CompareAndSwap(false, true) {
		bankFeedAgain.Store(true)
		return
	}
	go func() {
		defer bankFeedRunning.Store(false)
		for {
			bankFeedAgain.Store(false)
			runBankFeedPass()
			if !bankFeedAgain.Load() {
				return
			}
		}
	}()
}

// RefreshBankNow asks the server to fetch every bank connection of the
// workspace now, then imports what it brought.
func RefreshBankNow() {
	go func() {
		_ = refreshBank(backendrpc.RefreshBankNowRequest{})
		requestBankFeedSync()
	}()
}

// LinkBankAccount links an account to its bank account (appstate.App.LinkBankAccount)
// and fetches the account's whole history when the server may already have
// imported past it.
func LinkBankAccount(accountID string, link domain.BankLink) error {
	app := appstate.Default
	if app == nil {
		return appstate.ErrDurabilityUnavailable
	}
	sibling := hasLinkedSibling(app, accountID, link.EnrollmentID)
	if err := app.LinkBankAccount(accountID, link); err != nil {
		return err
	}
	afterBankLink(link.EnrollmentID, sibling)
	return nil
}

// CreateAccountFromBank creates and links an account for a bank account
// (appstate.App.CreateAccountFromBank) and fetches its whole history when the
// server may already have imported past it.
func CreateAccountFromBank(acct bankfeed.BankAccountSnapshot, enrollmentID, institution, ownerMemberID string) (domain.Account, error) {
	app := appstate.Default
	if app == nil {
		return domain.Account{}, appstate.ErrDurabilityUnavailable
	}
	if enrollmentID == "" {
		enrollmentID = acct.EnrollmentID
	}
	sibling := hasLinkedSibling(app, "", enrollmentID)
	ac, err := app.CreateAccountFromBank(acct, enrollmentID, institution, ownerMemberID)
	if err != nil {
		return domain.Account{}, err
	}
	afterBankLink(enrollmentID, sibling)
	return ac, nil
}

// hasLinkedSibling reports whether an account other than accountID is already
// linked to the bank login. Its imports may have moved the server's import
// floor past the history of an account linked now.
func hasLinkedSibling(app *appstate.App, accountID, enrollmentID string) bool {
	for _, ac := range app.Accounts() {
		if ac.ID != accountID && ac.IsLinked() && ac.BankLink.EnrollmentID == enrollmentID {
			return true
		}
	}
	return false
}

// afterBankLink saves a new link and starts a pass. When a sibling account of
// the same login was linked before, the pass first asks the server for the
// login's whole history again; importing it again changes nothing already
// there.
func afterBankLink(enrollmentID string, sibling bool) {
	uistate.BumpDataRevision()
	uistate.RequestPersist()
	if sibling {
		bankFeedBackfills.add(enrollmentID)
	}
	requestBankFeedSync()
}

// refreshBank asks the server to fetch now for the active workspace and
// reports whether it agreed.
func refreshBank(req backendrpc.RefreshBankNowRequest) error {
	app := appstate.Default
	scope, ok := currentV2Scope()
	if app == nil || !ok {
		return errors.New("this workspace is not connected to a server")
	}
	req.Owner, req.Workspace = v2RemoteAddress(scope.WorkspaceID)
	ctx, cancel := context.WithTimeout(context.Background(), bankFeedPassLimit)
	defer cancel()
	resp, err := bankFeedRPC{}.RefreshNow(ctx, req)
	if err != nil {
		app.Log().Warn("bank refresh failed", "fullHistory", req.FullHistory, "err", err)
		return err
	}
	app.Log().Info("bank refresh done", "fetched", resp.Fetched, "fullHistory", req.FullHistory)
	return nil
}

// currentBankFeedRun is a bank feed run for the active workspace, when it is
// unlocked, signed in, past its first sync and editable by this person.
func currentBankFeedRun() (bankFeedRun, bool) {
	app := appstate.Default
	if browserstore.Locked() {
		bankFeedKeys.forget()
	}
	if app == nil || pendingEnvelopeRaw != "" || !hydrationSucceeded || tabSuperseded() ||
		browserstore.Locked() || syncApplyPaused || uistate.SampleActive() || !app.CanEdit() {
		return bankFeedRun{}, false
	}
	scope, ok := currentV2Scope()
	if !ok || sharedWorkspaceFresh(scope) || pushBlockedReason() != "" {
		return bankFeedRun{}, false
	}
	eng, ok := ensureV2Engine()
	if !ok {
		return bankFeedRun{}, false
	}
	owner, workspace := v2RemoteAddress(scope.WorkspaceID)
	sealOwner := owner
	if sealOwner == "" {
		sealOwner = scope.AccountID
	}
	return bankFeedRun{
		server:    bankFeedRPC{},
		ledger:    app,
		synced:    func(ctx context.Context) error { return syncedForBankFeed(ctx, eng) },
		workspace: backendrpc.BankWorkspace{Owner: owner, Workspace: workspace},
		sealOwner: sealOwner,
		saved:     saveDatasetNow,
		pushed:    func(ctx context.Context) error { return pushLocalChanges(ctx, eng) },
		backfills: &bankFeedBackfills,
		gaps:      &bankFeedGaps,
		keys:      &bankFeedKeys,
		scope:     scope,
		log:       app.Log(),
	}, true
}

// runBankFeedPass does one pass for the active workspace, when it can.
func runBankFeedPass() {
	app := appstate.Default
	run, ok := currentBankFeedRun()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), bankFeedPassLimit)
	defer cancel()
	out, err := run.run(ctx)
	if recordBankKeyState(app, out.Key) {
		app.Log().Info("bank inbox key checked", "held", out.Key == bankKeyFine)
		uistate.BumpDataRevision()
	}
	if len(out.Imports) > 0 {
		recordBankImports(app, out.Imports)
		uistate.BumpDataRevision()
		postBankImportNotice(out.Imports)
	}
	switch {
	case err == nil:
	case errors.Is(err, errBankFeedSyncUnhealthy):
		app.Log().Info("bank feed waits for sync", "err", err)
	case rpcprotocol.IsCode(err, "Unimplemented"):
		// An older server without the bank feed.
	default:
		app.Log().Warn("bank feed pass failed", "err", err)
	}
}

// errBankFeedSyncUnhealthy means the sync cycle before a bank feed pass did
// not finish cleanly, so no bank item is applied.
var errBankFeedSyncUnhealthy = errors.New("sync did not finish cleanly")

// syncedForBankFeed runs a sync cycle before bank items are applied. It
// brings the household's inbox key if another device made it, the bank rows
// other devices already imported and how far they applied each bank login.
// A device that has not synced must never make a key of its own, nor apply
// an item another device may have applied already.
func syncedForBankFeed(ctx context.Context, eng *syncengine.Engine) error {
	if err := eng.SyncOnce(ctx); err != nil {
		return fmt.Errorf("%w: %w", errBankFeedSyncUnhealthy, err)
	}
	if st := eng.Status(); st.Phase != syncstate.PhaseSynced {
		return fmt.Errorf("%w: %s", errBankFeedSyncUnhealthy, st.Phase)
	}
	return nil
}

// saveDatasetNow waits until the local dataset is saved, which also queues its
// changes for sync.
func saveDatasetNow(ctx context.Context) error {
	app := appstate.Default
	if app == nil {
		return appstate.ErrDurabilityUnavailable
	}
	done := make(chan error, 1)
	app.RequestDurable(func(r appstate.DurableResult) { done <- r.Err })
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// pushLocalChanges confirms that every change saved on this device is on the
// server: the save queues them for sync, a full sync cycle sends them, and the
// sync outbox must then be empty.
func pushLocalChanges(ctx context.Context, eng *syncengine.Engine) error {
	if err := saveDatasetNow(ctx); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	if reason := pushBlockedReason(); reason != "" {
		return fmt.Errorf("%w: %s", errBankImportNotPushed, reason)
	}
	if syncApplyPaused {
		// Saves made while sync is paused are not queued for it.
		return errBankImportNotPushed
	}
	if err := eng.SyncOnce(ctx); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	if st := eng.Status(); st.Phase != syncstate.PhaseSynced || st.Pending > 0 {
		return errBankImportNotPushed
	}
	return nil
}

// postBankImportNotice shows one toast for a pass that brought new bank rows:
// how many arrived and how many were sorted automatically, and, when some bank
// accounts are not linked yet, a link to Settings → Bank connections.
func postBankImportNotice(imports []appstate.BankImportResult) {
	n, ok := bankfeedview.Summarize(imports).Notice()
	if !ok {
		return
	}
	text := uistate.T(n.Text.Key, n.Text.Args...)
	if n.Unlinked.Empty() {
		uistate.PostTransient(text)
		return
	}
	text += " " + uistate.T(n.Unlinked.Key, n.Unlinked.Args...)
	uistate.PostTransientLink(text, uistate.T("bankfeed.noticeOpenSettings"), "/settings/cloud", screens.BankConnectionsCardID)
}
