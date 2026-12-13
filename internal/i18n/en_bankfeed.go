// SPDX-License-Identifier: MIT

package i18n

// bankfeedKeys holds the English strings for the bank feed: transactions that
// arrive from a linked bank account.
var bankfeedKeys = Catalog{
	"bankfeed.pending":      "Pending",
	"bankfeed.pendingTitle": "Pending at the bank. The amount or date can still change until the bank posts it.",

	// Connection status lines (bankfeedview.Status).
	"bankfeed.statusUpToDate":    "Up to date · checked %s",
	"bankfeed.statusWaiting":     "Connected · getting your transactions for the first time",
	"bankfeed.statusNeedsSignin": "Needs you to sign in again",
	"bankfeed.statusRemoved":     "Removed",
	"bankfeed.statusUnknown":     "Status unknown",
	"bankfeed.agoJustNow":        "just now",
	"bankfeed.agoMinute":         "1 minute ago",
	"bankfeed.agoMinutes":        "%d minutes ago",
	"bankfeed.agoHour":           "1 hour ago",
	"bankfeed.agoHours":          "%d hours ago",
	"bankfeed.agoDay":            "yesterday",
	"bankfeed.agoDays":           "%d days ago",

	// How many of the server's bank connections are left (bankfeedview.Budget).
	"bankfeed.used":    "%d of %d bank connections used",
	"bankfeed.usedAll": "All of this server's free bank connections are used. You can still fix the banks already connected.",
	"bankfeed.lowOne":  "Only 1 free bank connection is left on this server.",
	"bankfeed.lowMany": "Only %d free bank connections are left on this server.",

	// Bank accounts and links.
	"bankfeed.account":            "%s",
	"bankfeed.accountWithDigits":  "%s ··%s",
	"bankfeed.linkedTo":           "Linked to %s",
	"bankfeed.linkedToDigits":     "Linked to %s ··%s",
	"bankfeed.linkedToBank":       "Linked to your bank",
	"bankfeed.linkedToBankDigits": "Linked to your bank ··%s",

	// The notice after an import (bankfeedview.ImportSummary).
	"bankfeed.noticeOne":          "1 new bank transaction.",
	"bankfeed.noticeOneSorted":    "1 new bank transaction, sorted into a category automatically.",
	"bankfeed.noticeMany":         "%d new bank transactions.",
	"bankfeed.noticeManySorted":   "%d new bank transactions, %d sorted into categories automatically.",
	"bankfeed.noticeUnlinkedOne":  "One bank account isn't linked to an account yet.",
	"bankfeed.noticeUnlinkedMany": "%d bank accounts aren't linked to an account yet.",

	// Balance notes (bankfeedview.DriftNote).
	"bankfeed.drift":     "%s: the bank says %s; CashFlux shows %s.",
	"bankfeed.driftOwed": "%s: the bank says you owe %s; CashFlux shows %s owed.",
}

func init() {
	for k, v := range bankfeedKeys {
		english[k] = v
	}
}
