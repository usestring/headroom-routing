package quota

import "time"

// The types below are what a supplier publishes to the clients that route
// work to it. Amounts are in account-windows: 1 is one account's whole
// window of the named kind.

// PoolReport is one pool of a supplier's accounts as a client sees it.
type PoolReport struct {
	// Provider labels the upstream the pool serves; it is opaque.
	Provider   string
	Pool       string
	ObservedAt time.Time
	Accounts   int
	Windows    []PoolWindow
	// Forecast is the supplier's forecast of the pool's Budget window against
	// its demand; nil when none has been built.
	Forecast *PoolForecast
	// Credit is each prepaid credit key that serves the pool's upstream.
	// Credit keys are not counted in Accounts or Windows. Empty when the
	// supplier holds none or does not report them; it is left out of the
	// encoding then, so a report without credit keys encodes as before.
	Credit []CreditWindow `json:",omitempty"`
}

// CreditWindow is one prepaid credit key's allowance this period. The credit
// a key has left at its refresh is lost, so a client can count the credit
// that lapses: Left times Capacity requests before Refresh.
type CreditWindow struct {
	// Key labels the credit key; it is opaque.
	Key string
	// Left is the share of the period's allowance still unused, from 0 to 1.
	Left float64
	// Refresh is when the allowance refreshes and the unused share lapses.
	Refresh time.Time
	// Capacity is the whole allowance in requests, at the supplier's estimate
	// of credits per request.
	Capacity float64
}

// PoolWindow is one window summed over a pool.
type PoolWindow struct {
	Name string
	Kind Kind
	// Used is the mean utilization of the pool's accounts.
	Used float64
	// Headroom is what the supplier can still place on the pool's accounts
	// before their targets.
	Headroom float64
	// NextReset and LastReset are when the first and the last account reset.
	NextReset time.Time
	LastReset time.Time
}

// PoolForecast is a supplier's outlook for a pool.
type PoolForecast struct {
	At       time.Time
	Window   string
	Headroom float64
	// RunoutP50 and RunoutP90 are when demand is first predicted to go
	// unserved; zero when not within the forecast's horizon.
	RunoutP50 time.Time
	RunoutP90 time.Time
	// ShortfallP50 and ShortfallP90 are the demand predicted to go unserved
	// over ShortfallSpan.
	ShortfallP50  float64
	ShortfallP90  float64
	ShortfallSpan time.Duration
}

// ConsumerBudget is one consumer's cap on a supplier's pool.
type ConsumerBudget struct {
	Consumer string
	// Enforcing is whether the caps apply now; a supplier applies them only
	// while its pool runs short.
	Enforcing bool
	Unlimited bool
	Windows   []BudgetWindow
	// RetryAt is when a refused consumer falls back under its cap with no
	// further use; zero when it is not refused.
	RetryAt time.Time
}

// BudgetWindow is a consumer's use over one sliding span.
type BudgetWindow struct {
	Name string
	Span time.Duration
	// Used and Limit are in account-windows; Limit is NaN for an unlimited
	// consumer.
	Used  float64
	Limit float64
}
