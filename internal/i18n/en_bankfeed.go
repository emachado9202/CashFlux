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
	"bankfeed.noticeOpenSettings": "Link them",

	// Balance notes (bankfeedview.DriftNote).
	"bankfeed.drift":     "%s: the bank says %s; CashFlux shows %s.",
	"bankfeed.driftOwed": "%s: the bank says you owe %s; CashFlux shows %s owed.",

	// Settings → Cloud → Bank connections.
	"bankfeed.title":             "Bank connections",
	"bankfeed.intro":             "Connect a bank and its transactions arrive by themselves, sorted by your rules. Your bank sign-in is handled by Teller; CashFlux never sees your bank password.",
	"bankfeed.noConnections":     "No banks connected yet.",
	"bankfeed.loadFailed":        "Bank connections couldn't be loaded right now. They'll show again when the server answers.",
	"bankfeed.readOnly":          "Only people who can edit this household can change its bank connections.",
	"bankfeed.connect":           "Connect a bank",
	"bankfeed.checkNow":          "Check now",
	"bankfeed.checking":          "Checking your banks…",
	"bankfeed.fixIt":             "Fix it",
	"bankfeed.fixItAria":         "Sign in to %s again",
	"bankfeed.disconnect":        "Disconnect",
	"bankfeed.disconnectAria":    "Disconnect %s",
	"bankfeed.disconnecting":     "Disconnecting…",
	"bankfeed.disconnectConfirm": "Disconnect %s? The transactions already imported stay in CashFlux; new ones stop arriving. Teller's free plan doesn't give this connection back, so connecting this bank again uses another one.",
	"bankfeed.disconnected":      "%s is disconnected. Its imported transactions stay.",
	"bankfeed.disconnectFailed":  "The bank couldn't be disconnected right now. Please try again.",
	"bankfeed.thisBank":          "this bank",
	"bankfeed.unnamedBank":       "Your bank",
	"bankfeed.waiting":           "Finish signing in to your bank in the window that opened…",
	"bankfeed.stopWaiting":       "Stop waiting",
	"bankfeed.connected":         "%s is connected. Its transactions will arrive in a moment.",
	"bankfeed.connectedNoName":   "Your bank is connected. Its transactions will arrive in a moment.",
	"bankfeed.cancelled":         "Bank connection cancelled.",
	"bankfeed.failed":            "The bank connection didn't finish. Please try again.",
	"bankfeed.popupBlocked":      "Your browser blocked the bank sign-in window. Allow pop-ups for this site, then try again.",
	"bankfeed.atLimit":           "All of this server's free bank connections are used, so a new bank can't be connected. You can still fix the banks already connected.",
	"bankfeed.lastConfirmOne":    "This is the last free bank connection on this server, and Teller's free plan doesn't give it back if the bank is disconnected later. Use it for this bank?",
	"bankfeed.lastConfirmMany":   "Only %d free bank connections are left on this server, and Teller's free plan doesn't give one back if a bank is disconnected later. Use one for this bank?",
	"bankfeed.lastConfirmAction": "Use one",

	// Bank accounts waiting for an account.
	"bankfeed.unlinkedTitle":   "Bank accounts waiting for an account",
	"bankfeed.unlinkedIntro":   "Choose where each bank account's transactions go: an account you already have, or a new one.",
	"bankfeed.linkTo":          "Link to an existing account",
	"bankfeed.linkToAria":      "Link %s to an existing account",
	"bankfeed.linkPick":        "Choose an account",
	"bankfeed.linkButton":      "Link",
	"bankfeed.noCandidates":    "You have no unlinked %s accounts to link it to.",
	"bankfeed.addNew":          "Add as a new account",
	"bankfeed.addNewAria":      "Add %s as a new account",
	"bankfeed.ownerAria":       "Who owns the new account for %s",
	"bankfeed.linkedDone":      "Linked. Its bank transactions will arrive shortly.",
	"bankfeed.createdDone":     "%s added and linked. Its bank transactions will arrive shortly.",
	"bankfeed.alreadyLinked":   "That bank account is already linked to another account.",
	"bankfeed.unsupportedType": "CashFlux can't hold this kind of bank account yet.",
	"bankfeed.linkFailed":      "The account couldn't be linked right now. Please try again.",

	// The account editor's bank link.
	"bankfeed.unlink":        "Unlink",
	"bankfeed.unlinkAria":    "Unlink %s from its bank",
	"bankfeed.unlinkConfirm": "Unlink %s from its bank? The transactions already imported stay; new ones stop arriving. You can link it again from Settings → Cloud → Bank connections.",
	"bankfeed.unlinked":      "%s is no longer linked to its bank.",
	"bankfeed.unlinkFailed":  "The account couldn't be unlinked right now. Please try again.",

	// Balances that differ from the bank's.
	"bankfeed.driftTitle": "Balances that differ from the bank",
	"bankfeed.driftIntro": "Nothing was changed. If the bank is right, update the account's balance.",
}

func init() {
	for k, v := range bankfeedKeys {
		english[k] = v
	}
}
