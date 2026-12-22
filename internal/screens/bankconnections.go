// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/bankfeedview"
	"github.com/monstercameron/CashFlux/internal/domain"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/ui/tw"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/css"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

// BankConnectOutcome is how an attempt to connect or repair a bank ended.
type BankConnectOutcome int

// Connect outcomes.
const (
	// BankConnected means the bank login is stored on the server.
	BankConnected BankConnectOutcome = iota
	// BankConnectCancelled means the person left the bank sign-in.
	BankConnectCancelled
	// BankConnectBlocked means the browser blocked the sign-in window.
	BankConnectBlocked
	// BankConnectNeedsConfirm means few connections are left and the server
	// wants the person to confirm using one.
	BankConnectNeedsConfirm
	// BankConnectAtLimit means no connections are left.
	BankConnectAtLimit
	// BankConnectFailed is any other failure.
	BankConnectFailed
	// BankConnectUnavailable means this browser cannot open the bank sign-in.
	BankConnectUnavailable
	// BankConnectKeyMismatch means this device does not hold the bank key the
	// server registered, so no bank was connected.
	BankConnectKeyMismatch
)

// BankConnectResult is the end of a connect or repair attempt.
type BankConnectResult struct {
	Outcome     BankConnectOutcome
	Institution string
}

// BankFeedService is what the Bank connections card needs from the app: the
// server calls, the bank's sign-in and the account links. The app
// package injects it at boot (internal/app/bankfeed_ui.go), because the RPC
// session and the sync scope live there.
type BankFeedService interface {
	// Ready reports whether the active workspace syncs to a server this
	// person is signed in to; the card stays hidden otherwise.
	Ready() bool
	// Status reads the workspace's bank connections.
	Status(ctx context.Context) (backendrpc.BankFeedStatusResponse, error)
	// Connect runs the bank's sign-in for a new bank, or to repair the login
	// repairEnrollmentID. It is called from the click itself, in case the
	// sign-in needs a window the browser only allows then. done is called
	// once; the returned func stops waiting.
	Connect(repairEnrollmentID string, useLastConnections bool, done func(BankConnectResult)) (cancel func())
	// CheckNow asks the server to fetch every bank now and imports what it
	// brings; done is called with the server's answer.
	CheckNow(done func(error))
	// Disconnect removes a bank login.
	Disconnect(ctx context.Context, enrollmentID string) error
	// LinkAccount links an existing account to a bank account.
	LinkAccount(accountID string, link domain.BankLink) error
	// CreateAccount adds an account for a bank account and links it.
	// institution names the bank the account is held at.
	CreateAccount(acct bankfeed.BankAccountSnapshot, institution, ownerMemberID string) (domain.Account, error)
	// LastUnlinked are the bank accounts recent imports found unlinked.
	LastUnlinked() []bankfeed.BankAccountSnapshot
	// DriftNotes are the accounts whose balance differs from the bank's.
	DriftNotes() []bankfeedview.DriftNote
	// KnownConnections are the bank logins the server last listed, for naming
	// a linked account's bank; nil before the first answer.
	KnownConnections() []backendrpc.BankConnection
	// KeyNotHeld reports that the last check found this household's data does
	// not hold the key the server seals bank transactions to.
	KeyNotHeld() bool
	// RecoveryCode returns the code the server's operator needs to register
	// this household's key instead.
	RecoveryCode(ctx context.Context) (string, error)
}

// BankFeed is the injected bank feed service. Nil hides the card.
var BankFeed BankFeedService

// BankConnectionsCardID is the card's element id, the target of links to
// Settings → Bank connections.
const BankConnectionsCardID = "bank-connections"

// bankStatusPhase is where loading the card's status is.
type bankStatusPhase int

const (
	bankStatusLoading bankStatusPhase = iota
	bankStatusLoaded
)

// bankStatusState is the last status the server gave. Stale is set when a
// later read failed: the card keeps showing the last good answer with a note,
// and stays hidden when no read ever succeeded.
type bankStatusState struct {
	Phase  bankStatusPhase
	Status backendrpc.BankFeedStatusResponse
	Stale  bool
}

