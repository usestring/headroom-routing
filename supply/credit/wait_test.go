package credit

import (
	"testing"
	"time"
)

func TestExhaustedWait(t *testing.T) {
	now := at("2026-11-10T12:00:00Z")
	const recheck = 30 * time.Minute
	for _, c := range []struct {
		name       string
		retryAfter time.Duration
		refresh    time.Time
		want       time.Duration
	}{
		{"nothing known rechecks", 0, time.Time{}, recheck},
		{"a named wait longer than the recheck", 2 * time.Hour, now.Add(48 * time.Hour), 2 * time.Hour},
		{"a named wait no longer than the recheck", recheck, time.Time{}, recheck},
		{"the refresh over a named wait equal to the recheck", recheck, now.Add(3 * time.Hour), 3 * time.Hour},
		{"a short named wait rechecks", time.Minute, time.Time{}, recheck},
		{"a negative named wait is none", -time.Hour, time.Time{}, recheck},
		{"the refresh when nothing longer is named", 0, now.Add(48 * time.Hour), 48 * time.Hour},
		{"the refresh over a short named wait", time.Minute, now.Add(3 * time.Hour), 3 * time.Hour},
		{"a refresh within the recheck rechecks", 0, now.Add(recheck), recheck},
		{"a refresh just past the recheck", 0, now.Add(recheck + time.Nanosecond), recheck + time.Nanosecond},
		{"a past refresh rechecks", 0, now.Add(-time.Hour), recheck},
	} {
		if got := ExhaustedWait(c.retryAfter, c.refresh, recheck, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
