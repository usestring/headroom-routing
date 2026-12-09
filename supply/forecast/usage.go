package forecast

import (
	"math"
	"time"
)

// Full is the utilization at which a window counts as spent; an hour after a
// reading at Full carries no demand signal. Readings are commonly rounded to
// a percent, and a window at 99.5% takes no meaningful work.
const Full = 0.995

// Reading is one hour's latest reading of a window.
type Reading struct {
	// U is the utilization at the end of the hour; NaN when unread.
	U float64
	// Reset is when the window resets, as that reading said.
	Reset time.Time
}

// resetSlack absorbs jitter in a reported reset time; a later reset by more
// than this is a new window.
const resetSlack = time.Hour

// maxSpread is the longest gap between readings whose use is spread over its
// hours. Over a longer one, how the use fell across the hours is a guess, and
// counting them as observed would pass a forecast's history and calibration
// checks on hours nobody read.
const maxSpread = 6

// dropSlack is the fall in U a reading may show without a reset: a reading
// rounded to a percent moves 1% back and forth without any new window.
const dropSlack = 0.02

// Increments turns hourly readings into hourly use (the increment of U).
//
// A reset counts the new window's U as the hour's use, since that is what was
// used after it. A gap of several hours between readings spreads the
// increment over them evenly, up to maxSpread hours; a longer gap's hours are
// NaN. So are a gap's hours when its window reset inside it: the old window's
// use after its last reading, and any window between, were never read, so the
// new window's U alone would understate them. An hour after a reading at Full
// is NaN: the window could not be used, so its zero says nothing about demand.
// So are the hours before the first reading.
func Increments(rs []Reading) []float64 {
	use, _ := increments(rs)
	return use
}

// LastReset is the first hour of the last window rs shows starting, as
// Increments reads them: a reset the readings carried, or a fall in U that
// held into the next reading. Such a fall is a reset the reading carried no
// time for, which is how a redeemed one-off reset shows: U drops to near zero
// while the reported reset stays where it was. -1 when rs shows none.
func LastReset(rs []Reading) int {
	_, at := increments(rs)
	return at
}

// increments is Increments, with LastReset's hour.
func increments(rs []Reading) (out []float64, lastReset int) {
	out = make([]float64, len(rs))
	lastReset = -1
	last, dropped := -1, false
	for t, r := range rs {
		out[t] = math.NaN()
		if math.IsNaN(r.U) {
			continue
		}
		if last < 0 {
			last = t
			continue
		}
		prev := rs[last]
		var d float64
		switch {
		case !prev.Reset.IsZero() && r.Reset.After(prev.Reset.Add(resetSlack)):
			d, lastReset = r.U, last+1
		case r.U < prev.U-dropSlack && !dropped:
			// Use never falls without a reset. A reading that says it did
			// (a restart's empty reading, a poll that lost its windows) is
			// skipped, or the next good one would count as a window of use.
			// A fall that holds into the next reading is a reset whose time
			// the reading did not carry.
			dropped = true
			continue
		case r.U < prev.U-dropSlack:
			d, lastReset = r.U, last+1
		case prev.U >= Full:
			last = t
			continue
		default:
			d = max(r.U-prev.U, 0)
		}
		gap := t - last
		reset := !prev.Reset.IsZero() && r.Reset.After(prev.Reset.Add(resetSlack))
		if gap > maxSpread || gap > 1 && reset {
			last, dropped = t, false
			continue
		}
		for i := last + 1; i <= t; i++ {
			out[i] = d / float64(gap)
		}
		last, dropped = t, false
	}
	return out, lastReset
}

// minOwnerHours is how many hours with supplier traffic OwnerUsage needs
// before it trusts its estimate of the supplier's share.
const minOwnerHours = 24

// OwnerUsage splits an account's hourly use into what its owner used directly
// and what the supplier did. served is the supplier's traffic on the account
// each hour (tokens, requests, or any unit whose cost in the window is
// steady); kappa is the use one unit of it costs, fitted by least squares
// with an intercept (the intercept is the owner's mean use). An account the
// supplier never served is all owner use. With too few hours of traffic to
// fit kappa, the hours with traffic are dropped (NaN) and the rest are the
// owner's; kappa is then NaN. ok is false when that leaves nothing, or when
// use and served differ in length: they pair hour for hour.
func OwnerUsage(use, served []float64) (owner []float64, kappa float64, ok bool) {
	if len(use) != len(served) {
		return nil, math.NaN(), false
	}
	f := fitOwner(use, served)
	owner = make([]float64, len(use))
	if f.busy == 0 {
		copy(owner, use)
		return owner, 0, true
	}
	if f.busy < minOwnerHours || f.varX() <= 0 {
		left := 0
		for i, u := range use {
			owner[i] = math.NaN()
			if s := served[i]; !math.IsNaN(u) && (math.IsNaN(s) || s == 0) {
				owner[i] = u
				left++
			}
		}
		if left == 0 {
			return nil, math.NaN(), false
		}
		return owner, math.NaN(), true
	}
	kappa = max(f.slope(), 0)
	for i, u := range use {
		s := served[i]
		if math.IsNaN(s) {
			s = 0
		}
		owner[i] = math.NaN()
		if !math.IsNaN(u) {
			owner[i] = max(u-kappa*s, 0)
		}
	}
	return owner, kappa, true
}

