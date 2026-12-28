// SPDX-License-Identifier: MIT

package budgeting

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// Each period counts once, in the month after the one in which it ended.
func TestPooledLeftoverCountsEachEndedPeriodOnce(t *testing.T) {
	in := func(day time.Time, txns ...domain.Transaction) ViewInput {
		_, in := loanBudget()
		in.Recurring, in.PoolRollover, in.Transactions = nil, true, txns
		in.Period = ViewPeriod{Anchor: day, Now: day, WeekStart: time.Sunday}
		return in
	}
	date := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	budget := func(period domain.Period, limit int64) domain.Budget {
		return domain.Budget{ID: "b", CategoryID: "cat", Period: period, Limit: usdMinor(limit)}
	}
	summer := purchase(date(2026, time.August, 15), 40000)
	for _, tt := range []struct {
		name   string
		budget domain.Budget
		in     ViewInput
		want   int64
	}{
		// Weeks from Sunday that end in November: 1, 8, 15 and 22. The one of the
		// 8th went over and adds nothing.
		{"weeks of last month", budget(domain.PeriodWeekly, 2500), in(date(2026, time.December, 27), purchase(date(2026, time.November, 10), 8900)), 7500},
		{"the same on another day of the month", budget(domain.PeriodWeekly, 2500), in(date(2026, time.December, 2), purchase(date(2026, time.November, 10), 8900)), 7500},
		{"month", budget(domain.PeriodMonthly, 50000), in(date(2026, time.September, 10), summer), 10000},
		{"quarter, month after it", budget(domain.PeriodQuarterly, 60000), in(date(2026, time.October, 15), summer), 20000},
		{"quarter, one month later", budget(domain.PeriodQuarterly, 60000), in(date(2026, time.November, 15), summer), 0},
		{"year, in January", budget(domain.PeriodYearly, 120000), in(date(2027, time.January, 15), summer), 80000},
		{"year, in February", budget(domain.PeriodYearly, 120000), in(date(2027, time.February, 15), summer), 0},
		{"saving", domain.Budget{ID: "s", CategoryID: "cat", Period: domain.PeriodMonthly, Limit: usdMinor(50000), Direction: domain.DirectionSave}, in(date(2026, time.September, 10)), 0},
		{"tracking only", domain.Budget{ID: "t", CategoryID: "cat", Period: domain.PeriodMonthly, Limit: usdMinor(50000), TrackingOnly: true}, in(date(2026, time.September, 10)), 0},
	} {
		if v := EvaluateViewBudget(tt.budget, tt.in); !v.Valid || v.PooledRollover != tt.want {
			t.Errorf("%s: pooled %d, want %d (%v)", tt.name, v.PooledRollover, tt.want, v.Error)
		}
	}
}
