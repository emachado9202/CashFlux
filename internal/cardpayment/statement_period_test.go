// SPDX-License-Identifier: MIT

package cardpayment

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// TestStatementPeriodDay31AcrossShortMonths guards against stepping from a day that was
// already moved to the end of a short month: calling dateutil.AddMonths on an already-clamped date
// (e.g. 2026-03-31 minus 1 month → 2026-03-03, or 2026-02-28 plus 1 month → 2026-03-28)
// caused March 1–2 to fall outside their own statement period and left a gap after March 28.
func TestStatementPeriodDay31AcrossShortMonths(t *testing.T) {
	acct := domain.Account{ID: "c1", DueDayOfMonth: 31}
	wantStart := time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)

	for _, day := range []time.Time{
		time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 30, 0, 0, 0, 0, time.UTC),
	} {
		p := StatementPeriod(acct, day)
		if !p.Start.Equal(wantStart) || !p.End.Equal(wantEnd) {
			t.Errorf("StatementPeriod(day=31, %s) = [%s, %s), want [%s, %s)",
				day.Format("2006-01-02"), p.Start.Format("2006-01-02"), p.End.Format("2006-01-02"),
				wantStart.Format("2006-01-02"), wantEnd.Format("2006-01-02"))
		}
		if day.Before(p.Start) || !day.Before(p.End) {
			t.Errorf("day %s is outside its own StatementPeriod [%s, %s)",
				day.Format("2006-01-02"), p.Start.Format("2006-01-02"), p.End.Format("2006-01-02"))
		}
	}
}

// Every day belongs to its own period, and one period ends where the next one starts.
func TestStatementPeriodsLeaveNoDayOut(t *testing.T) {
	for _, due := range []int{1, 15, 28, 29, 30, 31} {
		acct := domain.Account{ID: "c1", DueDayOfMonth: due}
		day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		for ; day.Year() < 2029; day = day.AddDate(0, 0, 1) {
			p := StatementPeriod(acct, day)
			if day.Before(p.Start) || !day.Before(p.End) {
				t.Fatalf("due day %d: %s is outside its period %v to %v", due, day.Format(time.DateOnly), p.Start, p.End)
			}
			if next := StatementPeriod(acct, p.End); !next.Start.Equal(p.End) {
				t.Fatalf("due day %d: the period after %v starts on %v", due, p.End, next.Start)
			}
		}
	}
}
