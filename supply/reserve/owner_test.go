package reserve

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// clock builds short-window samples as a caller's ledger would.
type clock struct {
	samples []Sample
	now     time.Time
	reset   time.Time
	served  float64
	gaps    int
}

func newClock() *clock { return &clock{now: t0, reset: t0.Add(4 * time.Hour)} }

func (c *clock) step(d time.Duration, served, u float64) {
	c.now = c.now.Add(d)
	c.served += served
	c.samples = append(c.samples, Sample{At: c.now, Used: u, ResetsAt: c.reset, Served: c.served, Gaps: c.gaps})
}

// pace is the owner's rate over the last hour, less a reading's rounding.
func (c *clock) pace(kappa float64) float64 {
	return max(OutsideUse(c.samples, c.now.Add(-time.Hour), kappa)-0.01, 0)
}

func TestOutsideUse(t *testing.T) {
	if !math.IsNaN(OutsideUse(nil, t0, 0.01)) {
		t.Fatal("no samples")
	}
	c := newClock()
	c.step(0, 0, 0.20)
	if !math.IsNaN(OutsideUse(c.samples, t0.Add(-time.Hour), 0.01)) {
		t.Fatal("one sample tells no span")
	}
	c.step(10*time.Minute, 0, 0.21)
	if r := c.pace(0.01); r > 1e-9 {
		t.Fatalf("one point of rounding is no pace: %v", r)
	}
	c.step(10*time.Minute, 0, 0.32)
	if r := c.pace(0.01); !near(r, 0.11) {
		t.Fatalf("pace %v, want 0.11", r)
	}

	c = newClock()
	c.step(0, 0, 0.20)
	c.step(15*time.Minute, 10, 0.50)
	if r := c.pace(0.01); !near(r, 0.19) {
		t.Fatalf("owner beside the caller: pace %v, want 0.19", r)
	}
	if r := c.pace(math.NaN()); !math.IsNaN(r) {
		t.Fatalf("no κ: a span the caller served says nothing: %v", r)
	}
	old := OutsideUse(c.samples, c.now, 0.01)
	if !math.IsNaN(old) {
		t.Fatalf("spans ending before from are not read: %v", old)
	}

	c = newClock()
	c.step(0, 0, 0.20)
	c.step(7*time.Hour, 0, 0.60)
	if r := OutsideUse(c.samples, t0, 0.01); !math.IsNaN(r) {
		t.Fatalf("a pair further apart than maxPair: %v", r)
	}
}

func TestOutsideUseWithUncountedServes(t *testing.T) {
	c := newClock()
	c.step(0, 0, 0.20)
	c.gaps++
	c.step(10*time.Minute, 0, 0.45)
	if r := c.pace(0.01); !math.IsNaN(r) {
		t.Fatalf("a span with uncounted serves: %v", r)
	}
	c.step(5*time.Minute, 0, 0.47)
	if r := c.pace(0.01); !math.IsNaN(r) {
		t.Fatalf("the span settling after it: %v", r)
	}
	c.step(10*time.Minute, 0, 0.62)
	if r := c.pace(0.01); !near(r, 0.14) {
		t.Fatalf("the idle span after that: %v, want 0.14", r)
	}
}

func TestOutsideUseAcrossAReset(t *testing.T) {
	c := newClock()
	c.step(0, 0, 0.80)
	c.reset = c.reset.Add(5 * time.Hour)
	c.step(10*time.Minute, 0, 0.05)
	if r := c.pace(0.01); !near(r, 0.04) {
		t.Fatalf("across a reset: %v, want 0.04", r)
	}
	c.step(2*time.Minute, 0, 0)
	c.step(2*time.Minute, 0, 0.06)
	if r := c.pace(0.01); !near(r, 0.05) {
		t.Fatalf("an empty reading between two: %v, want 0.05", r)
	}
	c.step(2*time.Minute, 0, 0)
	c.step(2*time.Minute, 0, 0.01)
	if r := c.pace(0.01); !near(r, 0.06) {
		t.Fatalf("a fall the next reading holds is a reset: %v, want 0.06", r)
	}
}

