package reserve

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/supply/forecast"
)

// paceClock drives one account's OwnerPace as a caller would.
type paceClock struct {
	o     OwnerPace
	s     Slowdown
	kappa float64
	now   time.Time
	reset time.Time
}

func newPaceClock(kappa float64) *paceClock {
	return &paceClock{s: DefaultPolicy().Slowdown, kappa: kappa, now: t0, reset: t0.Add(4 * time.Hour)}
}

func (c *paceClock) step(d time.Duration, served, u float64) {
	c.now = c.now.Add(d)
	c.o.Spend(served)
	c.o.Read(c.now, u, c.reset, c.kappa, c.s)
}

func (c *paceClock) rate() float64 { return c.o.Rate(c.s, c.now) }

func TestOwnerPaceFromOutsideUse(t *testing.T) {
	c := newPaceClock(0.01)
	c.step(0, 0, 0.20)
	c.step(10*time.Minute, 0, 0.21)
	if r := c.rate(); r > 1e-9 {
		t.Fatalf("one point of rounding is no pace: %v", r)
	}
	c.step(10*time.Minute, 0, 0.32)
	if r := c.rate(); !near(r, 0.11) {
		t.Fatalf("rate %v, want 0.11", r)
	}
	c = newPaceClock(0.01)
	c.step(0, 0, 0.20)
	c.step(15*time.Minute, 10, 0.50)
	if r := c.rate(); !near(r, 0.19) {
		t.Fatalf("owner beside the caller: rate %v, want 0.19", r)
	}
	var none *OwnerPace
	if !math.IsNaN(none.Rate(c.s, t0)) {
		t.Fatal("an account never read has no pace")
	}
}

func TestOwnerPaceHoldsUntilAQuietReading(t *testing.T) {
	c := newPaceClock(0.01)
	c.step(0, 0, 0.20)
	c.step(10*time.Minute, 0, 0.35)
	c.step(40*time.Minute, 0, 0.35)
	if r := c.rate(); !near(r, 0.14) {
		t.Fatalf("inside the quiet period: rate %v, want the active reading's 0.14", r)
	}
	c.step(80*time.Minute, 0, 0.36)
	if r := c.rate(); r > 1e-9 {
		t.Fatalf("a quiet reading past Quiet: rate %v", r)
	}
	c = newPaceClock(0.01)
	c.step(0, 0, 0.20)
	c.step(10*time.Minute, 0, 0.35)
	c.now = c.now.Add(c.s.Quiet + maxWait - time.Minute)
	if r := c.rate(); !near(r, 0.14) {
		t.Fatalf("lapsed before the longest wait: %v", r)
	}
	c.now = c.now.Add(2 * time.Minute)
	if r := c.rate(); !math.IsNaN(r) {
		t.Fatalf("a pace no reading replaced held past the longest wait: %v", r)
	}
}

func TestOwnerPaceIgnoresTheCallersTraffic(t *testing.T) {
	const kappa = 0.002
	c := newPaceClock(kappa)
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
		if r := c.rate(); r > 0.03 {
			t.Fatalf("minute %d: the caller's traffic read as a pace of %.3f", i, r)
		}
	}
	for range 20 {
		exact += kappa*pending + 0.006
		pending = 6
		c.step(time.Minute, 6, math.Round(exact*100)/100)
	}
	if r := c.rate(); r < 0.09 {
		t.Fatalf("owner on top of the caller: rate %.3f", r)
	}
	if n := len(c.o.Samples); n > 70 {
		t.Fatalf("samples older than the window are dropped: %d kept", n)
	}
}

func TestOwnerPaceWrongKappaSlowsButNeverStops(t *testing.T) {
	const kappa = 0.003
	for _, k := range []float64{kappa / 3, math.NaN()} {
		c := newPaceClock(k)
		c.step(0, 0, 0.10)
		for range 30 {
			c.step(time.Minute, 5, c.o.Samples[len(c.o.Samples)-1].Used+kappa*5)
		}
		r := c.rate()
		if math.IsNaN(k) {
			if !math.IsNaN(r) {
				t.Fatalf("no κ: rate %v, want unknown", r)
			}
			continue
		}
		if !near(r, 0.29) {
			t.Fatalf("κ/3: rate %v, want two thirds of the 0.45 drain, less rounding", r)
		}
		if _, s := OwnerScale(c.s, r, 0.13, 20, 0.6, 2, 0.5); s != c.s.MinScale {
			t.Fatalf("scale %v, want the floor %v", s, c.s.MinScale)
		}
	}
}

