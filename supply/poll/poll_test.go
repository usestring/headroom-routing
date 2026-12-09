package poll

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// fixed always draws u and counts its draws.
type fixed struct {
	u     float64
	draws int
}

func (r *fixed) Float64() float64 { r.draws++; return r.u }

func TestDefaultSchedule(t *testing.T) {
	d := DefaultSchedule()
	if d.Interval != 15*time.Minute || d.Jitter != 0.5 || d.MinGap != 3*time.Minute || d.MaxBackoff != time.Hour {
		t.Fatalf("defaults = %v ±%v, gap %v, backoff %v; want 15m ±0.5, gap 3m, backoff 1h", d.Interval, d.Jitter, d.MinGap, d.MaxBackoff)
	}
	if d.IdleAfter != time.Hour || d.IdleCap != time.Hour || d.DormantAfter != 6*time.Hour || d.DormantInterval != time.Hour {
		t.Fatalf("activity tiers = %+v", d)
	}
	if d.CoolingInterval != 15*time.Minute || d.SoonSpread != 2*time.Minute || d.NeverDormant {
		t.Fatalf("cooling, spread = %+v", d)
	}
	// Zero fields take the defaults, except Jitter, where zero means none.
	want := d
	want.Jitter = 0
	if got := (Schedule{}).resolved(); got != want {
		t.Fatalf("zero schedule resolves to %+v, want %+v", got, want)
	}
}

func TestResolved(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   Schedule
		want func(Schedule) bool
	}{
		{"min gap follows a short interval", Schedule{Interval: 2 * time.Minute}, func(s Schedule) bool { return s.MinGap == 2*time.Minute }},
		{"min gap keeps its default under a long interval", Schedule{Interval: 5 * time.Minute}, func(s Schedule) bool { return s.MinGap == 3*time.Minute }},
		{"max backoff never below the interval", Schedule{Interval: 2 * time.Hour}, func(s Schedule) bool { return s.MaxBackoff == 2*time.Hour }},
		{"max backoff below the interval takes the default", Schedule{Interval: 5 * time.Minute, MaxBackoff: time.Minute}, func(s Schedule) bool { return s.MaxBackoff == time.Hour }},
		{"jitter of one takes the default", Schedule{Jitter: 1}, func(s Schedule) bool { return s.Jitter == 0.5 }},
		{"negative jitter takes the default", Schedule{Jitter: -0.1}, func(s Schedule) bool { return s.Jitter == 0.5 }},
		{"NaN jitter takes the default", Schedule{Jitter: math.NaN()}, func(s Schedule) bool { return s.Jitter == 0.5 }},
		{"jitter in range stays", Schedule{Jitter: 0.2}, func(s Schedule) bool { return s.Jitter == 0.2 }},
		{"set fields stay", Schedule{SoonSpread: time.Second, CoolingInterval: time.Minute, NeverDormant: true}, func(s Schedule) bool {
			return s.SoonSpread == time.Second && s.CoolingInterval == time.Minute && s.NeverDormant
		}},
	} {
		if got := tc.in.resolved(); !tc.want(got) {
			t.Errorf("%s: resolved %+v", tc.name, got)
		}
	}
}

func TestBackoff(t *testing.T) {
	short := Schedule{Interval: 5 * time.Minute, Jitter: 0.2}
	for _, tc := range []struct {
		s        Schedule
		failures int
		want     time.Duration
	}{
		{DefaultSchedule(), -1, 15 * time.Minute},
		{DefaultSchedule(), 0, 15 * time.Minute},
		{DefaultSchedule(), 1, 30 * time.Minute},
		{DefaultSchedule(), 2, time.Hour},
		{DefaultSchedule(), 3, time.Hour},
		{DefaultSchedule(), 5000, time.Hour},
		{short, 1, 10 * time.Minute},
		{short, 2, 20 * time.Minute},
		{short, 3, 40 * time.Minute},
		{short, 4, time.Hour},
	} {
		if got := tc.s.Backoff(tc.failures); got != tc.want {
			t.Errorf("Backoff(%d) at %v = %v, want %v", tc.failures, tc.s.Interval, got, tc.want)
		}
	}
}

