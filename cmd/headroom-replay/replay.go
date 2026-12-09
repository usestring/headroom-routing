package main

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/usestring/headroom-routing/demand/plan"
)

// policy is how a replay chooses a subscription for each launch.
type policy string

// The policies a replay compares. The snapshot policies choose from the
// latest reading alone; the reserved policies allocate through plan, which
// also counts the projected spend of agents still running.
const (
	// snapshotEarliest takes the fitting subscription whose budget resets
	// first.
	snapshotEarliest policy = "snapshot-earliest"
	// snapshotHeadroom takes the fitting subscription with the largest share
	// of its burst window left.
	snapshotHeadroom policy = "snapshot-headroom"
	// reservedMean and reservedQuantile allocate with the mean and the tail
	// cost estimate from completed agents.
	reservedMean     policy = "reserved-mean"
	reservedQuantile policy = "reserved-quantile"
)

var policies = []policy{snapshotEarliest, snapshotHeadroom, reservedMean, reservedQuantile}

func (p policy) reserved() bool { return strings.HasPrefix(string(p), "reserved-") }

// scenario is a synthetic workload over integer minutes from 0.
type scenario struct {
	Name string
	// Subscriptions are the accounts' real capacity at minute 0. Each
	// window's Length is the period its reset rolls forward by.
	Subscriptions []plan.Subscription
	Agents        []agent
	// Horizon is the last minute replayed; every agent must finish before it.
	Horizon plan.Minute
	// ReportInterval is how often a usage reading reaches the allocator;
	// zero means 120.
	ReportInterval plan.Minute
	// History is the cost of agents completed before the replay, oldest
	// first.
	History []int
	// DefaultUnits is the estimate with no history; zero means 10.
	DefaultUnits int
	// ExternalSpend is use the allocator never sees except through readings.
	ExternalSpend []spend
}

// agent is one launch. Duration and ActualUnits are what really happens and
// are never shown to the allocator; ExpectedDuration is a prior estimate it
// may use.
type agent struct {
	ID               string
	At               plan.Minute
	Duration         plan.Minute
	ExpectedDuration *plan.Minute
	ActualUnits      int
	AllowedIDs       []string
}

type spend struct {
	At             plan.Minute
	SubscriptionID string
	Units          int
}

// selection is one launch decision; SubscriptionID is empty when the agent
// waited.
type selection struct {
	ID             string
	At             plan.Minute
	SubscriptionID string
	EstimatedUnits int
}

// result is a replay's outcome. A block is an agent that found less quota
// left than it actually spent when it finished.
type result struct {
	Policy                 policy      `json:"policy"`
	Selected               []selection `json:"-"`
	Admitted               int         `json:"admitted"`
	Waiting                int         `json:"waiting"`
	Completed              int         `json:"completed"`
	BurstBlocks            int         `json:"burstBlocks"`
	BudgetBlocks           int         `json:"budgetBlocks"`
	ExpiredBudgetUnits     int         `json:"expiredBudgetUnits"`
	ActualSpentUnits       int         `json:"actualSpentUnits"`
	EstimatedAdmittedUnits int         `json:"estimatedAdmittedUnits"`
}

// running is an admitted agent until it finishes.
type running struct {
	agent
	subscriptionID string
	finishAt       plan.Minute
	finished       bool
}

