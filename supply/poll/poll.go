package poll

import (
	"math"
	"time"
)

// Schedule tunes when accounts are read. Zero fields take DefaultSchedule's
// values, except Jitter, where zero means none.
type Schedule struct {
	// Interval is the target time between two reads of an account in use.
	Interval time.Duration
	// Jitter spreads each next read uniformly over its gap·(1±Jitter), so
	// accounts read together drift apart. A value outside [0, 1) takes the
	// default.
	Jitter float64
	// MaxBackoff caps the delay after consecutive failed reads. A value
	// below Interval takes the default.
	MaxBackoff time.Duration
	// MinGap is the least time between the starts of two reads of one
	// account, a requested read included. The default is at most Interval.
	MinGap time.Duration
	// IdleAfter doubles the interval for an account that served nothing for
	// that long, up to IdleCap; DormantAfter moves it to DormantInterval.
	// Neither gap is ever shorter than Interval.
	IdleAfter       time.Duration
	IdleCap         time.Duration
	DormantAfter    time.Duration
	DormantInterval time.Duration
	// CoolingInterval is the longest gap between reads of an account cooling
	// down after a quota refusal, so quota that returns early is seen.
	CoolingInterval time.Duration
	// SoonSpread spreads a requested read.
	SoonSpread time.Duration
	// NeverDormant exempts accounts whose only quota signal is the poll:
	// they keep the idle rate however long they go unused.
	NeverDormant bool
}

// DefaultSchedule reads an account in use every 15 minutes ±50 %, an idle
// one every 30 minutes, and a dormant one hourly. Failed reads back off to at
// most an hour. Two reads of one account start at least 3 minutes apart, an
// account cooling down is read at least every 15 minutes, and a requested
// read comes within 2 minutes.
func DefaultSchedule() Schedule {
	return Schedule{
		Interval:        15 * time.Minute,
		Jitter:          0.5,
		MaxBackoff:      time.Hour,
		MinGap:          3 * time.Minute,
		IdleAfter:       time.Hour,
		IdleCap:         time.Hour,
		DormantAfter:    6 * time.Hour,
		DormantInterval: time.Hour,
		CoolingInterval: 15 * time.Minute,
		SoonSpread:      2 * time.Minute,
	}
}

// State is one account as the scheduler sees it.
type State struct {
	// LastServed is the account's last served request; zero counts as long
	// ago. To read a busy account at the idle rate, such as one held at a
	// hard limit until its reset, pass now minus IdleAfter.
	LastServed time.Time
	// LastPoll is when the last read started; zero before the first.
	LastPoll time.Time
	// Failures counts consecutive failed reads, the one that just ended
	// included.
	Failures int
	// Cooling is set while the account cools down after a quota refusal.
	Cooling bool
	// Requested is when a read asked for out of schedule (see Soon) is due;
	// zero for none.
	Requested time.Time
}

// Rand is the randomness jitter draws from. *math/rand/v2.Rand implements it.
type Rand interface {
	Float64() float64
}

// Next is when to read the account after the read that ended at now.
//
// A failed read (Failures above zero) backs off by Backoff(Failures), and
// a read asked for while it was out is dropped. Otherwise the gap follows
// the account's use: Interval while it serves requests, twice that (at most
// IdleCap) once it has served nothing for IdleAfter, and DormantInterval
// once it has served nothing for DormantAfter, unless the schedule is
// NeverDormant. An account cooling down waits at most CoolingInterval. The
// gap is jittered, and a read asked for while this one was out (Requested)
// still comes when it was due.
//
// For an account never read (LastPoll zero), Next is its first read:
// uniform within one Interval of now, so accounts enrolled together do not
// read at once, or Requested if that is sooner. An account whose reading is
// missing or stale should read sooner, with Soon.
//
// A reading that arrives between reads, such as one the account's own
// traffic carried, is as good as a read: keep the later of the read already
// planned and Next with LastPoll and now at the reading's time.
//
// Next draws at most one value from rng, and after a read, none when Jitter
// is zero. Draw takes that value when the read is dispatched.
func (s Schedule) Next(st State, now time.Time, rng Rand) time.Time {
	s = s.resolved()
	if st.LastPoll.IsZero() {
		return earlierSet(now.Add(spread(s.Interval, rng)), st.Requested)
	}
	if st.Failures > 0 {
		return now.Add(s.jitter(s.Backoff(st.Failures), rng))
	}
	gap := s.gap(now.Sub(st.LastServed))
	if st.Cooling {
		gap = min(gap, s.CoolingInterval)
	}
	return earlierSet(now.Add(s.jitter(gap, rng)), st.Requested)
}

// Backoff is the delay after failures consecutive failed reads, before
// jitter: Interval doubled for each failure, at most MaxBackoff. With no
// failures it is Interval.
func (s Schedule) Backoff(failures int) time.Duration {
	s = s.resolved()
	return min(scale(s.Interval, math.Pow(2, float64(max(failures, 0)))), s.MaxBackoff)
}