// A backoff or jittered gap past the longest Duration holds there instead of
// wrapping negative.
func TestLongestBackoffHolds(t *testing.T) {
	const longest = time.Duration(math.MaxInt64)
	for _, s := range []Schedule{
		{Interval: time.Hour, MaxBackoff: longest, Jitter: 0.5},
		{Interval: longest, Jitter: 0.5},
	} {
		for _, failures := range []int{0, 1, 62, 63, 5000} {
			if got := s.Backoff(failures); got <= 0 || got > longest {
				t.Errorf("Backoff(%d) at %v = %v, want positive", failures, s.Interval, got)
			}
		}
		if got := s.Backoff(5000); got != longest {
			t.Errorf("Backoff(5000) at %v = %v, want the longest Duration", s.Interval, got)
		}
		st := State{LastServed: t0, LastPoll: t0, Failures: 5000}
		if got := s.Next(st, t0, &fixed{u: 0.99}); !got.After(t0) {
			t.Errorf("Next after 5000 failures at %v = %v, want after now", s.Interval, got.Sub(t0))
		}
	}
}

func TestNext(t *testing.T) {
	now := t0
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	def := DefaultSchedule()
	read := State{LastServed: ago(time.Minute), LastPoll: ago(time.Second)}
	with := func(f func(*State)) State { st := read; f(&st); return st }
	for _, tc := range []struct {
		name string
		s    Schedule
		st   State
		u    float64
		want time.Duration
	}{
		{"active", def, read, 0.5, 15 * time.Minute},
		{"active, lowest jitter", def, read, 0, 7*time.Minute + 30*time.Second},
		{"active, jitter up", def, read, 0.75, 18*time.Minute + 45*time.Second},
		{"idle an hour", def, with(func(s *State) { s.LastServed = ago(time.Hour) }), 0.5, 30 * time.Minute},
		{"idle, capped", Schedule{Interval: 45 * time.Minute}, with(func(s *State) { s.LastServed = ago(time.Hour) }), 0.5, time.Hour},
		{"idle, never below the interval", Schedule{Interval: 90 * time.Minute}, with(func(s *State) { s.LastServed = ago(time.Hour) }), 0.5, 90 * time.Minute},
		{"dormant", def, with(func(s *State) { s.LastServed = ago(6 * time.Hour) }), 0.5, time.Hour},
		{"dormant, never below the interval", Schedule{Interval: 2 * time.Hour}, with(func(s *State) { s.LastServed = ago(6 * time.Hour) }), 0.5, 2 * time.Hour},
		{"never served counts as dormant", def, with(func(s *State) { s.LastServed = time.Time{} }), 0.5, time.Hour},
		{"never dormant keeps the idle rate", Schedule{NeverDormant: true}, with(func(s *State) { s.LastServed = time.Time{} }), 0.5, 30 * time.Minute},
		{"never dormant, dormancy before idleness", Schedule{NeverDormant: true, DormantAfter: 30 * time.Minute}, with(func(s *State) { s.LastServed = time.Time{} }), 0.5, 30 * time.Minute},
		{"cooling caps a dormant gap", def, with(func(s *State) { s.LastServed, s.Cooling = ago(7*time.Hour), true }), 0.5, 15 * time.Minute},
		{"cooling caps the interval", Schedule{Interval: 30 * time.Minute, CoolingInterval: 10 * time.Minute}, with(func(s *State) { s.Cooling = true }), 0.5, 10 * time.Minute},
		{"cooling, jittered", def, with(func(s *State) { s.Cooling = true }), 0, 7*time.Minute + 30*time.Second},
		{"a failed read backs off", def, with(func(s *State) { s.Failures = 1 }), 0.5, 30 * time.Minute},
		{"backoff is jittered", def, with(func(s *State) { s.Failures = 1 }), 0, 15 * time.Minute},
		{"backoff caps", def, with(func(s *State) { s.Failures = 4 }), 0.5, time.Hour},
		{"backoff ignores cooling", def, with(func(s *State) { s.Failures, s.Cooling = 1, true }), 0.5, 30 * time.Minute},
		{"a failed read drops a request", def, with(func(s *State) { s.Failures, s.Requested = 1, now.Add(time.Minute) }), 0.5, 30 * time.Minute},
		{"a request comes when due", def, with(func(s *State) { s.Requested = now.Add(time.Minute) }), 0.5, time.Minute},
		{"an overdue request comes at once", def, with(func(s *State) { s.Requested = ago(time.Minute) }), 0.5, -time.Minute},
		{"a later request moves nothing", def, with(func(s *State) { s.Requested = now.Add(time.Hour) }), 0.5, 15 * time.Minute},
		{"no jitter", Schedule{}, read, 0.9, 15 * time.Minute},
		{"first read, within one interval", def, State{}, 0.25, 3*time.Minute + 45*time.Second},
		{"first read, no jitter still spreads", Schedule{}, State{}, 0.5, 7*time.Minute + 30*time.Second},
		{"first read, a sooner request", def, State{Requested: now.Add(time.Minute)}, 0.5, time.Minute},
	} {
		r := &fixed{u: tc.u}
		if got := tc.s.Next(tc.st, now, r).Sub(now); got != tc.want {
			t.Errorf("%s: next read in %v, want %v", tc.name, got, tc.want)
		}
		if r.draws > 1 {
			t.Errorf("%s: %d draws, want at most one", tc.name, r.draws)
		}
		if tc.s.resolved().Jitter == 0 && !tc.st.LastPoll.IsZero() && r.draws != 0 {
			t.Errorf("%s: drew with no jitter", tc.name)
		}
	}
}

