// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeedview"
	"github.com/monstercameron/CashFlux/internal/domain"
	uiw "github.com/monstercameron/CashFlux/internal/ui"
	"github.com/monstercameron/CashFlux/internal/ui/tw"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/css"
	. "github.com/monstercameron/GoWebComponents/v8/html/shorthand"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

type accountBankLinkRowProps struct {
	Account domain.Account
}

// accountBankLinkRow is the account editor's "Linked to Chase ··1234" line
// with "Unlink". Unlinking stops new bank transactions; the ones already
// imported stay. It is its own component so its click hook has a stable place.
func accountBankLinkRow(p accountBankLinkRowProps) ui.Node {
	a := p.Account
	var conns []backendrpc.BankConnection
	if BankFeed != nil {
		conns = BankFeed.KnownConnections()
	}
	label := phraseText(bankfeedview.LinkedLabel(a, conns))
	app := appstate.Default
	canEdit := app != nil && app.CanEdit()
	onUnlink := func() {
		uistate.ConfirmModalLabeled(uistate.T("bankfeed.unlinkConfirm", a.Name), uistate.T("bankfeed.unlink"), true, func(ok bool) {
			if !ok || appstate.Default == nil {
				return
			}
			if err := appstate.Default.UnlinkBankAccount(a.ID); err != nil {
				uistate.PostNotice(uistate.T("bankfeed.unlinkFailed"), true)
				return
			}
			uistate.BumpDataRevision()
			uistate.RequestPersist()
			uistate.PostNotice(uistate.T("bankfeed.unlinked", a.Name), false)
		})
	}
	return Div(css.Class("acct-bank-link", tw.Flex, tw.ItemsCenter, tw.Gap2, "flex-wrap"), Attr("data-testid", "acct-edit-bank-link"),
		Span(css.Class(tw.FontSM), label),
		uiw.ActionButton(uiw.ActionButtonProps{Label: uistate.T("bankfeed.unlink"), Class: "btn-sm", TestID: "acct-edit-bank-unlink",
			AriaLabel: uistate.T("bankfeed.unlinkAria", a.Name), Disabled: !canEdit, OnClick: onUnlink}),
	)
}
