// SPDX-License-Identifier: MIT

package appstate

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/txnclassify"
)

// bankPaymentsLinkedKey records that the bank rows already in the dataset were
// searched once for debt payments imported as two rows. Later imports search
// only the rows they bring, so a pair a person unlinked by editing a row is not
// linked again by the next import.
const bankPaymentsLinkedKey = "cashflux:bankfeed:payments-linked"

// plaidPaymentCategories are Plaid's primary categories for money moved
// between a person's own accounts. A row the bank files under one of them is a
// payment as far as the bank knows, even when its description does not say so.
var plaidPaymentCategories = map[string]bool{"LOAN_PAYMENTS": true, "TRANSFER_IN": true, "TRANSFER_OUT": true}

// linkBankPayments links each credit-card or loan payment that arrived as two
// unlinked rows, one leaving an account and one arriving on the debt, as one
// transfer (txnclassify.LinkCardPayments). It starts from the rows this import
// brought and, the first time it runs on a dataset, from every bank row already
// there. The other leg may be anywhere in the ledger, because a card and the
// account that pays it are often at different banks and arrive in different
// items.
//
// added holds the new rows not yet written; their linked versions replace them
// in place. Every other linked row is written through w.
func linkBankPayments(w *bankWrite, accounts []domain.Account, txns, added []domain.Transaction, hints map[string]string, result *BankImportResult) error {
	ledger := make([]domain.Transaction, 0, len(txns)+len(added))
	for _, t := range txns {
		if w.removed[t.ID] {
			continue
		}
		if next, ok := w.wrote[t.ID]; ok {
			t = next
		}
		ledger = append(ledger, t)
	}
	known := make(map[string]bool, len(ledger))
	for _, t := range ledger {
		known[t.ID] = true
	}
	for id, t := range w.wrote {
		if !known[id] {
			ledger = append(ledger, t)
		}
	}
	ledger = append(ledger, added...)

	subjects := make([]domain.Transaction, 0, len(added)+len(hints))
	subjects = append(subjects, added...)
	for id := range hints {
		if t, ok := w.wrote[id]; ok {
			subjects = append(subjects, t)
		}
	}
	firstRun := w.stored["appkv"][bankPaymentsLinkedKey] == nil
	if firstRun {
		for _, t := range ledger {
			if t.Source == domain.TxnSourceBankFeed {
				subjects = append(subjects, t)
			}
		}
	}
	saysPayment := func(t domain.Transaction) bool {
		return plaidPaymentCategories[strings.ToUpper(strings.TrimSpace(hints[t.ID]))]
	}
	linked := txnclassify.LinkCardPayments(subjects, ledger, accounts, saysPayment)
	at := make(map[string]int, len(added))
	for i, t := range added {
		at[t.ID] = i
	}
	for _, t := range linked {
		if i, ok := at[t.ID]; ok {
			added[i] = t
			continue
		}
		if err := w.put(t); err != nil {
			return err
		}
	}
	result.PaymentsLinked = len(linked) / 2
	if firstRun {
		return w.change("appkv", bankPaymentsLinkedKey, "1")
	}
	return nil
}
