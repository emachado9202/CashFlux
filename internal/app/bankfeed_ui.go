// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/bankfeedview"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/screens"
)

func init() {
	screens.BankFeed = bankFeedUI{}
}

// bankFeedUI is the Bank connections card's view of the bank feed
// (screens.BankFeedService).
type bankFeedUI struct{}

var _ screens.BankFeedService = bankFeedUI{}

// bankFeedRecent is what recent passes found that the card shows: bank
// accounts nobody linked yet and balances that differ from the bank's. It is
// kept in memory only; the card also derives unlinked accounts from the
// server's list, so a reload loses nothing it needs. It belongs to one open
// household (app): another household never sees it.
var bankFeedRecent struct {
	mu       sync.Mutex
	app      *appstate.App
	unlinked []bankfeed.BankAccountSnapshot
	drift    []bankfeedview.DriftNote
	conns    []backendrpc.BankConnection
	// keyNotHeld is whether the last pass found that this data does not hold
	// the inbox key the server registered.
	keyNotHeld bool
}

// bankRecentForLocked makes the cache belong to app, dropping another
// household's findings. The caller holds bankFeedRecent.mu.
func bankRecentForLocked(app *appstate.App) {
	if bankFeedRecent.app != app {
		bankFeedRecent.app = app
		bankFeedRecent.unlinked, bankFeedRecent.drift, bankFeedRecent.conns = nil, nil, nil
		bankFeedRecent.keyNotHeld = false
	}
}

// recordBankImports keeps what a pass's imports found for the card. It runs
// right after the pass, so the balance notes compare against the data the
// imports left.
func recordBankImports(app *appstate.App, imports []appstate.BankImportResult) {
	if app == nil || len(imports) == 0 {
		return
	}
	fresh := bankfeedview.DriftNotes(imports, app.Accounts(), app.Transactions())
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(app)
	bankFeedRecent.unlinked = bankfeedview.MergeUnlinked(bankFeedRecent.unlinked, imports)
	bankFeedRecent.drift = bankfeedview.MergeDrift(bankFeedRecent.drift, fresh, imports)
}

// recordBankKeyState keeps what a pass found out about the inbox key for the
// card and reports whether that changed.
func recordBankKeyState(app *appstate.App, state bankKeyState) bool {
	if state == bankKeyUnknown {
		return false
	}
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(app)
	was := bankFeedRecent.keyNotHeld
	bankFeedRecent.keyNotHeld = state == bankKeyNotHeld
	return was != bankFeedRecent.keyNotHeld
}

func (bankFeedUI) KeyNotHeld() bool {
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(appstate.Default)
	return bankFeedRecent.keyNotHeld
}

func (bankFeedUI) RecoveryCode(ctx context.Context) (string, error) {
	run, ok := currentBankFeedRun()
	if !ok {
		return "", errors.New("this workspace is not ready to sync")
	}
	code, err := run.recoveryCode(ctx)
	if err != nil {
		logBankConnect("bank recovery code could not be made", err)
	}
	return code, err
}

func (bankFeedUI) LastUnlinked() []bankfeed.BankAccountSnapshot {
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(appstate.Default)
	return append([]bankfeed.BankAccountSnapshot(nil), bankFeedRecent.unlinked...)
}

func (bankFeedUI) DriftNotes() []bankfeedview.DriftNote {
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(appstate.Default)
	return append([]bankfeedview.DriftNote(nil), bankFeedRecent.drift...)
}

// bankWorkspace addresses the active workspace on the server, when it syncs to
// one this person is signed in to.
func bankWorkspace() (backendrpc.BankWorkspace, bool) {
	scope, ok := currentV2Scope()
	if !ok {
		return backendrpc.BankWorkspace{}, false
	}
	owner, workspace := v2RemoteAddress(scope.WorkspaceID)
	return backendrpc.BankWorkspace{Owner: owner, Workspace: workspace}, true
}

func (bankFeedUI) Ready() bool {
	_, ok := bankWorkspace()
	return ok && appstate.Default != nil
}

