// SPDX-License-Identifier: MIT

package i18n

// inheritedCopyKeys holds English strings that reached the screens, the shared
// component library and the sync gate as hardcoded literals and were moved into
// the catalog afterwards. Merged via init so it does not touch the shared en.go.
var inheritedCopyKeys = Catalog{
	// Transfer dialog opened from quick add: return to the transaction draft.
	"inherited.backToDraft": "Back to draft",
	// Category picker opened for an income transaction.
	"inherited.catpickContext":      "Categorizing transaction",
	"inherited.catpickShowIncome":   "Show income categories",
	"inherited.catpickCreditRefund": "Credit a spending category (refund)",
	"inherited.catpickCreditHint":   "Crediting a spending category offsets that category's net spending instead of counting as income.",
	// Empty-state "add transaction" with no accounts yet.
	"inherited.addAccountFirst": "Add an account first, then record your first transaction.",
	// Reconcile worksheet facts (%d = number of uncleared transactions).
	"inherited.workingBalance": "Working balance (includes outstanding)",
	"inherited.outstanding":    "Outstanding (%d uncleared)",
	"inherited.clearedBalance": "Cleared balance",
	// Recurring agenda: bill marked paid (%s = name, %s = date).
	"inherited.markedPaid": "Marked %s (%s) paid.",
	// Report drill-down into the ledger with several accounts in scope.
	"inherited.ledgerOneAccount": "Ledger filters one account at a time — showing the first account from your report scope.",
	// Saved view removed from the dashboard (%s = view name).
	"inherited.unpinnedView": "Unpinned %s from dashboard.",
	// Bulk recategorize where no selected row fits the category's direction.
	"inherited.bulkDirectionMismatch": "None of the selected transactions match this category's direction (income vs. expense).",
	// Transactions noise toggles.
	"inherited.visualFilters":     "Visual filters",
	"inherited.hideAdjustments":   "Hide adjustments",
	"inherited.hideTransfers":     "Hide transfers",
	"inherited.hideExcludedTitle": "Hide transactions left out of budgets and reports",
	"inherited.hideExcluded":      "Hide excluded",
	// Data table column resize handle tooltip.
	"inherited.colResizeTitle": "Drag to resize · Double-click to reset",
	// Sync stopped because the server lost the record-level history.
	"inherited.syncHistoryMissing": "The server no longer has this household's sync history. Nothing was uploaded; contact whoever runs your server.",
}

func init() {
	for k, v := range inheritedCopyKeys {
		english[k] = v
	}
}
