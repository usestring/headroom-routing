package forecast

import (
	"math"
	"slices"
	"testing"
	"time"
)

var fhNow = time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)

// shortLen is the short window's length in these tests, and fallbackCap
// the Cap ShortCaps falls back to.
const (
	shortLen    = 5 * time.Hour
	fallbackCap = 0.2
)

func fhAt(h float64) time.Time { return fhNow.Add(time.Duration(h * float64(time.Hour))) }

// Four accounts with half a week left each, whose short window holds a quarter
// of a week: at 0.5 a week per hour they serve two hours before every short
// window is full, though the weekly quota would last four.
func TestRefusalsStartWhenTheShortWindowsFill(t *testing.T) {
	var accts []ServeAccount
	for range 4 {
		accts = append(accts, ServeAccount{Weight: 1, U: 0.5, Ceiling: 1, Reset: fhAt(100), Window: 168 * time.Hour,
			Short: ShortLimit{Length: shortLen, Cap: 0.25}})
	}
	at, ok := RefusalStart(fhNow, fhAt(48), accts, 0.5)
	if !ok || at.Before(fhAt(1.8)) || at.After(fhAt(2.2)) {
		t.Fatalf("refusals at %v (%v), want about 2 h in", at.Sub(fhNow), ok)
	}
	for i := range accts {
		accts[i].Short = ShortLimit{}
	}
	at, ok = RefusalStart(fhNow, fhAt(48), accts, 0.5)
	if !ok || at.Before(fhAt(3.8)) || at.After(fhAt(4.2)) {
		t.Fatalf("without short windows: refusals at %v (%v), want the long-window run-out, about 4 h in", at.Sub(fhNow), ok)
	}
}

// An account whose short window is full serves nothing until it resets; a
// window that has reset is empty again.
func TestShortWindowResets(t *testing.T) {
	full := ServeAccount{Weight: 1, U: 0.1, Ceiling: 1, Short: ShortLimit{Length: shortLen, Cap: 0.2, U: 1, Reset: fhAt(1)}}
	if Usable(full.U, full.Ceiling, full.Short, fhNow) || !Usable(full.U, full.Ceiling, full.Short, fhAt(1)) {
		t.Fatal("a full short window must be unusable until its reset and usable after")
	}
	at, ok := RefusalStart(fhNow, fhAt(10), []ServeAccount{full}, 0.05)
	if !ok || !at.Equal(fhNow) {
		t.Fatalf("refusals at %v (%v), want now", at, ok)
	}
	// After the reset it serves 0.2 (one window) in 4 h at 0.05/h, then its
	// new window, started at the reset, is full until 1 h + 5 h.
	at, ok = RefusalStart(fhAt(1), fhAt(20), []ServeAccount{full}, 0.05)
	if !ok || at.Before(fhAt(4.8)) || at.After(fhAt(5.2)) {
		t.Fatalf("after the reset: refusals at %v, want about 5 h", at.Sub(fhNow))
	}
	if Usable(0.996, 1, ShortLimit{}, fhNow) {
		t.Fatal("an account at its weekly ceiling is not usable")
	}
}

func TestServeRate(t *testing.T) {
	if got := ServeRate(0.6, ShortLimit{Length: shortLen, Cap: 0.25}); math.Abs(got-0.05) > 1e-9 {
		t.Fatalf("rate %v, want one quarter week per 5 h", got)
	}
	if got := ServeRate(0.1, ShortLimit{Length: shortLen, Cap: 0.25}); math.Abs(got-0.02) > 1e-9 {
		t.Fatalf("rate %v, want the weekly room over 5 h", got)
	}
	if got := ServeRate(0.3, ShortLimit{}); got != 0.3 {
		t.Fatalf("no short window: rate %v, want all the room", got)
	}
	if got := ServeRate(-0.1, ShortLimit{Length: shortLen, Cap: 0.25}); got != 0 {
		t.Fatalf("over the ceiling: rate %v", got)
	}
}