func TestDue(t *testing.T) {
	def := DefaultSchedule()
	last := t0
	for _, tc := range []struct {
		name string
		s    Schedule
		st   State
		next time.Time
		want time.Time
	}{
		{"never read", def, State{}, t0.Add(-time.Hour), t0.Add(-time.Hour)},
		{"on plan", def, State{LastPoll: last}, last.Add(10 * time.Minute), last.Add(10 * time.Minute)},
		{"held by the min gap", def, State{LastPoll: last}, last.Add(time.Minute), last.Add(3 * time.Minute)},
		{"overdue, held by the min gap", def, State{LastPoll: last}, last.Add(-time.Minute), last.Add(3 * time.Minute)},
		{"cooling pulls a late read in", def, State{LastPoll: last, Cooling: true}, last.Add(time.Hour), last.Add(15 * time.Minute)},
		{"cooling leaves a sooner read", def, State{LastPoll: last, Cooling: true}, last.Add(5 * time.Minute), last.Add(5 * time.Minute)},
		{"cooling under backoff", def, State{LastPoll: last, Cooling: true, Failures: 1}, last.Add(time.Hour), last.Add(time.Hour)},
		{"min gap over a short cooling bound", Schedule{CoolingInterval: time.Minute}, State{LastPoll: last, Cooling: true}, last.Add(time.Hour), last.Add(3 * time.Minute)},
	} {
		if got := tc.s.Due(tc.st, tc.next); !got.Equal(tc.want) {
			t.Errorf("%s: due %v after the last read, want %v", tc.name, got.Sub(last), tc.want.Sub(last))
		}
	}
}

func TestSoon(t *testing.T) {
	for _, tc := range []struct {
		s    Schedule
		u    float64
		want time.Duration
	}{
		{DefaultSchedule(), 0, 0},
		{DefaultSchedule(), 0.5, time.Minute},
		{Schedule{SoonSpread: 10 * time.Minute}, 0.25, 150 * time.Second},
	} {
		r := &fixed{u: tc.u}
		if got := tc.s.Soon(t0, r).Sub(t0); got != tc.want || r.draws != 1 {
			t.Errorf("Soon over %v at u=%v: %v after %d draws, want %v after one", tc.s.SoonSpread, tc.u, got, r.draws, tc.want)
		}
	}
}

func TestDormant(t *testing.T) {
	for _, tc := range []struct {
		s      Schedule
		served time.Time
		want   bool
	}{
		{DefaultSchedule(), t0.Add(-6*time.Hour + time.Second), false},
		{DefaultSchedule(), t0.Add(-6 * time.Hour), true},
		{DefaultSchedule(), time.Time{}, true},
		{Schedule{NeverDormant: true}, time.Time{}, false},
		{Schedule{DormantAfter: time.Hour}, t0.Add(-time.Hour), true},
	} {
		if got := tc.s.Dormant(State{LastServed: tc.served}, t0); got != tc.want {
			t.Errorf("Dormant after %v idle (never dormant %v) = %v, want %v", t0.Sub(tc.served), tc.s.NeverDormant, got, tc.want)
		}
	}
}

