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
}

// Policy is every consumer's caps: Default, and Overrides by consumer name.
// The module ships no caps; they are the caller's measure of its own pool.
type Policy struct {
	Default Caps
	// Overrides are per-consumer caps by name, compared without case or
	// surrounding space. An override names only the caps it changes: a
	// window it leaves out keeps Default's, and a zero NewSessionShare takes
	// Default's.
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

// Admission is a cap check's answer.
type Admission struct {
	Admit bool
	// Window names the cap that refused; RetryAfter is when use falls back
	// under it with no further draw. Callers clamp it to their own bounds.
	Window     string
	RetryAfter time.Duration
}

// Lot is quota that resets within the spare horizon.
type Lot struct {
	Account string
	// ResetsIn is the time to the account's long reset; Left its long window
	// left under its ceiling; BurstServe what its burst windows can still
	// serve before then. The lot holds min(Left, BurstServe).
	ResetsIn   time.Duration
	Left       float64
	BurstServe float64
}

// Calibration maps a demand rate to demand at quantile tau over h hours:
// Ratios[i][j] is realized over predicted demand at Quantiles[i] over
// Hours[j]. Callers measure it on their own pool; the module ships none.
type Calibration struct {
	Quantiles []float64
	Hours     []float64
	Ratios    [][]float64
}

// Spare tunes the expiring-spare release.
type Spare struct {
	Horizon time.Duration
	Tau     float64
	// Memory is the span the demand rate is measured over and RateFloor the
	// least rate assumed, in account-windows per hour.
	Memory    time.Duration
	RateFloor float64
	// Open and Close are the spare, in account-windows, at which a release
	// starts and ends.
	Open, Close float64
	Calibration Calibration
}

// Release is the spare shared out at one refresh.
type Release struct {
	Spare float64
	// Binding is the hours to the lot that set the spare.
	Binding float64
	// Level is the water level: each capped consumer may draw Level less
	// what it has already drawn above its cap.
	Level float64
	Open  bool
}
