package credit

import "time"

// Allowance is a key's prepaid credit: Amount credits per period, refreshed
// monthly. Unused credit is lost at each refresh. The period ends on Day of
// each month at Clock past midnight UTC, with Day clamped to the month's
// length, or, when Anchor is set, at Anchor and the same day and time of each
// later month.
type Allowance struct {
	// Amount is the credit each period holds. A key whose Amount is not
	// positive admits nothing.
	Amount float64
	// Day is the day of the month the period ends on; a day past the
	// month's last is its last, and one below 1 is the first.
	Day int
	// Clock is the time of day, past midnight UTC, the period ends at. One
	// outside [0, 24h) is midnight.
	Clock time.Duration
	// Anchor, when set, is a refresh instant. It overrides Day and Clock
	// with its own day and time of day.
	Anchor time.Time
}

// monthDate is day of month y/m at clock, with day clamped to the month's
// length. Month 0 is December of the year before.
func monthDate(y int, m time.Month, day int, clock time.Duration) time.Time {
	first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(max(day, 1), last)-1).Add(clock)
}

// Period is the credit period containing now: [start, end). An anchor in the
// future ends the period there, so a refresh date moved later lengthens the
// current period rather than starting a new one.
func (a Allowance) Period(now time.Time) (start, end time.Time) {
	now = now.UTC()
	day, clock := a.Day, a.Clock
	if clock < 0 || clock >= 24*time.Hour {
		clock = 0
	}
	y, m := now.Year(), now.Month()
	if !a.Anchor.IsZero() {
		anchor := a.Anchor.UTC()
		day = anchor.Day()
		clock = anchor.Sub(time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.UTC))
		if anchor.After(now) {
			return monthDate(anchor.Year(), anchor.Month()-1, day, clock), anchor
		}
	}
	end = monthDate(y, m, day, clock)
	if !end.After(now) {
		end = monthDate(y, m+1, day, clock)
	}
	ey, em := end.Year(), end.Month()
	return monthDate(ey, em-1, day, clock), end
}
