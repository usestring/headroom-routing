package forecast

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // a Monday, midnight UTC

// daily is n hours of use: base plus peak in working hours (9-17 UTC) on
// weekdays, with noise of sd.
func daily(n int, base, peak, sd float64, seed uint64) Series {
	rng := rand.New(rand.NewPCG(seed, 1))
	v := make([]float64, n)
	for t := range v {
		at := t0.Add(time.Duration(t) * time.Hour)
		x := base
		if h := at.Hour(); h >= 9 && h < 17 && at.Weekday() != time.Saturday && at.Weekday() != time.Sunday {
			x += peak
		}
		v[t] = max(x+rng.NormFloat64()*sd, 0)
	}
	return Series{Start: t0, Values: v}
}

func TestSeries(t *testing.T) {
	s := Series{Start: t0, Values: []float64{0.1, math.NaN(), 0.2}}
	if !s.End().Equal(t0.Add(3*time.Hour)) || s.Observed() != 2 {
		t.Errorf("End %v, Observed %d", s.End(), s.Observed())
	}
}

func TestSelectPrefersTheSeasonTheHistoryCanShow(t *testing.T) {
	cases := []struct {
		hours int
		want  string
	}{
		{4, ""},
		{12, "ewma_profile"},
		{4 * 168, "holt_winters_168h"},
	}
	for _, c := range cases {
		s := daily(c.hours, 0.001, 0.01, 0.0005, 2)
		m, _ := Select(s, DefaultModels(), min(48, c.hours/4))
		got := ""
		if m != nil {
			got = m.Name()
		}
		if got != c.want {
			t.Errorf("%d h of history: selected %q, want %q", c.hours, got, c.want)
		}
	}
}

// A model with too little history for the holdout is scored NaN and taken
// only when no model could be scored.
func TestSelectFallsBackToAnUnscoredModel(t *testing.T) {
	s := daily(10, 0.001, 0.01, 0.0005, 2)
	m, scores := Select(s, []Model{Profile{}}, 8)
	if m == nil || m.Name() != "ewma_profile" || !math.IsNaN(scores["ewma_profile"]) {
		t.Errorf("selected %v with scores %v", m, scores)
	}
}

// TestIntervalsCover checks the calibrated p90 on a weekday rhythm plus
// noise: across many origins the next day's use should stay under p90 about
// nine times in ten.
func TestIntervalsCover(t *testing.T) {
	s := daily(5*168, 0.001, 0.008, 0.004, 3)
	n, under90, under50 := 0, 0, 0
	for o := 3 * 168; o+24 <= len(s.Values); o += 7 {
		train := Series{Start: s.Start, Values: s.Values[:o]}
		f := Predict(train, Profile{}, 24, uint64(o))
		actual := 0.0
		for _, v := range s.Values[o : o+24] {
			actual += v
		}
		n++
		if actual <= f.Use(0.9, 24) {
			under90++
		}
		if actual <= f.Use(0.5, 24) {
			under50++
		}
	}
	if r := float64(under90) / float64(n); r < 0.75 || r > 1 {
		t.Errorf("p90 covered %.0f%% of %d origins, want about 90%%", 100*r, n)
	}
	if r := float64(under50) / float64(n); r < 0.3 || r > 0.7 {
		t.Errorf("p50 covered %.0f%% of %d origins, want about 50%%", 100*r, n)
	}
}

// TestCoverage replays the p90 at the forecast's own calibration origins: a
// steady series is covered about nine times in ten, one whose use has tripled
// over the last three days is not, and a forecast without calibration has
// nothing to check.
func TestCoverage(t *testing.T) {
	steady := daily(3*168, 0.001, 0.008, 0.004, 3)
	if c, n := Predict(steady, Profile{}, 24, 1).Coverage(0.9, 24); n < 8 || c < 0.8 {
		t.Errorf("steady series: p90 held %.0f%% of %d points", 100*c, n)
	}
	stepped := daily(3*168, 0.001, 0.008, 0.002, 3)
	for i := len(stepped.Values) - 72; i < len(stepped.Values); i++ {
		stepped.Values[i] *= 3
	}
	if c, n := Predict(stepped, Profile{}, 24, 1).Coverage(0.9, 24); n < 8 || c >= 0.8 {
		t.Errorf("series whose use tripled: p90 held %.0f%% of %d points", 100*c, n)
	}
	if c, n := Predict(daily(30, 0.001, 0.008, 0.004, 3), Profile{}, 24, 1).Coverage(0.9, 24); n != 0 || c != 0 {
		t.Errorf("uncalibrated forecast: %v of %d", c, n)
	}
}

