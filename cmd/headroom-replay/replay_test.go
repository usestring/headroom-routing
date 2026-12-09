package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/usestring/headroom-routing/demand/plan"
)

func scenarioNamed(t *testing.T, name string) scenario {
	t.Helper()
	for _, sc := range builtinScenarios() {
		if sc.Name == name {
			return sc
		}
	}
	t.Fatalf("no built-in scenario %q", name)
	return scenario{}
}

func mustReplay(t *testing.T, sc scenario, pol policy) result {
	t.Helper()
	res, err := replay(sc, pol)
	if err != nil {
		t.Fatalf("replay %s under %s: %v", sc.Name, pol, err)
	}
	return res
}

func chosen(res result) []string {
	out := make([]string, len(res.Selected))
	for i, s := range res.Selected {
		out[i] = s.SubscriptionID
	}
	return out
}

func TestDelayedReportsOvercommitWithoutReservations(t *testing.T) {
	sc := scenarioNamed(t, "idle-burst-delayed-report")
	base := mustReplay(t, sc, snapshotEarliest)
	if base.Admitted != 100 || base.BurstBlocks != 95 {
		t.Fatalf("snapshot baseline: admitted %d, burst blocks %d; want 100 and 95", base.Admitted, base.BurstBlocks)
	}
	res := mustReplay(t, sc, reservedQuantile)
	got := chosen(res)
	if !slices.Equal(got[:4], []string{"a", "a", "a", "a"}) || slices.ContainsFunc(got[4:], func(id string) bool { return id != "" }) {
		t.Fatalf("reserved selections %v; want four on a, then waiting", got)
	}
	if res.Completed != 4 || res.BurstBlocks != 0 {
		t.Fatalf("reserved: completed %d, burst blocks %d; want 4 and 0", res.Completed, res.BurstBlocks)
	}
}

func TestEstimatesAgainstAnExpensiveTail(t *testing.T) {
	sc := scenarioNamed(t, "expensive-tail")
	mean := mustReplay(t, sc, reservedMean)
	if mean.Selected[0].EstimatedUnits != 12 || mean.Admitted != 3 || mean.Completed != 2 || mean.BurstBlocks != 1 {
		t.Fatalf("mean: estimate %d, admitted %d, completed %d, blocks %d; want 12, 3, 2, 1",
			mean.Selected[0].EstimatedUnits, mean.Admitted, mean.Completed, mean.BurstBlocks)
	}
	tail := mustReplay(t, sc, reservedQuantile)
	if got := chosen(tail); !slices.Equal(got, []string{"a", "a", "", ""}) || tail.Completed != 2 || tail.BurstBlocks != 0 {
		t.Fatalf("tail: selections %v, completed %d, blocks %d; want [a a  ], 2, 0", got, tail.Completed, tail.BurstBlocks)
	}
}

func TestBudgetPriorityUsesTheExpiringAccount(t *testing.T) {
	sc := scenarioNamed(t, "weekly-expiry")
	res := mustReplay(t, sc, reservedQuantile)
	if got := chosen(res); !slices.Equal(got, []string{"early", "early", "early", "early"}) || res.ExpiredBudgetUnits != 0 {
		t.Fatalf("reserved: selections %v, expired %d; want early four times and 0", got, res.ExpiredBudgetUnits)
	}
	if base := mustReplay(t, sc, snapshotHeadroom); base.ExpiredBudgetUnits != 40 {
		t.Fatalf("headroom baseline expired %d budget units; want 40", base.ExpiredBudgetUnits)
	}
}

func TestSustainedDemandAcrossStaggeredResets(t *testing.T) {
	res := mustReplay(t, scenarioNamed(t, "sustained-staggered-resets"), reservedQuantile)
	if res.Completed != 60 || res.BurstBlocks != 0 {
		t.Fatalf("completed %d, burst blocks %d; want 60 and 0", res.Completed, res.BurstBlocks)
	}
}

func TestReplayHidesFutureActualCosts(t *testing.T) {
	sc := scenarioNamed(t, "unseen-cost-outlier")
	expensive := mustReplay(t, sc, reservedQuantile)
	cheap := sc
	cheap.Agents = slices.Clone(sc.Agents)
	for i := range cheap.Agents {
		cheap.Agents[i].ActualUnits = 10
	}
	cheapRes := mustReplay(t, cheap, reservedQuantile)
	if !reflect.DeepEqual(expensive.Selected, cheapRes.Selected) {
		t.Fatalf("selections depend on actual cost: %v vs %v", expensive.Selected, cheapRes.Selected)
	}
	if expensive.BurstBlocks != 1 || cheapRes.BurstBlocks != 0 {
		t.Fatalf("burst blocks %d and %d; want 1 and 0", expensive.BurstBlocks, cheapRes.BurstBlocks)
	}
}

func TestBufferCannotCoverUntrackedExternalSpend(t *testing.T) {
	res := mustReplay(t, scenarioNamed(t, "unseen-external-spend"), reservedQuantile)
	if res.Admitted != 4 || res.BurstBlocks != 2 {
		t.Fatalf("admitted %d, burst blocks %d; want 4 and 2", res.Admitted, res.BurstBlocks)
	}
}

func TestTailReservationsCanWasteBudget(t *testing.T) {
	sc := scenarioNamed(t, "tail-overreservation")
	mean, tail := mustReplay(t, sc, reservedMean), mustReplay(t, sc, reservedQuantile)
	if mean.Completed != 3 || tail.Completed != 2 || mean.ExpiredBudgetUnits != 20 || tail.ExpiredBudgetUnits != 30 ||
		mean.BurstBlocks+tail.BurstBlocks != 0 {
		t.Fatalf("mean %+v, tail %+v; want 3 and 2 completed, 20 and 30 expired, no blocks", mean, tail)
	}
}

