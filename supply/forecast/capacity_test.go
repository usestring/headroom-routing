package forecast

import (
	"math"
	"testing"
)

func TestSimulateSpendsExpiringQuotaFirst(t *testing.T) {
	flat := func(rate float64) func(float64) float64 { return func(h float64) float64 { return rate * h } }
	// Two accounts with half a window each; one resets in 10 h. Demand of
	// 0.05 an hour spends the expiring one first, so its reset refills an
	// empty account and the pool lasts: 0.5 + 1 + 0.5 = 2 windows = 40 h.
	accts := []Account{{Headroom: 0.5, Reset: 100, Length: 168}, {Headroom: 0.5, Reset: 10, Length: 168}}
	o := Simulate(flat(0.05), accts, 72)
	if !o.Exhausted || math.Abs(o.ExhaustedIn-40) > 0.01 {
		t.Errorf("ran out at %.2f (%v), want 40 h", o.ExhaustedIn, o.Exhausted)
	}
	if math.Abs(o.Shortfall-32*0.05) > 1e-9 {
		t.Errorf("shortfall = %.3f, want %.3f", o.Shortfall, 32*0.05)
	}
	if accts[0].Headroom != 0.5 {
		t.Error("Simulate must not change its argument")
	}
	if o := Simulate(flat(0.001), accts, 72); o.Exhausted || !math.IsInf(o.ExhaustedIn, 1) {
		t.Errorf("light demand ran out: %+v", o)
	}
}
