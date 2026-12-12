// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"sort"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// debtConvertHeldKey remembers which debts were last reported as left alone, so the
// notice about them is shown once rather than on every start.
const debtConvertHeldKey = "cashflux:debtConvertHeld"

// convertOldDebts moves every debt still kept under the older positive-owed
// convention to the one new debts use (appstate.ConvertPositiveOwedDebts), once the
// household is loaded and unlocked. It runs before the undo baseline, so the change
// is not something Undo walks back, and it goes through the change journal, so the
// other devices receive it like any edit. Debts it converts are named in a notice;
// one it had to leave alone is named once, in the same notice.
func convertOldDebts() {
	app := appstate.Default
	if app == nil || pendingEnvelopeRaw != "" || !hydrationSucceeded || tabSuperseded() {
		return
	}
	report, err := app.ConvertPositiveOwedDebts()
	if err != nil {
		app.Log().Error("convert debts to the negative-owed convention", "err", err)
		return
	}
	var notices []string
	if len(report.Converted) > 0 {
		names := make([]string, len(report.Converted))
		for i, ac := range report.Converted {
			names[i] = ac.Name
		}
		app.Log().Info("converted debts to the negative-owed convention", "accounts", len(names))
		uistate.BumpDataRevision()
		uistate.RequestPersist()
		notices = append(notices, uistate.T("debtConvert.done", strings.Join(names, ", ")))
	}
	held := make([]string, 0, len(report.Held))
	names := make([]string, 0, len(report.Held))
	for _, h := range report.Held {
		held = append(held, h.Account.ID)
		names = append(names, h.Account.Name)
		app.Log().Warn("left a debt under the positive-owed convention", "account", h.Account.ID, "rows", len(h.Rows), "reason", h.Rows[0].Reason)
	}
	sort.Strings(held)
	if key := strings.Join(held, ","); key != browserstore.GetString(debtConvertHeldKey) {
		browserstore.Set(debtConvertHeldKey, key)
		if len(names) > 0 {
			notices = append(notices, uistate.T("debtConvert.held", strings.Join(names, ", ")))
		}
	}
	if len(notices) > 0 {
		postDebtNotice(strings.Join(notices, " "))
	}
}

// postDebtNotice shows text once the toast surface is on the page. The conversion runs
// before the first render, where PostNotice is a no-op, so the post waits, and it waits
// past the upgrade greeting so neither replaces the other unseen.
func postDebtNotice(text string) {
	go func() {
		time.Sleep(4 * time.Second)
		uistate.PostNotice(text, false)
	}()
}
