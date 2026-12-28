package place

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// minCapacityShare is the least share of the prior capacity the learner may
// settle on. It sits well below any real mix of request sizes and only stops
// one stray sample from collapsing an account's capacity.
const minCapacityShare = 0.1

// staleDrop is the largest fall in a window's use, without a reset, that the
// learner takes as a stale reading rather than a correction. Providers report
// use in whole percent, so a stale reading is one or two points behind.
const staleDrop = 0.05

// learner estimates kappa, the share of a window one request uses, from
// successive readings: kappa = change in use / requests served between them.
type learner struct {
	// length is the window the learner learned on; another length starts it
	// again from the prior.
	length    time.Duration
	kappa     float64
	primed    bool
	lastU     float64
	lastReset time.Time
	served    float64
}

func (a *account) learner(name string) *learner {
	l := a.learn[name]
	if l == nil {
		l = &learner{}
		a.learn[name] = l
		a.names = append(a.names, name)
	}
	return l
}

// priorCapacity is the requests a weight-1 account of class holds in a
// window of kind before any observation, or 0 when the caller gave none.
func (p *Placer) priorCapacity(class string, kind quota.Kind) float64 {
	for _, c := range [...]string{class, ""} {
		if v := p.p.PriorCapacity[c][kind]; v > 0 && !math.IsInf(v, 0) {
			return v
		}
	}
	return 0
}

// observe passes a reading to the account's capacity learners.
func (p *Placer) observe(a *account, rd []reading, weight float64) {
	if math.IsNaN(weight) {
		weight = 0
	}
	for i := range rd {
		r := &rd[i]
		l := a.learner(r.name)
		if r.length > 0 {
			if l.length > 0 && l.length != r.length {
				*l = learner{} // another window under the same name
			}
			l.length = r.length
		}
		// k0 is the prior capacity, 0 when there is none: the window is then
		// learned from observation only.
		k0 := 0.0
		if prior := p.priorCapacity(a.class, r.kind); prior > 0 {
			k0 = math.Max(prior*math.Max(weight, 1e-3), 1)
		}
		if l.kappa <= 0 && k0 > 0 {
			l.kappa = 1 / k0
		}
		if r.capacity > 0 {
			l.kappa = 1 / r.capacity
			continue
		}
		if !r.seen {
			continue
		}
		u, reset := r.u, r.reset
		switch {
		case !l.primed, absDuration(reset.Sub(l.lastReset)) > time.Minute, u < l.lastU-staleDrop:
			// First reading, a reset, or a correction: a new baseline.
		case u < l.lastU-1e-9:
			// A small step back within the window is a stale reading, such as
			// a response that left before a later one, or a second source
			// rounding the same use the other way. Taking it as the baseline
			// would charge the next step up to the few requests served since,
			// and one such sample can cut the capacity tenfold: keep the
			// baseline and keep counting.
			continue
		case u > l.lastU+1e-9 && l.served == 0:
			// Use made outside this Placer, such as an account's owner working
			// on it directly, says nothing about what a placed request costs:
			// move the baseline past it rather than charge it to the next
			// requests and drain an account that still has headroom.
		case u > l.lastU+1e-9 && l.kappa <= 0:
			l.kappa = (u - l.lastU) / l.served // the first estimate of an unknown window
		case u > l.lastU+1e-9:
			l.kappa = (1-p.p.LearnRate)*l.kappa + p.p.LearnRate*(u-l.lastU)/l.served
			// A move this Placer did not cause can still land among its
			// requests; the floor keeps one such sample from draining an
			// account that has headroom.
			if k0 > 0 {
				l.kappa = math.Min(l.kappa, 1/(minCapacityShare*k0))
			}
		default:
			continue // no move yet: keep counting
		}
		l.primed, l.lastU, l.lastReset, l.served = true, u, reset, 0
	}
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// Observe passes a reading of account taken outside a request, such as a
// periodic poll, to its capacity learners; Route does this itself for
// every candidate's Windows. weight is the account's Weight.
func (p *Placer) Observe(account string, windows []quota.Window, weight float64) {
	a, ok := p.accounts[account]
	if !ok {
		a = p.acct(account, "", p.clock)
	}
	rd := readWindows(&Candidate{Windows: windows}, p.clock)
	p.observe(a, rd, weight)
	a.read = a.read || seenAny(rd)
}

// AddServed counts n requests other replicas served on account since the
// last call in its capacity learners, so every replica learns from all of
// the account's traffic.
func (p *Placer) AddServed(account string, n float64) {
	a, ok := p.accounts[account]
	if !ok || !(n > 0) || math.IsInf(n, 0) {
		return
	}
	for _, l := range a.learn {
		l.served += n
	}
}

// Learned returns the capacity learned for every account, by account.
func (p *Placer) Learned() []Learned {
	out := make([]Learned, 0, len(p.accounts))
	for id, a := range p.accounts {
		ls := Learned{Account: id, Class: a.class}
		learned := false
		for _, name := range a.names {
			l := a.learn[name]
			ls.Windows = append(ls.Windows, LearnedWindow{Name: name, Length: l.length, PerRequest: l.kappa,
				Primed: l.primed, LastUsed: l.lastU, LastReset: l.lastReset, Served: l.served})
			learned = learned || l.kappa > 0
		}
		if learned {
			out = append(out, ls)
		}
	}
	slices.SortFunc(out, func(a, b Learned) int { return cmp.Compare(a.Account, b.Account) })
	return out
}

// RestoreLearned installs saved capacities for accounts the Placer has not
// seen yet and reports how many it took. It runs before the first request:
// those accounts count as present from the start, so the fresh ramp leaves
// them alone. An account already seen keeps what it learned here, and one
// with a value that is not finite and non-negative starts from the prior.
func (p *Placer) RestoreLearned(ls []Learned) int {
	n := 0
	for _, s := range ls {
		if _, seen := p.accounts[s.Account]; seen || s.Account == "" || !validLearned(s) {
			continue
		}
		a := &account{id: s.Account, class: s.Class, learn: map[string]*learner{}}
		for _, w := range s.Windows {
			*a.learner(w.Name) = learner{length: max(w.Length, 0), kappa: w.PerRequest, primed: w.Primed,
				lastU: w.LastUsed, lastReset: w.LastReset, served: w.Served}
		}
		p.accounts[s.Account] = a
		n++
	}
	return n
}

func validLearned(s Learned) bool {
	for _, w := range s.Windows {
		finite := !math.IsNaN(w.PerRequest) && !math.IsInf(w.PerRequest, 0) && !math.IsNaN(w.LastUsed) &&
			!math.IsNaN(w.Served) && !math.IsInf(w.Served, 0)
		if !finite || w.PerRequest < 0 || w.Served < 0 {
			return false
		}
	}
	return true
}