func (bankFeedUI) Status(ctx context.Context) (backendrpc.BankFeedStatusResponse, error) {
	ws, ok := bankWorkspace()
	if !ok {
		return backendrpc.BankFeedStatusResponse{}, nil
	}
	st, err := bankFeedRPC{}.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: ws})
	if rpcprotocol.IsCode(err, "Unimplemented") {
		// An older server without the bank feed: the card stays hidden.
		return backendrpc.BankFeedStatusResponse{}, nil
	}
	if err == nil {
		bankFeedRecent.mu.Lock()
		bankRecentForLocked(appstate.Default)
		bankFeedRecent.conns = append([]backendrpc.BankConnection(nil), st.Connections...)
		bankFeedRecent.mu.Unlock()
	}
	return st, err
}

func (bankFeedUI) KnownConnections() []backendrpc.BankConnection {
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(appstate.Default)
	return append([]backendrpc.BankConnection(nil), bankFeedRecent.conns...)
}

func (bankFeedUI) CheckNow(done func(error)) {
	go func() {
		err := refreshBank(backendrpc.RefreshBankNowRequest{})
		requestBankFeedSync()
		if done != nil {
			done(err)
		}
	}()
}

func (bankFeedUI) Disconnect(ctx context.Context, enrollmentID string) error {
	ws, ok := bankWorkspace()
	if !ok {
		return errors.New("this workspace is not connected to a server")
	}
	_, err := bankFeedRPC{}.Disconnect(ctx, backendrpc.DisconnectBankRequest{BankWorkspace: ws, EnrollmentID: enrollmentID})
	if err == nil {
		if app := appstate.Default; app != nil {
			app.Log().Info("bank disconnected", "enrollment", enrollmentID)
		}
	}
	return err
}

func (bankFeedUI) LinkAccount(accountID string, link domain.BankLink) error {
	return LinkBankAccount(accountID, link)
}

func (bankFeedUI) CreateAccount(acct bankfeed.BankAccountSnapshot, institution, ownerMemberID string) (domain.Account, error) {
	return CreateAccountFromBank(acct, acct.EnrollmentID, institution, ownerMemberID)
}

// rpcCode is the status code of a server error, or "".
func rpcCode(err error) string {
	var rpcErr *rpcprotocol.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return ""
}

// rpcReason is the structured reason of a server error, or "".
func rpcReason(err error) string {
	var rpcErr *rpcprotocol.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Reason
	}
	return ""
}

