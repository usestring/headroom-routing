package plan

import (
	"cmp"
	"errors"
	"reflect"
	"slices"
)

// NewState starts a routing state from a usage snapshot taken at
// observedAt, rejecting one the planner could not use.
func NewState(subs []Subscription, ledger Ledger, observedAt Minute) (State, error) {
	if err := validateSnapshot(subs, observedAt); err != nil {
		return State{}, err
	}
	return State{Subscriptions: slices.Clone(subs), Ledger: ledger, ObservedAt: observedAt,
		LastAllocatedAt: observedAt}, nil
}

func validateSnapshot(subs []Subscription, observedAt Minute) error {
	if observedAt < 0 {
		return errors.New("plan: observation time must be >= 0")
	}
	horizon := observedAt + 1
	for i := range subs {
		horizon = max(horizon, subs[i].Budget.ResetAt)
	}
	return validate(observedAt, horizon, subs, []Request{{At: observedAt, Units: 1}}, 1)
}

func checkRevision(s State, expected int64) error {
	if expected < 0 || expected != s.Revision {
		return errors.New("plan: routing state changed; reload before writing")
	}
	return nil
}

// Allocate chooses a subscription for a launch and reserves its estimate in
// one state transition. The caller stores the returned State with a
// compare-and-swap on Revision before launching. A retry of an accepted
// launch returns the existing reservation without planning again, even
// against a newer state; a launch that fits nowhere returns Waiting and s.
func Allocate(s State, a Allocation) (Result, error) {
	switch {
	case a.ID == "":
		return Result{}, errors.New("plan: agent id is required")
	case a.At < 0:
		return Result{}, errors.New("plan: allocation time must be >= 0")
	case a.EstimatedUnits < 1:
		return Result{}, errors.New("plan: estimated units must be >= 1")
	}
	if i, err := s.Ledger.agent(a.ID); err == nil {
		r := s.Ledger.Agents[i]
		if r.EstimatedUnits != a.EstimatedUnits {
			return Result{}, errors.New("plan: conflicting launch retry")
		}
		if a.AllowedIDs != nil && !slices.Contains(a.AllowedIDs, r.SubscriptionID) {
			return Result{}, errors.New("plan: retry excludes the reserved subscription")
		}
		return Result{State: s, Status: AlreadyReserved, SelectedID: r.SubscriptionID}, nil
	}
	if err := checkRevision(s, a.ExpectedRevision); err != nil {
		return Result{}, err
	}
	if a.At < max(s.ObservedAt, s.LastAllocatedAt) {
		return Result{}, errors.New("plan: allocation time cannot move backwards")
	}
	launch := Request{At: a.At, SpendAt: a.SpendAt, Units: a.EstimatedUnits, AllowedIDs: a.AllowedIDs,
		UseReserved: a.UseReserved}
	decision, err := Select(Input{Subscriptions: s.Subscriptions, Requests: append([]Request{launch}, a.Forecast...),
		Ledger: s.Ledger, Now: a.At, Horizon: a.Horizon, MaxStates: a.MaxStates, Planner: a.Planner,
		BeamWidth: a.BeamWidth})
	if err != nil {
		return Result{}, err
	}
	if decision.SelectedID == "" {
		return Result{State: s, Status: Waiting, Decision: &decision}, nil
	}
	ledger, err := s.Ledger.Reserve(a.ID, decision.SelectedID, a.EstimatedUnits)
	if err != nil {
		return Result{}, err
	}
	next := s
	next.Ledger, next.LastAllocatedAt, next.Revision = ledger, a.At, s.Revision+1
	return Result{State: next, Status: Reserved, SelectedID: decision.SelectedID, Decision: &decision}, nil
}

func sortedByID(subs []Subscription) []Subscription {
	out := slices.Clone(subs)
	slices.SortFunc(out, func(a, b Subscription) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// ApplySnapshot replaces the state's usage reading and marks the charges it
// includes. A reading older than the state's is rejected, as is a different
// reading at the same time. A reading at the same time may not acknowledge
// spend recorded since, because it was taken before that spend. LastAllocatedAt
// is kept, so a delayed report cannot move allocation time backwards.
func ApplySnapshot(s State, snap Snapshot) (State, error) {
	if err := checkRevision(s, snap.ExpectedRevision); err != nil {
		return State{}, err
	}
	if snap.ObservedAt < s.ObservedAt {
		return State{}, errors.New("plan: snapshot is older than the state's")
	}
	if err := validateSnapshot(snap.Subscriptions, snap.ObservedAt); err != nil {
		return State{}, err
	}
	subs := sortedByID(snap.Subscriptions)
	same := snap.ObservedAt == s.ObservedAt
	if same && !reflect.DeepEqual(subs, sortedByID(s.Subscriptions)) {
		return State{}, errors.New("plan: conflicting snapshot at the same observation time")
	}
	for _, r := range s.Ledger.Agents {
		if !slices.ContainsFunc(subs, func(x Subscription) bool { return x.ID == r.SubscriptionID }) {
			return State{}, errors.New("plan: snapshot cannot drop a subscription with reservations")
		}
	}
	ledger := s.Ledger
	for _, w := range [...]struct {
		ids      []string
		included func(Charge) bool
		burst    bool
	}{
		{snap.BurstCharges, func(c Charge) bool { return c.BurstIncluded }, true},
		{snap.BudgetCharges, func(c Charge) bool { return c.BudgetIncluded }, false},
	} {
		if same {
			for _, id := range w.ids {
				if !slices.ContainsFunc(ledger.Charges, func(c Charge) bool { return c.ID == id && w.included(c) }) {
					return State{}, errors.New("plan: a reused observation cannot acknowledge new spend")
				}
			}
		}
		var err error
		if w.burst {
			ledger, err = ledger.Acknowledge(w.ids, nil)
		} else {
			ledger, err = ledger.Acknowledge(nil, w.ids)
		}
		if err != nil {
			return State{}, err
		}
	}
	next := s
	next.Subscriptions, next.Ledger, next.ObservedAt, next.Revision = subs, ledger, snap.ObservedAt, s.Revision+1
	return next, nil
}
