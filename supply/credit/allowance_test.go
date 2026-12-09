package credit

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestAllowancePeriod(t *testing.T) {
	for _, c := range []struct {
		name       string
		a          Allowance
		now        string
		start, end string
	}{
		{"refresh day", Allowance{Day: 15}, "2026-11-29T10:00:00Z", "2026-11-15T00:00:00Z", "2026-12-15T00:00:00Z"},
		{"on the refresh instant", Allowance{Day: 15}, "2026-11-15T00:00:00Z", "2026-11-15T00:00:00Z", "2026-12-15T00:00:00Z"},
		{"just before the refresh", Allowance{Day: 15}, "2026-11-14T23:59:59Z", "2026-10-15T00:00:00Z", "2026-11-15T00:00:00Z"},
		{"day 31 clamps to February", Allowance{Day: 31}, "2027-02-10T00:00:00Z", "2027-01-31T00:00:00Z", "2027-02-28T00:00:00Z"},
		{"day 31 after a short month", Allowance{Day: 31}, "2027-03-01T00:00:00Z", "2027-02-28T00:00:00Z", "2027-03-31T00:00:00Z"},
		{"day 29 in a leap year", Allowance{Day: 29}, "2028-02-10T00:00:00Z", "2028-01-29T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"day below 1 is the first", Allowance{Day: 0}, "2026-11-29T10:00:00Z", "2026-11-01T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"across a year", Allowance{Day: 10}, "2026-12-20T00:00:00Z", "2026-12-10T00:00:00Z", "2027-01-10T00:00:00Z"},
		{"time of day", Allowance{Day: 15, Clock: 9*time.Hour + 30*time.Minute}, "2026-11-15T09:00:00Z", "2026-10-15T09:30:00Z", "2026-11-15T09:30:00Z"},
		{"time of day past", Allowance{Day: 15, Clock: 9*time.Hour + 30*time.Minute}, "2026-11-15T09:30:00Z", "2026-11-15T09:30:00Z", "2026-12-15T09:30:00Z"},
		{"time of day out of range is midnight", Allowance{Day: 15, Clock: 25 * time.Hour}, "2026-11-29T10:00:00Z", "2026-11-15T00:00:00Z", "2026-12-15T00:00:00Z"},
		{"anchor ahead", Allowance{Anchor: at("2026-12-05T08:30:00Z")}, "2026-11-29T10:00:00Z", "2026-11-05T08:30:00Z", "2026-12-05T08:30:00Z"},
		{"anchor ahead by more than a month", Allowance{Anchor: at("2027-01-20T00:00:00Z")}, "2026-11-29T10:00:00Z", "2026-12-20T00:00:00Z", "2027-01-20T00:00:00Z"},
		{"anchor in the past repeats monthly", Allowance{Anchor: at("2026-01-10T08:00:00Z")}, "2026-11-29T10:00:00Z", "2026-11-10T08:00:00Z", "2026-12-10T08:00:00Z"},
		{"anchor on the 31st", Allowance{Anchor: at("2026-01-31T00:00:00Z")}, "2026-11-29T10:00:00Z", "2026-10-31T00:00:00Z", "2026-11-30T00:00:00Z"},
		{"anchor across a year", Allowance{Anchor: at("2027-01-03T00:00:00Z")}, "2026-12-20T00:00:00Z", "2026-12-03T00:00:00Z", "2027-01-03T00:00:00Z"},
		{"anchor overrides day and time", Allowance{Day: 20, Clock: time.Hour, Anchor: at("2026-01-10T08:00:00Z")}, "2026-11-29T10:00:00Z", "2026-11-10T08:00:00Z", "2026-12-10T08:00:00Z"},
		{"anchor in another zone", Allowance{Anchor: at("2026-01-10T08:00:00+05:00")}, "2026-11-29T10:00:00Z", "2026-11-10T03:00:00Z", "2026-12-10T03:00:00Z"},
	} {
		start, end := c.a.Period(at(c.now))
		if !start.Equal(at(c.start)) || !end.Equal(at(c.end)) {
			t.Errorf("%s: Period = [%s, %s), want [%s, %s)", c.name, start, end, c.start, c.end)
		}
		if start.Location() != time.UTC || end.Location() != time.UTC {
			t.Errorf("%s: Period not in UTC: [%s, %s)", c.name, start, end)
		}
	}
}
