package forecast

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// Five cost classes, in an arbitrary currency. truth is what one
// account-window of each is worth in the generated histories.
var valueTruth = []float64{40, 25, 60, 80, 30}

// costHistory is hours of one account whose window fills by what it is
// served: cost(hour) by class at the true values, times plan (2 is a plan
// half the size), plus owner per hour.
func costHistory(n int, truth []float64, plan, owner float64, cost func(hour int) []float64) []CostHour {
	reset := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	hours := make([]CostHour, n)
	u := 0.0
	for i := range hours {
		c := cost(i)
		for f, v := range c {
			u += plan * v / truth[f]
		}
		u += owner
		hours[i] = CostHour{U: u, Reset: reset, Cost: c, Known: true}
	}
	return hours
}

// mixed serves each hour a different mix of the first three classes.
func mixed(seed uint64, scale float64) func(int) []float64 {
	rng := rand.New(rand.NewPCG(seed, 1))
	return func(int) []float64 {
		c := make([]float64, len(valueTruth))
		c[0], c[1], c[2] = scale*rng.Float64()*0.4, scale*rng.Float64()*0.25, scale*rng.Float64()*0.3
		return c
	}
}

func within(got, want, tol float64) bool { return math.Abs(got-want) <= tol*want }

// A history made at known values gives them back, per class, with an owner
// using one account directly throughout; an account on a plan less than half
// the size is left out rather than pulling the values down.
func TestFitWindowValueRecoversKnownValues(t *testing.T) {
	prior := []float64{25, 33, 30, 80, 30}
	var blocks []CostBlock
	for i, acct := range []struct {
		name        string
		plan, owner float64
	}{{"a", 1, 0}, {"b", 1, 0.002}, {"c", 1, 0}, {"small", 2.3, 0}} {
		bs, _ := CostBlocks(acct.name, costHistory(60, valueTruth, acct.plan, acct.owner, mixed(uint64(i+1), 1)), 1)
		blocks = append(blocks, bs...)
	}
	fit := FitWindowValue(blocks, prior, 400, 1)
	if len(fit.Left) != 1 || fit.Left[0] != "small" {
		t.Fatalf("left out %v, want the smaller plan only", fit.Left)
	}
	if len(fit.Accounts) != 3 || !within(fit.Ratios["small"], 2.3, 0.05) {
		t.Fatalf("accounts %v, ratios %v", fit.Accounts, fit.Ratios)
	}
	for f := range 3 {
		if !within(fit.Value[f], valueTruth[f], 0.01) {
			t.Errorf("class %d = %.2f, want %.2f", f, fit.Value[f], valueTruth[f])
		}
		if !(fit.Lo[f] <= fit.Value[f]*1.001 && fit.Hi[f] >= fit.Value[f]*0.999) {
			t.Errorf("class %d bounds [%.2f, %.2f] do not hold %.2f", f, fit.Lo[f], fit.Hi[f], fit.Value[f])
		}
		if !(fit.Evidence[f] > 0.1) {
			t.Errorf("class %d evidence = %.3f", f, fit.Evidence[f])
		}
	}
	// Classes nothing was served of have no value.
	if !math.IsNaN(fit.Value[3]) || !math.IsNaN(fit.Value[4]) || fit.Evidence[3] != 0 {
		t.Errorf("unserved classes fitted: %v", fit.Value)
	}
	if !within(fit.Pooled, fit.Cost/fit.Rise, 1e-12) || fit.Blocks == 0 {
		t.Errorf("pooled %v, cost %v, rise %v, blocks %d", fit.Pooled, fit.Cost, fit.Rise, fit.Blocks)
	}
	// The same blocks in another order give the same fit, bounds included.
	rev := make([]CostBlock, len(blocks))
	for i, b := range blocks {
		rev[len(blocks)-1-i] = b
	}
	again := FitWindowValue(rev, prior, 400, 1)
	for f := range fit.Value {
		same := func(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) || within(a, b, 1e-9) }
		if !same(fit.Value[f], again.Value[f]) || !same(fit.Lo[f], again.Lo[f]) || !same(fit.Hi[f], again.Hi[f]) {
			t.Errorf("class %d differs by block order: %v %v %v vs %v %v %v", f, fit.Value[f], fit.Lo[f], fit.Hi[f], again.Value[f], again.Lo[f], again.Hi[f])
		}
	}
}

