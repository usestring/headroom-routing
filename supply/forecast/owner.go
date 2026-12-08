package forecast

import "time"

// OwnerSeries is one protected account's hourly use outside the supplier,
// oldest first; NaN where it is unknown.
type OwnerSeries struct {
	Start time.Time
	Use   []float64
}

// OwnerBaseline is an owner-use forecast pooled across a group of protected
// accounts, so an account needs no history of its own to be lent safely.
type OwnerBaseline struct {
	// Mean is the pool's mean use per observed hour.
	Mean float64
	// Shape is the factor of each hour of the week (UTC, Sunday first); its
	// mean is 1.
	Shape [168]float64
	// Levels are the accounts' use per hour at a shape factor of 1, in the
	// order they were given.
	Levels []float64
}
