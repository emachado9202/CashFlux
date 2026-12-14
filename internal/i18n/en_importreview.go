// SPDX-License-Identifier: MIT

package i18n

// importReviewKeys holds the English strings for the statement import and
// review flow: the inline OpenAI key form, statement balance checks, the draft
// row card-payment choices, CSV preflight hints, the per-statement duplicate
// check and the statement review window. Merged via init so it does not touch
// the shared en.go.
var importReviewKeys = Catalog{
	// Inline OpenAI key setup on the PDF import screen.
	"importReview.addKey":      "Add AI key",
	"importReview.keyPrivacy":  "Your key is used directly from this browser to send your PDF to your AI provider (OpenAI or Anthropic) when you choose Read statement.",
	"importReview.keyAria":     "AI API key (OpenAI or Claude)",
	"importReview.keyRemember": "Remember key on this device",
	"importReview.keyChecking": "Checking key…",
	"importReview.keySave":     "Save & verify key",
	// Prompt to pick an account before importing (%d = number of extracted rows).
	"importReview.chooseAccount": "Choose an account for these %d extracted transactions before importing.",
	// Statement opening/closing balance check.
	"importReview.checkReconciles":  "Statement check: extracted activity reconciles to opening and closing balances.",
	"importReview.addInterestRow":   "+ Add interest row",
	"importReview.addMissingRow":    "+ Add missing row",
	"importReview.checkUnavailable": "Statement opening/closing balance check could not be performed (balances were not extracted from the PDF).",
	// Card payment handling on a draft row (%s = account name for a transfer).
	"importReview.repaymentUnresolved": "Card payment — excluded from income (other side unresolved)",
	"importReview.repaymentTransfer":   "Transfer from %s",
	"importReview.repaymentRefund":     "Merchant refund / credit (keep in reports)",
	"importReview.repaymentAria":       "Credit-card payment handling",
	// CSV preflight hints.
	"importReview.csvColumnsHint": "Expected columns: Date (or Posted), Payee/Merchant/Description, and either Amount (with optional Debit/Credit Type) or separate Debit/Money Out and Credit/Money In columns.",
	"importReview.rowPreview":     "Row preview",
	// Import history: reopen a statement's review.
	"importReview.resumeReview": "Resume statement review",
	// Duplicate check scoped to one statement (%d = groups across all accounts).
	"importReview.noDuplicates":        "No possible duplicates found in this statement.",
	"importReview.noDuplicatesDetail":  "Every row imported by this statement is distinct from existing ledger entries in its account.",
	"importReview.reviewAllDuplicates": "Review %d duplicate group(s) across all accounts",
	// Statement review window lines (%s = start date, %s = end date).
	"importReview.statementPeriod": "Statement period: %s – %s",
	"importReview.importedRange":   "Imported transactions: %s – %s",
}

func init() {
	for k, v := range importReviewKeys {
		english[k] = v
	}
}
