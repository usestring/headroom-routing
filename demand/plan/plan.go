package plan

// Minute is a time on the caller's clock, in whole minutes.
type Minute int64

// Window is one of a subscription's windows, in work units.
type Window struct {
	Capacity  int
	Remaining int
	ResetAt   Minute
	// Length is the window's period, by which the planner rolls it forward
	// past a reset inside the horizon.
	Length Minute
	// Buffer is held back from every request; Reserve is held back except
	// from requests with UseReserved.
	Buffer  int
	Reserve int
}

// Subscription is one account in work units. The planner models two
// windows: Burst refills within hours and its unused quota is not lost;
// Budget is lost unused at its reset.
type Subscription struct {
	ID     string
	Burst  Window
	Budget Window
	// AvailableAt is when an outage ends; Disabled removes the account.
	AvailableAt Minute
	Disabled    bool
	// ExpiresAt is a fixed end after which no quota renews; nil for none.
	// It is a pointer because minute 0 is a valid end.
	ExpiresAt *Minute
}

// Request is one forecast or live request.
type Request struct {
	At Minute
	// SpendAt is when the request is expected to spend; 0 charges at At.
	SpendAt     Minute
	Units       int
	AllowedIDs  []string
	UseReserved bool
}

// Score is a plan's cost, compared lexicographically in field order.
// BurstExposure and AdmissionPressure are fractional sums, so CompareScores
// treats differences within 1e-9 as ties.
type Score struct {
	BlockedRequests        int
	ExpiredBudgetUnits     int
	EarlyExpiryUnitMinutes int64
	BurstExposure          float64
	AdmissionPressure      float64
}

// Candidate is the best plan that starts on one subscription.
type Candidate struct {
	ID    string
	Score Score
	// Plan is the subscription each request takes; "" is blocked.
	Plan []string
}

// Planner is the search a Selection used.
type Planner string

// The planners.
const (
	Exact Planner = "exact"
	Beam  Planner = "beam"
)

// Projected is a subscription's headroom after the plan's first step.
type Projected struct {
	ID              string
	BurstRemaining  int
	BudgetRemaining int
}

// Selection is the planner's answer for the first request of a forecast.
type Selection struct {
	// SelectedID is empty when nothing fits; RetryAt is then the earliest
	// time something may, or -1 when unknown.
	SelectedID     string
	RetryAt        Minute
	Score          Score
	Plan           []string
	Candidates     []Candidate
	Projected      []Projected
	ExploredStates int
	Planner        Planner
	Optimal        bool
}

// Input is a planning problem. A zero Horizon ends at the latest, over
// subscriptions, of each one's next budget reset or earlier expiry; zero
// MaxStates, Planner and BeamWidth mean 50000, Exact and 32.
type Input struct {
	Subscriptions []Subscription
	Requests      []Request
	Ledger        Ledger
	Now           Minute
	Horizon       Minute
	MaxStates     int
	Planner       Planner
	BeamWidth     int
}

// Reservation is one agent's projected spend.
type Reservation struct {
	ID             string
	SubscriptionID string
	EstimatedUnits int
	FutureUnits    int
	Completed      bool
}

// Charge is measured spend not yet seen in a usage snapshot.
type Charge struct {
	ID             string
	AgentID        string
	SpentUnits     int
	BurstResetAt   Minute
	BudgetResetAt  Minute
	BurstIncluded  bool
	BudgetIncluded bool
}

// Ledger is projected and pending spend. Operations return a new Ledger.
type Ledger struct {
	Agents  []Reservation
	Charges []Charge
}

// State is everything an allocation reads and writes, versioned for
// compare-and-swap in shared storage.
type State struct {
	Subscriptions   []Subscription
	Ledger          Ledger
	ObservedAt      Minute
	LastAllocatedAt Minute
	Revision        int64
}

// Allocation is a request to launch one agent.
type Allocation struct {
	ID               string
	At               Minute
	SpendAt          Minute
	EstimatedUnits   int
	ExpectedRevision int64
	AllowedIDs       []string
	UseReserved      bool
	Forecast         []Request
	Horizon          Minute
	MaxStates        int
	Planner          Planner
	BeamWidth        int
}

// Status is an allocation's outcome.
type Status string

// The allocation outcomes.
const (
	Reserved        Status = "reserved"
	Waiting         Status = "waiting"
	AlreadyReserved Status = "already_reserved"
)

// Result is an allocation's new state and decision. Decision is nil for
// AlreadyReserved.
type Result struct {
	State      State
	Status     Status
	SelectedID string
	Decision   *Selection
}

// Snapshot is a usage reading to apply to a State.
type Snapshot struct {
	Subscriptions    []Subscription
	ObservedAt       Minute
	ExpectedRevision int64
	// BurstCharges and BudgetCharges are charge ids the reading includes.
	BurstCharges  []string
	BudgetCharges []string
}

// EstimateMode is how history becomes an estimate.
type EstimateMode string

// The estimate modes.
const (
	Quantile EstimateMode = "quantile"
	Mean     EstimateMode = "mean"
)

// EstimateOptions tunes EstimateUnits. Zero fields take the defaults: 10
// units, Quantile mode, the 0.9 quantile, 5 minimum and 50 maximum samples.
type EstimateOptions struct {
	DefaultUnits int
	Mode         EstimateMode
	// Quantile is a pointer because 0, the observed minimum, is valid.
	Quantile       *float64
	MinimumSamples int
	MaxSamples     int
}

// Estimate is a cost estimate and its basis.
type Estimate struct {
	Units       int
	SampleCount int
	// Source is "fallback", "cold_start" or "history".
	Source string
	Mode   EstimateMode
}