// phraseText translates a bankfeedview phrase.
func phraseText(p bankfeedview.Phrase) string {
	if p.Empty() {
		return ""
	}
	return uistate.T(p.Key, p.Args...)
}

// statusText is a connection's translated status line.
func statusText(line bankfeedview.StatusLine) string {
	if !line.Ago.Empty() {
		return uistate.T(line.Text.Key, phraseText(line.Ago))
	}
	return phraseText(line.Text)
}

// BankConnectionsCard is Settings → Cloud → Bank connections: the household's
// bank logins with their status, connecting, fixing, checking and
// disconnecting them, the bank accounts still waiting for an account, and
// calm notes where a balance differs from the bank's. It is hidden when the
// workspace is not synced to a server or the server has no bank feed.
func BankConnectionsCard() ui.Node {
	dataRev := uistate.UseDataRevision().Get()
	rev := ui.UseState(0)
	state := ui.UseState(bankStatusState{})
	busy := ui.UseState("")
	cancelRef := ui.UseRef((func())(nil))
	canStop := ui.UseState(false)
	recovery := ui.UseState("")
	bump := func() { rev.Update(func(n int) int { return n + 1 }) }
	svc := BankFeed
	ready := svc != nil && svc.Ready()

	ui.UseEffect(func() func() {
		if !ready {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		go func() {
			st, err := svc.Status(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				state.Update(func(prev bankStatusState) bankStatusState {
					prev.Stale = prev.Phase == bankStatusLoaded
					return prev
				})
				return
			}
			state.Set(bankStatusState{Phase: bankStatusLoaded, Status: st})
		}()
		return cancel
	}, ready, rev.Get(), dataRev)
	// Stop waiting for a sign-in window when the card goes away.
	ui.UseEffect(func() func() {
		return func() {
			if stop := cancelRef.Get(); stop != nil {
				stop()
			}
		}
	}, "bank-connect-cleanup")

	cur := state.Get()
	if !ready || cur.Phase != bankStatusLoaded || !cur.Status.Enabled {
		return Fragment()
	}

	app := appstate.Default
	canEdit := app != nil && app.CanEdit()
	st := cur.Status
	budget := bankfeedview.NewBudget(st.EnrollmentsUsed, st.EnrollmentsLimit)
	var accounts []domain.Account
	var members []domain.Member
	base := ""
	if app != nil {
		accounts, members, base = app.Accounts(), app.Members(), app.Settings().BaseCurrency
	}
	unlinked := bankfeedview.Unlinked(st.Connections, svc.LastUnlinked(), accounts)
	drift := svc.DriftNotes()
	working := busy.Get()

	var startConnect func(repair string, useLast bool)
	confirmLast := func(remaining int, repair string) {
		msg := uistate.T("bankfeed.lastConfirmMany", remaining)
		if remaining == 1 {
			msg = uistate.T("bankfeed.lastConfirmOne")
		}
		uistate.ConfirmModalLabeled(msg, uistate.T("bankfeed.lastConfirmAction"), false, func(ok bool) {
			if ok {
				startConnect(repair, true)
			}
		})
	}
	startConnect = func(repair string, useLast bool) {
		if busy.Get() != "" {
			return
		}
		busy.Set(uistate.T("bankfeed.waiting"))
		stop := svc.Connect(repair, useLast, func(r BankConnectResult) {
			cancelRef.Set(nil)
			canStop.Set(false)
			busy.Set("")
			switch r.Outcome {
			case BankConnected:
				if name := strings.TrimSpace(r.Institution); name != "" {
					uistate.PostTransient(uistate.T("bankfeed.connected", name))
				} else {
					uistate.PostTransient(uistate.T("bankfeed.connectedNoName"))
				}
			case BankConnectCancelled:
				uistate.PostTransient(uistate.T("bankfeed.cancelled"))
			case BankConnectBlocked:
				uistate.PostNotice(uistate.T("bankfeed.popupBlocked"), true)
			case BankConnectNeedsConfirm:
				// The server counted fewer connections left than this card did.
				confirmLast(bankfeedview.LowConnections, repair)
			case BankConnectAtLimit:
				uistate.PostNotice(uistate.T("bankfeed.atLimit"), true)
			case BankConnectUnavailable:
				uistate.PostNotice(uistate.T("bankfeed.connectUnavailable"), true)
			case BankConnectKeyMismatch:
				uistate.PostNotice(uistate.T("bankfeed.keyRefused"), true)
			default:
				uistate.PostNotice(uistate.T("bankfeed.failed"), true)
			}
			bump()
		})
		cancelRef.Set(stop)
		canStop.Set(true)
	}
	onConnect := func() {
		switch {
		case budget.Full:
			uistate.PostNotice(uistate.T("bankfeed.atLimit"), true)
		case budget.Low:
			confirmLast(budget.Remaining, "")
		default:
			startConnect("", false)
		}
	}
	onFix := func(enrollmentID string) { startConnect(enrollmentID, false) }
	onStopWaiting := func() {
		if stop := cancelRef.Get(); stop != nil {
			stop()
		}
	}
	onCheck := func() {
		if busy.Get() != "" {
			return
		}
		busy.Set(uistate.T("bankfeed.checking"))
		svc.CheckNow(func(err error) {
			busy.Set("")
			if err != nil {
				uistate.PostNotice(uistate.T("bankfeed.checkFailed"), true)
			} else {
				uistate.PostTransient(uistate.T("bankfeed.checkDone"))
			}
			bump()
		})
	}
	keyNotHeld := len(st.Connections) > 0 && svc.KeyNotHeld()
	onRecoveryCode := func() {
		if busy.Get() != "" {
			return
		}
		busy.Set(uistate.T("bankfeed.keyCodeWorking"))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			code, err := svc.RecoveryCode(ctx)
			busy.Set("")
			if err != nil {
				uistate.PostNotice(uistate.T("bankfeed.keyCodeFailed"), true)
				return
			}
			recovery.Set(code)
		}()
	}
	onDisconnect := func(c backendrpc.BankConnection) {
		name := strings.TrimSpace(c.Institution)
		if name == "" {
			name = uistate.T("bankfeed.thisBank")
		}
		uistate.ConfirmModalLabeled(uistate.T("bankfeed.disconnectConfirm", name), uistate.T("bankfeed.disconnect"), true, func(ok bool) {
			if !ok || busy.Get() != "" {
				return
			}
			busy.Set(uistate.T("bankfeed.disconnecting"))
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				err := svc.Disconnect(ctx, c.EnrollmentID)
				busy.Set("")
				if err != nil {
					uistate.PostNotice(uistate.T("bankfeed.disconnectFailed"), true)
				} else {
					uistate.PostTransient(uistate.T("bankfeed.disconnected", name))
				}
				bump()
			}()
		})
	}
	onLink := func(item bankfeedview.UnlinkedAccount, accountID string) {
		link := domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: item.EnrollmentID, ExternalAccountID: item.Account.AccountID}
		if err := svc.LinkAccount(accountID, link); err != nil {
			uistate.PostNotice(bankLinkError(err), true)
			return
		}
		uistate.PostTransient(uistate.T("bankfeed.linkedDone"))
		bump()
	}
	onCreate := func(item bankfeedview.UnlinkedAccount, owner string) {
		ac, err := svc.CreateAccount(item.Account, item.Institution, owner)
		if err != nil {
			uistate.PostNotice(bankLinkError(err), true)
			return
		}
		uistate.PostTransient(uistate.T("bankfeed.createdDone", ac.Name))
		bump()
	}

	var counter ui.Node
	if c := budget.Counter(); !c.Empty() {
		tone := uiw.PillNeutral
		if budget.Low || budget.Full {
			tone = uiw.PillAttention
		}
		counter = uiw.Pill(uiw.PillProps{Label: phraseText(c), Tone: tone, TestID: "bank-connections-used"})
	}
	var warning ui.Node
	if w := budget.Warning(); !w.Empty() {
		warning = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Body: Span(phraseText(w)), TestID: "bank-connections-warning"})
	}
	now := time.Now()

	return Div(Attr("id", BankConnectionsCardID), uiw.Card(uiw.CardProps{
		TestID: "bank-connections-card",
		Header: Div(css.Class("card-head"),
			H3(css.Class(tw.FontLG, tw.FontSemibold), uistate.T("bankfeed.title")),
			counter,
		),
		Body: Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3),
			P(css.Class(tw.FontMD), uistate.T("bankfeed.intro")),
			If(cur.Stale, uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveStatus, Body: Span(uistate.T("bankfeed.loadFailed"))})),
			If(working != "", Div(css.Class(tw.Flex, tw.ItemsCenter, tw.Gap2, "flex-wrap"),
				P(css.Class(tw.FontSM, tw.TextDim), Attr("role", "status"), Attr("data-testid", "bank-connections-busy"), working),
				If(canStop.Get(), uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.stopWaiting"), Class: "btn-sm", TestID: "bank-connect-stop", OnClick: onStopWaiting})),
			)),
			If(keyNotHeld, bankKeyCallout(recovery.Get(), canEdit, working != "", onRecoveryCode)),
			warning,
			If(!canEdit, P(css.Class(tw.FontSM, tw.TextDim), uistate.T("bankfeed.readOnly"))),
			IfElse(len(st.Connections) == 0,
				P(css.Class(tw.FontSM, tw.TextDim), Attr("data-testid", "bank-connections-empty"), uistate.T("bankfeed.noConnections")),
				Div(css.Class("setting-rows"), Attr("data-testid", "bank-connections-list"), MapKeyed(st.Connections, func(c backendrpc.BankConnection) any { return c.EnrollmentID }, func(c backendrpc.BankConnection) ui.Node {
					return ui.CreateElement(bankConnectionRow, bankConnectionRowProps{Conn: c, Line: bankfeedview.Status(c, now), CanEdit: canEdit, CanFix: !keyNotHeld, Busy: working != "", OnFix: onFix, OnDisconnect: onDisconnect})
				})),
			),
			Div(css.Class(tw.Flex, tw.Gap2, "flex-wrap"),
				uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.connect"), Kind: uiw.ActionPrimary, TestID: "bank-connect", Disabled: !canEdit || keyNotHeld || working != "" || budget.Full, OnClick: onConnect}),
				If(len(st.Connections) > 0, uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.checkNow"), TestID: "bank-check-now", Disabled: !canEdit || working != "", OnClick: onCheck})),
			),
			If(len(unlinked) > 0, Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "bank-unlinked"),
				H4(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("bankfeed.unlinkedTitle")),
				P(css.Class(tw.FontSM, tw.TextDim), uistate.T("bankfeed.unlinkedIntro")),
				Div(css.Class("setting-rows"), MapKeyed(unlinked, func(u bankfeedview.UnlinkedAccount) any { return u.Account.AccountID }, func(u bankfeedview.UnlinkedAccount) ui.Node {
					return ui.CreateElement(bankUnlinkedRow, bankUnlinkedRowProps{Item: u, Candidates: bankfeedview.LinkCandidates(u.Account, accounts, base),
						Members: members, CanEdit: canEdit, OnLink: onLink, OnCreate: onCreate})
				})),
			)),
			If(len(drift) > 0, Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1), Attr("data-testid", "bank-drift"),
				H4(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("bankfeed.driftTitle")),
				Ul(css.Class(tw.Flex, tw.FlexCol, tw.Gap1), MapKeyed(drift, func(n bankfeedview.DriftNote) any { return n.AccountID }, func(n bankfeedview.DriftNote) ui.Node {
					return Li(css.Class(tw.FontSM), phraseText(n.Text(fmtMoney)))
				})),
				P(css.Class(tw.FontXS, tw.TextDim), uistate.T("bankfeed.driftIntro")),
			)),
		),
	}))
}

