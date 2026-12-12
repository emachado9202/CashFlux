// SPDX-License-Identifier: MIT

package recurringview

import (
	"testing"
	"time"
)

func TestScheduleAdvancedPastComparesCalendarDays(t *testing.T) {
	day := func(d, h int) time.Time { return time.Date(2026, time.July, d, h, 0, 0, 0, time.UTC) }
	cases := []struct {
		name         string
		due, nextDue time.Time
		want         bool
	}{
		// A bill created today with a blank date was saved as today at noon.
		{name: "same day, next due later that day", due: day(1, 0), nextDue: day(1, 12), want: false},
		{name: "next due is a later day", due: day(1, 0), nextDue: day(2, 0), want: true},
		{name: "next due is the due day", due: day(1, 0), nextDue: day(1, 0), want: false},
		{name: "next due before due", due: day(5, 0), nextDue: day(1, 0), want: false},
		{name: "no next due", due: day(1, 0), nextDue: time.Time{}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := scheduleAdvancedPast(tc.due, tc.nextDue); got != tc.want {
				t.Fatalf("scheduleAdvancedPast(%v, %v) = %v, want %v", tc.due, tc.nextDue, got, tc.want)
			}
		})
	}
}
