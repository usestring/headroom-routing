package budget

import (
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
// less.
func Used(h Hourly, span time.Duration, now time.Time) float64 {
	sum := 0.0
	for i, u := range h.Units {
		start := h.Start.Add(time.Duration(i) * time.Hour)
		if start.After(now) {
			break
		}
		sum += u * inSpan(start, span, now)
	}
	return sum
}

// inSpan is the share of the hour starting at start that lies in the span
// before now, as the span slides off it: whole until the span's start reaches
// the hour, none once the span has passed it.
func inSpan(start time.Time, span time.Duration, now time.Time) float64 {
	left := start.Add(span + time.Hour).Sub(now)
	return min(max(float64(left)/float64(time.Hour), 0), 1)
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
// the one that frees last. An Unlimited consumer is always allowed. Call it
// only while Enforcing.
func Check(c Caps, h Hourly, now time.Time, newSession bool) CheckResult {
	if c.Unlimited {
		return CheckResult{Allowed: true}
	}
	if a, over := overCaps(c.Windows, h, now, 1); over {
		return a
	}
	if s := c.NewSessionShare; newSession && s > 0 && s < 1 {
		if a, over := overCaps(c.Windows, h, now, s); over {
			return a
		}
	}
	return CheckResult{Allowed: true}
}

// overCaps is the refusal of use h at share of each cap: the cap that frees
// last among those reached.
func overCaps(caps []Cap, h Hourly, now time.Time, share float64) (CheckResult, bool) {
	var worst CheckResult
	over := false
	for _, c := range caps {
		limit := c.Limit * share
		if Used(h, c.Span, now) < limit {
			continue
		}
		if wait := freeIn(h, c.Span, now, limit); !over || wait > worst.RetryAfter {
			worst, over = CheckResult{Window: c.Name, RetryAfter: wait}, true
		}
	}
	return worst, over
}

// freeIn is how long from now until h's use over span falls below limit with
// no further use, to the second after the crossing; zero when it is below
// already. Use falls piecewise linearly: each hour starts leaving the span
// when the span's start reaches it and has left an hour later. A limit of
// zero or less is never undercut; freeIn is then the span and an hour, the
// longest any use stays in it.
func freeIn(h Hourly, span time.Duration, now time.Time, limit float64) time.Duration {
	if Used(h, span, now) < limit {
		return 0
	}
	if limit <= 0 {
		return span + time.Hour
	}
	var bends []float64 // seconds after now at which the slope changes
	for i := range h.Units {
		start := h.Start.Add(time.Duration(i) * time.Hour)
		if start.After(now) {
			break
		}
		for _, at := range []time.Time{start.Add(span), start.Add(span + time.Hour)} {
			if at.After(now) {
				bends = append(bends, at.Sub(now).Seconds())
			}
		}
	}
	slices.Sort(bends)
	prev, used := 0.0, Used(h, span, now)
	for _, b := range bends {
		next := Used(h, span, now.Add(time.Duration(b*float64(time.Second))))
		if next < limit {
			cross := prev + (b-prev)*(used-limit)/(used-next)
			return time.Duration(cross)*time.Second + time.Second
		}
		prev, used = b, next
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
	out := Caps{Unlimited: o.Unlimited, NewSessionShare: o.NewSessionShare}
	if out.NewSessionShare == 0 {
		out.NewSessionShare = p.Default.NewSessionShare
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