// The caller's own traffic, rounded and arriving a reading late, never reads
// as an owner's pace; an owner on top of it does.
func TestOutsideUseIgnoresTheCallersTraffic(t *testing.T) {
	const kappa = 0.002
	c := newClock()
	rng := rand.New(rand.NewPCG(1, 2))
	exact, pending := 0.10, 0.0
	c.step(0, 0, exact)
	for i := range 6 * 60 {
		served := 4 + 8*rng.Float64()
		exact += kappa * pending
		pending = served
		if exact >= 0.9 {
			exact, c.reset = 0.02, c.reset.Add(5*time.Hour)
		}
		c.step(time.Minute, served, math.Round(exact*100)/100)
		if r := c.pace(kappa); r > 0.03 {
			t.Fatalf("minute %d: the caller's traffic read as a pace of %.3f", i, r)
		}
	}
	for range 20 {
		exact += kappa*pending + 0.006
		pending = 6
		c.step(time.Minute, 6, math.Round(exact*100)/100)
	}
	if r := c.pace(kappa); r < 0.09 {
		t.Fatalf("owner on top of the caller: pace %.3f", r)
	}
}

func TestOwnerScale(t *testing.T) {
	s := DefaultPolicy().Slowdown
	if need, sc := OwnerScale(s, 0.005, 0.13, 24, 0.8, math.NaN(), math.NaN()); sc < 0.99 || !near(need, 0.005*0.13*5) {
		t.Fatalf("a light pace: need %v scale %v", need, sc)
	}
	if need, sc := OwnerScale(s, 0.10, 0.13, 24, 0.1, math.NaN(), math.NaN()); !near(need, 0.065) || !near(sc, 0.35) {
		t.Fatalf("a heavy pace: need %v scale %v", need, sc)
	}
	if need, _ := OwnerScale(s, 0.10, 0.13, 2, 0.5, math.NaN(), math.NaN()); !near(need, 0.026) {
		t.Fatalf("two hours to the reset: need %v", need)
	}
	if _, sc := OwnerScale(s, 0.10, 0.13, 24, 0.8, 2, 0.4); !near(sc, 0.5) {
		t.Fatalf("short room: scale %v, want 0.5", sc)
	}
	if _, sc := OwnerScale(s, 1, 0.13, 24, 0.1, math.NaN(), math.NaN()); sc != s.MinScale {
		t.Fatalf("scale %v, want the floor", sc)
	}
	if need, sc := OwnerScale(s, math.NaN(), 0.13, 24, 0.4, 2, 0.4); sc != 1 || !math.IsNaN(need) {
		t.Fatalf("unknown pace: need %v scale %v", need, sc)
	}
	if need, sc := OwnerScale(s, 0.10, math.NaN(), 24, 0.4, math.NaN(), math.NaN()); sc != 1 || !math.IsNaN(need) {
		t.Fatalf("no ρ, no short room: need %v scale %v", need, sc)
	}
	if _, sc := OwnerScale(s, 0, 0.13, 24, 0, math.NaN(), math.NaN()); sc != 1 {
		t.Fatalf("no pace and no room: scale %v", sc)
	}
}

func TestLongPerShort(t *testing.T) {
	nan := math.NaN()
	for _, c := range []struct {
		name        string
		long, short []float64
		rho         float64
		ok          bool
	}{
		{"one full short window", []float64{0.05, 0.05, 0.03}, []float64{0.5, 0.3, 0.2}, 0.13, true},
		{"unread hours are left out", []float64{0.05, nan, 0.08, 0.02}, []float64{0.6, 0.5, nan, 0.4}, 0.07, true},
		{"too little short use", []float64{0.05, 0.05}, []float64{0.5, 0.4}, nan, false},
		{"no long use", []float64{0, 0}, []float64{0.6, 0.6}, nan, false},
		{"unequal lengths", []float64{0.1}, []float64{1, 5}, 0.1, true},
	} {
		rho, ok := LongPerShort(c.long, c.short)
		if ok != c.ok || ok && !near(rho, c.rho) || !ok && !math.IsNaN(rho) {
			t.Fatalf("%s: %v %v", c.name, rho, ok)
		}
	}
}
