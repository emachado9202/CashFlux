// SPDX-License-Identifier: MIT

package i18n

// bankfeedKeys holds the English strings for the bank feed: transactions that
// arrive from a linked bank account.
var bankfeedKeys = Catalog{
	"bankfeed.pending":      "Pending",
	"bankfeed.pendingTitle": "Pending at the bank. The amount or date can still change until the bank posts it.",
}

func init() {
	for k, v := range bankfeedKeys {
		english[k] = v
	}
}
