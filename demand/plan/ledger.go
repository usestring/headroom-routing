package plan

import (
	"errors"
	"fmt"
	"slices"
)

// EmptyLedger returns a ledger with no reservations or charges.
func EmptyLedger() Ledger { return Ledger{} }

func (l Ledger) agent(id string) (int, error) {
	i := slices.IndexFunc(l.Agents, func(r Reservation) bool { return r.ID == id })
	if i < 0 {
		return -1, fmt.Errorf("plan: unknown agent %q", id)
	}
	return i, nil
}

// withAgent returns a copy of l whose agent i is changed by f.
func (l Ledger) withAgent(i int, f func(*Reservation)) Ledger {
	agents := slices.Clone(l.Agents)
	f(&agents[i])
	return Ledger{Agents: agents, Charges: l.Charges}
}

// Reserve records a launch's whole estimate as future spend. Retrying the
// same launch returns l unchanged, so a retry after partial spend cannot
// recreate the original reservation.
func (l Ledger) Reserve(id, subscriptionID string, estimatedUnits int) (Ledger, error) {
	switch {
	case id == "":
		return l, errors.New("plan: agent id is required")
	case subscriptionID == "":
		return l, errors.New("plan: subscription id is required")
	case estimatedUnits < 1:
		return l, errors.New("plan: estimated units must be >= 1")
	}
	if i, err := l.agent(id); err == nil {
		if r := l.Agents[i]; r.SubscriptionID != subscriptionID || r.EstimatedUnits != estimatedUnits {
			return l, errors.New("plan: conflicting launch retry")
		}
		return l, nil
	}
	r := Reservation{ID: id, SubscriptionID: subscriptionID, EstimatedUnits: estimatedUnits, FutureUnits: estimatedUnits}
	return Ledger{Agents: append(slices.Clip(l.Agents), r), Charges: l.Charges}, nil
}

// RecordSpend moves measured spend from an agent's future reservation into a
// charge that stays pending until a usage snapshot includes it. Spend above
// the estimate becomes debt at once. Retrying the same charge returns l
// unchanged; the charge's Included fields are ignored.
func (l Ledger) RecordSpend(c Charge) (Ledger, error) {
	if c.ID == "" {
		return l, errors.New("plan: charge id is required")
	}
	i, err := l.agent(c.AgentID)
	switch {
	case err != nil:
		return l, err
	case c.SpentUnits < 1:
		return l, errors.New("plan: spent units must be >= 1")
	case c.BurstResetAt < 0 || c.BudgetResetAt < 0:
		return l, errors.New("plan: charge resets must be >= 0")
	}
	if j := slices.IndexFunc(l.Charges, func(x Charge) bool { return x.ID == c.ID }); j >= 0 {
		x := l.Charges[j]
		if x.AgentID != c.AgentID || x.SpentUnits != c.SpentUnits || x.BurstResetAt != c.BurstResetAt ||
			x.BudgetResetAt != c.BudgetResetAt {
			return l, errors.New("plan: conflicting spend retry")
		}
		return l, nil
	}
	if l.Agents[i].Completed {
		return l, errors.New("plan: cannot record new spend after completion")
	}
	c.BurstIncluded, c.BudgetIncluded = false, false
	next := l.withAgent(i, func(r *Reservation) { r.FutureUnits = max(0, r.FutureUnits-c.SpentUnits) })
	next.Charges = append(slices.Clip(l.Charges), c)
	return next, nil
}

// ReviseFutureSpend replaces a running agent's remaining estimate.
func (l Ledger) ReviseFutureSpend(agentID string, futureUnits int) (Ledger, error) {
	i, err := l.agent(agentID)
	switch {
	case err != nil:
		return l, err
	case l.Agents[i].Completed:
		return l, errors.New("plan: cannot revise a completed agent")
	case futureUnits < 0:
		return l, errors.New("plan: future units must be >= 0")
	}
	return l.withAgent(i, func(r *Reservation) { r.FutureUnits = futureUnits }), nil
}

// Complete releases an agent's future reservation. Spent but unreported
// charges stay pending until a snapshot includes them.
func (l Ledger) Complete(agentID string) (Ledger, error) {
	i, err := l.agent(agentID)
	if err != nil {
		return l, err
	}
	return l.withAgent(i, func(r *Reservation) { r.FutureUnits, r.Completed = 0, true }), nil
}

// Acknowledge marks charges a usage snapshot includes, per window. Every id
// must name a recorded charge.
func (l Ledger) Acknowledge(burst, budget []string) (Ledger, error) {
	for _, id := range slices.Concat(burst, budget) {
		if !slices.ContainsFunc(l.Charges, func(c Charge) bool { return c.ID == id }) {
			return l, fmt.Errorf("plan: unknown charge %q", id)
		}
	}
	if len(burst) == 0 && len(budget) == 0 {
		return l, nil
	}
	charges := slices.Clone(l.Charges)
	for i := range charges {
		if slices.Contains(burst, charges[i].ID) {
			charges[i].BurstIncluded = true
		}
		if slices.Contains(budget, charges[i].ID) {
			charges[i].BudgetIncluded = true
		}
	}
	return Ledger{Agents: l.Agents, Charges: charges}, nil
}

// ProjectedSpend is what the ledger expects s to spend beyond its reported
// remaining: future reservations, plus each window's pending charges made
// against that window's current reset. A charge against an earlier reset no
// longer counts, because the reset cleared it.
func (l Ledger) ProjectedSpend(s Subscription) (future, burst, budget int) {
	agents := map[string]bool{}
	for _, r := range l.Agents {
		if r.SubscriptionID == s.ID {
			agents[r.ID] = true
			future += r.FutureUnits
		}
	}
	burst, budget = future, future
	for _, c := range l.Charges {
		if !agents[c.AgentID] {
			continue
		}
		if !c.BurstIncluded && c.BurstResetAt == s.Burst.ResetAt {
			burst += c.SpentUnits
		}
		if !c.BudgetIncluded && c.BudgetResetAt == s.Budget.ResetAt {
			budget += c.SpentUnits
		}
	}
	return future, burst, budget
}
