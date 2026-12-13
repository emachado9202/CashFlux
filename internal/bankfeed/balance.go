// SPDX-License-Identifier: MIT

package bankfeed

import (
	"fmt"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// PostedSum adds up acc's rows the bank has posted, in acc's currency. Pending
// rows are left out because the bank's ledger balance leaves them out too.
func PostedSum(acc domain.Account, txns []domain.Transaction) (int64, error) {
	sum := money.New(0, acc.Currency)
	for _, t := range txns {
		if t.AccountID != acc.ID || t.Pending {
			continue
		}
		next, err := sum.Add(t.Amount)
		if err != nil {
			return 0, fmt.Errorf("bankfeed: account %s: %w", acc.ID, err)
		}
		sum = next
	}
	return sum.Amount, nil
}

// Drift is how far acc's posted balance in CashFlux is from the bank's ledger
// balance, both booked in acc's own sign: positive when CashFlux shows more.
// Zero means the two agree.
func Drift(acc domain.Account, bankLedgerMinor int64, txns []domain.Transaction) (int64, error) {
	posted, err := PostedSum(acc, txns)
	if err != nil {
		return 0, err
	}
	return acc.OpeningBalance.Amount + posted - bankLedgerMinor, nil
}

// AnchorOpening is the opening balance that makes acc's posted balance equal the
// bank's ledger balance. The bank's history is finite, so without it the
// balance would be the sum of whatever history the bank still shows. Pending
// rows then sit on top, as they do in the bank's available balance.
func AnchorOpening(acc domain.Account, bankLedgerMinor int64, txns []domain.Transaction) (money.Money, error) {
	posted, err := PostedSum(acc, txns)
	if err != nil {
		return money.Money{}, err
	}
	return money.New(bankLedgerMinor-posted, acc.Currency), nil
}
