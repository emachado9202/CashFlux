// SPDX-License-Identifier: MIT

package budgeting

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

func usdMinor(minor int64) money.Money { return money.New(minor, "USD") }

func dayIn(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)
}

// loanBudget is a monthly budget of $1,000 with a loan bill of $900, due on the 5th.
func loanBudget() (domain.Budget, ViewInput) {
	budget := domain.Budget{ID: "home", CategoryID: "cat", Period: domain.PeriodMonthly, Limit: usdMinor(100000)}
	return budget, ViewInput{
		Base: "USD", Rates: currency.Rates{Base: "USD"},
		Period: ViewPeriod{Anchor: dayIn(time.December, 1), Now: dayIn(time.December, 20).Add(12 * time.Hour), WeekStart: time.Monday},
		Accounts: []domain.Account{
			{ID: "chk", Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD"},
			{ID: "loan", Class: domain.ClassLiability, Type: domain.TypeLoan, Currency: "USD"},
		},
		Recurring: []domain.Recurring{{ID: "bill", Label: "Loan payment", Amount: usdMinor(-90000), Cadence: domain.CadenceMonthly,
			NextDue: dayIn(time.December, 5), AccountID: "chk", CategoryID: "cat"}},
	}
}

func loanTransfer(day time.Time, minor int64) domain.Transaction {
	return domain.Transaction{ID: "pay-" + day.Format(time.DateOnly), AccountID: "chk", TransferAccountID: "loan", Date: day, Desc: "Loan payment", Amount: usdMinor(-minor)}
}

func purchase(day time.Time, minor int64) domain.Transaction {
	return domain.Transaction{ID: "buy-" + day.Format(time.DateOnly), AccountID: "chk", CategoryID: "cat", Date: day, Desc: "Shop", Amount: usdMinor(-minor)}
}

func TestBudgetCountsBillPaidByTransfer(t *testing.T) {
	budget, in := loanBudget()
	in.Transactions = []domain.Transaction{loanTransfer(dayIn(time.December, 5), 90000), purchase(dayIn(time.December, 8), 30000)}
	v := EvaluateViewBudget(budget, in)
	if !v.Valid || v.CommitmentError != nil {
		t.Fatalf("view failed: %+v", v)
	}
	st := v.Status
	if st.State != StateOver || st.Spent != usdMinor(120000) || st.Remaining != usdMinor(-20000) || st.Percent != 120 {
		t.Errorf("state %v, spent %v, remaining %v, %d%%; want over, $1,200, -$200, 120%%", st.State, st.Spent, st.Remaining, st.Percent)
	}
	if v.FreeAfterCommitted != usdMinor(-20000) {
		t.Errorf("free = %v, want -$200: the bill must be deducted once", v.FreeAfterCommitted)
	}
	bought := st.Purchases()
	if bought.Spent != usdMinor(30000) || bought.Limit != usdMinor(10000) || bought.Remaining != st.Remaining {
		t.Errorf("purchases = %v of %v", bought.Spent, bought.Limit)
	}
	start, end := dayIn(time.December, 1), dayIn(time.December, 31).AddDate(0, 0, 1)
	other, err := EvaluateRollupWithBills(budget, NewNettedLedger(in.Transactions), Bills{Recurring: in.Recurring, Accounts: in.Accounts}, start, end, in.Rates, nil)
	if err != nil || other.State != st.State || other.Spent != st.Spent || other.Remaining != st.Remaining {
		t.Errorf("other screens see %+v, %v", other, err)
	}

	budget.TrackingOnly = true
	if st := EvaluateViewBudget(budget, in).Status; st.Spent != usdMinor(30000) || st.State != StateOK {
		t.Errorf("a budget that only tracks: %+v", st)
	}
}

// What a month leaves for the next one leaves out the bills that transfers paid.
func TestLeftoversLeaveOutBillsPaidByTransfer(t *testing.T) {
	budget, in := loanBudget()
	in.Transactions = []domain.Transaction{loanTransfer(dayIn(time.November, 5), 90000), purchase(dayIn(time.November, 8), 3000)}
	in.ShowPrior = true

	pooled := in
	pooled.PoolRollover = true
	v := EvaluateViewBudget(budget, pooled)
	if v.PooledRollover != 7000 {
		t.Errorf("pooled leftover = %d, want 7000", v.PooledRollover)
	}
	if !v.HasPrior || v.Prior.Spent != usdMinor(93000) || v.Prior.Remaining != usdMinor(7000) {
		t.Errorf("last month = spent %v, left %v; want $930 and $70", v.Prior.Spent, v.Prior.Remaining)
	}

	budget.Rollover, budget.RolloverStart = true, dayIn(time.November, 1)
	v = EvaluateViewBudget(budget, in)
	if v.Carry != usdMinor(7000) || v.Status.Limit != usdMinor(107000) {
		t.Errorf("carried %v, limit %v; want $70 and $1,070", v.Carry, v.Status.Limit)
	}

	budget.Rollover = false
	in.Period.Anchor, in.Period.Now = dayIn(time.November, 1), dayIn(time.December, 2)
	plan, err := EvaluateSweep([]domain.Budget{budget}, in, SweepConfig{Enabled: true, BudgetIDs: []string{budget.ID}}, "", nil)
	if err != nil || plan.Total != usdMinor(7000) {
		t.Errorf("sweep = %v, %v; want $70", plan.Total, err)
	}
}
