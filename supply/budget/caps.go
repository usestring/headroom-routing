package budget

import (
	"math"
	"slices"
	"strings"
	"time"
)

// AccountWindows converts spend by cost class into account-windows: each
// class's spend over perWindow, what one account-window of that class costs.
// A class without a positive perWindow counts nothing.
func AccountWindows(spend, perWindow []float64) float64 {
	sum := 0.0
	for i, s := range spend {
		if s != 0 && i < len(perWindow) && perWindow[i] > 0 {
			sum += s / perWindow[i]
		}
	}
	return sum
}

// Used is h's use over the span before now. Each hour's use is taken as
// spread evenly over that hour, so the hour sliding out of the span counts in
// part; the hour now falls in counts whole, its use being only what has been
// drawn so far. Spans are meant in whole hours; hourly use cannot resolve
// less. The sum runs newest hour first and adds the part of the oldest last.
func Used(h Hourly, span time.Duration, now time.Time) float64 {
	cur, _ := hourAt(h, now)
	tail, gone := hourAt(h, now.Add(-span))
	return wholeSince(h, cur, tail) + unit(h, cur, tail)*(1-fracOfHour(gone))
}

// hourAt is the index in h.Units of the hour t falls in, and how far into
// that hour t is.
func hourAt(h Hourly, t time.Time) (int, time.Duration) {
	d := t.Sub(h.Start)
	i := d / time.Hour
	if d%time.Hour < 0 {
		i--
	}
	return int(i), d - i*time.Hour
}

// unit is the use of hour i of h as seen from hour cur: none for an hour h
// does not hold or one after cur.
func unit(h Hourly, cur, i int) float64 {
	if i < 0 || i > cur || i >= len(h.Units) {
		return 0
	}
	return h.Units[i]
}

// wholeSince is the use of the hours after tail up to cur, newest first.
func wholeSince(h Hourly, cur, tail int) float64 {
	sum := 0.0
	for i := min(cur, len(h.Units)-1); i > tail && i >= 0; i-- {
		sum += h.Units[i]
	}
	return sum
}

// fracOfHour is d as a share of an hour, within [0, 1].
func fracOfHour(d time.Duration) float64 {
	return min(max(d.Seconds()/3600, 0), 1)
}

// Enforcing is whether caps apply: while the pool's run-out is closer than
// t.BelowRunout, or its burst headroom per account is under
// t.BelowBurstHeadroom. Pass a runout no closer than the trigger, such as
// the longest Duration, when none is forecast or no forecast exists, and a
// NaN burst headroom when no account shows a burst window: neither then
// triggers. A run-out already passed is closer than any trigger.
func Enforcing(t Trigger, runout time.Duration, burstHeadroom float64) bool {
	return t.BelowRunout > 0 && runout < t.BelowRunout ||
		t.BelowBurstHeadroom > 0 && burstHeadroom < t.BelowBurstHeadroom
}

// Check checks a request against c with the consumer's hourly use h. It is
// refused once use over a cap's span reaches its limit or, for a request that
// starts a session, NewSessionShare of it, so work already running finishes
// before new work starts. With several caps at their limit the refusal names
// the one that frees last, its wait taken within c.RetryMin and c.RetryMax;
// of caps that tie, the first in c.Windows. An Unlimited consumer is always
// allowed. Call it only while Enforcing.
func Check(c Caps, h Hourly, now time.Time, newSession bool) CheckResult {
	if c.Unlimited {
		return CheckResult{Allowed: true}
	}
	if a, over := c.over(h, now, 1); over {
		return a
	}
	if s := c.NewSessionShare; newSession && s > 0 && s < 1 {
		if a, over := c.over(h, now, s); over {
			return a
		}
	}
	return CheckResult{Allowed: true}
}

// over is the refusal of use h at share of each of c's caps: the cap that
// frees last among those reached, by its wait within c's bounds.
func (c Caps) over(h Hourly, now time.Time, share float64) (CheckResult, bool) {
	var worst CheckResult
	over := false
	for _, w := range c.Windows {
		limit := w.Limit * share
		if Used(h, w.Span, now) < limit {
			continue
		}
		wait := freeIn(h, w.Span, now, limit)
		if c.RetryMin > 0 {
			wait = max(wait, c.RetryMin)
		}
		if c.RetryMax > 0 {
			wait = min(wait, c.RetryMax)
		}
		if !over || wait > worst.RetryAfter {
			worst, over = CheckResult{Window: w.Name, RetryAfter: wait}, true
		}
	}
	return worst, over
}