// A draw taken at dispatch gives Next the value it would have drawn itself.
func TestDrawReplaysOneValue(t *testing.T) {
	s := DefaultSchedule()
	st := State{LastServed: t0, LastPoll: t0}
	direct := rand.New(rand.NewPCG(1, 2))
	early := rand.New(rand.NewPCG(1, 2))
	for range 20 {
		d := s.Draw(early)
		if a, b := s.Next(st, t0, d), s.Next(st, t0, direct); !a.Equal(b) {
			t.Fatalf("Next after Draw = %v, Next drawing itself = %v", a, b)
		}
	}
	r := &fixed{u: 0.3}
	s.Jitter = 0
	s.Next(st, t0, s.Draw(r))
	if r.draws != 0 {
		t.Fatalf("Draw with no jitter drew %d values", r.draws)
	}
}

// With the defaults, an active account's next read lands uniformly in
// 7.5–22.5 min, and its first read within one interval.
func TestDefaultScheduleSpreadsEachNextRead(t *testing.T) {
	m := newSim(DefaultSchedule(), 1)
	m.add(false, "a")
	m.step(48*time.Hour, func() { m.served("a") })
	ts := m.byID["a"].reads
	if first := ts[0].Sub(t0); first > 15*time.Minute {
		t.Fatalf("first read after %v, want within one interval", first)
	}
	var gaps []time.Duration
	var sum time.Duration
	for i := 1; i < len(ts); i++ {
		gaps = append(gaps, ts[i].Sub(ts[i-1]))
		sum += gaps[len(gaps)-1]
	}
	lo, hi, mean := slices.Min(gaps), slices.Max(gaps), sum/time.Duration(len(gaps))
	// 5 s ticks round each gap up by less than one tick.
	if lo < 7*time.Minute+30*time.Second || hi > 22*time.Minute+35*time.Second {
		t.Fatalf("gaps span %v–%v, want within 7.5–22.5 min", lo, hi)
	}
	if lo > 9*time.Minute || hi < 21*time.Minute || mean < 14*time.Minute || mean > 16*time.Minute {
		t.Fatalf("gaps %v–%v, mean %v over %d reads: not spread over the whole range", lo, hi, mean, len(gaps))
	}
}

// First reads of accounts that hold a current reading spread across one
// interval, so accounts do not line up.
func TestFirstReadsSpreadAcrossOneInterval(t *testing.T) {
	m := newSim(DefaultSchedule(), 2)
	for i := range 200 {
		m.add(true, fmt.Sprint("a", i))
	}
	m.step(16*time.Minute, nil)
	var firsts []time.Duration
	for _, a := range m.accts {
		if len(a.reads) == 0 || a.reads[0].Sub(t0) > 15*time.Minute+10*time.Second {
			t.Fatalf("%s: first-interval reads %v", a.id, a.reads)
		}
		firsts = append(firsts, a.reads[0].Sub(t0))
	}
	slices.Sort(firsts)
	if firsts[0] > 2*time.Minute || firsts[len(firsts)-1] < 13*time.Minute || firsts[len(firsts)/2] < 5*time.Minute || firsts[len(firsts)/2] > 10*time.Minute {
		t.Fatalf("first reads span %v–%v, median %v", firsts[0], firsts[len(firsts)-1], firsts[len(firsts)/2])
	}
}

// An account with no current reading reads within SoonSpread of being seen;
// one with a current reading keeps its first read spread over the interval.
func TestFirstReadSoonForUnreadAccounts(t *testing.T) {
	m := newSim(DefaultSchedule(), 9)
	var unread, current []string
	for i := range 20 {
		unread = append(unread, fmt.Sprint("unread", i))
		current = append(current, fmt.Sprint("current", i))
	}
	m.add(false, unread...)
	m.add(true, current...)
	m.step(2*time.Minute+10*time.Second, nil)
	for _, id := range unread {
		if len(m.byID[id].reads) == 0 {
			t.Errorf("%s: no read within 2 min of being seen", id)
		}
	}
	early := 0
	for _, id := range current {
		early += len(m.byID[id].reads)
	}
	// 20 first reads spread over 15 min: about 3 fall in the first 2 min.
	if early > 8 {
		t.Errorf("%d of %d accounts with a current reading read within 2 min", early, len(current))
	}
}