// Connect opens the bank sign-in window straight from the click, so the
// browser allows it, then starts the connection (or the repair of
// repairEnrollmentID) on the server, runs Plaid Link in the window, completes
// the link on the server and fetches the bank. done is called once.
func (bankFeedUI) Connect(repairEnrollmentID string, useLastConnections bool, done func(screens.BankConnectResult)) func() {
	finishNow := func(outcome screens.BankConnectOutcome) func() {
		go done(screens.BankConnectResult{Outcome: outcome})
		return func() {}
	}
	ws, ok := bankWorkspace()
	if !ok {
		return finishNow(screens.BankConnectFailed)
	}
	w, err := openBankConnectWindow()
	switch {
	case errors.Is(err, errBankConnectBlocked):
		return finishNow(screens.BankConnectBlocked)
	case errors.Is(err, errBankConnectUnavailable):
		return finishNow(screens.BankConnectUnavailable)
	case err != nil:
		logBankConnect("bank sign-in window could not open", err)
		return finishNow(screens.BankConnectFailed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bankConnectWait)
	go func() {
		defer cancel()
		result := connectBank(ctx, ws, repairEnrollmentID, useLastConnections, w)
		done(result)
	}()
	return cancel
}

// connectBank is one connect or repair attempt in the window w, which it
// closes before it returns, whatever the outcome.
func connectBank(ctx context.Context, ws backendrpc.BankWorkspace, repair string, useLast bool, w *bankConnectWindow) screens.BankConnectResult {
	key, err := bankLinkKey(ctx, ws)
	if err != nil {
		w.close()
		if ctx.Err() != nil {
			return screens.BankConnectResult{Outcome: screens.BankConnectCancelled}
		}
		logBankConnect("bank connection could not start", err)
		if errors.Is(err, appstate.ErrBankInboxKeyNotHeld) || rpcprotocol.HasReason(err, backendrpc.BankErrKeyMismatch) {
			return screens.BankConnectResult{Outcome: screens.BankConnectKeyMismatch}
		}
		return screens.BankConnectResult{Outcome: screens.BankConnectFailed}
	}
	start, err := bankFeedRPC{}.StartLink(ctx, backendrpc.StartBankLinkRequest{BankWorkspace: ws,
		UseLastConnections: useLast, RepairEnrollmentID: repair, PublicKey: key})
	if err != nil {
		w.close()
		if ctx.Err() != nil {
			// Stop waiting, or the attempt timed out.
			return screens.BankConnectResult{Outcome: screens.BankConnectCancelled}
		}
		switch bankfeedview.RefusalFor(rpcCode(err), rpcReason(err)) {
		case bankfeedview.StartNeedsConfirm:
			return screens.BankConnectResult{Outcome: screens.BankConnectNeedsConfirm}
		case bankfeedview.StartAtLimit:
			return screens.BankConnectResult{Outcome: screens.BankConnectAtLimit}
		case bankfeedview.StartKeyMismatch:
			return screens.BankConnectResult{Outcome: screens.BankConnectKeyMismatch}
		}
		logBankConnect("bank connection could not start", err)
		return screens.BankConnectResult{Outcome: screens.BankConnectFailed}
	}
	answer, err := openBankConnect(ctx, w, start, repair != "")
	w.close()
	switch {
	case ctx.Err() != nil || answer.Cancelled:
		return screens.BankConnectResult{Outcome: screens.BankConnectCancelled}
	case err != nil:
		logBankConnect("bank sign-in failed", err)
		return screens.BankConnectResult{Outcome: screens.BankConnectFailed}
	}
	req := answer.Link
	req.BankWorkspace, req.PublicKey = ws, key
	return completeBankLink(req)
}

// bankLinkKey is the inbox public key to connect a bank to ws with.
func bankLinkKey(ctx context.Context, ws backendrpc.BankWorkspace) ([]byte, error) {
	run, ok := currentBankFeedRun()
	if !ok || run.workspace != ws {
		return nil, errors.New("this workspace is not ready to sync")
	}
	return run.linkKey(ctx)
}

func logBankConnect(msg string, err error) {
	if app := appstate.Default; app != nil {
		app.Log().Warn(msg, "err", err)
	}
}

// completeBankLink stores the new login on the server and fetches it. A call
// the network lost is tried again with the same session: the server answers a
// session it already completed with the login it made, so a lost answer never
// costs one of the server's limited bank connections.
func completeBankLink(req backendrpc.CompleteBankLinkRequest) screens.BankConnectResult {
	result := screens.BankConnectResult{Outcome: screens.BankConnectFailed, Institution: req.Institution}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*3) * time.Second)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		var resp backendrpc.CompleteBankLinkResponse
		resp, err = bankFeedRPC{}.CompleteLink(ctx, req)
		cancel()
		if err == nil {
			result.Outcome = screens.BankConnected
			if resp.Connection.Institution != "" {
				result.Institution = resp.Connection.Institution
			}
			break
		}
		if rpcReason(err) == backendrpc.BankErrKeyMismatch {
			result.Outcome = screens.BankConnectKeyMismatch
			break
		}
		if code := rpcCode(err); code == "PermissionDenied" || code == "InvalidArgument" || code == "NotFound" {
			break
		}
	}
	if err != nil {
		if app := appstate.Default; app != nil {
			app.Log().Warn("bank connection could not be completed", "err", err)
		}
	}
	if result.Outcome == screens.BankConnected {
		RefreshBankNow()
	}
	return result
}
