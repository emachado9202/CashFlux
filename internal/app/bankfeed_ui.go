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
	unlinked []bankfeed.TellerAccount
	drift    []bankfeedview.DriftNote
	conns    []backendrpc.BankConnection
}

// bankRecentForLocked makes the cache belong to app, dropping another
// household's findings. The caller holds bankFeedRecent.mu.
func bankRecentForLocked(app *appstate.App) {
	if bankFeedRecent.app != app {
		bankFeedRecent.app = app
		bankFeedRecent.unlinked, bankFeedRecent.drift, bankFeedRecent.conns = nil, nil, nil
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

func (bankFeedUI) LastUnlinked() []bankfeed.TellerAccount {
	bankFeedRecent.mu.Lock()
	defer bankFeedRecent.mu.Unlock()
	bankRecentForLocked(appstate.Default)
	return append([]bankfeed.TellerAccount(nil), bankFeedRecent.unlinked...)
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

func (bankFeedUI) CreateAccount(acct bankfeed.TellerAccount, ownerMemberID string) (domain.Account, error) {
	return CreateAccountFromBank(acct, acct.EnrollmentID, acct.Institution.Name, ownerMemberID)
}

// rpcCode is the status code of a server error, or "".
func rpcCode(err error) string {
	var rpcErr *rpcprotocol.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code
	}
	return ""
}

// errBankConnectUnavailable means this version has no way to sign in to a
// bank yet.
var errBankConnectUnavailable = errors.New("connecting a bank isn't available yet")

// bankConnectAnswer is what the bank sign-in returned: the link to complete on
// the server, or that the person cancelled.
type bankConnectAnswer struct {
	Cancelled bool
	Link      backendrpc.CompleteBankLinkRequest
}

// openBankConnect runs the bank's sign-in for a session the server started
// (start) and returns what it answered. A repair names the login in
// repairEnrollmentID. It is the one place the bank provider's sign-in is
// launched; this version has none, so it reports errBankConnectUnavailable.
func openBankConnect(ctx context.Context, start backendrpc.StartBankLinkResponse, repairEnrollmentID string) (bankConnectAnswer, error) {
	return bankConnectAnswer{}, errBankConnectUnavailable
}

// Connect starts a bank connection (or the repair of repairEnrollmentID) on the
// server, runs the bank's sign-in through openBankConnect, then completes the
// link on the server and fetches the bank. done is called once.
func (bankFeedUI) Connect(repairEnrollmentID string, useLastConnections bool, done func(screens.BankConnectResult)) func() {
	ws, ok := bankWorkspace()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	go func() {
		defer cancel()
		if !ok {
			done(screens.BankConnectResult{Outcome: screens.BankConnectFailed})
			return
		}
		done(connectBank(ctx, ws, repairEnrollmentID, useLastConnections))
	}()
	return cancel
}

// connectBank is one connect or repair attempt.
func connectBank(ctx context.Context, ws backendrpc.BankWorkspace, repair string, useLast bool) screens.BankConnectResult {
	start, err := bankFeedRPC{}.StartLink(ctx, backendrpc.StartBankLinkRequest{BankWorkspace: ws,
		UseLastConnections: useLast, RepairEnrollmentID: repair})
	if err != nil {
		switch bankfeedview.RefusalFor(rpcCode(err)) {
		case bankfeedview.StartNeedsConfirm:
			return screens.BankConnectResult{Outcome: screens.BankConnectNeedsConfirm}
		case bankfeedview.StartAtLimit:
			return screens.BankConnectResult{Outcome: screens.BankConnectAtLimit}
		}
		logBankConnect("bank connection could not start", err)
		return screens.BankConnectResult{Outcome: screens.BankConnectFailed}
	}
	answer, err := openBankConnect(ctx, start, repair)
	switch {
	case errors.Is(err, errBankConnectUnavailable):
		return screens.BankConnectResult{Outcome: screens.BankConnectUnavailable}
	case ctx.Err() != nil || answer.Cancelled:
		return screens.BankConnectResult{Outcome: screens.BankConnectCancelled}
	case err != nil:
		logBankConnect("bank sign-in failed", err)
		return screens.BankConnectResult{Outcome: screens.BankConnectFailed}
	}
	req := answer.Link
	req.BankWorkspace = ws
	return completeBankLink(req)
}

func logBankConnect(msg string, err error) {
	if app := appstate.Default; app != nil {
		app.Log().Warn(msg, "err", err)
	}
}

// completeBankLink stores the new login on the server and fetches it. A call
// the network lost is tried again with the same answer: the server uses up the
// session only once it has it, and losing the answer would cost one of the
// server's limited bank connections.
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
		code := rpcCode(err)
		if code == "PermissionDenied" || code == "InvalidArgument" {
			// A retry after a reply the network lost finds the session used:
			// the login is stored if the server lists it.
			if attempt > 0 && bankLoginListed(req.BankWorkspace, req.EnrollmentID) {
				result.Outcome, err = screens.BankConnected, nil
			}
			break
		}
	}
	if err != nil {
		if app := appstate.Default; app != nil {
			app.Log().Warn("bank connection could not be completed", "enrollment", req.EnrollmentID, "err", err)
		}
	}
	if result.Outcome == screens.BankConnected {
		RefreshBankNow()
	}
	return result
}

// bankLoginListed reports whether the server lists the bank login.
func bankLoginListed(ws backendrpc.BankWorkspace, enrollmentID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := bankFeedRPC{}.Status(ctx, backendrpc.BankFeedStatusRequest{BankWorkspace: ws})
	if err != nil {
		return false
	}
	for _, c := range st.Connections {
		if c.EnrollmentID == enrollmentID {
			return true
		}
	}
	return false
}