// A class with too little cost to fit is taken at its prior, and does not
// bend the classes that are fitted.
func TestFitWindowValueTakesAThinClassAtItsPrior(t *testing.T) {
	prior := []float64{25, 33, valueTruth[2], valueTruth[3], valueTruth[4]}
	var blocks []CostBlock
	for i, name := range []string{"a", "b"} {
		cost := mixed(uint64(i+7), 1)
		bs, _ := CostBlocks(name, costHistory(60, valueTruth, 1, 0, func(h int) []float64 {
			c := cost(h)
			c[2] = 0.015 // 0.03 account-windows in all
			return c
		}), 1)
		blocks = append(blocks, bs...)
	}
	fit := FitWindowValue(blocks, prior, 0, 1)
	if !math.IsNaN(fit.Value[2]) {
		t.Fatalf("class 2 fitted on 0.03 account-windows: %.2f", fit.Value[2])
	}
	if !within(fit.Value[0], valueTruth[0], 0.01) || !within(fit.Value[1], valueTruth[1], 0.01) {
		t.Fatalf("class 0 %.2f, class 1 %.2f, want %v and %v", fit.Value[0], fit.Value[1], valueTruth[0], valueTruth[1])
	}
}

// Cost in a class with no prior value, or past the end of the prior, is left
// out of the fit but counted in the totals; a shorter Cost slice is zeros.
func TestFitWindowValueClassesWithoutAPrior(t *testing.T) {
	prior := []float64{25, 33, 30, 0}
	var blocks []CostBlock
	for i, name := range []string{"a", "b", "c"} {
		cost := mixed(uint64(i+1), 1)
		hs := costHistory(60, valueTruth, 1, 0, func(h int) []float64 {
			c := slices.Clone(cost(h)[:3])
			if h == 1 {
				return c[:1] // served only class 0
			}
			return c
		})
		for k := range hs {
			if k != 1 {
				// Served at no cost to the window: never fitted, still counted.
				hs[k].Cost = append(hs[k].Cost, 0.5, 0, 0.7)
			}
		}
		bs, _ := CostBlocks(name, hs, 1)
		blocks = append(blocks, bs...)
	}
	fit := FitWindowValue(blocks, prior, 0, 1)
	if len(fit.Value) != 4 || len(fit.Evidence) != 4 || !math.IsNaN(fit.Value[3]) || fit.Evidence[3] != 0 {
		t.Fatalf("values %v, evidence %v: want one per class of the prior, none for class 3", fit.Value, fit.Evidence)
	}
	for f := range 3 {
		if !within(fit.Value[f], valueTruth[f], 0.01) {
			t.Errorf("class %d = %.2f, want %.2f", f, fit.Value[f], valueTruth[f])
		}
	}
	var served float64
	for _, b := range blocks {
		for _, x := range b.Cost {
			served += x
		}
	}
	if !within(fit.Cost, served, 1e-12) {
		t.Errorf("cost %v, want every class's %v", fit.Cost, served)
	}
	if empty := FitWindowValue(nil, prior, 10, 1); len(empty.Value) != len(prior) || !math.IsNaN(empty.Value[0]) || !math.IsNaN(empty.Pooled) {
		t.Errorf("no blocks: %+v", empty)
	}
}

