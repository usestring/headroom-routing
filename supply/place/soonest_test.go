package place

import (
	"fmt"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// weekly is a candidate whose long window resets in resetIn (zero: not
// started) with ul of it used, and whose short window is nearly empty.
func weekly(id string, ul float64, resetIn time.Duration, now time.Time) Candidate {
	long := quota.Window{Name: "long", Kind: quota.Budget, Used: ul, Length: longLen, ObservedAt: now}
	if resetIn > 0 {
		long.ResetsAt = now.Add(resetIn)
	}
	return Candidate{ID: id, Class: "c", Weight: 1, Windows: []quota.Window{
		seenWin("short", quota.Burst, 0.01, 4*time.Hour, shortLen, now), long,
	}}
}

// placements routes n new sessions and counts where they went.
func placements(p *Placer, now time.Time, n int, cands []Candidate) map[string]int {
	got := map[string]int{}
	for i := range n {
		id, _ := route(p, now, fmt.Sprint("s", i), cands)
		got[id]++
		now = now.Add(time.Second)
	}
	return got
}

func TestSoonestResetOffDrawsAcrossTier(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{weekly("a", 0.1, 24*time.Hour, t0), weekly("b", 0.1, 48*time.Hour, t0),
		weekly("c", 0.1, 120*time.Hour, t0), weekly("d", 0.1, 0, t0)}
	got := placements(p, t0, 40, cands)
	for _, id := range []string{"a", "b", "c", "d"} {
		if got[id] == 0 {
			t.Errorf("SoonestReset 0 placed nothing on %s: %v", id, got)
		}
	}
}

func TestSoonestResetDrawsAmongFirstN(t *testing.T) {
	p := testPlacer(1, Params{SoonestReset: 2})
	// Listed out of order: the order is the reset's, not the caller's.
	cands := []Candidate{weekly("c", 0.1, 120*time.Hour, t0), weekly("d", 0.1, 0, t0),
		weekly("b", 0.1, 48*time.Hour, t0), weekly("a", 0.1, 24*time.Hour, t0)}
	got := placements(p, t0, 10, cands)
	if got["c"]+got["d"] > 0 || got["a"] == 0 || got["b"] == 0 {
		t.Errorf("want every session on a and b, the two resetting soonest: %v", got)
	}
}

func TestSoonestResetSkipsGroupAtPace(t *testing.T) {
	p := testPlacer(1, Params{SoonestReset: 2})
	// a and b are placeable but on their pace: little left to their targets
	// and a bound session's burn already above the rate that spends it.
	at := func(id string, resetIn time.Duration) Candidate {
		c := weekly(id, 0.885, resetIn, t0)
		c.Targets = map[string]float64{"long": 0.9}
		return c
	}
	cands := []Candidate{at("a", 24*time.Hour), at("b", 30*time.Hour),
		weekly("c", 0.1, 48*time.Hour, t0), weekly("d", 0.1, 60*time.Hour, t0), weekly("e", 0.1, 0, t0)}
	for _, id := range []string{"a", "b"} {
		route(p, t0, "busy-"+id, []Candidate{cands[map[string]int{"a": 0, "b": 1}[id]]})
	}
	for _, c := range cands[:2] {
		rd := readWindows(&c, t0)
		if pace := paceOf(rd, p.accounts[c.ID].capacityOf, t0, 1); pace-p.committed(p.accounts[c.ID], t0) > 0 {
			t.Fatalf("%s has spare pace %.2f: the test needs it on pace", c.ID, pace)
		}
	}
	got := placements(p, t0.Add(time.Second), 10, cands)
	if got["a"]+got["b"]+got["e"] > 0 || got["c"] == 0 || got["d"] == 0 {
		t.Errorf("want every session on c and d, the next two: %v", got)
	}
}

func TestSoonestResetFiltersForRoomFirst(t *testing.T) {
	p := testPlacer(1, Params{SoonestReset: 2})
	full := weekly("a", 0.97, 24*time.Hour, t0) // over its target: not placeable
	full.Targets = map[string]float64{"long": 0.9}
	cands := []Candidate{full, weekly("b", 0.1, 48*time.Hour, t0), weekly("c", 0.1, 72*time.Hour, t0),
		weekly("d", 0.1, 96*time.Hour, t0)}
	got := placements(p, t0, 10, cands)
	if got["a"]+got["d"] > 0 || got["b"] == 0 || got["c"] == 0 {
		t.Errorf("want every session on b and c, the two placeable accounts resetting soonest: %v", got)
	}
}

func TestSoonestResetRollsAPassedReset(t *testing.T) {
	p := testPlacer(1, Params{SoonestReset: 1})
	// a's reading predates its reset: it has started its next week, so it
	// resets last of the started windows.
	a := weekly("a", 0.5, 24*time.Hour, t0)
	now := t0.Add(25 * time.Hour)
	cands := []Candidate{a, weekly("b", 0.1, 48*time.Hour, now), weekly("c", 0.1, 0, now)}
	cands[0].Windows[0] = seenWin("short", quota.Burst, 0.01, 4*time.Hour, shortLen, now)
	got := placements(p, now, 5, cands)
	if got["b"] != 5 {
		t.Errorf("want every session on b: %v", got)
	}
}

func TestBudgetReset(t *testing.T) {
	c := weekly("a", 0.1, 0, t0)
	if r := budgetReset(&c, t0); !r.IsZero() {
		t.Errorf("unstarted window: reset %v, want zero", r)
	}
	c = weekly("a", 0.1, time.Hour, t0)
	if r := budgetReset(&c, t0.Add(2*time.Hour)); !r.Equal(t0.Add(time.Hour + longLen)) {
		t.Errorf("passed reset rolls a period: %v", r)
	}
	c.Windows = c.Windows[:1]
	if r := budgetReset(&c, t0); !r.IsZero() {
		t.Errorf("no budget window: reset %v, want zero", r)
	}
}
