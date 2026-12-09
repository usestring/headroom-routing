package supply

import "time"

// ResetReason is why RecommendReset chose an offer.
type ResetReason string

// The reasons RecommendReset gives.
const (
	// ResetForExhaustion: every account the caller can route to is at a
	// limit.
	ResetForExhaustion ResetReason = "exhausted"
	// ResetAddsCapacity: the offer expires before the account's budget
	// window would refill, or it clears the window that is projected to bind
	// first before that reset, so redeeming it adds capacity rather than
	// replacing a refill that was coming anyway.
	ResetAddsCapacity ResetReason = "adds_capacity"
)

// ResetOffer is a single-use offer to refill an account's windows before
// their natural reset. An empty Windows list covers every window.
type ResetOffer struct {
	ID        string
	Account   string
	ExpiresAt time.Time
	Windows   []string
	// MinUsed is the share a window the offer clears must have used before
	// the offer may be redeemed; 0 accepts any. It is for an upstream that
	// refuses a reset while most of a window is left.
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