func TestForecastQuantilesAreOrderedAndGrow(t *testing.T) {
	s := daily(3*24, 0.002, 0.01, 0.003, 4)
	f := Predict(s, Profile{}, 48, 1)
	if f.Model != "ewma_profile" || !f.Start.Equal(s.End()) || f.Horizon() != 48 {
		t.Fatalf("model %q, start %v, horizon %d", f.Model, f.Start, f.Horizon())
	}
	prev := 0.0
	for h := 1.0; h <= 48; h++ {
		lo, mid, hi := f.Use(0.1, h), f.Use(0.5, h), f.Use(0.9, h)
		if lo > mid || mid > hi {
			t.Fatalf("hour %v: p10 %.4f, p50 %.4f, p90 %.4f out of order", h, lo, mid, hi)
		}
		if hi < prev {
			t.Fatalf("hour %v: p90 fell from %.4f to %.4f", h, prev, hi)
		}
		prev = hi
	}
	if f.Use(0.9, 0) != 0 || f.Use(0.9, 100) != f.Use(0.9, 48) {
		t.Error("use before the start must be 0 and past the horizon the horizon's")
	}
	if f.Mean(0) != 0 || f.Mean(100) != f.Mean(48) || !(f.Mean(24) > 0) {
		t.Error("mean before the start must be 0, past the horizon the horizon's, and positive between")
	}
}

// The same history and seed give the same forecast, bootstrapped or not.
func TestPredictIsDeterministic(t *testing.T) {
	for _, n := range []int{30, 3 * 168} {
		s := daily(n, 0.002, 0.01, 0.003, 4)
		a, b := Predict(s, Profile{}, 24, 9), Predict(s, Profile{}, 24, 9)
		for _, q := range []float64{0.1, 0.5, 0.9} {
			if a.Use(q, 24) != b.Use(q, 24) {
				t.Errorf("%d h: p%v differs: %v vs %v", n, 100*q, a.Use(q, 24), b.Use(q, 24))
			}
		}
	}
}

func TestCrossing(t *testing.T) {
	// A flat 1% an hour with no noise crosses 0.1 at 10 h.
	v := make([]float64, 48)
	for i := range v {
		v[i] = 0.01
	}
	f := Predict(Series{Start: t0, Values: v}, Profile{}, 24, 1)
	at, ok := f.Crossing(0.5, 0.1)
	if !ok || math.Abs(at-10) > 0.01 {
		t.Errorf("Crossing = %.2f, %v; want 10 h", at, ok)
	}
	if _, ok := f.Crossing(0.5, 0.5); ok {
		t.Error("0.5 is not reached in 24 h")
	}
	if at, ok := f.Crossing(0.5, 0); !ok || at != 0 {
		t.Error("a window with no headroom is exhausted now")
	}
	if got := f.Mean(2.5); math.Abs(got-0.025) > 1e-9 {
		t.Errorf("Mean(2.5) = %v, want 0.025", got)
	}
}

func TestQuantile(t *testing.T) {
	s := []float64{1, 2, 3, 4, 5}
	for _, c := range []struct{ q, want float64 }{{0, 1}, {0.5, 3}, {0.625, 3.5}, {1, 5}, {-1, 1}, {2, 5}} {
		if got := quantile(s, c.q); got != c.want {
			t.Errorf("quantile(%v) = %v, want %v", c.q, got, c.want)
		}
	}
	if quantile([]float64{7}, 0.9) != 7 {
		t.Error("one value is every quantile")
	}
}