// Reads per hour follow use: an active account reads every interval, one
// idle for an hour at twice the interval, and one idle for 6 h about hourly
// until its next request, which brings one read within 2 min.
func TestReadsFollowActivity(t *testing.T) {
	m := newSim(DefaultSchedule(), 3)
	m.add(false, "active", "idle")
	m.step(10*time.Hour, func() { m.served("active") })
	perHour := func(id string, from, to time.Duration) float64 {
		return float64(countIn(m.byID[id].reads, t0.Add(from), t0.Add(to))) / (to - from).Hours()
	}
	active := perHour("active", time.Hour, 10*time.Hour)
	// Every account starts as idle for one hour: "idle" goes dormant 5 h in.
	idle := perHour("idle", time.Hour, 5*time.Hour)
	dormant := perHour("idle", 5*time.Hour+30*time.Minute, 10*time.Hour)
	t.Logf("reads per hour: active %.1f, idle 1–5 h %.1f, dormant %.1f", active, idle, dormant)
	if active < 3.4 || active > 4.6 {
		t.Errorf("active account: %.1f reads/h, want about 4", active)
	}
	if idle < 1.5 || idle > 2.5 {
		t.Errorf("idle account: %.1f reads/h, want about 2", idle)
	}
	if dormant < 0.6 || dormant > 1.5 {
		t.Errorf("account idle past 6 h: %.1f reads/h, want about 1", dormant)
	}
	before := len(m.byID["idle"].reads)
	m.served("idle")
	m.step(2*time.Minute, nil)
	if n := len(m.byID["idle"].reads) - before; n != 1 {
		t.Fatalf("woken account read %d times within 2 min, want 1", n)
	}
}

// Refusals across accounts ask for reads spread over 0–2 min, so they do not
// fire in step, and MinGap still holds after each account's last read.
func TestRequestsSpreadAcrossAccounts(t *testing.T) {
	m := newSim(DefaultSchedule(), 4)
	// Few enough that the read slots cannot spread them alone.
	for i := range 16 {
		m.add(false, fmt.Sprint("s", i))
	}
	m.step(15*time.Minute, m.serveAll)
	burst := m.now
	last := map[string]time.Time{}
	for _, a := range m.accts {
		last[a.id] = a.reads[len(a.reads)-1]
		m.refused(a.id)
	}
	m.step(3*time.Minute+2*time.Minute+5*time.Second, nil)
	var at []time.Duration
	for _, a := range m.accts {
		got := a.reads[len(a.reads)-1]
		if !got.After(last[a.id]) {
			t.Fatalf("%s: no read after its refusal", a.id)
		}
		if got.Sub(last[a.id]) < 3*time.Minute {
			t.Fatalf("%s read %v after its last read, inside MinGap", a.id, got.Sub(last[a.id]))
		}
		// The delay beyond what MinGap alone imposes is the spread.
		at = append(at, got.Sub(later(burst, last[a.id].Add(3*time.Minute))))
	}
	slices.Sort(at)
	if at[len(at)-1]-at[0] < time.Minute || at[len(at)-1] > 2*time.Minute+5*time.Second {
		t.Fatalf("added delays after a burst of refusals span %v–%v, want spread over 0–2 min", at[0], at[len(at)-1])
	}
}

// A requested read right after a read waits out the 3 min gap.
func TestMinGapHoldsARequestedRead(t *testing.T) {
	for seed := range uint64(20) {
		m := newSim(DefaultSchedule(), seed)
		a := m.add(false, "a")[0]
		for i := 0; len(a.reads) == 0 && i < 200; i++ {
			m.step(5*time.Second, func() { m.served("a") })
		}
		m.step(5*time.Second, nil)
		m.refused("a")
		m.step(3*time.Minute+2*time.Minute+5*time.Second, nil)
		if len(a.reads) != 2 {
			t.Fatalf("seed %d: %d reads after the refusal, want 1", seed, len(a.reads)-1)
		}
		if gap := a.reads[1].Sub(a.reads[0]); gap < 3*time.Minute {
			t.Fatalf("seed %d: read %v after the last read, inside the 3 min gap", seed, gap)
		}
	}
}

