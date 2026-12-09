package demand

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Urgency is how much of an account's quota is close to being lost: the
// headroom of its binding Budget or Credit window (Standing.Expiring) over
// the square of the hours until that quota is lost, the hours floored at
// MinHorizon so an account minutes from its reset scores high rather than
// infinite. Squaring the hours makes the account whose unspent quota is
// nearest its loss win even over one with more headroom that resets much
// later: ten times nearer its reset, the same headroom scores a hundred times
// higher.
//
// An account with no Budget or Credit window loses nothing at a reset and
// scores 0.
func Urgency(s quota.Standing, now time.Time) float64 {
	if math.IsNaN(s.Expiring) || s.ResetsAt.IsZero() {
		return 0
	}
	hours := max(s.ResetsAt.Sub(now), MinHorizon).Hours()
	return s.Expiring / (hours * hours)
}

// Rank returns the accounts of the usable standings in the order to use
// them: accounts clear of their reserve first, most urgent first, then the
// accounts a non-strict quota.Policy lets work inside their reserve, by
// reserveUrgency. Account ID breaks ties, so repeated decisions use the same
// order.
func Rank(standings []quota.Standing, now time.Time) []string {
	usable := slices.DeleteFunc(slices.Clone(standings), func(s quota.Standing) bool { return !s.Usable })
	tier := func(s quota.Standing) int {
		if s.InReserve {
			return 1
		}
		return 0
	}
	score := func(s quota.Standing) float64 {
		if s.InReserve {
			return reserveUrgency(s, now)
		}
		return Urgency(s, now)
	}
	slices.SortFunc(usable, func(a, b quota.Standing) int {
		return cmp.Or(cmp.Compare(tier(a), tier(b)), cmp.Compare(score(b), score(a)), cmp.Compare(a.Account, b.Account))
	})
	ids := make([]string, len(usable))
	for i, s := range usable {
		ids[i] = s.Account
	}
	return ids
}

// reserveUrgency orders accounts working inside their reserve. Their
// headroom is negative, so Urgency's headroom over squared hours would put
// the account whose quota is lost soonest last. They rank instead on the
// allowance left before a window is spent (1 - Used, floored at 0) per
// squared hour until that quota is lost, the hours floored at MinHorizon:
// the least over their Budget and Credit windows, or 0 with none.
func reserveUrgency(s quota.Standing, now time.Time) float64 {
	// Standing.ResetsAt is when the binding window's quota is lost. When that
	// comes before the window's own reset, the subscription ends then, and
	// every window's quota is lost by then too.
	var end time.Time
	for _, w := range s.Windows {
		if w.Name == s.ExpiringWindow && s.ResetsAt.Before(lostAt(w.Window, now)) {
			end = s.ResetsAt
		}
	}
	least := math.Inf(1)
	for _, w := range s.Windows {
		if (w.Kind != quota.Budget && w.Kind != quota.Credit) || math.IsNaN(w.Headroom) {
			continue
		}
		lost := lostAt(w.Window, now)
		if !end.IsZero() && end.Before(lost) {
			lost = end
		}
		hours := max(lost.Sub(now), MinHorizon).Hours()
		least = min(least, max(0, 1-w.Used)/(hours*hours))
	}
	if math.IsInf(least, 1) {
		return 0
	}
	return least
}

// lostAt is when w's quota is lost if the subscription does not end first:
// its reset, or the end of its whole Length when it has not started.
func lostAt(w quota.Window, now time.Time) time.Time {
	if w.ResetsAt.IsZero() {
		return now.Add(w.Length)
	}
	return w.ResetsAt
}

// WorthSwitching is whether a session on a destination of urgency from
// should move to one of urgency to: only for one SwitchMargin times as
// urgent, since a move costs a restart and the prompt cache, and two alike
// would trade the session back and forth. It never moves a session to a
// destination no more urgent than its own, which a negative urgency (an
// account working inside its reserve) would otherwise allow.
func WorthSwitching(from, to float64) bool {
	return to > from && to >= from*SwitchMargin
}