// Hours where the rise is not all use are cut out: each would otherwise put a
// false rise (or none) against the cost served in it.
func TestCostBlocksLeaveOutResetsCapsAndRestarts(t *testing.T) {
	accounts := []string{"a", "b", "c"}
	base := func(i int) []CostHour { return costHistory(40, valueTruth, 1, 0, mixed(uint64(i+3), 1.5)) }
	var clean []CostBlock
	for i, id := range accounts {
		bs, skips := CostBlocks(id, base(i), 1)
		if len(bs) != 39 || skips != (CostSkips{}) {
			t.Fatalf("clean history: %d blocks, skips %+v", len(bs), skips)
		}
		clean = append(clean, bs...)
	}
	want := FitWindowValue(clean, valueTruth, 0, 1)
	if !within(want.Value[0], valueTruth[0], 0.01) {
		t.Fatalf("clean fit: %v", want.Value)
	}

	spoil := func(i int) []CostHour {
		hs := base(i)
		// A window reset: utilization starts again and the reset time moves on.
		for i := 10; i < len(hs); i++ {
			hs[i].U -= hs[9].U
			hs[i].Reset = hs[i].Reset.Add(7 * 24 * time.Hour)
		}
		// A redeemed one-off reset: utilization falls, the reset time stays.
		for i := 20; i < len(hs); i++ {
			hs[i].U -= 0.1
		}
		// A capped reading: the hours served into it show no rise.
		hs[25].U, hs[26].U = 1, 1
		// A replica started: its hour's cost is short, so the rise looks dear.
		hs[30].Restart = true
		hs[30].Cost = nil
		// An hour with no reading, and one whose cost is not split by class.
		hs[33].U = math.NaN()
		hs[36].Known = false
		hs[36].Cost = nil
		return hs
	}
	var cut, all []CostBlock
	for i, id := range accounts {
		hs := spoil(i)
		bs, skips := CostBlocks(id, hs, 1)
		// The step down out of the cap counts as a fall.
		if skips != (CostSkips{Unread: 3, Reset: 1, Fell: 2, Capped: 2, Restart: 1}) {
			t.Fatalf("skips = %+v", skips)
		}
		cut = append(cut, bs...)
		// The same hours with nothing marking them.
		for i := range hs {
			hs[i].Reset, hs[i].Restart, hs[i].Known = time.Time{}, false, true
			if hs[i].U >= Full {
				hs[i].U = 0.99
			}
			if math.IsNaN(hs[i].U) {
				hs[i].U = hs[i-1].U
			}
		}
		for j := 1; j < len(hs); j++ {
			all = append(all, CostBlock{Account: id, Hours: 1, Cost: hs[j].Cost, Rise: hs[j].U - hs[j-1].U})
		}
	}
	got := FitWindowValue(cut, valueTruth, 0, 1)
	for f := range 3 {
		if !within(got.Value[f], want.Value[f], 0.01) {
			t.Errorf("class %d = %.2f with the spoiled hours cut out, want %.2f", f, got.Value[f], want.Value[f])
		}
	}
	// Left in, they move the fit: the exclusions are doing the work.
	if bad := FitWindowValue(all, valueTruth, 0, 1); within(bad.Value[0], valueTruth[0], 0.05) && within(bad.Value[1], valueTruth[1], 0.05) && within(bad.Value[2], valueTruth[2], 0.05) {
		t.Fatalf("fit unmoved with the spoiled hours left in: %v", bad.Value)
	}
}

// Blocks are up to span hours, and a run's last block takes up a remainder
// under half a span.
func TestCostBlocksSpan(t *testing.T) {
	hs := costHistory(11, valueTruth, 1, 0, mixed(1, 1))
	lengths := func(bs []CostBlock) (out []float64) {
		for _, b := range bs {
			out = append(out, b.Hours)
		}
		return out
	}
	for _, c := range []struct {
		hours, span int
		want        []float64
	}{{11, 4, []float64{4, 4, 2}}, {10, 4, []float64{4, 5}}, {11, 0, []float64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1}}} {
		bs, _ := CostBlocks("a", hs[:c.hours], c.span)
		got := lengths(bs)
		if len(got) != len(c.want) {
			t.Errorf("%d hours by %d: blocks %v, want %v", c.hours, c.span, got, c.want)
			continue
		}
		rise, cost := 0.0, 0.0
		for i, b := range bs {
			if got[i] != c.want[i] {
				t.Errorf("%d hours by %d: blocks %v, want %v", c.hours, c.span, got, c.want)
				break
			}
			rise += b.Rise
			cost += b.Cost[0]
		}
		var wantCost float64
		for _, h := range hs[1:c.hours] {
			wantCost += h.Cost[0]
		}
		if !within(rise, hs[c.hours-1].U-hs[0].U, 1e-9) || !within(cost, wantCost, 1e-9) {
			t.Errorf("%d hours by %d: rise %v cost %v, want %v and %v", c.hours, c.span, rise, cost, hs[c.hours-1].U-hs[0].U, wantCost)
		}
	}
}