// bankKeyCallout says why bank transactions stopped when this data does not hold
// the key they are sealed to, and how to get them back: a newer backup, or the
// recovery code for whoever runs the server.
func bankKeyCallout(code string, canEdit, busy bool, onCode func()) ui.Node {
	body := Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2),
		P(uistate.T("bankfeed.keyNotHeldBody")),
		P(uistate.T("bankfeed.keyNotHeldBackup")),
		P(uistate.T("bankfeed.keyNotHeldReset")),
		If(code != "", Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
			P(uistate.T("bankfeed.keyCodeIntro")),
			Code(css.Class(tw.FontMono), Style(map[string]string{"overflow-wrap": "anywhere"}), Attr("data-testid", "bank-key-code"), code),
		)),
	)
	action := uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.keyCodeShow"), Class: "btn-sm", TestID: "bank-key-code-show",
		Disabled: !canEdit || busy, OnClick: onCode})
	if code != "" {
		action = uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.keyCodeCopy"), Class: "btn-sm", TestID: "bank-key-code-copy",
			OnClick: func() { copyToClipboard(code, "") }})
	}
	return uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveStatus, Title: uistate.T("bankfeed.keyNotHeldTitle"),
		Body: body, Action: action, TestID: "bank-key-not-held"})
}

// bankLinkError is the plain message for a refused link or new account.
func bankLinkError(err error) string {
	switch {
	case errors.Is(err, appstate.ErrBankAccountLinked):
		return uistate.T("bankfeed.alreadyLinked")
	case errors.Is(err, appstate.ErrBankInvestmentAccount):
		return uistate.T("bankfeed.investmentUnsupported")
	case errors.Is(err, appstate.ErrBankAccountType):
		return uistate.T("bankfeed.unsupportedType")
	default:
		return uistate.T("bankfeed.linkFailed")
	}
}

