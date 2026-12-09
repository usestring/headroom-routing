package quota

import (
	"slices"
	"time"
)

// DefaultPolicy accepts a reading at most two minutes old, or up to five
// seconds ahead of the caller's clock. It keeps a reserve that tapers from
// 15% of a window just after its reset to 5% just before the next, and 10%
// of a window whose length is unknown. An account inside that reserve is
// refused. It requires no window and protects no further capacity.
func DefaultPolicy() Policy {
	return Policy{
		Freshness:       Freshness{MaxAge: 2 * time.Minute, MaxSkew: 5 * time.Second},
		Taper:           Taper{AfterReset: 0.15, BeforeReset: 0.05},
		FallbackReserve: 0.10,
		Strict:          true,
	}
}

// Reserve is the share of a window of the given length kept back with
// untilReset left before the window resets. It is AfterReset with the whole
// length ahead and BeforeReset at the reset, linear in between; untilReset
// is clamped to that span. A non-positive length has nothing to taper over
// and keeps the larger of the two.
func (t Taper) Reserve(untilReset, length time.Duration) float64 {
	if length <= 0 {
		return max(t.AfterReset, t.BeforeReset)
	}
	left := min(max(untilReset, 0), length)
	return t.BeforeReset + (t.AfterReset-t.BeforeReset)*left.Seconds()/length.Seconds()
}

// Ceiling is the share w may reach at now before it stops admitting work.
// It is 1 less the Taper's reserve for the time left to the window's reset,
// or less FallbackReserve when its Length is unknown, and less what Reserved
// protects for the window unless UseReserved is set. A window that has not
// started has its whole Length ahead of it. Ceiling never falls below 0.
//
// Ceiling reads the window alone; Assess also brings the reset forward to a
// subscription end that comes first.
func (p Policy) Ceiling(w Window, now time.Time) float64 {
	return max(0, p.taperCeiling(w, now)-p.protected(w.Name))
}

// taperCeiling is the ceiling the reserve alone sets, before any protected
// capacity.
func (p Policy) taperCeiling(w Window, now time.Time) float64 {
	if w.Length <= 0 {
		return 1 - p.FallbackReserve
	}
	left := w.Length
	if !w.ResetsAt.IsZero() {
		left = w.ResetsAt.Sub(now)
	}
	return 1 - p.Taper.Reserve(left, w.Length)
}

// protected is the further share Reserved keeps for the named window from
// work that may not use it.
func (p Policy) protected(name string) float64 {
	if p.UseReserved {
		return 0
	}
	return p.Reserved[name]
}

// valid reports whether p can assess r. Every share must lie in 0 to 1 and
// both freshness bounds must be non-negative. A Reserved entry must name a
// window r carries: protection the caller asked for on a window it cannot
// see is refused rather than silently dropped.
func (p Policy) valid(r Reading) bool {
	if p.Freshness.MaxAge < 0 || p.Freshness.MaxSkew < 0 ||
		!isShare(p.Taper.AfterReset) || !isShare(p.Taper.BeforeReset) || !isShare(p.FallbackReserve) {
		return false
	}
	for name, v := range p.Reserved {
		if !isShare(v) || !slices.ContainsFunc(r.Windows, func(w Window) bool { return w.Name == name }) {
			return false
		}
	}
	return true
}

// isShare reports whether v is a share of a window, 0 to 1. NaN is not.
func isShare(v float64) bool { return v >= 0 && v <= 1 }
