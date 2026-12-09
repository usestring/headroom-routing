package headroom

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
	"github.com/usestring/headroom-routing/supply"
)

const (
	ResetForExhaustion = "ordinary-quota-exhausted"
	ResetAddsCapacity  = "expiring-reset-adds-weekly-capacity"
)

// ResetOffer is a single-use offer for an account in the caller's provider pool.
// An empty Windows list covers every allowance on the account.
type ResetOffer struct {
	ID         string
	AccountID  string
	ExpiresAt  time.Time
	Windows    []string
	RedeemedAt time.Time
}

// Clears reports whether the offer resets the named allowance.
func (o ResetOffer) Clears(window string) bool {
	return supply.ResetOffer{Windows: o.Windows}.Clears(window)
}

// ResetRecommendation explains which offer to redeem and why.
type ResetRecommendation struct {
	OfferID   string
	AccountID string
	ExpiresAt time.Time
	Reason    string
}

// RecommendReset selects the earliest eligible offer for one provider, by
// expiry then ID. Include every compatible route, with an empty Usage for an
// unread route, so it cannot be mistaken for confirmed exhaustion. The Go
// admission policy must pass after clearing the offer's windows. A
// recommendation leaves the readings intact because only a fresh provider
// reading can establish restored capacity.
//
// Unlike Assess, a reading here must carry its observation time.
func RecommendReset(now time.Time, provider string, usage map[string]Usage, offers []ResetOffer) *ResetRecommendation {
	readings := make(map[string]quota.Reading, len(usage))
	for account, u := range usage {
		// A reading observed after the call is unread here, whatever skew
		// the policy allows.
		r := quota.Reading{}
		if !u.ObservedAt.After(now) {
			r = reading(u, u.ObservedAt, now)
		}
		r.Account = account
		readings[account] = r
	}
	// Codex accepts a manual reset only when a covered allowance has less
	// than 80% left.
	var minUsed float64
	if provider == "codex" {
		minUsed = 0.2
	}
	converted := make([]supply.ResetOffer, len(offers))
	for i, o := range offers {
		converted[i] = supply.ResetOffer{ID: o.ID, Account: o.AccountID, ExpiresAt: o.ExpiresAt, Windows: o.Windows,
			MinUsed: minUsed, RedeemedAt: o.RedeemedAt}
	}
	rec := supply.RecommendReset(now, readings, converted, policy(Options{}))
	if rec == nil {
		return nil
	}
	reason := ResetForExhaustion
	if rec.Reason == supply.ResetAddsCapacity {
		reason = ResetAddsCapacity
	}
	return &ResetRecommendation{OfferID: rec.OfferID, AccountID: rec.Account, ExpiresAt: rec.ExpiresAt, Reason: reason}
}
