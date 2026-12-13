// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/bankfeedview"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/screens"
)

// The Teller Connect page and the channel it answers on (web/bank-connect.js).
const (
	bankConnectPage    = "./bank-connect.html"
	bankConnectChannel = "cashflux-bank-connect"
	// bankConnectWait is how long the app waits for the person to finish at
	// their bank before it gives up and closes the window.
	bankConnectWait = 15 * time.Minute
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

func (bankFeedUI) CheckNow(done func()) {
	go func() {
		refreshBank(backendrpc.RefreshBankNowRequest{})
		requestBankFeedSync()
		if done != nil {
			done()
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

// bankConnectSession is one attempt to connect or repair a bank through the
// Teller Connect page. Browser callbacks and the goroutines below run on the
// single wasm thread, and none blocks while holding the lock, so a callback
// never waits on a goroutine.
type bankConnectSession struct {
	id        string
	workspace backendrpc.BankWorkspace
	repair    string
	useLast   bool
	done      func(screens.BankConnectResult)

	mu       sync.Mutex
	channel  js.Value
	listener js.Func
	config   *backendrpc.StartBankLinkResponse
	ready    bool
	finished bool
	timer    *time.Timer
}

// Connect opens the Teller Connect page in a popup, straight from the click so
// the browser allows it, then asks the server for a one-time nonce and hands
// it to the page. When the page reports success the link is completed on the
// server and the bank fetched.
func (bankFeedUI) Connect(repairEnrollmentID string, useLastConnections bool, done func(screens.BankConnectResult)) func() {
	finishNow := func(outcome screens.BankConnectOutcome) func() {
		go done(screens.BankConnectResult{Outcome: outcome})
		return func() {}
	}
	ws, ok := bankWorkspace()
	window := js.Global().Get("window")
	channelCtor := js.Global().Get("BroadcastChannel")
	if !ok || !window.Truthy() || channelCtor.Type() != js.TypeFunction {
		return finishNow(screens.BankConnectFailed)
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return finishNow(screens.BankConnectFailed)
	}
	s := &bankConnectSession{id: base64.RawURLEncoding.EncodeToString(raw), workspace: ws,
		repair: repairEnrollmentID, useLast: useLastConnections, done: done}
	// Listen before the page can load, so its first message is not missed.
	s.channel = channelCtor.New(bankConnectChannel)
	s.listener = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			s.onMessage(args[0].Get("data"))
		}
		return nil
	})
	s.channel.Set("onmessage", s.listener)
	pageURL := js.Global().Get("URL").New(bankConnectPage, js.Global().Get("document").Get("baseURI"))
	pageURL.Set("hash", "s="+s.id)
	popup := window.Call("open", pageURL.Call("toString"), "cashflux-bank-connect", "popup,width=480,height=760")
	if !popup.Truthy() {
		s.finish(screens.BankConnectResult{Outcome: screens.BankConnectBlocked}, false)
		return func() {}
	}
	s.timer = time.AfterFunc(bankConnectWait, func() {
		s.finish(screens.BankConnectResult{Outcome: screens.BankConnectCancelled}, true)
	})
	go s.start()
	return func() { s.finish(screens.BankConnectResult{Outcome: screens.BankConnectCancelled}, true) }
}

// start asks the server for the nonce and hands it to the page once the page
// is listening.
func (s *bankConnectSession) start() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := bankFeedRPC{}.StartLink(ctx, backendrpc.StartBankLinkRequest{BankWorkspace: s.workspace,
		UseLastConnections: s.useLast, RepairEnrollmentID: s.repair})
	if err != nil {
		outcome := screens.BankConnectFailed
		switch bankfeedview.RefusalFor(rpcCode(err)) {
		case bankfeedview.StartNeedsConfirm:
			outcome = screens.BankConnectNeedsConfirm
		case bankfeedview.StartAtLimit:
			outcome = screens.BankConnectAtLimit
		default:
			if app := appstate.Default; app != nil {
				app.Log().Warn("bank connection could not start", "err", err)
			}
		}
		s.finish(screens.BankConnectResult{Outcome: outcome}, true)
		return
	}
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		return
	}
	s.config = &resp
	ready := s.ready
	s.mu.Unlock()
	if ready {
		s.sendConfig()
	}
}

// post sends a message for this session to the page.
func (s *bankConnectSession) post(fields map[string]any) {
	msg := js.Global().Get("Object").New()
	msg.Set("session", s.id)
	for k, v := range fields {
		msg.Set(k, v)
	}
	s.channel.Call("postMessage", msg)
}

func (s *bankConnectSession) sendConfig() {
	s.mu.Lock()
	cfg := s.config
	finished := s.finished
	s.mu.Unlock()
	if cfg == nil || finished {
		return
	}
	fields := map[string]any{"type": "config", "applicationId": cfg.ApplicationID, "environment": cfg.Environment, "nonce": cfg.Nonce}
	if s.repair != "" {
		fields["enrollmentId"] = s.repair
	}
	s.post(fields)
}

// onMessage handles the page's messages for this session. It never blocks:
// completing the link runs in a goroutine.
func (s *bankConnectSession) onMessage(data js.Value) {
	if data.Type() != js.TypeObject || jsString(data.Get("session")) != s.id {
		return
	}
	switch jsString(data.Get("type")) {
	case "ready":
		s.mu.Lock()
		s.ready = true
		s.mu.Unlock()
		s.sendConfig()
	case "cancel":
		s.finish(screens.BankConnectResult{Outcome: screens.BankConnectCancelled}, false)
	case "failure":
		s.finish(screens.BankConnectResult{Outcome: screens.BankConnectFailed}, false)
	case "success":
		req := backendrpc.CompleteBankLinkRequest{BankWorkspace: s.workspace,
			Nonce:        jsString(data.Get("nonce")),
			AccessToken:  jsString(data.Get("accessToken")),
			TellerUserID: jsString(data.Get("userId")),
			EnrollmentID: jsString(data.Get("enrollmentId")),
			Institution:  jsString(data.Get("institution")),
		}
		if sigs := data.Get("signatures"); sigs.Type() == js.TypeObject {
			for i := 0; i < sigs.Length(); i++ {
				req.Signatures = append(req.Signatures, jsString(sigs.Index(i)))
			}
		}
		s.mu.Lock()
		if s.finished {
			s.mu.Unlock()
			return
		}
		s.finished = true
		s.mu.Unlock()
		s.release(false)
		go s.complete(req)
	}
}

// complete stores the new login on the server and fetches it. A call the
// network lost is tried again with the same answer from Teller: the nonce is
// used up only once the server has it, and losing the answer would cost one of
// Teller's limited connections.
func (s *bankConnectSession) complete(req backendrpc.CompleteBankLinkRequest) {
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
			// A retry after a reply the network lost finds the nonce used:
			// the login is stored if the server lists it.
			if attempt > 0 && bankLoginListed(s.workspace, req.EnrollmentID) {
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
	s.done(result)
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

// finish ends the attempt once: it tells the page to close when asked, stops
// listening and reports the outcome.
func (s *bankConnectSession) finish(result screens.BankConnectResult, closePage bool) {
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		return
	}
	s.finished = true
	s.mu.Unlock()
	s.release(closePage)
	go s.done(result)
}

// release tells the page to close when asked and stops listening.
func (s *bankConnectSession) release(closePage bool) {
	if s.timer != nil {
		s.timer.Stop()
	}
	if closePage {
		s.post(map[string]any{"type": "close"})
	}
	s.channel.Set("onmessage", js.Null())
	s.channel.Call("close")
	s.listener.Release()
}
