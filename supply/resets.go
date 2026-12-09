package supply

import (
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// ResetReason is why RecommendReset chose an offer.
type ResetReason string

// The reasons RecommendReset gives.
const (
	// ResetForExhaustion: every account the caller can route to is at a
	// limit.
	ResetForExhaustion ResetReason = "exhausted"
	// ResetAddsCapacity: the offer expires before the account's spent
	// windows would refill, or it clears the budget window that is projected
	// to bind first before its reset, so redeeming it adds capacity rather
	// than replacing a refill that was coming anyway.
	ResetAddsCapacity ResetReason = "adds_capacity"
)

// ResetOffer is a single-use offer to refill an account's windows before
// their natural reset. An empty Windows list covers every window.
type ResetOffer struct {
	ID        string
	Account   string
	ExpiresAt time.Time
	Windows   []string
	// MinUsed is the share that some window the offer clears must have used
	// more than before the offer may be redeemed; 0 accepts any. It is for an
	// upstream that refuses a reset while most of a window is left. An offer
	// whose MinUsed is not a share from 0 to 1 is never recommended.
	MinUsed    float64
	RedeemedAt time.Time
}

// ResetRecommendation names the offer to redeem and why.
type ResetRecommendation struct {
	OfferID   string
	Account   string
	ExpiresAt time.Time
	Reason    ResetReason
}

// Clears reports whether the offer refills the named window.
func (o ResetOffer) Clears(window string) bool {
	return len(o.Windows) == 0 || slices.Contains(o.Windows, window)
}

// RecommendReset picks the offer to redeem now, or nil to wait. Of the offers
// that qualify it picks the one that expires first, then the least ID.
//
// readings holds every account the caller can route to, keyed by account,
// with an empty Reading for one it has not read: an unread account is never
// mistaken for one confirmed at its limit. An offer qualifies when it is
// unredeemed and unexpired at now, its account's reading is current under p
// (every window read and fresh, the subscription not ended), it may be
// redeemed under MinUsed, the account would be usable under p with the
// windows the offer clears emptied, and one of these holds:
//
//   - every account in readings is current and has a window at its limit
//     (ResetForExhaustion);
//   - the offer's account has a window at its limit, and the offer expires
//     before the last of those windows refills (ResetAddsCapacity);
//   - no window of the account is at its limit, and at the pace each of its
//     Budget and Credit windows has kept since it opened, the first to reach
//     its limit before its reset and the subscription's end does so after
//     the offer expires, and the offer clears it (ResetAddsCapacity). A
//     window that reaches its limit while the offer is still valid makes
//     the account wait, to redeem the offer at exhaustion instead.
//
// The projection runs on each window's own clock and stops at its reset, so
// an offer that outlives the window's period waits for a later reading.
// Redemption can restart that clock, so the projection only says when to
// redeem. The readings are left unchanged, since only a fresh reading can
// show that a reset restored capacity.
func RecommendReset(now time.Time, readings map[string]quota.Reading, offers []ResetOffer,
	p quota.Policy) *ResetRecommendation {
	if len(offers) == 0 {
		return nil
	}
	// refills holds each current account's latest reset of a window at its
	// limit; zero when none is. assessed holds its reading as Assess read
	// it, so the projection sees the same resets.
	refills := make(map[string]time.Time, len(readings))
	assessed := make(map[string]quota.Reading, len(readings))
	allExhausted := len(readings) > 0
	for account, r := range readings {
		st := quota.Assess(r, now, p)
		if !current(st) {
			allExhausted = false
			continue
		}
		var refill time.Time
		r.Windows = make([]quota.Window, len(st.Windows))
		for i, w := range st.Windows {
			r.Windows[i] = w.Window
			if w.Reason == quota.ReasonLimit && w.ResetsAt.After(refill) {
				refill = w.ResetsAt
			}
		}
		refills[account], assessed[account] = refill, r
		allExhausted = allExhausted && !refill.IsZero()
	}

	var best *ResetRecommendation
	for _, offer := range offers {
		refill, ok := refills[offer.Account]
		if !ok || !offer.RedeemedAt.IsZero() || !now.Before(offer.ExpiresAt) ||
			!(offer.MinUsed >= 0 && offer.MinUsed <= 1) {
			continue
		}
		if best != nil && (offer.ExpiresAt.After(best.ExpiresAt) ||
			(offer.ExpiresAt.Equal(best.ExpiresAt) && offer.ID >= best.OfferID)) {
			continue
		}

		r := readings[offer.Account]
		var reason ResetReason
		switch {
		case allExhausted:
			reason = ResetForExhaustion
		case !refill.IsZero() && offer.ExpiresAt.Before(refill):
			reason = ResetAddsCapacity
		case refill.IsZero() && bridgesGap(assessed[offer.Account], offer):
			reason = ResetAddsCapacity
		}
		if reason != "" && reopens(r, offer, now, p) {
			best = &ResetRecommendation{
				OfferID: offer.ID, Account: offer.Account, ExpiresAt: offer.ExpiresAt, Reason: reason,
			}
		}
	}
	return best
}

// current reports whether a standing rests on a complete, fresh reading, so
// that a window at its limit is confirmed rather than assumed.
func current(st quota.Standing) bool {
	switch st.Reason {
	case quota.ReasonOK, quota.ReasonReserve, quota.ReasonLimit, quota.ReasonReservedCapacity:
		return true
	}
	return false
}

// reopens reports whether the offer may be redeemed under its MinUsed and
// would leave r's account usable under p, with every window it clears
// emptied. r itself is not changed.
func reopens(r quota.Reading, offer ResetOffer, now time.Time, p quota.Policy) bool {
	r.Windows = slices.Clone(r.Windows)
	eligible := offer.MinUsed == 0
	for i, w := range r.Windows {
		if offer.Clears(w.Name) {
			eligible = eligible || w.Used > offer.MinUsed
			r.Windows[i].Used = 0
		}
	}
	return eligible && quota.Assess(r, now, p).Usable
}

// bridgesGap reports whether redeeming the offer before it expires fills a
// gap r's Budget and Credit windows are projected to open before they
// refill: the first of them to reach its limit does so after the offer
// expires, and the offer clears it. With several first at once, it must
// clear them all.
func bridgesGap(r quota.Reading, offer ResetOffer) bool {
	var first time.Time
	clearsFirst := false
	for _, w := range r.Windows {
		if w.Kind != quota.Budget && w.Kind != quota.Credit {
			continue
		}
		at, ok := limitAt(w)
		if !ok || (!r.ExpiresAt.IsZero() && !at.Before(r.ExpiresAt)) {
			continue
		}
		// A window that runs out while the offer is valid is better served
		// by redeeming the offer then.
		if !at.After(offer.ExpiresAt) {
			return false
		}
		switch {
		case first.IsZero() || at.Before(first):
			first, clearsFirst = at, offer.Clears(w.Name)
		case at.Equal(first):
			clearsFirst = clearsFirst && offer.Clears(w.Name)
		}
	}
	return clearsFirst
}

// limitAt is when w reaches its limit at its pace since it was observed:
// BurnPerHour, or without one the average since the window opened, which
// needs a known Length and an hour of history. ok is false without a pace or
// when the window refills first. The time is rounded to the second so that
// rounding error in a share cannot move it across an instant it is compared
// with.
func limitAt(w quota.Window) (at time.Time, ok bool) {
	if w.ResetsAt.IsZero() {
		return time.Time{}, false
	}
	untilReset := w.ResetsAt.Sub(w.ObservedAt)
	rate := w.BurnPerHour
	if math.IsNaN(rate) {
		elapsed := w.Length - untilReset
		if w.Length <= 0 || elapsed < time.Hour {
			return time.Time{}, false
		}
		rate = w.Used / elapsed.Hours()
	}
	if !(rate > 0) || math.IsInf(rate, 0) {
		return time.Time{}, false
	}
	// Bound the hours before converting them, so a slow pace cannot
	// overflow a Duration.
	hours := (1 - w.Used) / rate
	if hours > untilReset.Hours()+1 {
		return time.Time{}, false
	}
	at = w.ObservedAt.Add(time.Duration(hours * float64(time.Hour)).Round(time.Second))
	return at, at.Before(w.ResetsAt)
}
