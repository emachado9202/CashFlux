// SPDX-License-Identifier: MIT

package txnclassify

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/transferpair"
)

// LinkCardPayments links each debt payment that arrived as two unlinked rows
// (transferpair.CardPayment) as one transfer, starting only from the rows in
// subjects and finding the other side anywhere in ledger. It returns both legs
// of every pair it linked, ready to write; nothing else is touched.
//
// Linking is an inference, not a person's decision, so it does not mark either
// row reviewed and does not count the payment toward the debt. A row a person
// has reviewed is left alone: that is how an unlink is recorded (Apply), and a
// person who said "this is not a transfer" is not overruled by the next import.
//
// The result depends only on its arguments: subjects are visited in ID order
// and each pair's group ID is derived from its two row IDs, so every device
// linking the same rows writes the same records.
func LinkCardPayments(subjects, ledger []domain.Transaction, accounts []domain.Account, saysPayment func(domain.Transaction) bool) []domain.Transaction {
	if len(subjects) == 0 {
		return nil
	}
	work := make([]domain.Transaction, len(ledger))
	copy(work, ledger)
	at := make(map[string]int, len(work))
	for i, t := range work {
		at[t.ID] = i
	}
	order := make([]string, 0, len(subjects))
	for _, s := range subjects {
		if _, ok := at[s.ID]; ok {
			order = append(order, s.ID)
		}
	}
	sort.Strings(order)
	var out []domain.Transaction
	for _, id := range order {
		leg := work[at[id]]
		if leg.Reviewed {
			continue
		}
		m, ok := transferpair.CardPayment(leg, work, accounts, saysPayment)
		if !ok || m.Partner.Reviewed {
			continue
		}
		a, b := linkPair(leg, m.Partner)
		work[at[a.ID]], work[at[b.ID]] = a, b
		out = append(out, a, b)
	}
	return out
}

// linkPair makes a and b the two legs of one transfer.
func linkPair(a, b domain.Transaction) (domain.Transaction, domain.Transaction) {
	group := cardPaymentGroupID(a.ID, b.ID)
	a.TransferAccountID, a.TransferGroupID = b.AccountID, group
	b.TransferAccountID, b.TransferGroupID = a.AccountID, group
	return a, b
}

// cardPaymentGroupID names the transfer group of two legs from their IDs alone,
// in either order.
func cardPaymentGroupID(a, b string) string {
	if b < a {
		a, b = b, a
	}
	sum := sha256.Sum256([]byte(a + "|" + b))
	return "cardpay-" + hex.EncodeToString(sum[:16])
}
