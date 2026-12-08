package forecast

import "time"

// Account is one account of a pool as Simulate serves demand from it. Times
// are in hours from now.
type Account struct {
	// Headroom is what is left of the window, less any reserve kept.
	Headroom float64
	// Reset is when the window resets and Length its length; after a reset
	// the account has a whole window again.
	Reset, Length float64
}

// Outcome is how a pool fares against a demand forecast.
type Outcome struct {
	// Shortfall is the demand the pool could not serve within the horizon,
	// in account-windows.
	Shortfall float64
	// ExhaustedIn is when demand first went unserved, in hours; Exhausted is
	// false when it never did within the horizon.
	ExhaustedIn float64
	Exhausted   bool
}

// ShortLimit is an account's short (burst) window as the forecast models it.
type ShortLimit struct {
	// Cap is how much of the long window one full short window holds; 0 is
	// an account with no short window.
	Cap float64
	// U is the window's utilization now and Ceiling the most of it routing
	// uses (0 means 1).
	U, Ceiling float64
	// Reset is when the current window ends; zero when none has started.
	// Length is the window's period, required when Cap is set.
	Reset  time.Time
	Length time.Duration
}

// LendTier lets a protected account be used down to Floor left once its long
// window resets within Within.
type LendTier struct {
	Within time.Duration
	Floor  float64
}

// Lend is how a protected account lends to other pools. Shares are of the
// window.
type Lend struct {
	// Reserve is the long-window share kept outside any tier, and Floor the
	// account's own floor under every tier.
	Reserve, Floor float64
	// Tiers are nearest the reset first; none when lending is off.
	Tiers []LendTier
	// NeedPerHour is the owner's forecast use per hour to the reset and
	// Margin what is kept above it. A negative NeedPerHour is no forecast
	// yet: nothing below the reserve is lent.
	NeedPerHour, Margin float64
	// ShortReserve is the short-window share kept, and ShortFloor what is
	// kept instead once the long window resets within ShortWithin.
	ShortReserve, ShortFloor float64
	ShortWithin              time.Duration
}

// ServeAccount is one account as RefusalStart serves a pool's demand.
type ServeAccount struct {
	LongRoom float64
	Short    ShortLimit
}