// 7ca3f9fd on 2026-12-05: 0.06 of its week at 22Z, 0.22 at 03:05Z. An unread
// short window is estimated from the week's rise over the last 5-6 hours.
func TestShortUseFromLong(t *testing.T) {
	start := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	nan := Reading{U: math.NaN()}
	// Hours 18Z to 02Z; 23Z unread.
	hourly := []Reading{{U: 0.05}, {U: 0.06}, {U: 0.06}, {U: 0.06}, {U: 0.06}, nan, {U: 0.06}, {U: 0.11}, {U: 0.13}}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 5, h, m, 0, 0, time.UTC) }
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

	// From the 21Z hour's reading (it ended 22:00, before 22:05).
	if got := ShortUseFromLong(hourly, nil, start, 0.22, 0.25, shortLen, at(3, 5)); !near(got, 0.16/0.25) {
		t.Fatalf("03:05: %v, want 0.16 of the week over 0.25", got)
	}
	// Five hours later only the rise since 02Z counts.
	later := append(slices.Clone(hourly), Reading{U: 0.22}, Reading{U: 0.22}, Reading{U: 0.22}, Reading{U: 0.22}, Reading{U: 0.22})
	if got := ShortUseFromLong(later, nil, start, 0.22, 0.25, shortLen, at(8, 30)); !near(got, 0.09/0.25) {
		t.Fatalf("08:30: %v, want the rise from 0.13", got)
	}
	if got := ShortUseFromLong(later, nil, start, 0.22, 0.25, shortLen, at(9, 30)); got != 0 {
		t.Fatalf("09:30: %v, want 0 once the use is over 5 h old", got)
	}
	// The week resets in between: the new window's rise counts.
	reset := []Reading{{U: 0.9}, {U: 0.95}, {U: 0.02}}
	if got := ShortUseFromLong(reset, nil, start, 0.07, 0.25, shortLen, start.Add(5*time.Hour)); !near(got, 0.1/0.25) {
		t.Fatalf("across the reset: %v, want 0.05 + 0.05 over 0.25", got)
	}
	// No history at all: only what is seen counts.
	if got := ShortUseFromLong(nil, nil, start, 0.4, 0.25, shortLen, start); got != 0 {
		t.Fatalf("one reading: %v", got)
	}
	// A short reading of a window still running is a floor: 0.7 at 02Z, then
	// 0.09 more of the week over 0.25.
	short := slices.Repeat([]Reading{nan}, len(hourly))
	short[len(short)-1] = Reading{U: 0.7, Reset: at(4, 0)}
	if got := ShortUseFromLong(hourly, short, start, 0.22, 0.25, shortLen, at(3, 5)); !near(got, 0.7+0.09/0.25) {
		t.Fatalf("from the short reading: %v", got)
	}
	if got := ShortUseFromLong(hourly, short, start, 0.22, 0.25, shortLen, at(4, 0)); !near(got, 0.16/0.25) {
		t.Fatalf("once that window ended: %v, want the rolling rise", got)
	}
	if got := ShortUseFromLong(hourly, nil, start, 0.22, 0, shortLen, at(3, 5)); got != 0 {
		t.Fatalf("no short window: %v", got)
	}
}

// The long window rises 0.01 an hour while the short one rises 0.04: a short
// window holds a quarter of a week. Hours across a short reset, and hours
// with the short window full, are left out.
func TestShortCapOf(t *testing.T) {
	var long, short []Reading
	lu, su := 0.1, 0.0
	sr := fhAt(5)
	for h := range 40 {
		if h > 0 && h%5 == 0 {
			su, sr = 0, sr.Add(5*time.Hour)
		}
		long = append(long, Reading{U: lu, Reset: fhAt(100)})
		short = append(short, Reading{U: su, Reset: sr})
		lu += 0.01
		su += 0.04
	}
	// A full short window with long-window use the short one cannot show.
	short[20].U, short[21].U = 1, 1
	c, ev := ShortCapOf(long, short)
	if math.Abs(c-0.25) > 1e-6 || ev < 1 {
		t.Fatalf("cap %v evidence %v, want 0.25 with over a window of evidence", c, ev)
	}
	// Any reading of its own is the account's Cap, however few; one with
	// none gets the median of the measured, not their evidence-weighted
	// mean (0.25 here, the heavy user's).
	got := ShortCaps([]float64{c, 0.6, 0.5, 0, 0.5}, []float64{ev, 0.05, 0.1, 0, 0.1}, []bool{true, true, true, true, false}, fallbackCap)
	for i, want := range []float64{0.25, 0.6, 0.5, 0.5, 0} {
		if math.Abs(got[i]-want) > 1e-6 {
			t.Fatalf("caps %v: account %d has %v, want %v (its own, its own, its own, the median, none)", got, i, got[i], want)
		}
	}
	if got := ShortCaps([]float64{0}, []float64{0}, []bool{true}, fallbackCap); got[0] != fallbackCap {
		t.Fatalf("no evidence: %v, want the default", got)
	}
}