// A reading the account's own traffic carried pushes the next read a full
// jittered interval past it.
func TestPassiveReadingPushesTheNextReadOut(t *testing.T) {
	m := newSim(DefaultSchedule(), 5)
	a := m.add(false, "a")[0]
	m.step(15*time.Minute, func() { m.served("a") })
	if len(a.reads) != 1 {
		t.Fatalf("reads = %d", len(a.reads))
	}
	for range 50 {
		m.step(5*time.Minute, func() { m.served("a") })
		m.passive("a")
		at, n := m.now, len(a.reads)
		// Nothing for at least half an interval after a passive reading.
		m.step(15*time.Minute/2-5*time.Second, func() { m.served("a") })
		if len(a.reads) != n {
			t.Fatalf("read within 7.5 min of a passive reading at %v", at)
		}
		m.passive("a")
	}
}

// A refusal that lands while a read is out still gets its read: that reading
// was taken before the limit.
func TestARequestDuringAReadStillGetsItsRead(t *testing.T) {
	m := newSim(DefaultSchedule(), 11)
	a := m.add(false, "a")[0]
	m.step(30*time.Minute, func() { m.served("a") })
	before := len(a.reads)
	m.during = func(*account) { m.during = nil; m.refused("a") }
	for i := 0; len(a.reads) == before && i < 1000; i++ {
		m.step(5*time.Second, func() { m.served("a") })
	}
	before = len(a.reads)
	m.step(3*time.Minute+2*time.Minute+5*time.Second, nil)
	if len(a.reads) == before {
		t.Fatalf("a refusal during a read got no read of its own")
	}
}

// Failed reads back off: about twice the interval, then four times; refusals
// meanwhile add no reads, and a read that succeeds puts the account back on
// its interval.
func TestFailedReadsBackOff(t *testing.T) {
	m := newSim(Schedule{Interval: 5 * time.Minute, Jitter: 0.2}, 1)
	failing := true
	m.fail = func(*account) (bool, time.Duration) { return failing, 0 }
	a := m.add(false, "a")[0]
	m.step(5*time.Minute, func() { m.served("a") })
	if len(a.reads) != 1 {
		t.Fatalf("reads = %d, want 1", len(a.reads))
	}
	// A refusal every 10 s until the second read, which fails again.
	for i := 0; len(a.reads) < 2 && i < 100; i++ {
		m.refused("a")
		m.step(10*time.Second, func() { m.served("a") })
	}
	// 10 min ±20 %: the refusals added no read.
	if g := a.reads[1].Sub(a.reads[0]); len(a.reads) != 2 || g < 8*time.Minute || g > 12*time.Minute+5*time.Second {
		t.Fatalf("reads %v: first backoff %v, want one read 8–12 min later", a.reads, g)
	}
	failing = false
	m.step(31*time.Minute, func() { m.served("a") })
	if len(a.reads) < 4 {
		t.Fatalf("reads = %d after the second backoff", len(a.reads))
	}
	if g := a.reads[2].Sub(a.reads[1]); g < 16*time.Minute || g > 24*time.Minute+5*time.Second {
		t.Fatalf("second backoff %v, want 16–24 min", g)
	}
	if g := a.reads[3].Sub(a.reads[2]); g < 4*time.Minute || g > 6*time.Minute+5*time.Second {
		t.Fatalf("gap after a recovered read %v, want the 4–6 min interval", g)
	}
}

// An account under a NeverDormant schedule that never serves keeps the idle
// rate past DormantAfter, never further apart than IdleCap·(1+Jitter), while
// an unused account beside it slows to about one read an hour.
func TestNeverDormantKeepsTheIdleRate(t *testing.T) {
	for seed := range uint64(5) {
		never := DefaultSchedule()
		never.NeverDormant = true
		m := newSim(never, seed)
		a := m.add(false, "a")[0]
		other := newSim(DefaultSchedule(), seed)
		b := other.add(false, "b")[0]
		m.step(12*time.Hour, nil)
		other.step(12*time.Hour, nil)
		if n := countIn(a.reads, t0.Add(6*time.Hour), m.now); n < 9 {
			t.Errorf("seed %d: %d reads in the 6 h past DormantAfter, want the idle rate (~12)", seed, n)
		}
		prev := t0
		for _, at := range append(a.reads, m.now) {
			if gap := at.Sub(prev); gap > 90*time.Minute+5*time.Second {
				t.Errorf("seed %d: %v between reads at %v", seed, gap, at.Sub(t0))
			}
			prev = at
		}
		if n := countIn(b.reads, t0.Add(5*time.Hour+30*time.Minute), other.now); n < 4 || n > 9 {
			t.Errorf("seed %d: unused account read %d times in the 6.5 h after going dormant, want about one an hour", seed, n)
		}
	}
}