// Due is when a read planned for next may start: never within MinGap of
// the last read, and while the account cools down with no failed reads, no
// later than CoolingInterval after it. The second catches a cooldown that
// began after the last read. Read an account once Due has passed, no read of
// it is in flight, and its quota source has not asked to wait.
func (s Schedule) Due(st State, next time.Time) time.Time {
	if st.LastPoll.IsZero() {
		return next
	}
	s = s.resolved()
	if st.Cooling && st.Failures == 0 {
		next = earlier(next, st.LastPoll.Add(s.CoolingInterval))
	}
	return later(next, st.LastPoll.Add(s.MinGap))
}

// Soon is when to read an account asked for out of schedule at now: after a
// refusal, when something suggests its quota changed, or when a request wakes
// it from dormancy. The read falls uniformly within SoonSpread of now, so a
// burst of requests across accounts does not fire in step. Keep the earlier
// of it and the read already planned; Due still holds MinGap. While reads
// of the account are failing, let the backoff stand instead. Soon draws one
// value from rng.
func (s Schedule) Soon(now time.Time, rng Rand) time.Time {
	return now.Add(spread(s.resolved().SoonSpread, rng))
}

// Dormant reports whether the account has served nothing for DormantAfter,
// so that it is read at DormantInterval. Its next request should ask for a
// read with Soon. Under a NeverDormant schedule no account is dormant.
func (s Schedule) Dormant(st State, now time.Time) bool {
	s = s.resolved()
	return !s.NeverDormant && now.Sub(st.LastServed) >= s.DormantAfter
}

// Draw takes, at once, the value Next will draw after the read being
// dispatched, and returns a Rand that gives it back: pass that Rand to Next
// when the read ends. Draw in dispatch order. Reads end in any order, so
// drawing as each ends would hand a seeded Rand's values to accounts in a
// different order each run, and one seed would give many schedules. With no
// jitter, Next draws nothing after a read and Draw draws nothing.
func (s Schedule) Draw(rng Rand) Rand {
	if s.resolved().Jitter == 0 {
		return drawn(0.5)
	}
	return drawn(rng.Float64())
}

// drawn is one value taken from a Rand, given back on every call.
type drawn float64

func (d drawn) Float64() float64 { return float64(d) }

// gap is the time between two reads of an account idle for idle, before
// jitter.
func (s Schedule) gap(idle time.Duration) time.Duration {
	switch {
	case !s.NeverDormant && idle >= s.DormantAfter:
		return max(s.DormantInterval, s.Interval)
	case idle >= s.IdleAfter:
		return max(min(2*s.Interval, s.IdleCap), s.Interval)
	}
	return s.Interval
}

// jitter scales d by a factor uniform over 1±Jitter, drawing nothing when
// Jitter is zero.
func (s Schedule) jitter(d time.Duration, rng Rand) time.Duration {
	if s.Jitter == 0 {
		return d
	}
	return scale(d, 1+s.Jitter*(2*rng.Float64()-1))
}

// scale is d·f, held at the longest Duration. A float product at or past
// 2^63 nanoseconds would otherwise wrap to a negative Duration, putting the
// next read in the past.
func scale(d time.Duration, f float64) time.Duration {
	x := float64(d) * f
	if x >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(x)
}

// resolved fills the fields left zero, or out of range, with the defaults.
func (s Schedule) resolved() Schedule {
	d := DefaultSchedule()
	if s.Interval <= 0 {
		s.Interval = d.Interval
	}
	if !(s.Jitter >= 0 && s.Jitter < 1) {
		s.Jitter = d.Jitter
	}
	if s.MaxBackoff < s.Interval {
		s.MaxBackoff = max(d.MaxBackoff, s.Interval)
	}
	if s.MinGap <= 0 {
		s.MinGap = min(d.MinGap, s.Interval)
	}
	if s.IdleAfter <= 0 {
		s.IdleAfter = d.IdleAfter
	}
	if s.IdleCap <= 0 {
		s.IdleCap = d.IdleCap
	}
	if s.DormantAfter <= 0 {
		s.DormantAfter = d.DormantAfter
	}
	if s.DormantInterval <= 0 {
		s.DormantInterval = d.DormantInterval
	}
	if s.CoolingInterval <= 0 {
		s.CoolingInterval = d.CoolingInterval
	}
	if s.SoonSpread <= 0 {
		s.SoonSpread = d.SoonSpread
	}
	return s
}

// spread is a uniform delay in [0, d).
func spread(d time.Duration, rng Rand) time.Duration {
	return time.Duration(rng.Float64() * float64(d))
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// earlierSet is the earlier of a and b, ignoring a zero b.
func earlierSet(a, b time.Time) time.Time {
	if b.IsZero() {
		return a
	}
	return earlier(a, b)
}
