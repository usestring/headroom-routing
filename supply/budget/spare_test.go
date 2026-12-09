package budget

import (
	"math"
	"slices"
	"testing"
	"time"
)

// calibration is a made-up demand calibration: the ratio dips past the
// second horizon, as demand that is autocorrelated over a few hours does,
// while ratio times hours keeps rising.
var calibration = Calibration{
	Quantiles: []float64{0.5, 0.75, 0.9},
	Hours:     []float64{4, 8, 16, 32},
	Ratios: [][]float64{
		{1.0, 1.2, 1.0, 0.8},
		{1.4, 1.5, 1.8, 1.2},
		{2.0, 2.4, 2.6, 1.6},
	},
}

func spareAt(tau float64) Spare {
	return Spare{Horizon: 48 * time.Hour, Tau: tau, RateFloor: 0.002, Open: 0.03, Close: 0.01, Calibration: calibration}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func hours(h float64) time.Duration { return time.Duration(h * float64(time.Hour)) }

// Demand over h hours is the calibrated ratio times h at the calibrated
// horizons, interpolated between them in h and in the quantile, and never
// falls as h grows, though the ratio itself falls past 16h.
func TestDemandHours(t *testing.T) {
	for _, c := range []struct{ tau, h, want float64 }{
		{0.75, 8, 1.5 * 8},
		{0.75, 2, 1.4 * 2},
		{0.75, 24, 1.8*16 + (1.2*32-1.8*16)/2},
		{0.75, 40, 1.2 * 40},
		{0.5, 16, 1.0 * 16},
		{0.9, 32, 1.6 * 32},
		{0.6, 8, 1.2*8 + (1.5-1.2)*8*0.4},
		{0.95, 4, 2.0 * 4}, // clamped to 0.9
		{0.1, 4, 1.0 * 4},  // clamped to 0.5
	} {
		if got := calibration.demandHours(c.tau, c.h); !near(got, c.want) {
			t.Errorf("demandHours(%v, %v) = %v, want %v", c.tau, c.h, got, c.want)
		}
	}
	for _, tau := range calibration.Quantiles {
		last := 0.0
		for h := 0.5; h <= 72; h += 0.5 {
			d := calibration.demandHours(tau, h)
			if d < last {
				t.Fatalf("tau %v: demand falls from %v to %v at %vh", tau, last, d, h)
			}
			last = d
		}
	}
	if got := (Calibration{}).demandHours(0.75, 7); got != 7 {
		t.Errorf("an empty calibration's demand over 7h = %v, want 7", got)
	}
	one := Calibration{Quantiles: []float64{0.8}, Hours: []float64{10}, Ratios: [][]float64{{2}}}
	if got := one.demandHours(0.5, 5); got != 10 {
		t.Errorf("one quantile and horizon: demand over 5h = %v, want 10", got)
	}
}

// The spare is the most the lots up to some reset hold beyond demand by
// then: a near lot can bind, or a later one once supply outgrows demand.
func TestExpiringSpare(t *testing.T) {
	lots := []Lot{{Account: "b", ResetsIn: 40 * time.Hour, Room: 0.1}, {Account: "a", ResetsIn: 20 * time.Hour, Room: 0.29}}
	s := spareAt(0.75)
	d20, d40 := calibration.demandHours(0.75, 20), calibration.demandHours(0.75, 40)
	spare, binding := ExpiringSpare(lots, 0.008, s)
	if !near(spare, 0.29-0.008*d20) || binding != 20*time.Hour {
		t.Fatalf("near lot binds: %v at %v", spare, binding)
	}
	spare, binding = ExpiringSpare(lots, 0.003, s)
	if !near(spare, 0.39-0.003*d40) || binding != 40*time.Hour {
		t.Fatalf("later lot binds: %v at %v", spare, binding)
	}
	if spare, binding := ExpiringSpare(lots, 1, s); spare != 0 || binding != 0 {
		t.Fatalf("demand above supply: %v at %v", spare, binding)
	}
	if spare, _ := ExpiringSpare(lots, 0, s); !near(spare, 0.39-s.RateFloor*d40) {
		t.Fatalf("an idle pool is taken at the rate floor: %v", spare)
	}
	if lots[0].Account != "b" {
		t.Fatal("ExpiringSpare reordered the caller's lots")
	}
	out := append(slices.Clone(lots), Lot{ResetsIn: 49 * time.Hour, Room: 1}, Lot{ResetsIn: -time.Minute, Room: 1}, Lot{ResetsIn: 0, Room: 1})
	if spare, binding := ExpiringSpare(out, 0.008, s); !near(spare, 0.29-0.008*d20) || binding != 20*time.Hour {
		t.Fatalf("a lot past the horizon or already reset counted: %v at %v", spare, binding)
	}
	s.Horizon = 0
	if spare, binding := ExpiringSpare(out, 0.008, s); !near(spare, 1.39-0.008*calibration.demandHours(0.75, 49)) || binding != 49*time.Hour {
		t.Fatalf("no horizon leaves out only lots already reset: %v at %v", spare, binding)
	}
}

// Consumers at a cap share the spare max-min: one that has drawn more gets
// less, and one that has drawn more than the level gets none.
func TestWaterFill(t *testing.T) {
	for _, c := range []struct {
		drawn []float64
		want  float64
	}{
		{nil, 0.3}, {[]float64{0}, 0.3}, {[]float64{0, 0}, 0.15}, {[]float64{0, 0.2}, 0.25}, {[]float64{0, 0.5}, 0.3},
		{[]float64{0.5, 0}, 0.3}, {[]float64{0.2, 0.1, 0}, 0.2},
	} {
		if got := WaterFill(0.3, c.drawn); !near(got, c.want) {
			t.Errorf("WaterFill(0.3, %v) = %v, want %v", c.drawn, got, c.want)
		}
	}
	drawn := []float64{0.2, 0.1}
	WaterFill(0.3, drawn)
	if drawn[0] != 0.2 {
		t.Error("WaterFill sorted the caller's slice")
	}
}

// One lot 20h from its reset with 0.29 left, at the rate floor: the release
// gives it all to the one consumer at a cap, and half to one that reaches a
// cap now.
func TestRefresh(t *testing.T) {
	s := spareAt(0.75)
	lots := []Lot{{Account: "a", ResetsIn: 20 * time.Hour, Room: 0.29}}
	want := 0.29 - s.RateFloor*calibration.demandHours(0.75, 20)
	r := Refresh(Release{}, lots, 0, []float64{0}, s)
	if !r.Open || !near(r.Expiring, want) || !near(r.Spare, want) || r.Binding != 20*time.Hour {
		t.Fatalf("release: %+v", r)
	}
	if got := r.Share(0, true); !near(got, want) {
		t.Fatalf("the capped consumer's share = %v, want %v", got, want)
	}
	if got := r.Share(0, false); !near(got, want/2) {
		t.Fatalf("a newcomer's share = %v, want %v", got, want/2)
	}
	if got := r.Share(want+0.1, true); got != 0 {
		t.Fatalf("a consumer that drew past the level has share %v", got)
	}
	r = Refresh(Release{}, lots, 0.29, []float64{0}, s)
	if r.Open || r.Spare != 0 || r.Expiring != 0 || r.Share(0, true) != 0 || r.Share(0, false) != 0 {
		t.Fatalf("no spare released something: %+v", r)
	}
}

// The release opens at Open and, once open, stays so down to Close.
func TestRefreshHysteresis(t *testing.T) {
	s := spareAt(0.75)
	room := func(e float64) []Lot {
		return []Lot{{ResetsIn: 20 * time.Hour, Room: e + s.RateFloor*calibration.demandHours(0.75, 20)}}
	}
	closed := Refresh(Release{}, room(0.02), 0, nil, s)
	if closed.Open || closed.Spare != 0 || !near(closed.Expiring, 0.02) {
		t.Fatalf("0.02 opened: %+v", closed)
	}
	open := Refresh(Release{}, room(0.04), 0, nil, s)
	if !open.Open || !near(open.Spare, 0.04) {
		t.Fatalf("0.04 did not open: %+v", open)
	}
	if r := Refresh(open, room(0.02), 0, nil, s); !r.Open || !near(r.Spare, 0.02) {
		t.Fatalf("0.02 closed an open release: %+v", r)
	}
	if r := Refresh(open, room(0.005), 0, nil, s); r.Open || r.Spare != 0 {
		t.Fatalf("0.005 kept a release open: %+v", r)
	}
}