// An account cooling down is read at least every CoolingInterval however long
// it has been unused, so quota that returns early ends its cooldown within
// minutes. An unused account that is not cooling stays at the dormant rate.
func TestCoolingAccountIsReadAtTheCoolingInterval(t *testing.T) {
	m := newSim(DefaultSchedule(), 11)
	accts := m.add(false, "cooling", "dormant")
	accts[0].st.Cooling = true
	m.step(12*time.Hour, nil)
	cooling := accts[0].reads
	for i := 1; i < len(cooling); i++ {
		if gap := cooling[i].Sub(cooling[i-1]); gap > 15*time.Minute+10*time.Second {
			t.Fatalf("cooling account read %v apart at %v, want at most 15 min", gap, cooling[i].Sub(t0))
		}
	}
	from, to := t0.Add(7*time.Hour), t0.Add(12*time.Hour)
	perHour := func(a *account) float64 { return float64(countIn(a.reads, from, to)) / to.Sub(from).Hours() }
	if got := perHour(accts[0]); got < 4 {
		t.Errorf("cooling account: %.1f reads/h past dormancy, want at least 4", got)
	}
	if got := perHour(accts[1]); got > 1.5 {
		t.Errorf("dormant account: %.1f reads/h, want about 1", got)
	}
}

// An account that starts cooling after its last read is read within
// CoolingInterval of that read, not at its dormant rate.
func TestAccountThatStartsCoolingIsReadSoon(t *testing.T) {
	m := newSim(DefaultSchedule(), 12)
	a := m.add(false, "a")[0]
	m.step(8*time.Hour, nil) // dormant: hourly reads
	last, began := a.reads[len(a.reads)-1], m.now
	a.st.Cooling = true
	m.step(16*time.Minute, nil)
	due := later(last.Add(15*time.Minute), began)
	var got time.Time
	for _, at := range a.reads {
		if at.After(last) {
			got = at
			break
		}
	}
	if got.IsZero() || got.Sub(due) > 10*time.Second {
		t.Fatalf("cooling began %v after the last read; next read %v after it, want by %v", began.Sub(last), got.Sub(last), due.Sub(last))
	}
}

// 300 accounts read every 5 min ±20 % never bunch: first reads spread, and
// jitter keeps accounts that started together out of step.
func TestNoThunderingHerdAcrossAccounts(t *testing.T) {
	const n = 300
	m := newSim(Schedule{Interval: 5 * time.Minute, Jitter: 0.2}, 7)
	m.every = time.Second
	for i := range n {
		m.add(false, fmt.Sprint("acct-", i))
	}
	m.step(30*time.Minute, m.serveAll)
	perSecond := map[int64]int{}
	for _, a := range m.accts {
		if len(a.reads) < 5 || len(a.reads) > 8 {
			t.Fatalf("%s read %d times in 30 min, want about 6", a.id, len(a.reads))
		}
		for _, at := range a.reads {
			perSecond[at.Unix()]++
		}
	}
	peak := 0
	for _, k := range perSecond {
		peak = max(peak, k)
	}
	if peak > m.slots {
		t.Fatalf("peak %d reads in one second", peak)
	}
	first, second := m.accts[0].reads, m.accts[1].reads
	if first[len(first)-1].Sub(first[0]) == second[len(second)-1].Sub(second[0]) {
		t.Fatalf("two accounts kept identical spacing; jitter is not applied")
	}
}