// The Monte Carlo: four accounts, each using 0.02 of a week an hour with
// half a week left, run out of weekly quota in about a day; with a short window
// holding 0.05 of a week each serves at most 0.01 an hour, so refusals start
// within hours, long before the run-out.
func TestMonteCarloRefusesBeforeTheWeekRunsOut(t *testing.T) {
	m := FitSeasonal(mcStart, [][]float64{synthetic(21, flat(0.02), 0.002, 3)}, Season{Mode: SeasonFlat}).Models[0]
	now := mcStart.Add(21 * 24 * time.Hour)
	mk := func(cap float64) []MCAccount {
		var as []MCAccount
		for range 4 {
			as = append(as, MCAccount{Provider: "p1", Pool: "main", Origin: "main", Weight: 1, U: 0.5, Ceiling: 1,
				Reset: now.Add(100 * time.Hour), Window: 168 * time.Hour, Model: m, Short: ShortLimit{Length: shortLen, Cap: cap}})
		}
		return as
	}
	cfg := MCConfig{Now: now, Hours: 72, Paths: 200, Seed: 1, NoFans: true}
	with := MonteCarlo(mk(0.05), cfg).Pools[0]
	if with.PRefuse < 0.95 || with.RefuseHours.P50 > 4 {
		t.Fatalf("with short windows: p %v at %v h, want refusals within hours", with.PRefuse, with.RefuseHours.P50)
	}
	if !(with.RunOutHours.P50 > with.RefuseHours.P50+10) {
		t.Fatalf("weekly run-out %v h should come long after refusals %v h", with.RunOutHours.P50, with.RefuseHours.P50)
	}
	without := MonteCarlo(mk(0), cfg).Pools[0]
	if without.RefuseHours.P50 < 20 || without.RefuseHours.P50 > 30 {
		t.Fatalf("without short windows: refusals at %v h, want the long-window run-out, about a day", without.RefuseHours.P50)
	}

	// A claim now of an account whose short window is full adds about one short
	// window (0.2 of a week here, 2.5 h of the pool's 0.08 an hour), not
	// its half week: refusals move by hours, not days.
	full := mk(0.2)
	for i := range full {
		full[i].Short.U, full[i].Short.Reset = 1, now.Add(4*time.Hour)
	}
	base := MonteCarlo(full, cfg).Pools[0]
	full[0].ClaimAt = now
	claimed := MonteCarlo(full, cfg).Pools[0]
	if base.RefuseHours.P50 != 0 {
		t.Fatalf("every short window full: refusals at %v h, want now", base.RefuseHours.P50)
	}
	if d := claimed.RefuseHours.P50 - base.RefuseHours.P50; d < 1.5 || d > 3.5 {
		t.Fatalf("a claim moved refusals by %v h, want about one short window's worth (2.5 h at 0.08/h)", d)
	}
}

// An account cooling down serves nothing until it is back, then serves: a
// pool whose other account runs dry in 2 h refuses then only when the
// cooling one is not back by then.
func TestRefusalsWaitForAnAccountComingBack(t *testing.T) {
	small := ServeAccount{Weight: 1, U: 0.8, Ceiling: 1}
	back := ServeAccount{Weight: 1, U: 0.2, Ceiling: 1, From: fhAt(1)}
	at, ok := RefusalStart(fhNow, fhAt(24), []ServeAccount{small, back}, 0.1)
	if !ok || at.Before(fhAt(9.8)) || at.After(fhAt(10.2)) {
		t.Fatalf("back in 1 h: refusals at %v (%v), want both weeks spent, about 10 h in", at.Sub(fhNow), ok)
	}
	back.From = fhAt(3)
	at, ok = RefusalStart(fhNow, fhAt(24), []ServeAccount{small, back}, 0.1)
	if !ok || !at.Equal(fhAt(2)) {
		t.Fatalf("back in 3 h: refusals at %v (%v), want 2 h in, when the other runs dry", at.Sub(fhNow), ok)
	}
}
