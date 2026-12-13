// SPDX-License-Identifier: MIT

package styles

// registerBankFeed styles Settings → Bank connections: each bank account
// waiting for an account is a stacked row (name, link choice, new account)
// separated like the other setting rows.
func registerBankFeed() {
	rule(".bank-unlinked-row",
		padding("var(--space-3) 0"),
		borderTop("var(--border-hairline)"),
	)
	rule(".setting-rows > .bank-unlinked-row:first-child",
		borderTop("0"),
		paddingTop("var(--space-1)"),
	)
}
