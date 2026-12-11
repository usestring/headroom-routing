package budget

import "time"

// Cap limits one consumer's use over a sliding span, in account-windows.
type Cap struct {
	Name  string
	Span  time.Duration
	Limit float64
}

// Caps are the caps of one consumer.
type Caps struct {
	Windows   []Cap
	Unlimited bool
	// NewSessionShare is the share of a cap at which a request that starts a
	// session is refused. Outside (0, 1) new sessions keep the whole cap.
	NewSessionShare float64
	// RetryMin and RetryMax bound each cap's wait before Check picks the cap
	// that frees last, so caps whose waits clamp to one bound tie and the
	// first in Windows names the refusal. List Windows shortest span first
	// for the short cap to win a tie. A zero bound is off.
	RetryMin, RetryMax time.Duration
}

// Policy is every consumer's caps: Default, and Overrides by consumer name.
// The module ships no caps; they are the caller's measure of its own pool.
type Policy struct {
	Default Caps
	// Overrides are per-consumer caps by name, compared without case or
	// surrounding space. An override names only the caps it changes: a
	// window it leaves out keeps Default's, and a zero NewSessionShare,
	// RetryMin or RetryMax takes Default's.
	Overrides map[string]Caps
}

// Trigger says when caps apply: while the pool's forecast run-out is closer
// than BelowRunout, or its burst headroom per account is under
// BelowBurstHeadroom. A zero threshold leaves its trigger out.
type Trigger struct {
	BelowRunout        time.Duration
	BelowBurstHeadroom float64
}

// Hourly is one consumer's use per whole hour, in account-windows, oldest
// first: Units[i] is the use of the hour starting i hours after Start. The
// hour now falls in holds the use so far.
type Hourly struct {
	Start time.Time
	Units []float64
}

// CheckResult is Check's answer.
type CheckResult struct {
	Allowed bool
	// Window names the cap that refused; RetryAfter is when use falls back
	// under it with no further draw, within Caps.RetryMin and RetryMax.
	Window     string
	RetryAfter time.Duration
}

// Lot is one account's quota that resets within the spare horizon.
type Lot struct {
	Account string
	// ResetsIn is the time to the account's long reset.
	ResetsIn time.Duration
	// Room is what the account can still serve before then, in
	// account-windows: its long window left under its ceiling, bounded by
	// what its burst windows can serve by the reset. The caller leaves out an
	// account that cannot lend it, and one whose reset time is estimated or
	// whose reading is too old to trust near the reset.
	Room float64
}

// Calibration maps a demand rate to demand at quantile tau over h hours:
// Ratios[i][j] is realized over predicted demand at Quantiles[i] over
// Hours[j], predicted as the rate times the hours. Quantiles and Hours are
// ascending, and Ratios has a row per quantile and a column per horizon.
// Callers measure it on their own pool; the module ships none. An empty
// Calibration takes demand as the rate times the hours.
type Calibration struct {
	Quantiles []float64
	Hours     []float64
	Ratios    [][]float64
}

// SpareMode is how far the expiring-spare rule runs. Any mode but
// SpareEnforce leaves the caps as they are.
type SpareMode string

// Spare modes.
const (
	// SpareOff computes nothing.
	SpareOff SpareMode = "off"
	// SpareShadow computes the release and the limits it would give, for
	// export; requests are checked on the caps.
	SpareShadow SpareMode = "shadow"
	// SpareEnforce checks requests on the limits the rule gives.
	SpareEnforce SpareMode = "enforce"
)

// SpareRule is how a release changes the caps.
type SpareRule string

// Spare rules.
const (
	// SpareRaise raises each cap of a consumer at a cap by its use above
	// the cap and its share of the release (Raise), so what it draws from
	// the release does not count toward the cap. A request only the raise
	// allows is served from the release's seats (Seats).
	SpareRaise SpareRule = "raise"
	// SpareSuspend lifts every cap while the expiring spare is at least
	// Spare.SuspendAbove.
	SpareSuspend SpareRule = "suspend"
)

// Spare tunes the expiring-spare release.
type Spare struct {
	// Mode and Rule say whether and how the release changes the caps.
	// Refresh and ExpiringSpare do not read them.
	Mode SpareMode
	Rule SpareRule
	// SuspendAbove is the expiring spare, in account-windows, at which
	// SpareSuspend lifts the caps.
	SuspendAbove float64
	// Horizon is how soon a lot must reset to count; 0 counts every lot.
	Horizon time.Duration
	// Tau is the demand quantile the spare is net of. It is clamped to the
	// calibrated quantiles.
	Tau float64
	// RateFloor is the least demand rate assumed, in account-windows per
	// hour, so an idle hour does not release a whole lot.
	RateFloor float64
	// Open and Close are the spare, in account-windows, at which a release
	// starts and ends: a release opens at Open and, once open, stays so down
	// to Close, so noise in the demand rate does not flap it.
	Open, Close float64
	Calibration Calibration
}

// Release is the expiring spare at one refresh.
type Release struct {
	// Expiring is the expiring spare before hysteresis, and Binding the time
	// to the reset of the lot that sets it.
	Expiring float64
	Binding  time.Duration
	// Open is whether the spare is released, and Spare is Expiring while
	// it is, else 0.
	Open  bool
	Spare float64
	// Level is the water level over the consumers at a cap: each may draw
	// Level less what it has already drawn above its cap. Newcomer is the
	// share of a consumer not yet at a cap, were it to reach one now.
	Level, Newcomer float64
}
