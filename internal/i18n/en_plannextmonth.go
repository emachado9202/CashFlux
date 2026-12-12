// SPDX-License-Identifier: MIT

package i18n

// planNextMonthKeys holds the English strings for the "Plan next month" budget
// dialog: its summary card, category allocation rows, unbudgeted choices and
// footer. Merged via init so it does not touch the shared en.go.
var planNextMonthKeys = Catalog{
	// Summary card shown instead of the figures while any amount is invalid.
	"planNext.fixInvalidBelow": "Fix the invalid amount(s) below before applying this plan.",
	// Summary card KPI heading and its caption (%s = period label, %s = total).
	"planNext.projectedPlan":        "Projected plan",
	"planNext.projectedMonthlyPlan": "Projected %s monthly plan: %s",
	// Note under the summary when last month had unbudgeted spending (%s = amount).
	"planNext.uncoveredNote": "Still unbudgeted from last month: %s — include any below to allocate under your ceiling.",
	// Section headings.
	"planNext.allocationsTitle":  "Category allocations",
	"planNext.allocationsHint":   "Lock a row to keep its limit fixed when fitting",
	"planNext.unbudgetedTitle":   "Unbudgeted last month",
	"planNext.fixInvalidToApply": "Fix invalid amounts to apply.",
	// Footer plan total (%s = amount) and the over-ceiling confirmation checkbox.
	"planNext.footerTotal":      "Plan %s",
	"planNext.allowOverCeiling": "Allow exceeding ceiling",
	// Per-row lock control: tooltip and screen-reader label (%s = category name).
	"planNext.lockTitle": "Lock this category to preserve its amount when fitting to ceiling",
	"planNext.lockAria":  "Lock %s",
	// Per-row current monthly limit (%s = amount).
	"planNext.currentPerMonth": "Current %s/mo",
	// Unbudgeted row: last month's actual spending (%s = amount) and its actions.
	"planNext.lastActual":      "Last actual %s",
	"planNext.includeInPlan":   "Include in plan",
	"planNext.leaveUnbudgeted": "Leave unbudgeted",
	"planNext.skipOnce":        "Skip once",
}

func init() {
	for k, v := range planNextMonthKeys {
		english[k] = v
	}
}
