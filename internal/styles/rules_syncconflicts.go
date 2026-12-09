// SPDX-License-Identifier: MIT

package styles

// registerSyncConflicts styles the git-like sync conflicts screen
// (/sync/conflicts) and its top-bar badge: a calm amber accent for "needs your
// decision", a list beside a merge-editor style comparison, and highlighted
// rows for the details that need a choice. Tokens only, no fixed colors.
func registerSyncConflicts() {
	const (
		hair     = "1px solid color-mix(in srgb, var(--border) 70%, transparent)"
		warnTint = "color-mix(in srgb, var(--warn) 12%, var(--bg-card))"
		warnLine = "color-mix(in srgb, var(--warn) 45%, var(--border))"
	)

	// --- Top-bar badge ------------------------------------------------------------
	rule(".sync-conflicts-badge",
		display("inline-flex"), alignItems("center"), gap("var(--space-2)"),
		padding("var(--space-1) var(--space-3)"),
		borderRadius("var(--radius-pill)"),
		border("1px solid "+warnLine),
		background(warnTint),
		color("var(--text)"),
		fontSize("var(--font-size-sm)"),
		fontWeight("var(--font-weight-medium)"),
		textDecoration("none"),
		whiteSpace("nowrap"),
	)
	rule(".sync-conflicts-badge:hover", borderColor("var(--warn)"))
	rule(".sync-conflicts-badge:focus-visible", outline("2px solid var(--warn)"), outlineOffset("2px"))
	// On a phone-width top bar only the amber dot shows; the link keeps its full
	// sentence as its accessible name and tooltip.
	ruleMedia("(max-width: 640px)", ".sync-conflicts-badge-label", display("none"))
	ruleMedia("(max-width: 640px)", ".sync-conflicts-badge", padding("var(--space-2)"))
	rule(".sync-conflicts-badge-dot",
		width("8px"), height("8px"), borderRadius("var(--radius-pill)"), background("var(--warn)"),
	)

	// --- Screen layout ----------------------------------------------------------------
	rule(".sync-conflicts", display("flex"), flexDirection("column"), gap("var(--space-4)"))
	rule(".sync-conflicts-head",
		display("flex"), flexWrap("wrap"), alignItems("flex-end"), justifyContent("space-between"), gap("var(--space-3)"),
	)
	rule(".sync-conflicts-count", fontSize("var(--font-size-xl)"), fontWeight("var(--font-weight-semibold)"))
	rule(".sync-conflicts-intro, .sync-conflicts-same, .sync-conflicts-hint, .sync-conflicts-working",
		color("var(--text-dim)"), fontSize("var(--font-size-sm)"), maxWidth("60ch"),
	)
	rule(".sync-conflicts-bulk, .sync-conflicts-actions",
		display("flex"), flexWrap("wrap"), gap("var(--space-2)"),
	)
	rule(".sync-conflicts-body",
		display("grid"), gridTemplateColumns("minmax(240px, 1fr) minmax(0, 2.2fr)"), gap("var(--space-4)"), alignItems("start"),
	)
	ruleMedia("(max-width: 860px)", ".sync-conflicts-body", gridTemplateColumns("1fr"))

	// --- List ---------------------------------------------------------------------------
	rule(".sync-conflicts-list", display("flex"), flexDirection("column"), gap("var(--space-4)"))
	rule(".sync-conflicts-grouptitle",
		fontSize("var(--font-size-xs)"), fontWeight("var(--font-weight-semibold)"), color("var(--text-dim)"),
		margin("0 0 var(--space-2)"), letterSpacing("0.04em"), textTransform("uppercase"),
	)
	rule(".sync-conflicts-rows", listStyle("none"), margin("0"), padding("0"), display("flex"), flexDirection("column"), gap("var(--space-2)"))
	rule(".sync-conflicts-row",
		display("flex"), flexDirection("column"), alignItems("flex-start"), gap("var(--space-1)"),
		width("100%"), textAlign("left"), cursor("pointer"),
		padding("var(--space-3)"),
		borderRadius("var(--radius-lg)"),
		border(hair),
		borderLeft("3px solid var(--warn)"),
		background("var(--bg-card)"),
		color("var(--text)"),
	)
	rule(".sync-conflicts-row:hover", background("var(--bg-elev)"))
	rule(".sync-conflicts-row:focus-visible", outline("2px solid var(--accent)"), outlineOffset("2px"))
	rule(".sync-conflicts-row.is-selected",
		background(warnTint), borderColor(warnLine),
	)
	rule(".sync-conflicts-rowtitle", fontWeight("var(--font-weight-semibold)"))
	rule(".sync-conflicts-rowkind", fontSize("var(--font-size-sm)"))
	rule(".sync-conflicts-rowwhen", fontSize("var(--font-size-xs)"), color("var(--text-dim)"))

	// --- Detail pane (merge editor) -------------------------------------------------------
	rule(".sync-conflicts-detail",
		display("flex"), flexDirection("column"), gap("var(--space-3)"),
		padding("var(--space-5)"),
		borderRadius("var(--radius-lg)"),
		border(hair),
		background("var(--bg-card)"),
		minWidth("0"),
	)
	rule(".sync-conflicts-detailtitle", fontSize("var(--font-size-lg)"), fontWeight("var(--font-weight-semibold)"))
	rule(".sync-conflicts-table", width("100%"), borderCollapse("collapse"), fontSize("var(--font-size-sm)"))
	rule(".sync-conflicts-table th, .sync-conflicts-table td",
		textAlign("left"), verticalAlign("top"), padding("var(--space-2) var(--space-3)"),
		borderBottom(hair), overflowWrap("anywhere"),
	)
	rule(".sync-conflicts-table thead th",
		fontSize("var(--font-size-xs)"), color("var(--text-dim)"), fontWeight("var(--font-weight-semibold)"),
	)
	rule(".sync-conflicts-table tbody th", fontWeight("var(--font-weight-medium)"))
	rule(".sync-conflicts-field.is-conflicting", background(warnTint))
	rule(".sync-conflicts-field.is-conflicting > th:first-child", boxShadow("var(--rail-warn)"))
	rule(".sync-conflicts-needs",
		display("block"), fontSize("var(--font-size-xs)"), color("var(--text-dim)"), fontWeight("var(--font-weight-regular)"),
	)
	rule(".sync-conflicts-result", display("flex"), flexDirection("column"), gap("var(--space-2)"))
	rule(".sync-conflicts-result.is-pending > span:first-child", color("var(--text-dim)"), fontStyle("italic"))
	rule(".sync-conflicts-outcomes", margin("0"), paddingLeft("var(--space-4)"))
}