// replay runs sc minute by minute under pol. Real capacity and the
// allocator's view are kept apart: the allocator sees a reading every
// ReportInterval minutes, and between readings only the resets it can
// predict. A reading includes every charge recorded before it.
func replay(sc scenario, pol policy) (result, error) {
	if !slices.Contains(policies, pol) {
		return result{}, fmt.Errorf("unknown replay policy %q", pol)
	}
	interval := cmp.Or(sc.ReportInterval, 120)
	defaultUnits := cmp.Or(sc.DefaultUnits, 10)
	if err := sc.validate(interval); err != nil {
		return result{}, err
	}
	state, err := plan.NewState(sc.Subscriptions, plan.EmptyLedger(), 0)
	if err != nil {
		return result{}, err
	}
	actual := slices.Clone(sc.Subscriptions)
	history := slices.Clone(sc.History)
	var active []*running
	res := result{Policy: pol}

	for now := plan.Minute(0); now <= sc.Horizon; now++ {
		reset := false
		for i := range actual {
			a := &actual[i]
			if a.Burst.ResetAt == now {
				a.Burst.Remaining = a.Burst.Capacity
				a.Burst.ResetAt += a.Burst.Length
				reset = true
			}
			if a.Budget.ResetAt == now {
				res.ExpiredBudgetUnits += a.Budget.Remaining
				a.Budget.Remaining = a.Budget.Capacity
				a.Budget.ResetAt += a.Budget.Length
				reset = true
			}
		}
		for _, e := range sc.ExternalSpend {
			if e.At == now {
				consume(find(actual, e.SubscriptionID), e.Units)
			}
		}
		for _, r := range active {
			if r.finished || r.finishAt != now {
				continue
			}
			a := find(actual, r.subscriptionID)
			burstBlocked := a.Burst.Remaining < r.ActualUnits
			budgetBlocked := a.Budget.Remaining < r.ActualUnits
			charge := plan.Charge{ID: "spend-" + r.ID, AgentID: r.ID, SpentUnits: consume(a, r.ActualUnits),
				BurstResetAt: a.Burst.ResetAt, BudgetResetAt: a.Budget.ResetAt}
			res.ActualSpentUnits += charge.SpentUnits
			if burstBlocked {
				res.BurstBlocks++
			}
			if budgetBlocked {
				res.BudgetBlocks++
			}
			if !burstBlocked && !budgetBlocked {
				res.Completed++
				history = append(history, r.ActualUnits)
			}
			if pol.reserved() {
				// The ledger changes outside Allocate, so the state's revision
				// moves with it, as a stored state's would.
				ledger := state.Ledger
				if charge.SpentUnits > 0 {
					if ledger, err = ledger.RecordSpend(charge); err != nil {
						return result{}, err
					}
				}
				if ledger, err = ledger.Complete(r.ID); err != nil {
					return result{}, err
				}
				state.Ledger = ledger
				state.Revision++
			}
			r.finished = true
		}

		report := now%interval == 0
		if report || reset {
			if state, err = observe(state, actual, now, report); err != nil {
				return result{}, err
			}
		}

		for _, ag := range sc.Agents {
			if ag.At != now {
				continue
			}
			mode := plan.Mean
			if pol == reservedQuantile {
				mode = plan.Quantile
			}
			est, err := plan.EstimateUnits(history, plan.EstimateOptions{DefaultUnits: defaultUnits, Mode: mode})
			if err != nil {
				return result{}, err
			}
			var chosen string
			if pol.reserved() {
				a := plan.Allocation{ID: ag.ID, At: now, EstimatedUnits: est.Units, ExpectedRevision: state.Revision,
					AllowedIDs: ag.AllowedIDs}
				if ag.ExpectedDuration != nil {
					a.SpendAt = now + *ag.ExpectedDuration
				}
				out, err := plan.Allocate(state, a)
				if err != nil {
					return result{}, err
				}
				state, chosen = out.State, out.SelectedID
			} else {
				chosen = snapshotChoice(state.Subscriptions, ag, est.Units, now, pol)
			}
			res.Selected = append(res.Selected, selection{ID: ag.ID, At: now, SubscriptionID: chosen, EstimatedUnits: est.Units})
			if chosen == "" {
				res.Waiting++
				continue
			}
			res.Admitted++
			res.EstimatedAdmittedUnits += est.Units
			active = append(active, &running{agent: ag, subscriptionID: chosen, finishAt: now + ag.Duration})
		}
	}
	for _, r := range active {
		if !r.finished {
			return result{}, errors.New("replay ended with an agent still running")
		}
	}
	return res, nil
}

