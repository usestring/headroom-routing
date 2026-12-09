package headroom

import (
	"math"
	"testing"
	"time"
)

var epoch = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func used(v float64) *float64 { return &v }

// week is a reading with the week used and resetting weekLeft from epoch,
// under a five-hour window used fiveHour.
func week(fiveHour, week float64, weekLeft time.Duration) Usage {
	return Usage{Windows: map[string]Window{
		FiveHour: {Utilization: used(fiveHour), ResetsAt: epoch.Add(5 * time.Hour)},
		SevenDay: {Utilization: used(week), ResetsAt: epoch.Add(weekLeft)},
	}}
}

func TestAssessRefusesReadingsThatCannotAuthorize(t *testing.T) {
	now := epoch
	for _, tc := range []struct {
		name   string
		change func(*Usage)
		reason string
	}{
		{"fresh", func(*Usage) {}, ""},
		{"stale", func(u *Usage) { u.ObservedAt = now.Add(-3 * time.Minute) }, "stale"},
		{"missing week", func(u *Usage) { delete(u.Windows, SevenDay) }, "unread"},
		{"unknown", func(u *Usage) {
			u.Windows[FiveHour] = Window{ResetsAt: now.Add(time.Hour)}
		}, "unread"},
		{"exhausted", func(u *Usage) {
			u.Windows[FiveHour] = Window{Utilization: used(100), ResetsAt: now.Add(time.Hour)}
		}, "limit"},
		{"week reserve", func(u *Usage) {
			u.Windows[SevenDay] = Window{Utilization: used(86), ResetsAt: now.Add(7 * 24 * time.Hour)}
		}, "reserve"},
		{"unused", func(u *Usage) { u.Windows[FiveHour] = Window{Utilization: used(0)} }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := week(20, 20, 7*24*time.Hour)
			tc.change(&u)
			st := Assess(u, now)
			if st.Usable != (tc.reason == "") || st.Reason != tc.reason {
				t.Fatalf("Assess = %+v, want reason %q", st, tc.reason)
			}
		})
	}
}

// Only the weekly window scores, however tight the five-hour one is: its
// score is the headroom left over the square of the hours until it resets.
func TestAssessScoresTheWeekAndClimbsAsItsResetNears(t *testing.T) {
	st := Assess(week(80, 70, 42*time.Hour), epoch)
	if !st.Usable || st.Window != SevenDay || !st.ResetsAt.Equal(epoch.Add(42*time.Hour)) {
		t.Fatalf("Assess = %+v", st)
	}
	// 95 less a reserve of 10 * 42/168 of the week, less the 70 used, over
	// 42 hours squared.
	if st.Headroom < 22.4 || st.Headroom > 22.6 || st.Score < 0.0127 || st.Score > 0.0128 {
		t.Fatalf("headroom %v score %v, want 22.5 and 0.01276", st.Headroom, st.Score)
	}
	if got := WindowScore(st.Headroom, 42*time.Hour); got != st.Score {
		t.Fatalf("WindowScore = %v, want the account's score %v", got, st.Score)
	}
	// The same headroom ten times nearer its reset scores a hundred times
	// higher; minutes from it the score is floored, not infinite.
	far, near := Assess(week(5, 50, 40*time.Hour), epoch), Assess(week(5, 50, 4*time.Hour), epoch)
	if ratio := near.Score / far.Score; ratio < 100 || ratio > 110 {
		t.Fatalf("score ratio %v for a reset ten times nearer", ratio)
	}
	if last := Assess(week(5, 50, time.Minute), epoch); math.IsInf(last.Score, 0) || last.Score > 16*45 {
		t.Fatalf("score a minute from reset = %v", last.Score)
	}
}

func TestAssessRanksTheQuotaClosestToBeingLost(t *testing.T) {
	fresh := 7 * 24 * time.Hour
	for _, tc := range []struct {
		name      string
		win, lose Usage
	}{
		{"same reset: the more headroom", week(5, 10, fresh), week(5, 60, fresh)},
		{"the sooner reset, with headroom left", week(5, 40, 30*time.Hour), week(5, 10, fresh)},
		{"a sooner reset with little left loses", week(5, 10, 48*time.Hour), week(5, 85, 24*time.Hour)},
		{"a nearer reset with less left beats a later one with more", week(5, 80, 12*time.Hour), week(5, 10, 48*time.Hour)},
		{"an hour from reset outscores two days", week(5, 90, time.Hour), week(5, 10, 48*time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			win, lose := Assess(tc.win, epoch), Assess(tc.lose, epoch)
			if !win.Usable || !lose.Usable || win.Score <= lose.Score {
				t.Fatalf("win %+v, lose %+v", win, lose)
			}
		})
	}
}

func TestWorthSwitchingOnlyForAMuchHigherScore(t *testing.T) {
	score := func(u Usage) float64 { return Assess(u, epoch).Score }
	if from, to := score(week(5, 10, 7*24*time.Hour)), score(week(5, 40, 30*time.Hour)); !WorthSwitching(from, to) {
		t.Fatalf("%v to %v: a much higher score did not switch", from, to)
	}
	if from, to := score(week(5, 10, 48*time.Hour)), score(week(5, 12, 40*time.Hour)); to <= from || WorthSwitching(from, to) {
		t.Fatalf("%v to %v: want a higher score inside the margin, not switched", from, to)
	}
}