func TestOwnerPaceWithUncountedServes(t *testing.T) {
	c := newPaceClock(0.01)
	c.step(0, 0, 0.20)
	c.o.Unknown()
	c.step(10*time.Minute, 0, 0.45)
	if r := c.rate(); !math.IsNaN(r) {
		t.Fatalf("a span with uncounted serves: rate %v", r)
	}
	c.step(5*time.Minute, 0, 0.47)
	if r := c.rate(); !math.IsNaN(r) {
		t.Fatalf("the span settling after it: rate %v", r)
	}
	c.step(10*time.Minute, 0, 0.62)
	if r := c.rate(); !near(r, 0.14) {
		t.Fatalf("the idle span after that: rate %v, want 0.14", r)
	}
	before := c.o.Served
	for _, bad := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		c.o.Spend(bad)
	}
	if c.o.Served != before {
		t.Fatalf("counts that are not positive finite numbers: %v", c.o.Served)
	}
}

func TestOwnerPaceAcrossAReset(t *testing.T) {
	c := newPaceClock(0.01)
	c.step(0, 0, 0.80)
	c.reset = c.reset.Add(5 * time.Hour)
	c.step(10*time.Minute, 0, 0.05)
	if r := c.rate(); !near(r, 0.04) {
		t.Fatalf("across a reset: rate %v, want 0.04", r)
	}
	n := len(c.o.Samples)
	c.step(10*time.Second, 0, 0.05)
	if len(c.o.Samples) != n {
		t.Fatal("an unchanged reading within a minute added a sample")
	}
	c.step(-20*time.Second, 0, 0.5)
	if len(c.o.Samples) != n {
		t.Fatal("a reading older than the last added a sample")
	}
	c.step(2*time.Minute, 0, 0)
	c.step(2*time.Minute, 0, 0.06)
	if r := c.rate(); !near(r, 0.05) {
		t.Fatalf("an empty reading between two: rate %v, want 0.05", r)
	}
}

func TestFitOwner(t *testing.T) {
	start := t0.Add(-100 * time.Hour)
	history := func(k, rho float64, busy bool) (long, short []forecast.Reading, served []float64) {
		u, ul := 0.0, 0.0
		reset := start.Add(5 * time.Hour)
		for i := range 100 {
			c, own := 0.0, 0.01*float64(i%3)
			if busy && i%2 == 0 {
				c = float64(10 + i%7)
			}
			use := k*c + own
			u += use
			ul += rho * use
			if i%5 == 4 {
				// The window resets: the hour's use is the new window's.
				u, reset = use, reset.Add(5*time.Hour)
			}
			short = append(short, forecast.Reading{U: u, Reset: reset})
			long = append(long, forecast.Reading{U: ul, Reset: start.Add(200 * time.Hour)})
			served = append(served, c)
		}
		return long, short, served
	}
	for _, c := range []struct{ kappa, rho float64 }{{0.002, 0.1}, {0.004, 0.2}} {
		kappa, rho := FitOwner(history(c.kappa, c.rho, true))
		if math.Abs(kappa-c.kappa) > c.kappa*0.1 || math.Abs(rho-c.rho) > 1e-6 {
			t.Fatalf("κ %v ρ %v, want about %v and %v", kappa, rho, c.kappa, c.rho)
		}
	}
	if kappa, rho := FitOwner(history(0, 0, false)); !math.IsNaN(kappa) || !math.IsNaN(rho) {
		t.Fatalf("an idle account fits neither: κ %v ρ %v", kappa, rho)
	}
	long, short, _ := history(0.002, 0.1, true)
	if kappa, rho := FitOwner(long, short, nil); !math.IsNaN(kappa) || !near(rho, 0.1) {
		t.Fatalf("never served: no κ, ρ from the readings: κ %v ρ %v", kappa, rho)
	}
	if kappa, _ := FitOwner(long, short, make([]float64, 10)); !math.IsNaN(kappa) {
		t.Fatalf("served hours that do not line up with the readings: κ %v", kappa)
	}
	if _, rho := FitOwner(long[:3], short[:3], nil); !math.IsNaN(rho) {
		t.Fatalf("too little short use for ρ: %v", rho)
	}
}