type bankConnectionRowProps struct {
	Conn    backendrpc.BankConnection
	Line    bankfeedview.StatusLine
	CanEdit bool
	// CanFix is false while a repair would be refused, because this data does
	// not hold the bank key.
	CanFix       bool
	Busy         bool
	OnFix        func(enrollmentID string)
	OnDisconnect func(backendrpc.BankConnection)
}

// bankConnectionRow is one bank login: its name, status line and accounts,
// with "Fix it" when the bank needs the person and "Disconnect".
func bankConnectionRow(p bankConnectionRowProps) ui.Node {
	name := strings.TrimSpace(p.Conn.Institution)
	if name == "" {
		name = uistate.T("bankfeed.unnamedBank")
	}
	labels := make([]string, 0, len(p.Conn.Accounts))
	for _, b := range p.Conn.Accounts {
		labels = append(labels, phraseText(bankfeedview.BankAccountLabel(bankfeedview.BankAccountFor(b, p.Conn))))
	}
	var meta ui.Node
	if len(labels) > 0 {
		meta = Span(css.Class(tw.FontXS, tw.TextDim), Attr("data-testid", "bank-connection-accounts"), strings.Join(labels, " · "))
	}
	var actions []any
	if p.Line.CanRepair {
		actions = append(actions, uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.fixIt"), Kind: uiw.ActionPrimary, Class: "btn-sm",
			TestID: "bank-fix-" + p.Conn.EnrollmentID, AriaLabel: uistate.T("bankfeed.fixItAria", name), Disabled: !p.CanEdit || !p.CanFix || p.Busy,
			OnClick: func() { p.OnFix(p.Conn.EnrollmentID) }}))
	}
	if p.Line.Kind != bankfeedview.StatusRemoved {
		actions = append(actions, uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.disconnect"), Kind: uiw.ActionDanger, Class: "btn-sm",
			TestID: "bank-disconnect-" + p.Conn.EnrollmentID, AriaLabel: uistate.T("bankfeed.disconnectAria", name), Disabled: !p.CanEdit || p.Busy,
			OnClick: func() { p.OnDisconnect(p.Conn) }}))
	}
	var action ui.Node
	if len(actions) > 0 {
		action = Div(append([]any{css.Class(tw.Flex, tw.Gap2, "flex-wrap")}, actions...)...)
	}
	return uiw.SettingRow(uiw.SettingRowProps{Title: name, Description: statusText(p.Line), Meta: meta, Action: action,
		TestID: "bank-connection-" + p.Conn.EnrollmentID})
}