func TestReplayIsDeterministicAndLeavesInputsAlone(t *testing.T) {
	sc := scenarioNamed(t, "sustained-staggered-resets")
	before := scenarioNamed(t, "sustained-staggered-resets")
	first, second := mustReplay(t, sc, reservedQuantile), mustReplay(t, sc, reservedQuantile)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("two replays of one scenario differ")
	}
	if !reflect.DeepEqual(sc, before) {
		t.Fatal("replay changed its scenario")
	}
}

func TestFirstReadingAtAResetSeesTheRefill(t *testing.T) {
	sc := scenarioNamed(t, "idle-burst-delayed-report")
	sc.Subscriptions = []plan.Subscription{subscription("a", func(s *plan.Subscription) { s.Burst.Remaining, s.Burst.ResetAt = 0, 0 })}
	sc.Agents = sc.Agents[:20]
	res := mustReplay(t, sc, reservedQuantile)
	if res.Admitted != 9 || res.Completed != 9 || res.BurstBlocks != 0 {
		t.Fatalf("admitted %d, completed %d, blocks %d; want 9, 9, 0", res.Admitted, res.Completed, res.BurstBlocks)
	}
}

// TestCoveredCostsNeverBlock sweeps report intervals, costs, burst sizes and
// reset times: when each agent's reservation covers its actual cost and all
// spend is tracked, no agent finds its quota gone.
func TestCoveredCostsNeverBlock(t *testing.T) {
	checked := 0
	for _, interval := range []plan.Minute{1, 30, 120} {
		for _, cost := range []int{5, 10, 15} {
			for _, count := range []int{1, 4, 8, 12, 30} {
				for _, reset := range []plan.Minute{30, 300} {
					agents := make([]agent, count)
					for i := range agents {
						agents[i] = agent{ID: fmt.Sprintf("agent-%d", i), At: plan.Minute(2 * i), Duration: 10, ActualUnits: cost}
					}
					sc := scenario{Name: "grid", Agents: agents, Horizon: 120, ReportInterval: interval,
						History:       []int{cost, cost, cost, cost, cost},
						Subscriptions: []plan.Subscription{subscription("a", func(s *plan.Subscription) { s.Burst.Remaining, s.Burst.ResetAt = 100, reset })}}
					res := mustReplay(t, sc, reservedQuantile)
					if res.BurstBlocks != 0 || res.BudgetBlocks != 0 {
						t.Errorf("interval %d cost %d count %d reset %d: blocks %d and %d", interval, cost, count, reset, res.BurstBlocks, res.BudgetBlocks)
					}
					checked++
				}
			}
		}
	}
	if checked != 90 {
		t.Fatalf("checked %d grids; want 90", checked)
	}
}

func TestKnownIdleDurationAvoidsAnExpiredBudget(t *testing.T) {
	sc := scenarioNamed(t, "idle-across-weekly-reset")
	base, res := mustReplay(t, sc, snapshotEarliest), mustReplay(t, sc, reservedQuantile)
	if base.Selected[0].SubscriptionID != "early" || base.ExpiredBudgetUnits != 200 {
		t.Fatalf("baseline chose %q and expired %d; want early and 200", base.Selected[0].SubscriptionID, base.ExpiredBudgetUnits)
	}
	if res.Selected[0].SubscriptionID != "later" || res.ExpiredBudgetUnits != 190 || res.BurstBlocks != 0 {
		t.Fatalf("reserved chose %q, expired %d, blocks %d; want later, 190, 0", res.Selected[0].SubscriptionID, res.ExpiredBudgetUnits, res.BurstBlocks)
	}
}

func TestIdleCommitmentsHoldRenewedBurstQuota(t *testing.T) {
	sc := scenarioNamed(t, "idle-across-session-reset")
	base, res := mustReplay(t, sc, snapshotEarliest), mustReplay(t, sc, reservedQuantile)
	if got := chosen(base); !slices.Equal(got, []string{"a", "a", "a"}) || base.BurstBlocks != 1 {
		t.Fatalf("baseline: selections %v, blocks %d; want a three times and 1", got, base.BurstBlocks)
	}
	if got := chosen(res); !slices.Equal(got, []string{"a", "a", ""}) || res.Completed != 2 || res.BurstBlocks != 0 {
		t.Fatalf("reserved: selections %v, completed %d, blocks %d; want [a a ], 2, 0", got, res.Completed, res.BurstBlocks)
	}
}

func TestInvalidScenariosAreRefused(t *testing.T) {
	base := scenarioNamed(t, "expensive-tail")
	for name, edit := range map[string]func(*scenario){
		"agent finishing at the horizon": func(sc *scenario) { sc.Agents[0].Duration = sc.Horizon },
		"duplicate agent":                func(sc *scenario) { sc.Agents[1].ID = sc.Agents[0].ID },
		"horizon past a budget window":   func(sc *scenario) { sc.Horizon = budgetLength + 1 },
		"spend on an unknown account": func(sc *scenario) {
			sc.ExternalSpend = []spend{{At: 1, SubscriptionID: "missing", Units: 1}}
		},
	} {
		sc := base
		sc.Agents = slices.Clone(base.Agents)
		edit(&sc)
		if _, err := replay(sc, reservedMean); err == nil {
			t.Errorf("%s: replay accepted it", name)
		}
	}
	if _, err := replay(base, "first-fit"); err == nil {
		t.Error("an unknown policy was accepted")
	}
}

func TestCommandPrintsEveryScenarioUnderEveryPolicy(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var out output
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Scenarios != len(builtinScenarios()) || len(out.Results) != out.Scenarios*len(policies) {
		t.Fatalf("%d scenarios, %d results", out.Scenarios, len(out.Results))
	}
}
