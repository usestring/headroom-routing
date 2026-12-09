package forecast

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

func sameFloats(t *testing.T, got, want []float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d values %v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if math.IsNaN(want[i]) != math.IsNaN(got[i]) || (!math.IsNaN(want[i]) && math.Abs(got[i]-want[i]) > 1e-9) {
			t.Errorf("hour %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestIncrements(t *testing.T) {
	reset1 := t0.Add(100 * time.Hour)
	reset2 := reset1.Add(168 * time.Hour)
	nan := math.NaN()
	rs := []Reading{
		{U: nan},
		{U: 0.10, Reset: reset1},
		{U: 0.12, Reset: reset1},
		{U: nan},                 // gap
		{U: 0.18, Reset: reset1}, // 0.06 over two hours
		{U: 0, Reset: reset1},    // a glitch: no reset, skipped
		{U: 0.19, Reset: reset1},
		{U: 0.995, Reset: reset1},
		{U: 0.995, Reset: reset1}, // full: says nothing about demand
		{U: 0.04, Reset: reset2},  // reset: 0.04 used since
		{U: 0.01},                 // a fall with no reset time...
		{U: 0.006},                // ...that holds is a reset
	}
	// The glitch hour and the hour after it share the 0.01 from 0.18 to 0.19;
	// the reset's 0.006 is shared the same way.
	sameFloats(t, Increments(rs), []float64{nan, nan, 0.02, 0.03, 0.03, 0.005, 0.005, 0.805, nan, 0.04, 0.003, 0.003})
}

// A gap with a reset inside, or longer than maxSpread, is unknown use: its
// hours are NaN, not the new window's U (or the long gap's increment) spread
// thin, and reading resumes after it.
func TestIncrementsAcrossGaps(t *testing.T) {
	nan := math.NaN()
	r1, r2 := t0.Add(5*time.Hour), t0.Add(10*time.Hour)
	rs := []Reading{
		{U: 0.2, Reset: r1},
		{U: nan}, {U: nan},
		{U: 0.1, Reset: r2}, // reset two hours into the gap
		{U: 0.15, Reset: r2},
		{U: nan}, {U: nan}, {U: nan}, {U: nan}, {U: nan}, {U: nan},
		{U: 0.45, Reset: r2}, // seven hours on: too long to spread
		{U: 0.5, Reset: r2},
		{U: nan},
		{U: 0.6, Reset: r2}, // a short gap is still spread
	}
	sameFloats(t, Increments(rs), []float64{nan, nan, nan, nan, 0.05, nan, nan, nan, nan, nan, nan, nan, 0.05, 0.05, 0.05})
}

func TestLastReset(t *testing.T) {
	r0 := time.Unix(1_800_000_000, 0)
	r1 := r0.Add(7 * 24 * time.Hour)
	at := func(reset time.Time, us ...float64) []Reading {
		rs := make([]Reading, len(us))
		for i, u := range us {
			rs[i] = Reading{U: u, Reset: reset}
		}
		return rs
	}
	cases := []struct {
		name string
		rs   []Reading
		want int
	}{
		{"none", at(r0, 0.1, 0.2, 0.3), -1},
		{"empty", nil, -1},
		// A redeemed one-off reset: U falls and holds, the reset stays put.
		{"held fall", at(r0, 0.5, 1, 0, 0.02, 0.04), 2},
		// One low reading that does not hold is a bad poll, not a reset.
		{"one-off dip", at(r0, 0.5, 0, 0.6, 0.7), -1},
		{"reset carried", append(at(r0, 0.5, 0.9), at(r1, 0.01, 0.03)...), 2},
		{"last of several", append(at(r0, 0.5, 0, 0, 0.4), at(r1, 0.01)...), 4},
	}
	for _, c := range cases {
		if got := LastReset(c.rs); got != c.want {
			t.Errorf("%s: LastReset = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestOwnerUsage(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 5))
	n := 200
	use, served := make([]float64, n), make([]float64, n)
	for i := range use {
		owner := 0.002 + rng.Float64()*0.002
		if i%3 == 0 {
			served[i] = float64(rng.IntN(50))
		}
		use[i] = owner + 0.0004*served[i]
	}
	owner, kappa, ok := OwnerUsage(use, served)
	if !ok || math.Abs(kappa-0.0004) > 0.00005 {
		t.Fatalf("kappa = %v, %v; want 0.0004", kappa, ok)
	}
	for i := range owner {
		if owner[i] < 0 || owner[i] > 0.0045 {
			t.Fatalf("hour %d: owner use %.4f outside the owner's 0.002-0.004", i, owner[i])
		}
	}

	// Never served: all of it is the owner's.
	owner, kappa, ok = OwnerUsage([]float64{0.01, 0.02}, []float64{0, 0})
	if !ok || kappa != 0 || owner[1] != 0.02 {
		t.Errorf("unserved account: %v, %v, %v", owner, kappa, ok)
	}
	// Too little traffic to fit: the served hours are dropped.
	owner, kappa, ok = OwnerUsage([]float64{0.01, 0.05, 0.02}, []float64{0, 10, 0})
	if !ok || !math.IsNaN(kappa) || !math.IsNaN(owner[1]) || owner[2] != 0.02 {
		t.Errorf("sparse traffic: %v, %v, %v", owner, kappa, ok)
	}
	// Every hour served, too few to fit: nothing is left.
	if owner, kappa, ok = OwnerUsage([]float64{0.01, 0.05}, []float64{3, 10}); ok || owner != nil || !math.IsNaN(kappa) {
		t.Errorf("all hours served, too few: %v, %v, %v", owner, kappa, ok)
	}
}

func TestSplitTrusted(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 7))
	n := 48
	use, served := make([]float64, n), make([]float64, n)
	for i := range use {
		served[i] = float64(100 + rng.IntN(2000))
		use[i] = 0.003 + 1e-5*served[i] + rng.Float64()*0.002
	}
	if !SplitTrusted(use, served) {
		t.Error("a positive cost per unit well above the noise must be trusted")
	}
	if !SplitTrusted([]float64{0.01, 0.02}, []float64{0, 0}) {
		t.Error("an account the supplier never served needs no split")
	}
	// Busier hours used less: OwnerUsage clamps the cost to 0.
	flipped := make([]float64, n)
	for i := range flipped {
		flipped[i] = 0.05 - 1e-5*served[i]
	}
	if SplitTrusted(flipped, served) {
		t.Error("a slope below zero must not be trusted")
	}
	// Use that does not follow the traffic: no clear cost.
	noise := make([]float64, n)
	for i := range noise {
		noise[i] = rng.Float64() * 0.04
	}
	if SplitTrusted(noise, served) {
		t.Error("use unrelated to the traffic must not be trusted")
	}
	if SplitTrusted(use[:minOwnerHours-1], served[:minOwnerHours-1]) {
		t.Error("too few hours with traffic must not be trusted")
	}
}

func TestWithoutCaps(t *testing.T) {
	reset := time.Unix(1_800_000_000, 0)
	rs := []Reading{{U: 0.2, Reset: reset}, {U: 1, Reset: reset}, {U: 0.996, Reset: reset}, {U: 0.99, Reset: reset}, {U: math.NaN()}}
	got := WithoutCaps(rs)
	for i, want := range []float64{0.2, math.NaN(), math.NaN(), 0.99, math.NaN()} {
		if math.IsNaN(want) != math.IsNaN(got[i].U) || !math.IsNaN(want) && got[i].U != want {
			t.Errorf("hour %d: got %v, want %v", i, got[i].U, want)
		}
		if !rs[i].Reset.Equal(got[i].Reset) {
			t.Errorf("hour %d: reset changed", i)
		}
	}
	if rs[1].U != 1 {
		t.Error("WithoutCaps must not change its input")
	}
}

func TestSpanUse(t *testing.T) {
	nan := math.NaN()
	got := SpanUse([]float64{1, 2, 3, nan, 4, 5, 6, 7}, 2)
	want := []float64{3, 5, 9, 11, 13}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if SpanUse([]float64{1, nan, 1}, 2) != nil || SpanUse([]float64{1}, 0) != nil {
		t.Fatal("no full run: want none")
	}
	// Unobserved hours break a run: they are unknown, not zero.
	gap := make([]float64, 10)
	gap[5] = nan
	if runs := spanRuns(gap, 5); len(runs) != 1 || runs[0].at != 0 {
		t.Fatalf("runs of 5 across a gap: %v, want one from hour 0", runs)
	}
}

func TestOwnerSplitNeedsPairedHours(t *testing.T) {
	use := []float64{0.01, 0.02, 0.03}
	for _, served := range [][]float64{nil, {1, 2}, {1, 2, 3, 4}} {
		if owner, kappa, ok := OwnerUsage(use, served); ok || owner != nil || !math.IsNaN(kappa) {
			t.Fatalf("%d served hours for %d used: %v %v %v", len(served), len(use), owner, kappa, ok)
		}
		if SplitTrusted(use, served) {
			t.Fatalf("%d served hours for %d used: trusted", len(served), len(use))
		}
	}
	if _, _, ok := OwnerUsage(use, []float64{0, 0, 0}); !ok {
		t.Fatal("paired hours never served are all the owner's")
	}
}