type bankUnlinkedRowProps struct {
	Item       bankfeedview.UnlinkedAccount
	Candidates []domain.Account
	Members    []domain.Member
	CanEdit    bool
	OnLink     func(item bankfeedview.UnlinkedAccount, accountID string)
	OnCreate   func(item bankfeedview.UnlinkedAccount, owner string)
}

// bankUnlinkedRow is one bank account waiting for an account: link it to an
// existing account of the same currency, or add it as a new one.
func bankUnlinkedRow(p bankUnlinkedRowProps) ui.Node {
	choice := ui.UseState("")
	owner := ui.UseState(domain.GroupOwnerID)
	label := phraseText(bankfeedview.BankAccountLabel(p.Item.Account))
	title := label
	if p.Item.Institution != "" {
		title = p.Item.Institution + " · " + label
	}
	options := []uiw.SelectOption{{Value: "", Label: uistate.T("bankfeed.linkPick")}}
	for _, a := range p.Candidates {
		options = append(options, uiw.SelectOption{Value: a.ID, Label: a.Name})
	}
	selected := choice.Get()
	valid := false
	for _, a := range p.Candidates {
		if a.ID == selected {
			valid = true
		}
	}
	linkLabel := uistate.T("bankfeed.linkTo")
	var linkControls ui.Node
	if len(p.Candidates) > 0 {
		linkControls = Div(css.Class(tw.Flex, tw.ItemsCenter, tw.Gap2, "flex-wrap"),
			uiw.SelectInput(uiw.SelectInputProps{Options: options, Selected: selected, OnChange: func(v string) { choice.Set(v) },
				AriaLabel: uistate.T("bankfeed.linkToAria", title), TestID: "bank-link-pick-" + p.Item.Account.AccountID}),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.linkButton"), Class: "btn-sm", TestID: "bank-link-" + p.Item.Account.AccountID,
				AriaLabel: uistate.T("bankfeed.linkToAria", title), Disabled: !p.CanEdit || !valid,
				OnClick: func() { p.OnLink(p.Item, choice.Get()) }}),
		)
	} else {
		linkControls = Span(css.Class(tw.FontXS, tw.TextDim), uistate.T("bankfeed.noCandidates", strings.ToUpper(p.Item.Account.Currency())))
	}
	if reason, unsupported := bankfeedview.Unsupported(p.Item.Account); unsupported {
		return Div(css.Class("bank-unlinked-row", tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "bank-unlinked-"+p.Item.Account.AccountID),
			Div(css.Class(tw.FontMD, tw.FontSemibold), title),
			Span(css.Class(tw.FontSM, tw.TextDim), Attr("data-testid", "bank-unsupported-"+p.Item.Account.AccountID), phraseText(reason)),
		)
	}
	return Div(css.Class("bank-unlinked-row", tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "bank-unlinked-"+p.Item.Account.AccountID),
		Div(css.Class(tw.FontMD, tw.FontSemibold), title),
		Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
			Span(css.Class(tw.FontSM), linkLabel),
			linkControls,
		),
		Div(css.Class(tw.Flex, tw.ItemsCenter, tw.Gap2, "flex-wrap"),
			uiw.SelectInput(uiw.SelectInputProps{Options: ownerSelectOptions(p.Members, owner.Get()), Selected: owner.Get(),
				OnChange: func(v string) { owner.Set(v) }, AriaLabel: uistate.T("bankfeed.ownerAria", title), TestID: "bank-owner-" + p.Item.Account.AccountID}),
			uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.addNew"), Class: "btn-sm", TestID: "bank-create-" + p.Item.Account.AccountID,
				AriaLabel: uistate.T("bankfeed.addNewAria", title), Disabled: !p.CanEdit,
				OnClick: func() { p.OnCreate(p.Item, owner.Get()) }}),
		),
	)
}