func TestAssessUsesFixedExpirationBeforeTheNextReset(t *testing.T) {
	u := week(20, 20, 7*24*time.Hour)
	u.ExpiresAt = epoch.Add(time.Hour)
	st := Assess(u, epoch)
	if !st.Usable || !st.ResetsAt.Equal(u.ExpiresAt) || st.Score != WindowScore(st.Headroom, time.Hour) {
		t.Fatalf("Assess = %+v, want the subscription expiration as the quota deadline", st)
	}
	if ordinary := Assess(week(20, 20, 7*24*time.Hour), epoch); st.Score <= ordinary.Score {
		t.Fatalf("expiring score %v must exceed ordinary score %v", st.Score, ordinary.Score)
	}
	u.ExpiresAt = epoch.Add(8 * 24 * time.Hour)
	if got := Assess(u, epoch); got != Assess(week(20, 20, 7*24*time.Hour), epoch) {
		t.Fatalf("a later expiration changed the next reset: %+v", got)
	}
}

func TestAssessRejectsExpiredSubscriptions(t *testing.T) {
	for _, until := range []time.Duration{-time.Second, 0, time.Nanosecond} {
		u := week(20, 20, 7*24*time.Hour)
		u.ExpiresAt = epoch.Add(until)
		st := Assess(u, epoch)
		if until <= 0 {
			if st.Usable || st.Reason != "expired" || st.Score != 0 || !st.ResetsAt.Equal(u.ExpiresAt) {
				t.Fatalf("Assess at %v = %+v, want expired", until, st)
			}
		} else if !st.Usable || math.IsInf(st.Score, 0) {
			t.Fatalf("Assess before expiration = %+v, want usable with a finite score", st)
		}
	}
}

func TestProtectedCapacitySeparatesOrdinaryAndSensitiveWork(t *testing.T) {
	u := week(70, 70, 7*24*time.Hour)
	options := Options{ReservedCapacity: map[string]float64{FiveHour: 20, SevenDay: 10}}
	if got := AssessWithOptions(u, epoch, options); got.Usable || got.Reason != "reserved_capacity" || got.Window != FiveHour {
		t.Fatalf("ordinary assessment = %+v", got)
	}
	options.UseReservedCapacity = true
	if got := AssessWithOptions(u, epoch, options); !got.Usable || got != Assess(u, epoch) {
		t.Fatalf("sensitive assessment = %+v", got)
	}
	if got := AssessWithOptions(week(86, 70, 7*24*time.Hour), epoch, options); got.Usable || got.Reason != "reserve" {
		t.Fatalf("sensitive work crossed safety reserve: %+v", got)
	}
	if got := AssessWithOptions(week(20, 100, 7*24*time.Hour), epoch, options); got.Usable || got.Reason != "limit" {
		t.Fatalf("sensitive work crossed quota: %+v", got)
	}
}

func TestProtectedCapacityChangesWeeklyRankingAndMargin(t *testing.T) {
	u := week(20, 60, 42*time.Hour)
	options := Options{ReservedCapacity: map[string]float64{SevenDay: 20}}
	before, after := Assess(u, epoch), AssessWithOptions(u, epoch, options)
	if !after.Usable || after.Headroom != before.Headroom-20 || after.Score >= before.Score || after.Margin != after.Headroom {
		t.Fatalf("before %+v, after %+v", before, after)
	}
	u.Windows["seven_day_model"] = Window{Utilization: used(40), ResetsAt: epoch.Add(42 * time.Hour)}
	options.ReservedCapacity["seven_day_model"] = 45
	if got := AssessWithOptions(u, epoch, options); !got.Usable || got.Window != "seven_day_model" || got.Headroom != 7.5 {
		t.Fatalf("additional weekly limit = %+v", got)
	}
}

func TestProtectedCapacityDoesNotAuthorizeInvalidReadings(t *testing.T) {
	options := Options{UseReservedCapacity: true, ReservedCapacity: map[string]float64{SevenDay: 20}}
	u := week(20, 20, time.Hour)
	u.ObservedAt = epoch.Add(-3 * time.Minute)
	if got := AssessWithOptions(u, epoch, options); got.Usable || got.Reason != "stale" {
		t.Fatalf("stale reading = %+v", got)
	}
	u.ObservedAt = epoch
	w := u.Windows[SevenDay]
	w.Utilization = nil
	u.Windows[SevenDay] = w
	if got := AssessWithOptions(u, epoch, options); got.Usable || got.Reason != "unread" {
		t.Fatalf("unknown utilization = %+v", got)
	}
}

