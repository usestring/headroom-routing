package credit

import (
	"slices"
	"strings"
	"time"
)

// Overflow is one subscription account that may serve a request as paid
// overflow, billed to its credit once its free quota refuses, and what was
// last learned about that credit.
type Overflow struct {
	Account string
	// Known is whether the account's credit availability has been learned.
	Known bool
	// Available is what was learned: whether the account had credit to spend.
	Available bool
	// At is when it was learned; zero when not known.
	At time.Time
}

// OverflowOrder is the order to try paid overflow in once free quota has
// refused on every account: the session's bound account first, to keep its
// prompt cache, then the accounts whose credit is known available, then those
// not known, each group by account name. Knowing an account had credit is
// kept however old it is, since the attempt itself tells. An account learned
// to have none within fresh of now is left out; one learned longer ago is
// treated as not known, since its owner may have topped it up. bound is ""
// for none, and a bound account left out stays out. Accounts are unique.
func OverflowOrder(cands []Overflow, bound string, fresh time.Duration, now time.Time) []string {
	var known, unknown []string
	for _, c := range cands {
		switch {
		case c.Known && c.Available:
			known = append(known, c.Account)
		case c.Known && !c.At.IsZero() && now.Sub(c.At) < fresh:
			// Known spent, recently: an attempt would only be refused.
		default:
			unknown = append(unknown, c.Account)
		}
	}
	slices.SortFunc(known, strings.Compare)
	slices.SortFunc(unknown, strings.Compare)
	ordered := append(known, unknown...)
	if bound != "" {
		if i := slices.Index(ordered, bound); i > 0 {
			copy(ordered[1:i+1], ordered[:i])
			ordered[0] = bound
		}
	}
	return ordered
}
