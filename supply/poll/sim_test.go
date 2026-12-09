package poll

import (
	"math/rand/v2"
	"time"
)

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

// account is one account as the reference caller keeps it.
type account struct {
	id       string
	st       State
	next     time.Time
	notUntil time.Time // the quota source asked not to be read before this
	inflight bool
	soon     bool      // a requested read that has not started yet
	soonAt   time.Time // when a refusal last asked for a read
	draw     Rand
	reads    []time.Time
}

// sim is a reference caller of Schedule, shaped like the poller this package
// was ported from. Each tick it walks the accounts in list order and starts
// a read of every due one, at most slots at a time; the rest stay due for the
// next tick. All of a tick's reads end within it.
type sim struct {
	s     Schedule
	rng   *rand.Rand
	now   time.Time
	every time.Duration
	slots int
	accts []*account
	byID  map[string]*account

	// order shuffles the order in which a tick's reads end; nil ends them in
	// dispatch order.
	order *rand.Rand
	// drawAtEnd draws each read's jitter as it ends, which ties the schedule
	// to the order reads end in.
	drawAtEnd bool
	// fail decides whether a read fails, and how long its source asks to
	// wait.
	fail func(a *account) (failed bool, wait time.Duration)
	// during runs while a read is out, before it ends.
	during func(a *account)
}

func newSim(s Schedule, seed uint64) *sim {
	return &sim{s: s, rng: rand.New(rand.NewPCG(seed, 7)), now: t0, every: 5 * time.Second, slots: 4, byID: map[string]*account{}}
}

// add enrols accounts first seen now. One holding a current reading takes
// its first read within one interval, one without within SoonSpread. Nothing
// records when an account last served across a restart, so each starts as
// idle for IdleAfter.
func (m *sim) add(current bool, ids ...string) []*account {
	var out []*account
	for _, id := range ids {
		a := &account{id: id}
		a.st.LastServed = m.now.Add(-m.s.resolved().IdleAfter)
		if current {
			a.next = m.s.Next(a.st, m.now, m.rng)
		} else {
			a.next = m.s.Soon(m.now, m.rng)
		}
		m.accts = append(m.accts, a)
		m.byID[id] = a
		out = append(out, a)
	}
	return out
}

// served records a request the account served. A dormant account is woken
// with a read within SoonSpread, unless its source asked to wait.
func (m *sim) served(id string) {
	a := m.byID[id]
	dormant := m.s.Dormant(a.st, m.now)
	a.st.LastServed = m.now
	if dormant && !m.now.Before(a.notUntil) {
		a.next = earlier(a.next, m.s.Soon(m.now, m.rng))
	}
}

// refused records a quota refusal. It is a served request too, and asks for
// a read, at most once per interval and not while reads are failing.
func (m *sim) refused(id string) {
	a := m.byID[id]
	m.served(id)
	if a.st.Failures == 0 && (a.soonAt.IsZero() || m.now.Sub(a.soonAt) >= m.s.resolved().Interval) {
		a.soon, a.soonAt = true, m.now
		a.next = earlier(a.next, m.s.Soon(m.now, m.rng))
	}
}

// passive records a reading the account's own traffic carried now.
func (m *sim) passive(id string) {
	a := m.byID[id]
	a.soon = false
	if !a.inflight && a.st.Failures == 0 {
		st := a.st
		st.LastPoll, st.Requested = m.now, time.Time{}
		a.next = later(a.next, m.s.Next(st, m.now, m.rng))
	}
}

func (m *sim) tick() {
	var batch []*account
	for _, a := range m.accts {
		if a.inflight || m.now.Before(m.s.Due(a.st, a.next)) || m.now.Before(a.notUntil) || len(batch) == m.slots {
			continue
		}
		a.st.LastPoll, a.inflight, a.soon = m.now, true, false
		if !m.drawAtEnd {
			a.draw = m.s.Draw(m.rng)
		}
		a.reads = append(a.reads, m.now)
		batch = append(batch, a)
	}
	if m.order != nil {
		m.order.Shuffle(len(batch), func(i, j int) { batch[i], batch[j] = batch[j], batch[i] })
	}
	for _, a := range batch {
		m.end(a)
	}
}

func (m *sim) end(a *account) {
	if m.during != nil {
		m.during(a)
	}
	failed, wait := false, time.Duration(0)
	if m.fail != nil {
		failed, wait = m.fail(a)
	}
	st := a.st
	st.Requested = time.Time{}
	if failed {
		st.Failures++
		a.soon = false
		if wait > 0 {
			a.notUntil = m.now.Add(wait)
		}
	} else {
		st.Failures = 0
		if a.soon {
			// A read asked for while this one was out.
			st.Requested = a.next
		}
	}
	draw := a.draw
	if m.drawAtEnd {
		draw = m.rng
	}
	a.next = m.s.Next(st, m.now, draw)
	a.st.Failures, a.inflight = st.Failures, false
}

// step advances the clock by d one tick at a time, calling each before every
// tick.
func (m *sim) step(d time.Duration, each func()) {
	for range int(d / m.every) {
		m.now = m.now.Add(m.every)
		if each != nil {
			each()
		}
		m.tick()
	}
}

// serveAll has every account serve a request.
func (m *sim) serveAll() {
	for _, a := range m.accts {
		m.served(a.id)
	}
}

func countIn(ts []time.Time, from, to time.Time) int {
	n := 0
	for _, t := range ts {
		if !t.Before(from) && t.Before(to) {
			n++
		}
	}
	return n
}
