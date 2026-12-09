// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/prefs"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/ui/tw"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/css"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/state"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// JoinScreen is the /join page an invitee opens from an invite link. It
// walks through account, passcode and acceptance, then waits for the owner's
// device to finish adding them, and opens the shared workspace.
func JoinScreen() uic.Node {
	prefsAtom := uistate.UsePrefs()
	current := uic.UseState(joinState{Phase: joinChecking})
	rev := uic.UseState(0)
	bump := func() { rev.Update(func(n int) int { return n + 1 }) }

	uic.UseEffect(func() func() {
		if !joinStorageReady() {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		go func() {
			next := advanceJoin(ctx)
			if ctx.Err() != nil {
				return
			}
			if next.Phase == joinConnect {
				next.Message = connectForJoin(prefsAtom)
			} else {
				endJoinConnect(next.Phase)
			}
			current.Set(next)
		}()
		return cancel
	}, rev.Get())

	phase := current.Get().Phase
	uic.UseEffect(func() func() {
		var delay time.Duration
		switch phase {
		case joinWaiting:
			delay = 5 * time.Second
		case joinConnect, joinFailed, joinPasscode:
			// Setting a passcode finishes asynchronously (its done callback
			// does not report completion), so keep checking.
			delay = 3 * time.Second
		default:
			return nil
		}
		t := time.AfterFunc(delay, bump)
		return func() { t.Stop() }
	}, phase, rev.Get())

	st := current.Get()
	p := st.Pending
	owner := ownerDisplayName(p.OwnerUsername, p.OwnerUserID)
	var body uic.Node
	switch phase {
	case joinChecking, joinAccepting:
		body = P(css.Class(tw.FontMD, tw.TextDim), Attr("role", "status"), uistate.T("join.checking"))
	case joinNone:
		body = P(css.Class(tw.FontMD), uistate.T("join.noInvite"))
	case joinBad, joinGone:
		body = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutDanger, Live: uiw.CalloutLiveAlert, Title: uistate.T("join.cannotUse"), Body: Span(st.Message)})
	case joinFailed:
		body = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveStatus, Body: Span(st.Message),
			Action: uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("cloud1.retry"), TestID: "join-retry", OnClick: bump})})
	case joinAccount:
		body = uic.CreateElement(joinAccountForm, joinAccountFormProps{Pending: p, Prefs: prefsAtom})
	case joinPasscode:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3),
			P(css.Class(tw.FontMD), uistate.T("join.passcodeIntro")),
			uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("join.setPasscode"), TestID: "join-set-passcode", Kind: cloudActionPrimary,
				OnClick: func() { showAppLockSetup(bump) }}),
		)
	case joinConnect:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap3),
			P(css.Class(tw.FontMD, tw.TextDim), Attr("role", "status"), uistate.T("join.connecting")),
			If(st.Message != "", uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveStatus, Body: Span(Attr("data-testid", "join-connect-message"), st.Message),
				Action: uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("join.reload"), TestID: "join-reload", OnClick: reloadJoinPage})})),
		)
	case joinOwnInvite:
		body = P(css.Class(tw.FontMD), uistate.T("join.ownInvite"))
	case joinOtherServer:
		current := backendHost(prefsAtom.Get().Normalize().ServerURL)
		body = uiw.Callout(uiw.CalloutProps{Tone: uiw.CalloutWarn, Live: uiw.CalloutLiveAlert, Title: uistate.T("join.otherServerTitle"),
			Body: Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "join-other-server"),
				P(css.Class(tw.FontMD), uistate.T("join.otherServer", backendHost(p.ServerURL), current, backendHost(p.ServerURL))),
				Div(css.Class(tw.Flex, tw.Gap2, "flex-wrap"),
					uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("join.otherServerUse", backendHost(p.ServerURL)), TestID: "join-other-server-use", Kind: cloudActionPrimary,
						OnClick: func() { go joinDecision(confirmJoinServer, bump) }}),
					uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("join.otherServerCancel"), TestID: "join-other-server-cancel",
						OnClick: func() { go joinDecision(cancelJoin, bump) }}),
				),
			)})
	case joinWaiting:
		body = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "join-waiting"),
			P(css.Class(tw.FontMD), Attr("role", "status"), uistate.T("join.waiting", owner)),
			P(css.Class(tw.FontSM, tw.TextDim), uistate.T("join.waitingHint")),
		)
	case joinDone:
		body = P(css.Class(tw.FontMD), Attr("role", "status"), Attr("data-testid", "join-done"), uistate.T("join.done"))
	}

	var headline uic.Node
	if p.Verified && owner != "" {
		headline = Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap1),
			H2(css.Class(tw.FontXL, tw.FontSemibold), Attr("data-testid", "join-headline"), uistate.T("join.invitedBy", owner)),
			P(css.Class(tw.FontSM, tw.TextDim), uistate.T("join.server", backendHost(p.ServerURL))),
			If(p.OwnerFingerprint() != "", P(css.Class(tw.FontXS, tw.TextDim), Attr("data-testid", "join-owner-code"), uistate.T("join.ownerCode", p.OwnerFingerprint()))),
		)
	}
	return Div(css.Class("join-page", tw.Flex, tw.FlexCol, tw.Gap4), Attr("data-testid", "join-page"), Attr("data-join-phase", string(phase)),
		uiw.Card(uiw.CardProps{
			Header: Div(css.Class("card-head"), H1(css.Class(tw.FontLG, tw.FontSemibold), uistate.T("join.title"))),
			Body:   Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap4), headline, body),
		}),
	)
}

