package place

import (
	"math"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// creditKind is the window kind a credit allowance has.
const creditKind = quota.Credit

// minLeft is the least time to a reset that pace divides by, in hours, so a
// window about to reset does not ask for an unbounded rate.
const minLeft = 1.0 / 60

// reading is one window of a candidate as placement uses it.
type reading struct {
	name   string
	kind   quota.Kind
	length time.Duration
	// u is the share used, 0 for an unread window; seen is false for one.
	u    float64
	seen bool
	// reset is when the window refills, never zero or past.
	reset time.Time
	// capacity is the window's known capacity in requests; zero to learn it.
	capacity float64
	// target is where placements stop and ceiling the hard limit.
	target, ceiling float64
}

func (r *reading) credit() bool { return r.kind == creditKind }

// readWindows is c's windows as placement reads them at now. A window with
// neither a reset nor a length is left out: it does not apply.
func readWindows(c *Candidate, now time.Time) []reading {
	out := make([]reading, 0, len(c.Windows))
	for _, w := range c.Windows {
		r := reading{name: w.Name, kind: w.Kind, length: max(w.Length, 0), reset: w.ResetsAt}
		r.seen = !w.ObservedAt.IsZero() && !math.IsNaN(w.Used) && !math.IsInf(w.Used, 0)
		if r.seen {
			r.u = max(w.Used, 0)
		}
		switch {
		case r.reset.IsZero() && r.length > 0:
			// Not started: its whole period is ahead of it.
			r.reset = now.Add(r.length)
		case r.reset.IsZero():
			continue
		case !r.reset.After(now) && r.length > 0:
			// The window reset since the reading: it starts empty.
			periods := math.Floor(float64(now.Sub(r.reset))/float64(r.length)) + 1
			r.reset = r.reset.Add(time.Duration(periods * float64(r.length)))
			r.u = 0
		case !r.reset.After(now):
			// Reset with no length to roll it forward by: unknown until read.
			continue
		}
		if v := c.Capacity[w.Name]; v > 0 && !math.IsInf(v, 0) {
			r.capacity = v
		}
		r.ceiling = 1
		if v, ok := c.Ceilings[w.Name]; ok && v >= 0 && !math.IsInf(v, 0) {
			r.ceiling = v
		}
		r.target = r.ceiling
		if v, ok := c.Targets[w.Name]; ok && !math.IsNaN(v) {
			r.target = min(v, r.ceiling)
		}
		out = append(out, r)
	}
	return out
}

// Pace is the request rate that lands c on its target in every window at its
// reset: the least over its windows of
//
//	(target - used) * capacity / (reset - now)
//
// in requests per hour, with capacity in requests per window. A window with
// a known Capacity on c uses it; others ask capacity, which may be nil when
// every window's is known. A window whose capacity is not positive is
// unknown and left out. The time left is floored at one minute. A Placer
// paces a Credit window to finish CreditLead ahead of its refresh; Pace
// gives the plain rate. With no window to pace by it is +Inf.
func Pace(c Candidate, capacity func(window string) float64, now time.Time) float64 {
	rd := readWindows(&c, now)
	return paceOf(rd, func(r *reading) float64 {
		if r.capacity > 0 {
			return r.capacity
		}
		if capacity == nil {
			return 0
		}
		return capacity(r.name)
	}, now, 1)
}

// paceOf is Pace over readings, with lead the share of the time to a credit
// refresh to aim for.
func paceOf(rd []reading, capacity func(*reading) float64, now time.Time, lead float64) float64 {
	pace := math.Inf(1)
	for i := range rd {
		r := &rd[i]
		left := math.Max(r.reset.Sub(now).Hours(), minLeft)
		if r.credit() {
			// Only new sessions can be steered onto a credit window, so a late
			// shortfall cannot be made up; finishing early just meets the cap.
			left = math.Max(left*lead, minLeft)
		}
		if k := capacity(r); k > 0 && !math.IsNaN(k) {
			pace = math.Min(pace, (r.target-r.u)*k/left)
		}
	}
	return pace
}

// headroom is the least over windows of known capacity of (goal - used) *
// capacity, in requests.
func headroom(rd []reading, capacity func(*reading) float64, goal func(*reading) float64) float64 {
	h := math.Inf(1)
	for i := range rd {
		r := &rd[i]
		if k := capacity(r); k > 0 {
			h = math.Min(h, (goal(r)-r.u)*k)
		}
	}
	return h
}

func target(r *reading) float64  { return r.target }
func ceiling(r *reading) float64 { return r.ceiling }

// exhausted reports whether a window is at its hard limit and has not reset.
func exhausted(rd []reading, now time.Time) bool {
	for i := range rd {
		if r := &rd[i]; r.seen && r.u >= r.ceiling && r.reset.After(now) {
			return true
		}
	}
	return false
}

// seenAny reports whether any window is a real reading.
func seenAny(rd []reading) bool {
	for i := range rd {
		if rd[i].seen {
			return true
		}
	}
	return false
}
