package main

import (
	"fmt"

	"github.com/usestring/headroom-routing/demand/plan"
)

// The built-in scenarios use a five-hour burst window and a one-week budget
// window. They are synthetic work-unit workloads, not measurements.
const (
	burstLength  plan.Minute = 5 * 60
	budgetLength plan.Minute = 7 * 24 * 60
)

// subscription is an account with 50 of 100 burst units left, a 10-unit
// burst buffer, and 500 of 1000 budget units left, changed by edit.
func subscription(id string, edit func(*plan.Subscription)) plan.Subscription {
	s := plan.Subscription{ID: id,
		Burst:  plan.Window{Capacity: 100, Remaining: 50, ResetAt: 300, Length: burstLength, Buffer: 10},
		Budget: plan.Window{Capacity: 1000, Remaining: 500, ResetAt: budgetLength, Length: budgetLength}}
	if edit != nil {
		edit(&s)
	}
	return s
}

// burst is count agents that each cost units, launched at minute at and
// running for duration minutes.
func burst(count, units int, at, duration plan.Minute) []agent {
	out := make([]agent, count)
	for i := range out {
		out[i] = agent{ID: fmt.Sprintf("agent-%d", i), At: at, Duration: duration, ActualUnits: units}
	}
	return out
}

// staggered launches agents every gap minutes from minute 0.
func staggered(agents []agent, gap plan.Minute) []agent {
	for i := range agents {
		agents[i].At = plan.Minute(i) * gap
	}
	return agents
}

func minutes(m plan.Minute) *plan.Minute { return &m }

func builtinScenarios() []scenario {
	single := []plan.Subscription{subscription("a", nil)}
	tail := []int{10, 10, 10, 10, 20}
	idle := burst(1, 10, 0, 20)
	idle[0].ExpectedDuration = minutes(20)
	sessionIdle := append(burst(2, 10, 0, 20),
		agent{ID: "later-agent", At: 11, Duration: 20, ExpectedDuration: minutes(20), ActualUnits: 10})
	return []scenario{
		{Name: "idle-burst-delayed-report", Subscriptions: single, Agents: burst(100, 10, 0, 60),
			Horizon: 120, ReportInterval: 120},
		{Name: "expensive-tail", Subscriptions: single, Agents: burst(4, 20, 0, 60), History: tail,
			Horizon: 120, ReportInterval: 120},
		{Name: "weekly-expiry", Subscriptions: []plan.Subscription{
			subscription("early", func(s *plan.Subscription) {
				s.Burst.Remaining, s.Burst.Buffer, s.Budget.Remaining, s.Budget.ResetAt = 40, 0, 40, 60
			}),
			subscription("later", func(s *plan.Subscription) {
				s.Burst.Remaining, s.Burst.Buffer, s.Budget.Remaining = 100, 0, 1000
			}),
		}, Agents: staggered(burst(4, 10, 0, 10), 10), Horizon: 60, ReportInterval: 60},
		{Name: "sustained-staggered-resets", Subscriptions: []plan.Subscription{
			subscription("a", func(s *plan.Subscription) { s.Burst.Remaining = 100 }),
			subscription("b", func(s *plan.Subscription) { s.Burst.Remaining, s.Burst.ResetAt = 100, 240 }),
			subscription("c", func(s *plan.Subscription) { s.Burst.Remaining, s.Burst.ResetAt = 100, 180 }),
		}, Agents: staggered(burst(60, 10, 0, 30), 20), Horizon: 1260, ReportInterval: 90},
		{Name: "unseen-cost-outlier", Subscriptions: single, Agents: burst(1, 60, 0, 60),
			History: []int{10, 10, 10, 10, 10}, Horizon: 120, ReportInterval: 120},
		{Name: "unseen-external-spend", Subscriptions: single, Agents: burst(4, 10, 0, 60),
			Horizon: 120, ReportInterval: 120, ExternalSpend: []spend{{At: 1, SubscriptionID: "a", Units: 30}}},
		{Name: "tail-overreservation", Subscriptions: []plan.Subscription{
			subscription("a", func(s *plan.Subscription) { s.Budget.Remaining, s.Budget.ResetAt = 50, 120 }),
		}, Agents: burst(4, 10, 0, 60), History: tail, Horizon: 120, ReportInterval: 120},
		{Name: "idle-across-weekly-reset", Subscriptions: []plan.Subscription{
			subscription("early", func(s *plan.Subscription) {
				s.Burst.Remaining, s.Burst.Buffer = 40, 0
				s.Budget.Capacity, s.Budget.Remaining, s.Budget.ResetAt = 100, 100, 10
			}),
			subscription("later", func(s *plan.Subscription) {
				s.Burst.Remaining, s.Burst.Buffer = 100, 0
				s.Budget.Capacity, s.Budget.Remaining, s.Budget.ResetAt = 100, 100, 100
			}),
		}, Agents: idle, Horizon: 110, ReportInterval: 100},
		{Name: "idle-across-session-reset", Subscriptions: []plan.Subscription{
			subscription("a", func(s *plan.Subscription) {
				s.Burst.Capacity, s.Burst.Remaining, s.Burst.Buffer, s.Burst.ResetAt = 20, 20, 0, 10
			}),
		}, Agents: sessionIdle, Horizon: 40, ReportInterval: 40},
	}
}