// hotPool runs n accounts that all serve requests and are refused every 30 s:
// a one-hour warm-up, over which their first reads spread, then d. order
// shuffles the order each tick's reads end in. It returns the accounts and
// the span after the warm-up.
func hotPool(n int, seed uint64, d time.Duration, order *rand.Rand, drawAtEnd bool) (accts []*account, from, to time.Time) {
	m := newSim(DefaultSchedule(), seed)
	m.order, m.drawAtEnd = order, drawAtEnd
	for i := range n {
		m.add(false, fmt.Sprint("a", i))
	}
	tick := 0
	hot := func() {
		tick++
		for _, a := range m.accts {
			m.served(a.id)
			if tick%6 == 0 {
				m.refused(a.id)
			}
		}
	}
	m.step(time.Hour, hot)
	from = m.now
	m.step(d, hot)
	return m.accts, from, m.now
}

// At 30 accounts, every one active and refused on every request (the worst
// case: each refusal asks for a read), the default schedule reads the pool
// about 170 times an hour, 5 to 7 times per account: one planned read per
// 7.5–22.5 min plus at most one requested read per interval, which also
// resets the schedule. No account starves behind the read slots. The bounds
// fail a schedule drifting toward 8 reads an hour per account. Across seeds
// 1–300 the busiest account reads 36–43 times in 6 h and tops 7/h twice, so
// the test leans on one seed giving one schedule (TestSeededScheduleRepeats).
func TestScheduleAtThirtyAccounts(t *testing.T) {
	const n = 30
	accts, from, to := hotPool(n, 3, 6*time.Hour, nil, false)
	total, minPer, maxPer := 0, 1<<30, 0
	for _, a := range accts {
		k := countIn(a.reads, from, to)
		total += k
		minPer, maxPer = min(minPer, k), max(maxPer, k)
	}
	perHour := float64(total) / 6
	t.Logf("%d accounts refused on every request: %.0f reads/h in all, per account %.1f–%.1f/h", n, perHour, float64(minPer)/6, float64(maxPer)/6)
	if maxPer > 6*7 {
		t.Errorf("an account read %d times in 6 h, want at most 7/h", maxPer)
	}
	if minPer < 6*4 {
		t.Errorf("an account read only %d times in 6 h: starved behind the read slots", minPer)
	}
	if perHour < 140 || perHour > 200 {
		t.Errorf("%.0f reads/h at %d accounts, want 140–200", perHour, n)
	}

	// First reads of 30 accounts enrolled at once with current readings
	// spread over one interval: no minute carries more than a few.
	m := newSim(DefaultSchedule(), 4)
	for i := range n {
		m.add(true, fmt.Sprint("a", i))
	}
	m.step(16*time.Minute, m.serveAll)
	for _, a := range m.accts {
		if len(a.reads) == 0 || a.reads[0].Sub(t0) > 15*time.Minute+5*time.Second {
			t.Errorf("%s: first read %v, want within one interval", a.id, a.reads)
		}
		// One that reads early may read again 7.5 min later, never more.
		if k := countIn(a.reads, t0, t0.Add(16*time.Minute)); k > 2 {
			t.Errorf("%s read %d times in its first interval", a.id, k)
		}
	}
	worst := 0
	for minute := range 16 {
		k := 0
		for _, a := range m.accts {
			k += countIn(a.reads, t0.Add(time.Duration(minute)*time.Minute), t0.Add(time.Duration(minute+1)*time.Minute))
		}
		worst = max(worst, k)
	}
	if worst > 8 {
		t.Errorf("%d first reads in one minute", worst)
	}
}

// One seed gives one schedule, whatever order a tick's reads end in, because
// each read's jitter is drawn when it is dispatched. Drawn as each read ends,
// the same seed gives a different schedule for each order.
func TestSeededScheduleRepeats(t *testing.T) {
	differs := func(drawAtEnd bool) (string, bool) {
		a, _, _ := hotPool(30, 3, time.Hour, rand.New(rand.NewPCG(1, 1)), drawAtEnd)
		b, _, _ := hotPool(30, 3, time.Hour, rand.New(rand.NewPCG(2, 2)), drawAtEnd)
		for i := range a {
			if !slices.EqualFunc(a[i].reads, b[i].reads, time.Time.Equal) {
				return a[i].id, true
			}
		}
		return "", false
	}
	if id, ok := differs(false); ok {
		t.Fatalf("%s read at different times under one seed when reads ended in another order", id)
	}
	if _, ok := differs(true); !ok {
		t.Fatalf("drawing at the end of each read gave one schedule for two orders; the test no longer exercises the order")
	}
}
