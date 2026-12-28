// SPDX-License-Identifier: MIT

package budgeting

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// A payment entered for a later day has not paid its bill yet: until that day
// its money stays reserved, whether a purchase or a transfer will pay it.
func TestBillDatedAheadStaysReserved(t *testing.T) {
	expense := purchase(dayIn(time.December, 29), 90000)
	expense.Desc = "Loan payment"
	for name, payment := range map[string]domain.Transaction{"expense": expense, "transfer": loanTransfer(dayIn(time.December, 29), 90000)} {
		t.Run(name, func(t *testing.T) {
			budget, in := loanBudget()
			in.Recurring[0].NextDue = dayIn(time.December, 29)
			in.Transactions = []domain.Transaction{payment}
			v := EvaluateViewBudget(budget, in)
			if v.Committed.Required != usdMinor(90000) || v.FreeAfterCommitted != usdMinor(10000) || !v.Status.Spent.IsZero() {
				t.Errorf("before its day: reserved %v, free %v, spent %v; want $900, $100, $0", v.Committed.Required, v.FreeAfterCommitted, v.Status.Spent)
			}
			in.Period.Now = dayIn(time.December, 29).Add(9 * time.Hour)
			v = EvaluateViewBudget(budget, in)
			if !v.Committed.Required.IsZero() || v.FreeAfterCommitted != usdMinor(10000) || v.Status.Spent != usdMinor(90000) {
				t.Errorf("on its day: reserved %v, free %v, spent %v; want $0, $100, $900", v.Committed.Required, v.FreeAfterCommitted, v.Status.Spent)
			}
		})
	}
}

// A yearly bill entered ahead does not take what was spent on other things to zero.
func TestSmoothedBillDatedAheadLeavesSpendingAlone(t *testing.T) {
	budget, in := loanBudget()
	in.Recurring = []domain.Recurring{{ID: "ins", Label: "Insurance", Amount: usdMinor(-60000), Cadence: domain.CadenceYearly,
		NextDue: dayIn(time.December, 29), AccountID: "chk", CategoryID: "cat", SmoothIntoBudgets: true}}
	ahead := purchase(dayIn(time.December, 29), 60000)
	ahead.Desc = "Insurance"
	in.Transactions = []domain.Transaction{purchase(dayIn(time.December, 8), 30000), ahead}
	if v := EvaluateViewBudget(budget, in); v.Status.Spent != usdMinor(30000) {
		t.Errorf("spent = %v, want $300", v.Status.Spent)
	}
}
