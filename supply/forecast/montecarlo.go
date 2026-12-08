package forecast

import "time"

// Season selects the seasonal shape a SeasonalModel fits.
type Season struct {
	// Mode is daily, weekly, or flat.
	Mode SeasonMode
	// Prior, when set, shrinks a short series' weekly shape toward it.
	Prior *WeekPrior
}

// SeasonMode is the seasonal shape of a SeasonalModel.
type SeasonMode int

// The shapes a SeasonalModel can fit.
const (
	SeasonFlat SeasonMode = iota
	SeasonDaily
	SeasonWeekly
)

// WeekPrior is an hour-of-week shape fitted on other series, supplied by the
// caller. The module ships none.
type WeekPrior struct {
	Shape  [168]float64
	Source string
}

// SeasonalModel is a fitted level, seasonal shape and residual pool for one
// account, which the Monte Carlo replays.
type SeasonalModel struct {
	Start     time.Time
	Level     float64
	Shape     []float64
	Residuals []float64
}

// MCAccount is one account in a Monte Carlo run.
type MCAccount struct {
	// Provider and Pool are opaque labels; pools are keyed by both.
	Provider, Pool string
	// Origin is the pool whose demand the account's model carries.
	Origin string
	// Weight is the account's size in its pool's unit.
	Weight float64
	// U is the long window's utilization now and Ceiling the most of it
	// routing uses.
	U, Ceiling float64
	Reset      time.Time
	Window     time.Duration
	// Model is nil for an account with no use of its own.
	Model *SeasonalModel
	// Spread scales the model's noise and Scale its use; 0 means 1.
	Spread, Scale float64
	// ClaimAt, when set, is when a one-off reset is redeemed.
	ClaimAt time.Time
	Short   ShortLimit
	// Lend makes the account a lender; Credit marks a prepaid allowance,
	// served after every subscription account.
	Lend   *Lend
	Credit bool
	// From is when the account can serve again after a hold or cooldown.
	From time.Time
}

// MCConfig sets up a Monte Carlo run.
type MCConfig struct {
	Now        time.Time
	Hours      int
	Paths      int
	Seed       uint64
	Demand     float64
	BlockHours float64
	NoFans     bool
}

// MCAccountResult is one account's outlook.
type MCAccountResult struct {
	Fan      []Band
	PHit     float64
	HitHours Band
	ResetIn  float64
	Waste    float64
}

// MCPoolResult is one pool's outlook, in the pool's unit.
type MCPoolResult struct {
	Provider, Pool string
	Fan            []Band
	Deadline       float64
	PRunOut        float64
	RunOutHours    Band
	PRefuse        float64
	RefuseHours    Band
	Shortfall      float64
	Waste          float64
	Capacity       float64
}

// MCResult is a run's outlook. Accounts are in input order.
type MCResult struct {
	Accounts []MCAccountResult
	Pools    []MCPoolResult
	// Providers is, per Provider label, the share of paths in which any of
	// its pools ran out before its deadline.
	Providers map[string]float64
}