// observe gives the allocator a reading at now: the real capacity when a
// report is due, and otherwise its own view with every reset up to now
// applied. A report acknowledges every charge recorded so far.
func observe(state plan.State, actual []plan.Subscription, now plan.Minute, report bool) (plan.State, error) {
	var subs []plan.Subscription
	if report {
		subs = slices.Clone(actual)
	} else {
		subs = slices.Clone(state.Subscriptions)
		for i := range subs {
			roll(&subs[i].Burst, now)
			roll(&subs[i].Budget, now)
		}
	}
	if now == 0 {
		return plan.NewState(subs, plan.EmptyLedger(), 0)
	}
	snap := plan.Snapshot{Subscriptions: subs, ObservedAt: now, ExpectedRevision: state.Revision}
	if report {
		for _, c := range state.Ledger.Charges {
			snap.BurstCharges = append(snap.BurstCharges, c.ID)
		}
		snap.BudgetCharges = slices.Clone(snap.BurstCharges)
	}
	return plan.ApplySnapshot(state, snap)
}

// roll refills w for every reset at or before now.
func roll(w *plan.Window, now plan.Minute) {
	for w.ResetAt <= now {
		w.Remaining = w.Capacity
		w.ResetAt += w.Length
	}
}

// snapshotChoice is a baseline that trusts the allocator's view as it
// stands, without the spend still to come from running agents.
func snapshotChoice(subs []plan.Subscription, ag agent, units int, now plan.Minute, pol policy) string {
	fits := slices.DeleteFunc(slices.Clone(subs), func(s plan.Subscription) bool {
		return s.Disabled || s.AvailableAt > now || ag.AllowedIDs != nil && !slices.Contains(ag.AllowedIDs, s.ID) ||
			s.Burst.Remaining-s.Burst.Buffer < units || s.Budget.Remaining-s.Budget.Buffer < units
	})
	if len(fits) == 0 {
		return ""
	}
	share := func(s plan.Subscription) float64 { return float64(s.Burst.Remaining) / float64(s.Burst.Capacity) }
	return slices.MinFunc(fits, func(a, b plan.Subscription) int {
		by := cmp.Compare(a.Budget.ResetAt, b.Budget.ResetAt)
		if pol == snapshotHeadroom {
			by = cmp.Compare(share(b), share(a))
		}
		return cmp.Or(by, cmp.Compare(a.ID, b.ID))
	}).ID
}

// consume spends up to units from both windows of s and returns what it
// spent: a request stops when either window runs out.
func consume(s *plan.Subscription, units int) int {
	spent := min(units, s.Burst.Remaining, s.Budget.Remaining)
	s.Burst.Remaining -= spent
	s.Budget.Remaining -= spent
	return spent
}

func find(subs []plan.Subscription, id string) *plan.Subscription {
	i := slices.IndexFunc(subs, func(s plan.Subscription) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return &subs[i]
}

// validate rejects a scenario the replay cannot run to completion.
func (sc scenario) validate(interval plan.Minute) error {
	span := plan.Minute(0)
	for _, s := range sc.Subscriptions {
		span = max(span, s.Budget.Length)
	}
	switch {
	case sc.Horizon < 1 || sc.Horizon > span:
		return errors.New("replay horizon must be within one budget window")
	case interval < 1:
		return errors.New("report interval must be >= 1")
	}
	ids := map[string]bool{}
	for _, a := range sc.Agents {
		switch {
		case a.ID == "" || ids[a.ID]:
			return errors.New("replay agent ids must be unique and non-empty")
		case a.At < 0 || a.At >= sc.Horizon:
			return fmt.Errorf("agent %q arrives outside the horizon", a.ID)
		case a.Duration < 1:
			return fmt.Errorf("agent %q needs a positive duration", a.ID)
		case a.At+a.Duration >= sc.Horizon:
			return fmt.Errorf("agent %q must finish before the horizon", a.ID)
		case a.ExpectedDuration != nil && *a.ExpectedDuration < 0:
			return fmt.Errorf("agent %q has a negative expected duration", a.ID)
		case a.ActualUnits < 1:
			return fmt.Errorf("agent %q needs a positive actual cost", a.ID)
		}
		ids[a.ID] = true
	}
	for _, e := range sc.ExternalSpend {
		switch {
		case e.At < 0 || e.At >= sc.Horizon:
			return errors.New("external spend falls outside the horizon")
		case e.Units < 1:
			return errors.New("external spend needs a positive cost")
		case find(sc.Subscriptions, e.SubscriptionID) == nil:
			return fmt.Errorf("external spend names unknown subscription %q", e.SubscriptionID)
		}
	}
	return nil
}
