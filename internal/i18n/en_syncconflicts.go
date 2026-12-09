// SPDX-License-Identifier: MIT

package i18n

// syncConflictsKeys holds the English strings for the per-record conflicts
// screen of git-like sync (/sync/conflicts, docs/GIT_LIKE_SYNC.md §UI). The
// older whole-copy dialog keeps its own "syncConflict.*" keys.
var syncConflictsKeys = Catalog{
	// Screen chrome.
	"syncConflicts.title":     "Items that need your decision",
	"syncConflicts.subtitle":  "The same item was changed on this device and somewhere else. Choose what to keep.",
	"syncConflicts.intro":     "Everything else is already in sync. Nothing here is lost: until you choose, this device keeps showing its own version.",
	"syncConflicts.listLabel": "Items that need your decision",
	"syncConflicts.countOne":  "1 item needs your decision",
	"syncConflicts.countMany": "%d items need your decision",

	// Badge in the top bar and the Settings → Data entry.
	"syncConflicts.badgeOne":      "1 item needs your decision",
	"syncConflicts.badgeMany":     "%d items need your decision",
	"syncConflicts.settingsTitle": "Sync decisions",
	"syncConflicts.settingsNone":  "Everything is in sync. Nothing needs your decision.",
	"syncConflicts.settingsSome":  "Some items were changed on two devices and need you to choose which version to keep.",
	"syncConflicts.settingsOpen":  "Review items",

	// Empty state.
	"syncConflicts.emptyTitle": "Everything is in sync",
	"syncConflicts.emptyBody":  "Nothing needs your decision right now.",

	// Bulk actions and their confirmation.
	"syncConflicts.bulkOurs":          "Keep all from this device",
	"syncConflicts.bulkTheirs":        "Keep all incoming",
	"syncConflicts.bulkConfirmOurs":   "Keep this device's version of all %d items? The incoming changes to them will be replaced.",
	"syncConflicts.bulkConfirmTheirs": "Keep the incoming version of all %d items? This device's changes to them will be replaced.",
	"syncConflicts.confirmYes":        "Yes, keep them",
	"syncConflicts.confirmCancel":     "Cancel",
	"syncConflicts.savedOne":          "Saved your decision. It will sync to your other devices.",
	"syncConflicts.savedMany":         "Saved %d decisions. They will sync to your other devices.",
	"syncConflicts.working":           "Saving your decision…",

	// Rows.
	"syncConflicts.untitled":           "Item %s",
	"syncConflicts.sourceUnknown":      "another device",
	"syncConflicts.sourceAuthorDevice": "%s on %s",
	"syncConflicts.kindEditEdit":       "Changed on this device and on %s",
	"syncConflicts.kindDeleteEdit":     "You deleted it on this device; it was changed on %s",
	"syncConflicts.kindEditDelete":     "You changed it on this device; it was deleted on %s",
	"syncConflicts.kindCreateCreate":   "Added on this device and on %s with different details",
	"syncConflicts.kindOther":          "Changed on this device and on %s",
	"syncConflicts.whenUnknown":        "unknown time",
	"syncConflicts.oursWhen":           "This device: %s",
	"syncConflicts.theirsWhen":         "Incoming: %s",

	// Detail pane.
	"syncConflicts.detailHint":       "Pick an item on the left to compare the two versions.",
	"syncConflicts.oursColumn":       "This device",
	"syncConflicts.incomingColumn":   "Incoming (%s)",
	"syncConflicts.resultColumn":     "Result",
	"syncConflicts.fieldColumn":      "Detail",
	"syncConflicts.sameOne":          "1 other detail is the same on both",
	"syncConflicts.sameMany":         "%d other details are the same on both",
	"syncConflicts.noDifferences":    "The details match; only the change history differs.",
	"syncConflicts.needsChoice":      "Needs your choice",
	"syncConflicts.pickFor":          "Which value to keep for %s",
	"syncConflicts.pickOurs":         "This device",
	"syncConflicts.pickTheirs":       "Incoming",
	"syncConflicts.pending":          "Choose a value",
	"syncConflicts.resultDeleted":    "This item will be deleted.",
	"syncConflicts.resultKeptOurs":   "This device's version will be kept as it is.",
	"syncConflicts.resultKeptTheirs": "The incoming version will be kept as it is.",
	"syncConflicts.resultBoth":       "Both will be kept: this device's copy is saved as a separate item.",
	"syncConflicts.keepOurs":         "Keep this device's",
	"syncConflicts.keepTheirs":       "Keep incoming",
	"syncConflicts.keepBoth":         "Keep both",
	"syncConflicts.applyFields":      "Apply my choices",
	"syncConflicts.applyFieldsHint":  "Choose a value for each highlighted detail to apply your choices.",

	// Values.
	"syncConflicts.valueNotSet":    "Not set",
	"syncConflicts.valueDeleted":   "Deleted",
	"syncConflicts.valueYes":       "Yes",
	"syncConflicts.valueNo":        "No",
	"syncConflicts.valueHousehold": "The whole household",

	// Errors.
	"syncConflicts.errMissingField": "Choose a value for every highlighted detail first.",
	"syncConflicts.errGone":         "This item was already sorted out. The list has been refreshed.",
	"syncConflicts.errInvalid":      "That choice doesn't fit this item. Please pick again.",
	"syncConflicts.errSave":         "We couldn't save your decision. Nothing was changed. Please try again.",
	"syncConflicts.errUnavailable":  "Sync isn't running right now, so decisions can't be saved yet. Try again once sync is on.",

	// Record types (group headings).
	"syncConflicts.table.members":             "People",
	"syncConflicts.table.accounts":            "Accounts",
	"syncConflicts.table.categories":          "Categories",
	"syncConflicts.table.transactions":        "Transactions",
	"syncConflicts.table.transfer_operations": "Transfers",
	"syncConflicts.table.budgets":             "Budgets",
	"syncConflicts.table.goals":               "Goals",
	"syncConflicts.table.holdings":            "Investments",
	"syncConflicts.table.tasks":               "To-dos",
	"syncConflicts.table.rules":               "Rules",
	"syncConflicts.table.recurring":           "Recurring items",
	"syncConflicts.table.documents":           "Documents",
	"syncConflicts.table.plans":               "Plans",
	"syncConflicts.table.institutions":        "Banks and institutions",
	"syncConflicts.table.settings":            "Settings",

	// Field labels for the most common details.
	"syncConflicts.field.name":              "Name",
	"syncConflicts.field.amount":            "Amount",
	"syncConflicts.field.date":              "Date",
	"syncConflicts.field.payee":             "Payee",
	"syncConflicts.field.desc":              "Description",
	"syncConflicts.field.note":              "Note",
	"syncConflicts.field.notes":             "Notes",
	"syncConflicts.field.categoryId":        "Category",
	"syncConflicts.field.accountId":         "Account",
	"syncConflicts.field.transferAccountId": "Transfer account",
	"syncConflicts.field.ownerId":           "Owner",
	"syncConflicts.field.memberId":          "Person",
	"syncConflicts.field.memberIds":         "People",
	"syncConflicts.field.parentId":          "Parent category",
	"syncConflicts.field.tags":              "Tags",
	"syncConflicts.field.cleared":           "Cleared",
	"syncConflicts.field.currency":          "Currency",
	"syncConflicts.field.openingBalance":    "Opening balance",
	"syncConflicts.field.balanceAsOf":       "Balance as of",
	"syncConflicts.field.limit":             "Limit",
	"syncConflicts.field.period":            "Period",
	"syncConflicts.field.targetAmount":      "Target amount",
	"syncConflicts.field.currentAmount":     "Saved so far",
	"syncConflicts.field.targetDate":        "Target date",
	"syncConflicts.field.interestRateApr":   "Interest rate",
	"syncConflicts.field.creditLimit":       "Credit limit",
	"syncConflicts.field.minPayment":        "Minimum payment",
	"syncConflicts.field.archived":          "Archived",
	"syncConflicts.field.color":             "Color",
	"syncConflicts.field.kind":              "Kind",
	"syncConflicts.field.type":              "Type",
	"syncConflicts.field.class":             "Group",
	"syncConflicts.field.scope":             "Shared with",
	"syncConflicts.field.institution":       "Bank or institution",
	"syncConflicts.field.splits":            "Splits",
	"syncConflicts.field.custom":            "Custom fields",
}

func init() {
	for k, v := range syncConflictsKeys {
		english[k] = v
	}
}