func TestProtectedCapacityRejectsInvalidOptions(t *testing.T) {
	for _, reserve := range []map[string]float64{
		{FiveHour: -1}, {SevenDay: 101}, {SevenDay: math.NaN()}, {FiveHour: math.Inf(1)}, {"seven_days": 10},
	} {
		for _, access := range []bool{false, true} {
			got := AssessWithOptions(week(10, 10, time.Hour), epoch, Options{ReservedCapacity: reserve, UseReservedCapacity: access})
			if got.Usable || got.Reason != "invalid_options" {
				t.Fatalf("options %+v, access %v: %+v", reserve, access, got)
			}
		}
	}
}

// The rules headroom applies to a reading before the quota package judges it.
func TestAssessKeepsHeadroomsReadingRules(t *testing.T) {
	// A reset more than a period away counts as one period away.
	far := week(20, 20, 8*24*time.Hour)
	if st := Assess(far, epoch); !st.Usable || !st.ResetsAt.Equal(epoch.Add(8*24*time.Hour)) ||
		st.Score != WindowScore(st.Headroom, 7*24*time.Hour) {
		t.Fatalf("a reset beyond its period = %+v", st)
	}
	// A reading a minute old whose reset is a whole period from the call.
	old := week(20, 20, 7*24*time.Hour)
	old.ObservedAt = epoch.Add(-time.Minute)
	if st := Assess(old, epoch); !st.Usable {
		t.Fatalf("a reading a minute old = %+v", st)
	}
	// Its windows are judged as of the call: a whole week from now keeps the
	// whole 15% reserve, which 85% used reaches.
	old.Windows[SevenDay] = Window{Utilization: used(85), ResetsAt: epoch.Add(7 * 24 * time.Hour)}
	if st := Assess(old, epoch); st.Usable || st.Reason != "reserve" {
		t.Fatalf("a reading a minute old at the reserve = %+v", st)
	}
	// A used window without a reset has passed its reset.
	passed := week(20, 20, 7*24*time.Hour)
	passed.Windows[FiveHour] = Window{Utilization: used(20)}
	if st := Assess(passed, epoch); st.Usable || st.Reason != "stale" || st.Window != FiveHour {
		t.Fatalf("a used window without a reset = %+v", st)
	}
	// A stale reading is stale even when it lacks a window.
	stale := week(20, 20, 7*24*time.Hour)
	stale.ObservedAt = epoch.Add(-3 * time.Minute)
	delete(stale.Windows, SevenDay)
	if st := Assess(stale, epoch); st.Reason != "stale" {
		t.Fatalf("a stale reading missing a window = %+v", st)
	}
	// A reading observed after the call is stale.
	future := week(20, 20, 7*24*time.Hour)
	future.ObservedAt = epoch.Add(time.Second)
	if st := Assess(future, epoch); st.Reason != "stale" {
		t.Fatalf("a reading from the future = %+v", st)
	}
	// The first window by name that cannot be judged names the reason.
	first := week(20, 20, 7*24*time.Hour)
	first.Windows[FiveHour] = Window{Utilization: used(20), ResetsAt: epoch.Add(-time.Minute)}
	first.Windows[SevenDay] = Window{ResetsAt: epoch.Add(time.Hour)}
	if st := Assess(first, epoch); st.Reason != "stale" || st.Window != FiveHour {
		t.Fatalf("a stale window before an unread one = %+v", st)
	}
	// Of the refusing windows, the one whose quota returns last names the
	// reason, with its reset as read.
	shut := week(100, 100, 6*24*time.Hour)
	if st := Assess(shut, epoch); st.Reason != "limit" || st.Window != SevenDay ||
		!st.ResetsAt.Equal(epoch.Add(6*24*time.Hour)) {
		t.Fatalf("two spent windows = %+v", st)
	}
}

// Windows whose headroom is equal in points tie by name, whatever the error
// in the shares they are computed from.
func TestAssessTiesInPointsByName(t *testing.T) {
	u := week(5, 85, 144*time.Hour)
	u.Windows["seven_day_model"] = Window{Utilization: used(90), ResetsAt: epoch.Add(60 * time.Hour)}
	st := Assess(u, epoch)
	if !st.Usable || st.MarginWindow != SevenDay || st.Window != SevenDay || st.Margin != st.Headroom {
		t.Fatalf("Assess = %+v, want the week to win both ties", st)
	}
	same := week(5, 50, 42*time.Hour)
	same.Windows["seven_day_model"] = Window{Utilization: used(50), ResetsAt: epoch.Add(42 * time.Hour)}
	if st := Assess(same, epoch); st.Window != SevenDay {
		t.Fatalf("Assess = %+v, want the week to win a tied score", st)
	}
}

func TestCeilingFollowsTheTaper(t *testing.T) {
	for _, tc := range []struct {
		left time.Duration
		want float64
	}{
		{7 * 24 * time.Hour, 85}, {42 * time.Hour, 92.5}, {0, 95}, {8 * 24 * time.Hour, 85}, {-time.Hour, 95},
	} {
		if got := Ceiling(tc.left, 7*24*time.Hour); got != tc.want {
			t.Errorf("Ceiling(%v) = %v, want %v", tc.left, got, tc.want)
		}
	}
}
