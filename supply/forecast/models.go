package forecast

import (
	"math"
	"strconv"
	"time"
)

// HoltWinters is additive exponential smoothing with a damped trend and a
// season of Period hours (24 for a daily rhythm, 168 for a weekly one). Its
// smoothing weights are chosen per series from a small grid by one-step
// squared error, so a steady series and a bursty one each get their own.
type HoltWinters struct{ Period int }

func (m HoltWinters) Name() string   { return "holt_winters_" + strconv.Itoa(m.Period) + "h" }
func (m HoltWinters) MinLength() int { return 2 * m.Period }

// The grid is small on purpose: with weeks of hourly points a finer one buys
// nothing measurable and costs a fit per point.
var (
	hwAlpha = []float64{0.02, 0.05, 0.1, 0.2, 0.4}
	hwBeta  = []float64{0, 0.02}
	hwGamma = []float64{0.05, 0.15, 0.3}
)

// hwDamping keeps a trend from compounding over a week-long horizon: use that
// rose today is not assumed to keep rising for seven days.
const hwDamping = 0.9

type hwFit struct {
	level, trend, phi float64
	season            []float64
	n                 int
	residuals         []float64
}

func (m HoltWinters) Fit(s Series) Fitted {
	var best *hwFit
	bestSSE := math.Inf(1)
	for _, a := range hwAlpha {
		for _, b := range hwBeta {
			for _, g := range hwGamma {
				f, sse := m.run(s.Values, a, b, g)
				if sse < bestSSE {
					best, bestSSE = f, sse
				}
			}
		}
	}
	return best
}

// run filters y with the given weights. A NaN hour is replaced by the model's
// own forecast, so a gap neither moves the state nor counts as error. Errors
// of the first season are left out: the initial season is fitted to those
// hours.
func (m HoltWinters) run(y []float64, alpha, beta, gamma float64) (*hwFit, float64) {
	p := m.Period
	f := &hwFit{season: make([]float64, p), n: len(y), phi: hwDamping}
	if beta == 0 {
		f.phi = 0
	}
	sum, cnt := 0.0, 0
	for _, v := range y[:p] {
		if !math.IsNaN(v) {
			sum += v
			cnt++
		}
	}
	if cnt > 0 {
		f.level = sum / float64(cnt)
	}
	for i, v := range y[:p] {
		if !math.IsNaN(v) {
			f.season[i] = v - f.level
		}
	}
	sse := 0.0
	for t, v := range y {
		i := t % p
		pred := f.level + f.phi*f.trend + f.season[i]
		if math.IsNaN(v) {
			v = pred
		} else if t >= p {
			e := v - pred
			sse += e * e
			f.residuals = append(f.residuals, e)
		}
		prev := f.level
		f.level = alpha*(v-f.season[i]) + (1-alpha)*(prev+f.phi*f.trend)
		f.trend = beta*(f.level-prev) + (1-beta)*f.phi*f.trend
		f.season[i] = gamma*(v-f.level) + (1-gamma)*f.season[i]
	}
	return f, sse
}

func (f *hwFit) Path(h int) []float64 {
	out := make([]float64, h)
	damp, trend := 0.0, f.phi
	for k := range out {
		damp += trend
		trend *= f.phi
		out[k] = f.level + damp*f.trend + f.season[(f.n+k)%len(f.season)]
	}
	return out
}

func (f *hwFit) Residuals() []float64 { return f.residuals }

// Profile is the fallback for a series with little history: an exponentially
// weighted level of hourly use plus each hour of day's offset from it, by UTC
// hour. An hour of day seen only a few times is pulled toward the level, so
// one busy afternoon does not become a daily peak.
type Profile struct {
	// HalfLife is how many hours back an hour's weight in the level halves.
	// 0 means about 6.6 hours: a weight of 0.1 on the latest hour.
	HalfLife float64
}

func (Profile) Name() string   { return "ewma_profile" }
func (Profile) MinLength() int { return 6 }

// profileAlpha is the weight of the latest hour in a Profile's level when
// HalfLife is unset.
const profileAlpha = 0.1

// profileShrink is how many sightings of an hour of day count as much as the
// overall level.
const profileShrink = 3

type profileFit struct {
	level     float64
	offset    [24]float64
	next      int // hour of day of the first forecast hour
	residuals []float64
}

// alpha is the weight of the latest hour in the level.
func (m Profile) alpha() float64 {
	if m.HalfLife <= 0 {
		return profileAlpha
	}
	return 1 - math.Exp2(-1/m.HalfLife)
}

func (m Profile) Fit(s Series) Fitted {
	alpha := m.alpha()
	hourOf := func(t int) int { return s.Start.Add(time.Duration(t) * Step).UTC().Hour() }
	var sum [24]float64
	var cnt [24]int
	total, n := 0.0, 0
	for t, v := range s.Values {
		if math.IsNaN(v) {
			continue
		}
		h := hourOf(t)
		sum[h] += v
		cnt[h]++
		total += v
		n++
	}
	f := &profileFit{next: hourOf(len(s.Values))}
	mean := total / float64(max(n, 1))
	for h := range f.offset {
		if cnt[h] > 0 {
			f.offset[h] = (sum[h]/float64(cnt[h]) - mean) * float64(cnt[h]) / float64(cnt[h]+profileShrink)
		}
	}
	started := false
	for t, v := range s.Values {
		if math.IsNaN(v) {
			continue
		}
		x := v - f.offset[hourOf(t)]
		if !started {
			f.level, started = x, true
			continue
		}
		f.residuals = append(f.residuals, x-f.level)
		f.level = alpha*x + (1-alpha)*f.level
	}
	return f
}

func (f *profileFit) Path(h int) []float64 {
	out := make([]float64, h)
	for k := range out {
		out[k] = f.level + f.offset[(f.next+k)%24]
	}
	return out
}

func (f *profileFit) Residuals() []float64 { return f.residuals }
