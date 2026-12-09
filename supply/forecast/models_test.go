package forecast

import (
	"math"
	"testing"
)

func TestHoltWintersLearnsTheWeek(t *testing.T) {
	s := daily(4*168, 0.001, 0.01, 0.001, 1)
	f := HoltWinters{Period: 168}.Fit(s)
	path := f.Path(168)
	// The forecast starts on a Monday at midnight: hours 9-16 are the peak
	// on Monday to Friday and quiet on Saturday (day 5).
	if got := path[10]; math.Abs(got-0.011) > 0.002 {
		t.Errorf("Monday 10:00 = %.4f, want about 0.011", got)
	}
	if got := path[5*24+10]; math.Abs(got-0.001) > 0.002 {
		t.Errorf("Saturday 10:00 = %.4f, want about 0.001", got)
	}
	if got := len(f.Residuals()); got != 3*168 {
		t.Errorf("%d residuals, want one per hour after the first season", got)
	}
}

// A gap is filled with the model's own forecast: it adds no residual.
func TestHoltWintersSkipsGaps(t *testing.T) {
	s := daily(4*24, 0.001, 0.01, 0.001, 1)
	for i := 60; i < 70; i++ {
		s.Values[i] = math.NaN()
	}
	if got := len(HoltWinters{Period: 24}.Fit(s).Residuals()); got != 3*24-10 {
		t.Errorf("%d residuals, want %d", got, 3*24-10)
	}
}

func TestProfileLearnsTheDay(t *testing.T) {
	s := daily(5*24, 0.001, 0.01, 0, 1) // Monday to Friday, no noise
	path := Profile{}.Fit(s).Path(24)
	// Five sightings of each hour against a shrink of three: the peak's
	// offset is 5/8 of its distance from the mean.
	if !(path[10] > path[3]+0.004) {
		t.Errorf("10:00 = %.4f, 03:00 = %.4f: the working day does not show", path[10], path[3])
	}
}

// HalfLife sets the level's weight: unset is a weight of 0.1 on the latest
// hour, the same as the half-life that weight has.
func TestProfileHalfLife(t *testing.T) {
	if got := (Profile{}).alpha(); got != 0.1 {
		t.Errorf("default alpha = %v", got)
	}
	h := math.Log(0.5) / math.Log(0.9)
	if got := (Profile{HalfLife: h}).alpha(); math.Abs(got-0.1) > 1e-12 {
		t.Errorf("alpha at a half-life of %.2f h = %v, want 0.1", h, got)
	}
	if got := (Profile{HalfLife: 1}).alpha(); got != 0.5 {
		t.Errorf("alpha at a one-hour half-life = %v, want 0.5", got)
	}
	// A shorter half-life follows a step up faster.
	v := make([]float64, 48)
	for i := range v {
		v[i] = 0.001
		if i >= 40 {
			v[i] = 0.01
		}
	}
	s := Series{Start: t0, Values: v}
	slow, fast := Profile{HalfLife: 24}.Fit(s).Path(1)[0], Profile{HalfLife: 2}.Fit(s).Path(1)[0]
	if !(fast > slow) {
		t.Errorf("after a step up: half-life 2 h forecasts %.4f, 24 h %.4f", fast, slow)
	}
}
