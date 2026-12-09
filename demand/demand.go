package demand

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// SwitchMargin is how much better another destination must score before a
// running session moves to it.
const SwitchMargin = 1.5

// MinHorizon floors the time to a reset that urgency divides by.
const MinHorizon = 15 * time.Minute

// Kind is what a destination is.
type Kind uint8

// The kinds of destination.
const (
	// Pool is a supplier's pool, which places the session on an account
	// itself.
	Pool Kind = iota + 1
	// Account is a subscription the client holds itself.
	Account
	// Key is an API credential: pay-per-use, or prepaid when its Standing
	// carries a quota.Credit window.
	Key
)

// Destination is one place a launch can go.
type Destination struct {
	ID   string
	Kind Kind
	// Provider labels the upstream the destination reaches; it is opaque.
	Provider string
	// Paid marks a destination whose use is billed rather than drawn from
	// prepaid quota. A prepaid Key leaves it false.
	Paid bool
	// Standing is the client's own reading of an Account, or of a prepaid
	// Key's credit as a quota.Credit window.
	Standing quota.Standing
	// Overage is whether an Account pays for requests past its spent
	// windows. One that still serves on overage stays eligible, as paid.
	Overage quota.Overage
	// Report and Budget are what a Pool's supplier publishes; nil when not
	// read.
	Report *quota.PoolReport
	Budget *quota.ConsumerBudget
	// BenchedUntil is when a destination that refused for its own reasons
	// may be tried again.
	BenchedUntil time.Time
	// Bias scales the destination's share; 0 means 1.
	Bias float64
}

// Weights tunes the Selector. Zero fields take the defaults: a knee of 0.5,
// a MaxUtilization of 0.85 and a MaxBench of one hour.
type Weights struct {
	// BurstKnee is the burst-window utilization past which weight falls
	// quadratically to 0 at the cap.
	BurstKnee float64
	// MaxUtilization is the utilization past which a destination is
	// preferred last but still chosen when nothing else is.
	MaxUtilization float64
	// MaxBench caps how long a refusal benches a destination.
	MaxBench time.Duration
}

// Selector is smooth weighted round-robin over destinations. It carries its
// running weights between calls, so the sequence is continuous; it is not
// safe for concurrent use.
type Selector struct {
	w Weights
	// current is each destination's running weight, by ID.
	current map[string]float64
}

// Reason is why a launch went where it did, or did not go.
type Reason string

// The reasons a Choice or Admission reports.
const (
	ReasonSelected   Reason = "selected"
	ReasonBenched    Reason = "benched"
	ReasonBudget     Reason = "consumer_budget"
	ReasonRunout     Reason = "pool_runout"
	ReasonReserve    Reason = "reserve"
	ReasonNoCapacity Reason = "no_capacity"
)

// Choice is the destination a launch takes.
type Choice struct {
	// ID is empty when none can take the launch now; RetryAt is then the
	// earliest time one may.
	ID      string
	Reason  Reason
	RetryAt time.Time
	// Order is every eligible destination, most preferred first, for a
	// supplier that accepts a caller-chosen pool order.
	Order []string
}

// AdmitPolicy is when a client holds work rather than launch it.
type AdmitPolicy struct {
	// MinRunout holds launches while a pool's p90 run-out is closer.
	MinRunout time.Duration
	// MinBurstHeadroom holds launches while a pool's burst headroom per
	// account is lower.
	MinBurstHeadroom float64
	// NewSessionShare is the share of a consumer cap at which new work is
	// held.
	NewSessionShare float64
}

// Admission is whether to launch now.
type Admission struct {
	Admit   bool
	Reason  Reason
	RetryAt time.Time
}

// Failure classifies how an attempt ended, for fallback.
type Failure uint8

// The failures an attempt can end in. Only RateLimited and Refused are
// properties of the credential; Work fails the same everywhere.
const (
	FailureNone Failure = iota
	FailureRateLimited
	FailureRefused
	FailureWork
)

// Attempt is one try of a launch on a destination.
type Attempt struct {
	Destination string
	Failure     Failure
	// StartedWork is true once the attempt did work a retry would repeat.
	StartedWork bool
	// ResetsAt is the window reset a rate limit reported, or the refresh of
	// a prepaid key refused for an empty balance; zero when none.
	ResetsAt time.Time
}

// Stage is one step of a fallback chain. A chain exhausts each stage's
// destinations before the next; paid stages belong last, in OrderStages'
// order.
type Stage struct {
	Name         string
	Destinations []string
	// Resume lets the stage take over an attempt that started work, for a
	// caller that can resume from a checkpoint.
	Resume bool
	// UnitPrice is what the stage bills per unit of work, in the caller's
	// currency and units; 0 for a stage drawn from prepaid quota. A caller
	// that accepts a cheaper model on a billed stage passes the stage once
	// per model, each at its own price.
	UnitPrice float64
	// Lapsing marks prepaid credit that is lost unspent at its refresh.
	// Spending it costs nothing more than leaving it, so the stage orders
	// with the free ones whatever its UnitPrice.
	Lapsing bool
}
