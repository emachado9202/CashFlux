// SPDX-License-Identifier: MIT

package budgeting

import (
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/dateutil"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/smoothing"
)

// billPayments is what the payments of a period settle of one recurring bill,
// in the currency of the budget.
type billPayments struct {
	// open is what is still to be paid.
	open int64
	// byTransfer is what transfers paid, whole or in part.
	byTransfer int64
	// partsSpent is the spending that paid the bill in part.
	partsSpent int64
}

// budgetsBill reports whether r is a bill of the budget that is paid when it
// falls due, rather than set aside for over the year.
func budgetsBill(budget domain.Budget, r domain.Recurring) bool {
	return r.Active() && r.Amount.IsNegative() && r.CategoryID != "" && budget.TracksCategory(r.CategoryID) && !r.Smooths()
}

// payBills matches the posted transactions of [start, end) to the bills of the
// budget and returns the result by position in recurrings. Payments of a whole
// bill are matched first, for all bills, so that what pays one of them is never
// taken for a part of another. No transaction pays two bills.
func payBills(budget domain.Budget, recurrings []domain.Recurring, posted []domain.Transaction, accounts []domain.Account, start, end time.Time, targetCurrency string, rates currency.Rates) (map[int]billPayments, error) {
	out := make(map[int]billPayments)
	claimed := make([]bool, len(posted))
	accountByID := make(map[string]domain.Account, len(accounts))
	for _, account := range accounts {
		accountByID[account.ID] = account
	}
	for i, r := range recurrings {
		if !budgetsBill(budget, r) {
			continue
		}
		mag, err := money.Abs(r.Amount.Amount)
		if err != nil {
			return nil, fmt.Errorf("recurring %q magnitude: %w", r.ID, err)
		}
		expected := len(smoothing.OccurrencesIn(r, start, end))
		if expected == 0 {
			continue
		}
		count, byTransfer, err := claimPostedMatchesWithRates(budget, posted, claimed, accountByID, r, mag, expected, start, end, targetCurrency, rates)
		if err != nil {
			return nil, err
		}
		paid := billPayments{byTransfer: byTransfer}
		if count < expected {
			one, err := rates.Convert(money.New(mag, r.Amount.Currency), targetCurrency)
			if err != nil {
				return nil, fmt.Errorf("convert recurring %q to %s: %w", r.ID, targetCurrency, err)
			}
			if paid.open, err = money.Mul(one.Amount, int64(expected-count)); err != nil {
				return nil, fmt.Errorf("scale recurring %q commitment: %w", r.ID, err)
			}
		}
		out[i] = paid
	}
	for i, r := range recurrings {
		paid, ok := out[i]
		if !ok || paid.open <= 0 {
			continue
		}
		paid, err := payInParts(paid, budget, r, posted, claimed, accountByID, start, end, targetCurrency, rates)
		if err != nil {
			return nil, err
		}
		out[i] = paid
	}
	return out, nil
}

// payInParts takes the payments that are smaller than the bill off what is
// still open. They count only when they say which bill they are for.
func payInParts(paid billPayments, budget domain.Budget, r domain.Recurring, posted []domain.Transaction, claimed []bool, accounts map[string]domain.Account, start, end time.Time, targetCurrency string, rates currency.Rates) (billPayments, error) {
	mag, err := money.Abs(r.Amount.Amount)
	if err != nil {
		return paid, fmt.Errorf("recurring %q magnitude: %w", r.ID, err)
	}
	tolerance := amountTolerance(mag)
	labelNorm := normalizeBillText(r.Label)
	for i, t := range posted {
		if paid.open <= 0 {
			break
		}
		if claimed[i] || !dateutil.InRange(t.Date, start, end) {
			continue
		}
		var part money.Money
		if t.IsTransfer() {
			if !transferPaysPart(budget, r, t, accounts, labelNorm) {
				continue
			}
			if part, err = t.Amount.AbsChecked(); err != nil {
				return paid, err
			}
		} else {
			// The bank takes an automatic payment whole, so a smaller purchase at
			// the same company is something else.
			if r.Autopay || !matchesBillLabel(labelNorm, t) || r.AccountID != "" && t.AccountID != r.AccountID {
				continue
			}
			var ok bool
			if part, ok, err = ContributionChecked(domain.Budget{CategoryID: r.CategoryID, Direction: budget.Direction}, t, nil); err != nil {
				return paid, err
			}
			if _, owned, err := ContributionChecked(budget, t, nil); err != nil || !owned || !ok {
				if err != nil {
					return paid, err
				}
				continue
			}
		}
		inBill, err := rates.Convert(part, r.Amount.Currency)
		if err != nil {
			continue // Without a rate nobody can say how much of the bill it paid.
		}
		if inBill.Amount <= 0 || inBill.Amount >= mag-tolerance {
			continue
		}
		converted, err := rates.Convert(part, targetCurrency)
		if err != nil {
			return paid, fmt.Errorf("convert part payment of %q to %s: %w", r.ID, targetCurrency, err)
		}
		claimed[i] = true
		paid.open -= converted.Amount
		sum := &paid.partsSpent
		if t.IsTransfer() {
			sum = &paid.byTransfer
		}
		if *sum, err = money.Add(*sum, converted.Amount); err != nil {
			return paid, fmt.Errorf("sum part payments of %q: %w", r.ID, err)
		}
	}
	// A bill is settled by about its amount, in parts as well as whole.
	one, err := rates.Convert(money.New(mag, r.Amount.Currency), targetCurrency)
	if err != nil {
		return paid, fmt.Errorf("convert recurring %q to %s: %w", r.ID, targetCurrency, err)
	}
	if paid.open <= amountTolerance(one.Amount) {
		paid.open = 0
	}
	return paid, nil
}

// transferPaysPart reports whether a transfer says that it pays this bill. A
// category alone says so only when the money went to a debt.
func transferPaysPart(budget domain.Budget, r domain.Recurring, t domain.Transaction, accounts map[string]domain.Account, labelNorm string) bool {
	matched, byLabel := transferMatchesRecurring(budget, r, t, accounts, labelNorm)
	if !matched || byLabel {
		return matched
	}
	if t.BillAccountID != "" && t.BillAccountID == r.AccountID {
		return true
	}
	to, ok := accounts[t.TransferAccountID]
	return ok && to.IsLiability()
}
