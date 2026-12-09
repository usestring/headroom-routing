package poll

import "time"

// Schedule tunes when accounts are read. Zero fields take DefaultSchedule's
// values.
type Schedule struct {
	Interval   time.Duration
	Jitter     float64
	MaxBackoff time.Duration
	MinGap     time.Duration
	// IdleAfter doubles the interval for an account that served nothing for
	// that long, up to IdleCap; DormantAfter moves it to DormantInterval.
	IdleAfter       time.Duration
	IdleCap         time.Duration
	DormantAfter    time.Duration
	DormantInterval time.Duration
	// CoolingInterval is the longest gap between reads of an account cooling
	// down after a quota refusal.
	CoolingInterval time.Duration
	// SoonSpread spreads a requested read.
	SoonSpread time.Duration
	// NeverDormant exempts accounts whose only quota signal is the poll.
	NeverDormant bool
}

// State is one account as the scheduler sees it.
type State struct {
	LastServed time.Time
	LastPoll   time.Time
	Failures   int
	Cooling    bool
	// Requested is a read asked for out of schedule; zero for none.
	Requested time.Time
}

// Rand is the randomness jitter draws from.
type Rand interface {
	Float64() float64
}
