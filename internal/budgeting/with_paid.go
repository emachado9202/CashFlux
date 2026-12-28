// SPDX-License-Identifier: MIT

package budgeting

import (
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// WithPaid returns the status with paid counted as spent: the bills of the
// budget that transfers paid. They are in no category, so the spending sum
// leaves them out, but their money is gone all the same. A saving budget and
// one that only tracks have no such bills and stay as they are.
func (s Status) WithPaid(paid money.Money) (Status, error) {
	if s.Budget.IsSaving() || s.Budget.TrackingOnly || !paid.IsPositive() {
		return s, nil
	}
	spent, err := s.Spent.Add(paid)
	if err != nil {
		return s, fmt.Errorf("add bills paid by transfer: %w", err)
	}
	remaining, err := s.Remaining.Sub(paid)
	if err != nil {
		return s, fmt.Errorf("deduct bills paid by transfer: %w", err)
	}
	s.Spent, s.Remaining, s.PaidByTransfer = spent, remaining, paid
	s.Percent = percent(spent, s.Limit)
	s.State = classifyDirected(s.Budget.Direction, spent, s.Limit, DefaultNearThreshold)
	return s, nil
}

// Purchases returns the status without the bills that transfers paid, in what
// was spent and in the limit alike. What compares single purchases, or the
// speed of spending, reads this one; Remaining is the same in both.
func (s Status) Purchases() Status {
	if !s.PaidByTransfer.IsPositive() {
		return s
	}
	s.Spent.Amount -= s.PaidByTransfer.Amount
	s.Limit.Amount -= s.PaidByTransfer.Amount
	s.PaidByTransfer = money.Zero(s.Spent.Currency)
	return s
}

// Bills is what a budget needs to know which of its bills transfers paid.
type Bills struct {
	Recurring []domain.Recurring
	Accounts  []domain.Account
}

// EvaluateRollupWithBills is EvaluateRollup with the bills that transfers paid
// counted as spent, as EvaluateViewBudget does. Whatever says whether a budget
// is over must use one of the two, or two screens contradict each other.
func EvaluateRollupWithBills(budget domain.Budget, all NettedLedger, bills Bills, start, end time.Time, rates currency.Rates, covers map[string]bool) (Status, error) {
	st, err := EvaluateRollup(budget, all, start, end, rates, DefaultNearThreshold, covers)
	if err != nil || budget.IsSaving() || budget.TrackingOnly {
		return st, err
	}
	scoped := budget
	scoped.CategoryIDs = ScopeOf(budget, covers).CategoryIDs
	paid, err := paidByTransferIn(scoped, bills.Recurring, all, bills.Accounts, start, end, st.Spent.Currency, rates)
	if err != nil {
		return Status{}, err
	}
	return st.WithPaid(paid)
}