// freeIn is how long from now until h's use over span falls below limit with
// no further use, rounded to the second, plus a second to be past the
// crossing; zero when it is below already. Use falls linearly within each
// hour as the span's start crosses it, the oldest hour's share shrinking to
// none, and the next hour then becomes the oldest. A limit of zero or less
// is never undercut; freeIn is then the span and an hour, the longest any
// use stays in it.
func freeIn(h Hourly, span time.Duration, now time.Time, limit float64) time.Duration {
	if Used(h, span, now) < limit {
		return 0
	}
	cur, _ := hourAt(h, now)
	tail, gone := hourAt(h, now.Add(-span))
	x0 := fracOfHour(gone)
	// j hours on, the hours after tail+j count whole and hour tail+j counts
	// as the share of it the span's start has not reached.
	for j := 0; tail+j <= cur; j++ {
		base := wholeSince(h, cur, tail+j)
		if base >= limit {
			continue
		}
		start := 0.0
		if j == 0 {
			start = x0
		}
		// The oldest hour counts u*(1-x) at x into it: under limit once x
		// passes 1 - (limit-base)/u.
		x := start
		if u := unit(h, cur, tail+j); u > 0 {
			x = max(start, 1-(limit-base)/u)
		}
		if x < 1 {
			d := (float64(j) + x - x0) * 3600
			// Rounded: a float a hair under a whole second (599.9999 for
			// 600) would truncate onto the crossing.
			return time.Duration(math.Round(d))*time.Second + time.Second
		}
	}
	return span + time.Hour
}

// For is the caps of a consumer known by names, such as its own name and a
// label made from it: the override of the first name that has one, laid over
// Default, else Default.
func (p Policy) For(names ...string) Caps {
	for _, name := range names {
		if o, ok := p.override(func(k string) bool { return k == normal(name) }); ok {
			return p.merge(o)
		}
	}
	return p.Default
}

// ForLabel is the caps of a consumer known only by a label that labelOf
// makes from its name, as for use counted under the label: an override by
// the label itself, else one whose name labelOf maps to it, else Default.
// Without the second step an override an operator wrote by the consumer's
// name would not apply where only the label is known. Two override names
// with one label resolve to the least of them, so every caller picks the
// same.
func (p Policy) ForLabel(label string, labelOf func(name string) string) Caps {
	if o, ok := p.override(func(k string) bool { return k == normal(label) }); ok {
		return p.merge(o)
	}
	if o, ok := p.override(func(k string) bool { return labelOf(k) == label }); ok {
		return p.merge(o)
	}
	return p.Default
}

// override is the override of the least normalized name that match accepts.
func (p Policy) override(match func(name string) bool) (Caps, bool) {
	best, found := "", false
	var out Caps
	for k, c := range p.Overrides {
		n := normal(k)
		if n != "" && match(n) && (!found || n < best) {
			best, out, found = n, c, true
		}
	}
	return out, found
}

// merge lays an override over Default.
func (p Policy) merge(o Caps) Caps {
	out := Caps{Unlimited: o.Unlimited, NewSessionShare: o.NewSessionShare, RetryMin: o.RetryMin, RetryMax: o.RetryMax}
	if out.NewSessionShare == 0 {
		out.NewSessionShare = p.Default.NewSessionShare
	}
	if out.RetryMin == 0 {
		out.RetryMin = p.Default.RetryMin
	}
	if out.RetryMax == 0 {
		out.RetryMax = p.Default.RetryMax
	}
	out.Windows = slices.Clone(p.Default.Windows)
	for _, w := range o.Windows {
		if i := slices.IndexFunc(out.Windows, func(d Cap) bool { return d.Name == w.Name }); i >= 0 {
			out.Windows[i] = w
		} else {
			out.Windows = append(out.Windows, w)
		}
	}
	return out
}

func normal(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
