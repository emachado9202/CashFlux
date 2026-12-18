// SPDX-License-Identifier: MIT

package styles

// phoneMax is the widest viewport that gets the phone ledger.
const phoneMax = "(max-width: 640px)"

// ledgerTable is the Transactions ledger table.
const ledgerTable = ".bento-ledger .txn-table"

// registerRulesLedgerPhone lays the Transactions ledger out for a phone. A
// table cannot fit there: it needs about 580px, so on an iPhone it ran past
// its card and the amount sat off screen. Each row becomes a two-line card
// instead (rules_lane3mobile.go places the cells: description and amount on
// line one, date and category on line two, the ⋯ menu pinned right). The
// header stays as a slim strip, so select-all and sorting by date,
// description or amount still work.
//
// rules_uxt3.go keeps the ledger a real table up to 1180px wide with the same
// selectors, some marked important, so this registers after it and repeats
// the importance where it has to win.
func registerRulesLedgerPhone() {
	ruleMedia(phoneMax, ledgerTable,
		display("block"),
		width("100%"),
		minWidth("0"),
	)
	ruleMedia(phoneMax, ledgerTable+" tbody",
		display("block"),
	)

	// The header: one strip with select-all and the sort buttons.
	ruleMedia(phoneMax, ledgerTable+" thead",
		display("block !important"),
	)
	ruleMedia(phoneMax, ledgerTable+" thead tr",
		display("flex"),
		alignItems("center"),
		gap("var(--space-3)"),
		padding("var(--space-1) var(--space-2)"),
	)
	ruleMedia(phoneMax, ledgerTable+" thead th",
		display("block !important"),
		// The table's column sizes (112px for Date and Amount, also the sizes a
		// user dragged on a wider screen) would push the strip off the screen.
		width("auto !important"),
		minWidth("0 !important"),
		padding("0"),
	)
	ruleMedia(phoneMax, ledgerTable+" thead th.td-cat, "+ledgerTable+" thead th.td-actions, "+ledgerTable+" thead .dt-col-resizer",
		display("none !important"),
	)
	ruleMedia(phoneMax, ledgerTable+" thead th",
		flexShrink("0"),
		whiteSpace("nowrap"),
	)
	ruleMedia(phoneMax, ledgerTable+" thead th.td-amount",
		marginLeft("auto"),
	)

	// The rows: two-line cards.
	ruleMedia(phoneMax, ledgerTable+" tbody tr.row",
		display("flex"),
		flexWrap("wrap"),
		alignItems("center"),
		prop("column-gap", "var(--space-2)"),
		// The zero-height break between the lines would double any row gap.
		rowGap("0"),
		// The right padding clears the 44px ⋯ button pinned to the card's edge.
		padding("var(--space-2) calc(var(--space-7) + var(--space-2)) var(--space-2) var(--space-2)"),
		position("relative"),
		// rules_txnaudit.go keeps desktop rows one line high (3rem).
		height("auto"),
		maxHeight("none"),
	)
	// A full-width break after the amount (order 2) starts line two, so the
	// date and category never squeeze the description off line one.
	ruleMedia(phoneMax, ledgerTable+" tbody tr.row::after",
		prop("content", `""`),
		order("2"),
		flexBasis("100%"),
		height("0"),
	)
	ruleMedia(phoneMax, ledgerTable+" tbody tr.row > td",
		display("block"),
		width("auto"),
		minWidth("0"),
		padding("0"),
	)
	// The table's fixed column widths would become flex sizes here.
	ruleMedia(phoneMax, ledgerTable+" tbody tr.row > td.td-select, "+ledgerTable+" tbody tr.row > td.td-date, "+ledgerTable+" tbody tr.row > td.td-amount, "+ledgerTable+" tbody tr.row > td.td-actions",
		width("auto"),
		minWidth("0"),
	)
	ruleMedia(phoneMax, ledgerTable+" tbody tr.row > td.td-actions",
		display("flex"),
	)
	// No entrance animation for the ledger on a phone. The tile animation's
	// forwards fill keeps a transform on each tile after it ends, so the ledger
	// tile stays a compositing layer as tall as the whole list, and the page
	// animation makes the entire page one while it plays. With every row shown
	// that is hundreds of thousands of pixels; on an iPhone the system process
	// that composites the screen ran out of memory and the app was closed.
	ruleMedia(phoneMax, ".bento-ledger > .w",
		animation("none"),
	)
	ruleMedia(phoneMax, "#cf-page-view.page-enter:has(.bento-ledger)",
		animation("none"),
	)
	// At 320px the select boxes give way, as rules_lane3mobile.go intends.
	ruleMedia("(max-width: 360px)", ledgerTable+" tbody tr.row > td.td-select, "+ledgerTable+" thead th.td-select",
		display("none !important"),
	)
}