// joinDecision records a choice on the join page (it waits for the
// encrypted write, so it runs on a goroutine) and refreshes the page.
func joinDecision(record func() error, refresh func()) {
	if err := record(); err != nil {
		uistate.PostNotice(customSyncErrorMessage(err, uistate.T("join.saveFailed")), true)
	}
	refresh()
}

// joinConnectChecks counts this page's connect checks; it restarts when
// the flow leaves the connect step.
var joinConnectChecks int

// joinReloadsKey counts the reloads the connect step made to pick up a newer
// saved household.
const joinReloadsKey = "cashflux:join:reloads"

// connectForJoin runs one connect check (see nextJoinConnect): it turns sync
// on, or reloads a page whose household is out of date, and returns the
// plain-English message to show ("" for none).
func connectForJoin(atom state.Atom[prefs.Prefs]) string {
	p := atom.Get().Normalize()
	plan := nextJoinConnect(joinConnectFacts{
		SyncOn:  !p.BackendDisabled && strings.TrimSpace(p.ServerURL) != "" && effectiveServerToken(p) != "",
		Stale:   tabSuperseded(),
		Reloads: joinReloads(),
		Checks:  joinConnectChecks,
	})
	joinConnectChecks++
	switch plan.Action {
	case joinConnectReload:
		sharingLog().Info("this page's household is out of date; reloading to turn sync on for joining")
		setJoinReloadsThen(joinReloads()+1, reloadPage)
	case joinConnectEnable:
		enableSyncForJoin(atom, p)
	case joinConnectWait:
		// Sync is on but not connected, or the account is not confirmed yet:
		// nudge it now and every few checks after.
		if (joinConnectChecks-1)%3 == 0 && (!backendConnectionActive(p) || signedInUserID() == "") {
			restartBackendSync()
		}
	}
	if plan.Message == "" {
		return ""
	}
	return uistate.T(plan.Message)
}

// endJoinConnect forgets the connect step's counters once the flow has
// moved past it.
func endJoinConnect(phase joinPhase) {
	if phase == joinChecking || phase == joinAccepting {
		return
	}
	joinConnectChecks = 0
	if joinReloads() != 0 {
		setJoinReloads(0)
	}
}

func joinReloads() int {
	n, _ := strconv.Atoi(browserstore.GetString(joinReloadsKey))
	return n
}

// setJoinReloads keeps the count in browserstore, which survives the reloads
// it counts. It is a plain counter, nothing personal (stored unencrypted, so
// it reads the same while the device is locked), and it is cleared as soon
// as the flow leaves the connect step.
func setJoinReloads(n int) {
	if n == 0 {
		browserstore.Remove(joinReloadsKey)
		return
	}
	browserstore.Set(joinReloadsKey, strconv.Itoa(n))
}

// setJoinReloadsThen saves the count and runs then only once the save is
// durable, so a reload can never outrun the count that bounds it. If the
// save fails, then does not run: no reload happens, and the next connect
// check tries again.
func setJoinReloadsThen(n int, then func()) {
	browserstore.SetDurable(joinReloadsKey, strconv.Itoa(n), func(err error) {
		if err != nil {
			sharingLog().Warn("could not save the join reload count; not reloading", "err", err)
			return
		}
		then()
	})
}

// reloadJoinPage is the person's own "reload" on the connect step: it
// starts the bounded automatic reloads over.
func reloadJoinPage() {
	setJoinReloads(0)
	reloadPage()
}

// enableSyncForJoin turns sync on for the invitee. A failed attempt is
// logged and tried again on the next check.
func enableSyncForJoin(atom state.Atom[prefs.Prefs], p prefs.Prefs) {
	if !p.BackendDisabled {
		restartBackendSync()
		return
	}
	p.BackendDisabled = false
	cloudCommitPreferences(atom, p, func(err error) {
		if err != nil {
			sharingLog().Warn("sync could not be turned on for joining; will try again", "err", err)
			return
		}
		restartBackendSync()
	})
}

type joinAccountFormProps struct {
	Pending sharedws.PendingJoin
	Prefs   state.Atom[prefs.Prefs]
}