// ownerFit holds the sums of OwnerUsage's least-squares fit of use on served
// over the hours where both are known.
type ownerFit struct {
	n, busy               int
	sx, sy, sxx, syy, sxy float64
}

func fitOwner(use, served []float64) ownerFit {
	var f ownerFit
	for i, u := range use {
		s := served[i]
		if math.IsNaN(u) || math.IsNaN(s) {
			continue
		}
		f.n++
		if s > 0 {
			f.busy++
		}
		f.sx += s
		f.sy += u
		f.sxx += s * s
		f.syy += u * u
		f.sxy += s * u
	}
	return f
}

func (f ownerFit) varX() float64 { return f.sxx - f.sx*f.sx/float64(f.n) }
func (f ownerFit) varY() float64 { return f.syy - f.sy*f.sy/float64(f.n) }
func (f ownerFit) cov() float64  { return f.sxy - f.sx*f.sy/float64(f.n) }

// slope is the fitted use per unit served, before OwnerUsage clamps it at 0.
func (f ownerFit) slope() float64 { return f.cov() / f.varX() }

// minSplitT is the t-statistic the fitted cost per unit served needs before
// SplitTrusted takes it: about 95% sure it is above zero.
const minSplitT = 2

// SplitTrusted reports whether OwnerUsage(use, served) tells the supplier's
// use of the hours it served from the owner's. It does not when the supplier
// served fewer than minOwnerHours of the observed hours (OwnerUsage then
// drops them), when served or use never varies, or when the fitted cost per
// unit is not clearly above zero: a slope at or below zero, which OwnerUsage
// clamps to a cost of 0 and so counts every served hour as all the owner's,
// or one whose t-statistic is under minSplitT. An account the supplier never
// served needs no split, so it is trusted. Series of different lengths do
// not pair hour for hour and are never trusted.
func SplitTrusted(use, served []float64) bool {
	if len(use) != len(served) {
		return false
	}
	f := fitOwner(use, served)
	if f.busy == 0 {
		return true
	}
	if f.busy < minOwnerHours {
		return false
	}
	vx, vy := f.varX(), f.varY()
	if vx <= 0 || vy <= 0 || f.cov() <= 0 {
		return false
	}
	r := f.cov() / math.Sqrt(vx*vy)
	if r >= 1 {
		return true
	}
	return r*math.Sqrt(float64(f.n-2)/(1-r*r)) >= minSplitT
}

// WithoutCaps is rs with every reading at Full unread (NaN). A window under a
// hard cap reads full however much of it was used, so the rise into that
// reading and the fall when the cap lifts are not use: read across them, the
// use is the rise from the last reading before the cap to the first after it.
func WithoutCaps(rs []Reading) []Reading {
	out := make([]Reading, len(rs))
	for i, r := range rs {
		out[i] = r
		if r.U >= Full {
			out[i].U = math.NaN()
		}
	}
	return out
}

// SpanUse is the use over each run of span consecutive hours of values, in
// order, skipping a run with an hour not observed (NaN): an unread hour's use
// is unknown, not zero.
func SpanUse(values []float64, span int) []float64 {
	if span <= 0 {
		return nil
	}
	var out []float64
	for _, r := range spanRuns(values, span) {
		out = append(out, r.sum)
	}
	return out
}

type spanRun struct {
	at  int
	sum float64
}

// spanRuns is SpanUse with each run's first hour.
func spanRuns(values []float64, span int) []spanRun {
	var out []spanRun
	sum, run := 0.0, 0
	for i, v := range values {
		if math.IsNaN(v) {
			sum, run = 0, 0
			continue
		}
		sum += v
		run++
		if run > span {
			sum -= values[i-span]
			run = span
		}
		if run == span {
			out = append(out, spanRun{i - span + 1, sum})
		}
	}
	return out
}
