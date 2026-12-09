package forecast

import (
	"math"
	"testing"
	"time"
)

var needStart = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC) // a Monday

// ownerPrior is the use per hour these tests assume for a pool with no
// observed hour.
const ownerPrior = 0.003

func level(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// A pool with no observed hour still has a need: the prior, so an account is
// not lent to its floor on no evidence at all.
func TestOwnerBaselineWithoutHistory(t *testing.T) {
	b := FitOwnerBaseline([]OwnerSeries{{Start: needStart}}, ownerPrior)
	if b.Mean != ownerPrior || math.Abs(b.Levels[0]-ownerPrior) > 1e-15 {
		t.Fatalf("mean %v level %v", b.Mean, b.Levels[0])
	}
	if got, want := b.Need(0, needStart, 10, 0.9), ownerPrior*10*ownerNoRuns; math.Abs(got-want) > 1e-12 {
		t.Fatalf("need over 10h = %v, want %v", got, want)
	}
	if b.Need(0, needStart, 0, 0.9) != 0 || b.Need(3, needStart, 5, 0.9) != 0 || b.Need(-1, needStart, 5, 0.9) != 0 {
		t.Fatal("no hours left, or no such account, needs nothing")
	}
	if got := b.Expected(0, needStart, 10); math.Abs(got-10*ownerPrior) > 1e-12 {
		t.Fatalf("expected over 10h = %v, want %v", got, 10*ownerPrior)
	}
}

// Each owner's need is the pool's runs scaled to that owner's own level: a
// new account borrows the pool's, a busy one keeps more, and a need grows
// with the hours left.
func TestOwnerBaselineScalesToEachOwner(t *testing.T) {
	busy := OwnerSeries{Start: needStart, Use: level(72, 0.01)}
	quiet := OwnerSeries{Start: needStart, Use: level(72, 0.001)}
	fresh := OwnerSeries{Start: needStart.Add(70 * time.Hour), Use: []float64{math.NaN(), math.NaN()}}
	b := FitOwnerBaseline([]OwnerSeries{busy, quiet, fresh}, ownerPrior)
	at := needStart.Add(72 * time.Hour)
	if !(b.Levels[0] > b.Levels[2] && b.Levels[2] > b.Levels[1]) || math.Abs(b.Levels[2]-b.Mean) > 1e-12 {
		t.Fatalf("levels %v, pool mean %v: an unobserved account takes the pool's mean", b.Levels, b.Mean)
	}
	// Every owner keeps at least 12 hours at their own level, and a little
	// more: the pool's busier runs, scaled down to them, are in the quantile.
	for _, k := range []int{1, 2} {
		if got, own := b.Need(k, at, 12, 0.9), 12*b.Levels[k]; got < own || got > 1.2*own {
			t.Fatalf("account %d: need %v against 12h at its level %v", k, got, own)
		}
	}
	// The busy owner's level is pulled toward the pool's, but their own runs
	// are a lower bound: 12 hours at their real 1% an hour.
	if got := b.Need(0, at, 12, 0.9); math.Abs(got-0.12) > 1e-9 {
		t.Fatalf("busy owner: need %v, want 0.12", got)
	}
	prev := 0.0
	for _, h := range []float64{0.5, 1, 6, 24, 36, 48, 72} {
		n := b.Need(1, at, h, 0.9)
		if n <= prev {
			t.Fatalf("need over %vh = %v, not above %v", h, n, prev)
		}
		prev = n
	}
	// Past a day, each further hour adds ownerTail times its expected use.
	if got, want := b.Need(1, at, 48, 0.9)-b.Need(1, at, 24, 0.9), ownerTail*24*b.Levels[1]; math.Abs(got-want) > 1e-9 {
		t.Fatalf("second day adds %v, want %v", got, want)
	}
	// A quantile past 1 is the highest run, not a panic.
	if got, top := b.Need(1, at, 12, 1.5), b.Need(1, at, 12, 1); got != top {
		t.Fatalf("q 1.5 = %v, q 1 = %v", got, top)
	}
}

// The need is a high quantile of what was seen, not the mean: an owner whose
// use comes in bursts keeps a burst.
func TestOwnerBaselineCoversBursts(t *testing.T) {
	use := level(96, 0)
	for i := 0; i < 96; i += 6 {
		use[i] = 0.03
	}
	b := FitOwnerBaseline([]OwnerSeries{{Start: needStart, Use: use}}, ownerPrior)
	at := needStart.Add(96 * time.Hour)
	if n, mean := b.Need(0, at, 3, 0.9), b.Expected(0, at, 3); n < 0.02 || n < 1.3*mean {
		t.Fatalf("p90 over 3h = %v with mean %v: a burst is not covered", n, mean)
	}
	// With 24 runs of their own, an owner's own quantile is a lower bound even
	// in a pool of quiet accounts.
	quiet := OwnerSeries{Start: needStart, Use: level(96, 0)}
	pooled := FitOwnerBaseline([]OwnerSeries{{Start: needStart, Use: use}, quiet, quiet, quiet, quiet, quiet, quiet, quiet, quiet, quiet, quiet, quiet}, ownerPrior)
	if n := pooled.Need(0, at, 3, 0.9); n < 0.02 {
		t.Fatalf("own p90 is a lower bound: %v", n)
	}
}

// An hour of the week the pool is busy in raises the need of a stretch that
// covers it, once there are weeks to learn it from.
func TestOwnerBaselineLearnsTheWeek(t *testing.T) {
	use := level(8*168, 0.001)
	for w := range 8 {
		for h := 14; h < 18; h++ { // Monday afternoons
			use[w*168+24+h] = 0.02
		}
	}
	b := FitOwnerBaseline([]OwnerSeries{{Start: needStart.Add(-24 * time.Hour), Use: use}}, ownerPrior) // starts on a Sunday
	sum := 0.0
	for _, v := range b.Shape {
		sum += v
	}
	if math.Abs(sum-168) > 1e-9 || b.Shape[24+15] < 2*b.Shape[3*24+15] {
		t.Fatalf("shape sums to %v; Monday 15h %v against Wednesday 15h %v", sum, b.Shape[24+15], b.Shape[3*24+15])
	}
	monday := needStart.Add(8*168*time.Hour + 13*time.Hour)
	wednesday := monday.Add(48 * time.Hour)
	if m, w := b.Need(0, monday, 6, 0.9), b.Need(0, wednesday, 6, 0.9); m <= w {
		t.Fatalf("need over a busy afternoon %v, over a quiet one %v", m, w)
	}
}

func TestWeekHour(t *testing.T) {
	sunday := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		at   time.Time
		want int
	}{{sunday, 0}, {sunday.Add(25 * time.Hour), 25}, {sunday.Add(167 * time.Hour), 167}, {sunday.Add(168 * time.Hour), 0}} {
		if got := weekHour(c.at); got != c.want {
			t.Errorf("weekHour(%v) = %d, want %d", c.at, got, c.want)
		}
	}
}