// joinAccountForm creates the invitee's account (admitted by the invite even
// when sign-ups are closed) or signs an existing account in.
func joinAccountForm(props joinAccountFormProps) uic.Node {
	mode := uic.UseState("register")
	username := uic.UseState("")
	password := uic.UseState("")
	busy := uic.UseState(false)
	errText := uic.UseState("")
	recovery := uic.UseState("")
	pending := uic.UseState(backendrpc.TokenPairResponse{})

	onUser := uic.UseEvent(func(v string) { username.Set(v) })
	onPass := uic.UseEvent(func(v string) { password.Set(v) })
	finish := func(pair backendrpc.TokenPairResponse) {
		busy.Set(true)
		persistAuthSessionThen(props.Prefs, props.Pending.ServerURL, pair, true, func(err error) {
			busy.Set(false)
			if err != nil {
				errText.Set(uistate.T("bv6d1.signInSaveFailedRetry"))
			}
		})
	}
	onSubmit := uic.UseEvent(Prevent(func() {
		if busy.Get() {
			return
		}
		u := normalizeUsername(username.Get())
		pw := password.Get()
		registering := mode.Get() == "register"
		if registering {
			if err := validateRegisterCredentials(u, pw); err != nil {
				errText.Set(joinCredentialMessage(err))
				return
			}
		} else if err := validateLoginCredentials(u, pw); err != nil {
			errText.Set(joinCredentialMessage(err))
			return
		}
		errText.Set("")
		busy.Set(true)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var pair backendrpc.TokenPairResponse
			var err error
			if registering {
				pair, err = registerWithInvite(ctx, props.Pending, u, pw)
			} else {
				pair, err = loginForJoin(ctx, props.Pending, u, pw)
			}
			busy.Set(false)
			if err != nil {
				fallback := uistate.T("authCards.loginFailed")
				if registering {
					fallback = uistate.T("authCards.registerFailed")
				}
				errText.Set(customSyncErrorMessage(err, fallback))
				return
			}
			password.Set("")
			if code := strings.TrimSpace(pair.RecoveryCode); code != "" {
				pending.Set(pair)
				recovery.Set(code)
				return
			}
			finish(pair)
		}()
	}))

	if code := recovery.Get(); code != "" {
		return Div(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "join-recovery"),
			Span(css.Class(tw.FontSM, tw.FontSemibold), uistate.T("authCards.recoveryTitle")),
			P(css.Class(tw.FontXS, tw.TextDim), uistate.T("authCards.recoveryIntro")),
			Div(css.Class("set-input", tw.FontLG), Attr("data-testid", "join-recovery-code"), Text(code)),
			uic.CreateElement(cloudAction, cloudActionProps{Label: uistate.T("authCards.recoveryDismiss"), TestID: "join-recovery-continue", Kind: cloudActionPrimary, Disabled: busy.Get(),
				OnClick: func() {
					pair := pending.Get()
					recovery.Set("")
					finish(pair)
				}}),
		)
	}
	registering := mode.Get() == "register"
	submitLabel := uistate.T("join.createAccount")
	if !registering {
		submitLabel = uistate.T("join.signIn")
	}
	if busy.Get() {
		submitLabel = uistate.T("join.working")
	}
	return Form(css.Class(tw.Flex, tw.FlexCol, tw.Gap2), Attr("data-testid", "join-account-form"), OnSubmit(onSubmit),
		P(css.Class(tw.FontMD), uistate.T("join.accountIntro")),
		uiw.Segmented(uiw.SegmentedProps{
			Label:    uistate.T("join.accountChoice"),
			Selected: mode.Get(),
			OnSelect: func(v string) { mode.Set(v); errText.Set("") },
			Options: []uiw.SegOption{
				{Value: "register", Label: uistate.T("join.modeNew"), TestID: "join-mode-new"},
				{Value: "login", Label: uistate.T("join.modeExisting"), TestID: "join-mode-existing"},
			},
		}),
		Input(css.Class("set-input"), Type("text"), Attr("autocomplete", "username"), Attr("aria-label", uistate.T("authCards.usernameLabel")),
			Attr("data-testid", "join-username"), Placeholder(uistate.T("authCards.usernamePlaceholder")), OnInput(onUser), uiw.FieldValue(username.Get())),
		Input(css.Class("set-input"), Type("password"), Attr("autocomplete", IfElseValue(registering, "new-password", "current-password")),
			Attr("aria-label", uistate.T("authCards.passwordLabel")), Attr("data-testid", "join-password"),
			Placeholder(IfElseValue(registering, uistate.T("authCards.passwordPlaceholderRegister"), uistate.T("authCards.passwordPlaceholderLogin"))),
			OnInput(onPass), uiw.FieldValue(password.Get())),
		If(errText.Get() != "", P(css.Class(tw.FontSM), Attr("role", "alert"), Attr("data-testid", "join-error"), errText.Get())),
		Button(css.Class("btn btn-primary"), Type("submit"), Attr("data-testid", "join-submit"), DisabledIf(busy.Get()), submitLabel),
	)
}

func joinCredentialMessage(err error) string {
	switch err {
	case ErrUsernameRequired:
		return uistate.T("authCards.usernameRequired")
	case ErrPasswordRequired:
		return uistate.T("authCards.passwordRequired")
	case ErrPasswordTooShort:
		return uistate.T("authCards.passwordTooShort", authMinPasswordLength)
	default:
		return uistate.T("authCards.registerFailed")
	}
}
