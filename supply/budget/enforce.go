package budget

import "time"

// Lifts reports whether s lifts every cap at release r: under SpareSuspend
// in SpareEnforce, while r's expiring spare, before hysteresis, is at least
// s.SuspendAbove. Caps apply while Enforcing and not Lifts.
func (s Spare) Lifts(r Release) bool {
	return s.Mode == SpareEnforce && s.Rule == SpareSuspend && r.Expiring >= s.SuspendAbove
}

// WouldEnforce reports whether the caps would bind unchanged at release r
// under s's rule, whatever its mode, while the pool runs short (enforcing):
// under SpareSuspend while the expiring spare is under s.SuspendAbove, and
// under any other rule while nothing is released. A shadow mode exports it
// to show when turning the rule on would change nothing.
func (s Spare) WouldEnforce(r Release, enforcing bool) bool {
	if !enforcing {
		return false
	}
	if s.Rule == SpareSuspend {
		return r.Expiring < s.SuspendAbove
	}
	return r.Spare <= 0
}

// AtCap reports whether a consumer with caps c and use used, where used[i]
// is its use over c.Windows[i].Span (as from Used), is at a cap, and what
// it has drawn above them: the use beyond the cap of the window furthest
// over one, and 0 when none is. It is at a cap once its use of some window
// reaches c.NewSessionShare of a limit above 0 (the whole limit for a share
// outside (0, 1)), where new sessions stop. An Unlimited consumer never is.
// Refresh takes drawn of the consumers at a cap, and Release.Share takes
// both.
func AtCap(c Caps, used []float64) (drawn float64, atCap bool) {
	if c.Unlimited {
		return 0, false
	}
	share := c.NewSessionShare
	if !(share > 0 && share < 1) {
		share = 1
	}
	for i, w := range c.Windows {
		if w.Limit > 0 && i < len(used) {
			atCap = atCap || used[i] >= w.Limit*share
			drawn = max(drawn, used[i]-w.Limit)
		}
	}
	return drawn, atCap
}

// Raise is c under SpareRaise for a consumer with use used, where used[i]
// is its use over c.Windows[i].Span, and share its share of the release
// (Release.Share): each limit above 0 plus the use above it plus share, so
// what the consumer draws from the release does not count toward the cap.
// A limit of 0 or less blocks the consumer and becomes 0. An Unlimited c is
// returned as it is. Check a request on the result in place of c.
func Raise(c Caps, used []float64, share float64) Caps {
	if c.Unlimited {
		return c
	}
	out := c
	out.Windows = make([]Cap, len(c.Windows))
	for i, w := range c.Windows {
		out.Windows[i] = Cap{Name: w.Name, Span: w.Span}
		if w.Limit > 0 {
			u := 0.0
			if i < len(used) {
				u = used[i]
			}
			out.Windows[i].Limit = w.Limit + max(u-w.Limit, 0) + share
		}
	}
	return out
}

// Seats are the accounts a request only SpareRaise allows may be served
// from: those of lots with room that reset by binding, the reset of the lot
// that sets the release (Release.Binding). What such a request draws there
// is quota that would otherwise reset unused. Nil when binding is 0, as
// when there is no spare; a caller then refuses the request on the caps.
func Seats(lots []Lot, binding time.Duration) map[string]bool {
	var out map[string]bool
	for _, l := range lots {
		if l.Room > 0 && l.ResetsIn > 0 && l.ResetsIn <= binding {
			if out == nil {
				out = map[string]bool{}
			}
			out[l.Account] = true
		}
	}
	return out
}
