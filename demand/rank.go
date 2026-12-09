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

// Rank returns the accounts of the usable standings, most urgent first.
// Account ID breaks ties, so repeated decisions use the same order.
func Rank(standings []quota.Standing, now time.Time) []string {
	usable := slices.DeleteFunc(slices.Clone(standings), func(s quota.Standing) bool { return !s.Usable })
	slices.SortFunc(usable, func(a, b quota.Standing) int {
		return cmp.Or(cmp.Compare(Urgency(b, now), Urgency(a, now)), cmp.Compare(a.Account, b.Account))
	})
	ids := make([]string, len(usable))
	for i, s := range usable {
		ids[i] = s.Account
	}
	return ids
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
