package forecast

import "time"

// The window value: what one account's whole long window is worth in list-price
// cost, per cost class (a model family, or any grouping the caller chooses).
// It converts what a consumer was served into account-windows, so caps can be
// set in a unit that does not drift with the model mix.

// CostHour is one hour of one account's long window as history keeps it.
type CostHour struct {
	// U is the utilization at the end of the hour, NaN when unread; Reset is
	// that reading's reset time.
	U     float64
	Reset time.Time
	// Cost is what the supplier served on the account in the hour at list
	// price, indexed by cost class. Known is false when some of it was not
	// attributed to a class.
	Cost  []float64
	Known bool
	// Restart marks an hour in which a replica started, whose counts may be
	// incomplete.
	Restart bool
}

// CostBlock is one span of an account's history where the window's rise is
// all use.
type CostBlock struct {
	Account string
	Hours   float64
	Cost    []float64
	Rise    float64
}

// CostSkips counts the hour-to-hour steps left out of blocks, by reason.
type CostSkips struct {
	Unread, Reset, Fell, Capped, Restart int
}

// WindowValueFit is a fit of the window value per cost class.
type WindowValueFit struct {
	// Value is the list-price cost of one account-window per class; NaN for a
	// class not fitted. Lo and Hi bound it at 95%.
	Value, Lo, Hi []float64
	// Evidence is the rise, in account-windows, the fit attributes to each
	// class.
	Evidence []float64
	// Pooled is cost per account-window at the blocks' own class mix.
	Pooled float64
	// Accounts were fitted; Left were excluded as off-plan or too lightly
	// served to judge.
	Accounts, Left []string
	Ratios         map[string]float64
	Blocks         int
	Cost, Rise     float64
}
