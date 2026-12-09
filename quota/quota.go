package quota

import "time"

// Kind says what running out of a window costs.
type Kind uint8

const (
	// KindUnknown is a window whose class could not be told from its name or
	// length. It limits admission like any window but never drives ranking.
	KindUnknown Kind = iota
	// Burst is a short window that refills within hours. It can shut an
	// account but its unused quota is not lost.
	Burst
	// Budget is a long window, such as a week or a month, whose unused quota
	// is lost at its reset.
	Budget
	// Credit is a prepaid allowance refreshed each period. Unused credit is
	// lost at the refresh and the allowance is a hard cap with no overage.
	Credit
)

// Window is one quota window as last read, in the caller's terms: the module
// never infers a Kind or a Length from a name.
type Window struct {
	// Name is unique within its account, such as "5h", "7d" or "credit".
	Name string
	Kind Kind
	// Used is the share of the window spent: 0 to 1, above 1 when overage is
	// billed, NaN when the reading did not say.
	Used float64
	// ResetsAt is when the window refills. Zero is a window that has not
	// started; with a known Length it has its whole period ahead of it.
	ResetsAt time.Time
	// Length is the window's period; zero when unknown.
	Length time.Duration
	// ObservedAt is when the reading was taken at its source. A window
	// without one cannot be judged fresh and is unread.
	ObservedAt time.Time
	// BurnPerHour is a measured pace of use in shares per hour; NaN when none
	// was measured, in which case the average since the window opened is used.
	BurnPerHour float64
}

// Overage is whether an account pays for requests past its allowance.
type Overage uint8

const (
	// OverageUnknown is a reading that does not say.
	OverageUnknown Overage = iota
	// OverageOff refuses a request once a window is spent; the refusal costs
	// nothing.
	OverageOff
	// OverageAvailable would bill a request that a spent window refuses.
	OverageAvailable
	// OverageInUse is a spent window whose requests are billed now.
	OverageInUse
)

// Reading is one account's quota as last observed.
type Reading struct {
	Account string
	// Windows are the windows the latest reading reports. A window it leaves
	// out does not apply: it is neither empty nor full.
	Windows []Window
	// ExpiresAt is a fixed end of the subscription, after which remaining
	// quota is lost without renewal. Zero means none is known.
	ExpiresAt time.Time
	Overage   Overage
}

// Freshness bounds how old, or how far in the future, a reading may be and
// still authorize work.
type Freshness struct {
	MaxAge  time.Duration
	MaxSkew time.Duration
}

// Taper is the safety reserve a window keeps, as a share of the window, from
// just after a reset (AfterReset) to just before the next one (BeforeReset),
// interpolated linearly in between.
type Taper struct {
	AfterReset  float64
	BeforeReset float64
}

// Policy decides when a reading may authorize work.
type Policy struct {
	Freshness Freshness
	Taper     Taper
	// FallbackReserve is the reserve of a window whose length is unknown.
	FallbackReserve float64
	// Required names windows a reading must carry; a reading missing one is
	// unread. Empty requires none, so a window an account does not have does
	// not apply.
	Required []string
	// Reserved protects further capacity per window name, as a share of the
	// window below its Taper ceiling, for work the caller authorizes with
	// UseReserved. An entry outside 0 to 1, or for a window the reading does
	// not carry, makes the Policy invalid for that reading.
	Reserved    map[string]float64
	UseReserved bool
	// Strict makes an account inside its Taper reserve unusable. When false
	// it stays usable at lower priority until a window is spent; protected
	// capacity still refuses.
	Strict bool
}

// Reason is why an account is or is not usable.
type Reason string

// The reasons a Standing reports. They are the vocabulary the conformance
// fixtures pin. A usable account reports ok, or reserve when a non-strict
// Policy lets it work inside its reserve.
const (
	ReasonOK               Reason = "ok"
	ReasonUnread           Reason = "unread"
	ReasonStale            Reason = "stale"
	ReasonLimit            Reason = "limit"
	ReasonReserve          Reason = "reserve"
	ReasonReservedCapacity Reason = "reserved_capacity"
	ReasonExpired          Reason = "expired"
	ReasonInvalidOptions   Reason = "invalid_options"
)

// The further reasons a FreeTierStanding reports.
const (
	// ReasonUncalibrated is a free tier that answered, with no quota or reset
	// known.
	ReasonUncalibrated Reason = "uncalibrated"
	// ReasonProbeError is a free tier whose latest probe failed for reasons
	// of its own.
	ReasonProbeError Reason = "probe_error"
	// ReasonInvalid is a probe history that cannot be assessed.
	ReasonInvalid Reason = "invalid"
)

// WindowStanding is one window assessed under a Policy.
type WindowStanding struct {
	Window
	// Ceiling is the share the window may reach before it stops admitting
	// work; Headroom is Ceiling less Used.
	Ceiling  float64
	Headroom float64
	// ProjectedUnused is the share still unused when the window's quota is
	// lost, at its reset or the subscription's end, at the window's pace
	// since the observation. NaN when there is no basis for an estimate: a
	// window not yet started, or one without a measured pace that is under
	// an hour into a known Length or of unknown Length.
	ProjectedUnused float64
	Reason          Reason
}

// Standing is how one account stands for new work now.
type Standing struct {
	Account string
	Usable  bool
	Reason  Reason
	// InReserve marks a usable account that is inside its reserve under a
	// non-strict Policy.
	InReserve bool
	// Margin is the least headroom of any window and MarginWindow names it;
	// NaN when no window's headroom is known.
	Margin       float64
	MarginWindow string
	// Expiring is the headroom of the Budget or Credit window that binds: the
	// least headroom per squared hour left before its quota is lost.
	// ExpiringWindow names it and ResetsAt is when that quota is lost: the
	// window's reset, the end of its Length if it has not started, or the
	// subscription's end, whichever is first. For an expired account
	// ResetsAt is the subscription's end.
	Expiring       float64
	ExpiringWindow string
	ResetsAt       time.Time
	Windows        []WindowStanding
}

// FreeTierOutcome is the billed result of one probe of a free tier.
type FreeTierOutcome string

// The outcomes a free-tier probe records.
const (
	FreeSuccess FreeTierOutcome = "free_success"
	FreeLimit   FreeTierOutcome = "free_limit"
	PaidSuccess FreeTierOutcome = "paid_success"
	ProbeError  FreeTierOutcome = "error"
)

// FreeTierObservation records the tier actually billed, not the model
// requested before any fallback.
type FreeTierObservation struct {
	At      time.Time
	Outcome FreeTierOutcome
}

// FreeTierStanding keeps observed availability without inventing a numerical
// quota or reset. It never authorizes a scored launch.
type FreeTierStanding struct {
	// Availability is "available", "exhausted" or "unknown".
	Availability string
	ObservedAt   time.Time
	Fresh        bool
	Reason       Reason
	// RecoveredAfter and RecoveredBy bound when a refused free tier came
	// back; both zero when no recovery was observed.
	RecoveredAfter time.Time
	RecoveredBy    time.Time
}
