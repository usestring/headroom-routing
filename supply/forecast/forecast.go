package forecast

import (
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

// Step is the length of one point of a Series.
const Step = time.Hour

// Series is hourly values from Start, oldest first. NaN marks an hour with no
// usable observation: no reading, or a window that was already full, so its
// use says nothing about demand.
type Series struct {
	Start  time.Time
	Values []float64
}

// End is the start of the first hour after the series.
func (s Series) End() time.Time { return s.Start.Add(time.Duration(len(s.Values)) * Step) }

// Observed counts the hours that are not NaN.
func (s Series) Observed() int {
	n := 0
	for _, v := range s.Values {
		if !math.IsNaN(v) {
			n++
		}
	}
	return n
}

// Model is one forecasting method.
type Model interface {
	// Name labels the model in reports.
	Name() string
	// MinLength is the fewest hours of history the model needs.
	MinLength() int
	// Fit fits the model to s, which has at least MinLength hours.
	Fit(s Series) Fitted
}

// Fitted is a model fitted to one series.
type Fitted interface {
	// Path is the point forecast of each of the next h hours.
	Path(h int) []float64
	// Residuals are the one-step in-sample errors at observed hours, oldest
	// first.
	Residuals() []float64
}

// DefaultModels are the models Select tries, weekly season first.
// Holt-Winters with a weekly season needs two weeks of history and a daily one
// two days; the profile needs six hours, so some model fits almost any series.
func DefaultModels() []Model {
	return []Model{HoltWinters{Period: 168}, HoltWinters{Period: 24}, Profile{}}
}

// Select returns the model whose forecasts of the last holdout hours of s,
// fitted on the hours before them, were closest in cumulative use, and the
// mean absolute error of each model tried (NaN for a model with too little
// history for the holdout). It returns nil when no model has enough history.
func Select(s Series, models []Model, holdout int) (Model, map[string]float64) {
	scores := map[string]float64{}
	var best Model
	bestErr := math.Inf(1)
	for _, m := range models {
		if s.Observed() < m.MinLength() {
			continue
		}
		e := math.NaN()
		if len(s.Values)-holdout >= m.MinLength() && holdout > 0 {
			train := Series{Start: s.Start, Values: s.Values[:len(s.Values)-holdout]}
			e = cumulativeError(m.Fit(train).Path(holdout), s.Values[len(s.Values)-holdout:])
		}
		scores[m.Name()] = e
		// A model with too little history for a holdout is a fallback: it is
		// used only when nothing could be scored.
		switch {
		case math.IsNaN(e):
			if best == nil {
				best = m
			}
		case e < bestErr:
			best, bestErr = m, e
		}
	}
	return best, scores
}

// cumulativeError is the mean absolute difference between predicted and
// actual cumulative use over the hours actual observed.
func cumulativeError(pred, actual []float64) float64 {
	var cp, ca, sum float64
	n := 0
	for i, a := range actual {
		if math.IsNaN(a) {
			continue
		}
		cp += max(pred[i], 0)
		ca += a
		sum += math.Abs(cp - ca)
		n++
	}
	if n == 0 {
		return math.NaN()
	}
	return sum / float64(n)
}

// samples is how many resampled paths Predict draws when it bootstraps.
const samples = 200

// Forecast is cumulative use over the hours after a series, with quantiles
// calibrated on the series' own past errors. It is read through its methods.
type Forecast struct {
	// Model is the name of the model that made the forecast.
	Model string
	// Start is when the forecast begins: the series' End.
	Start time.Time
	// mean[k] is the point forecast of use over the first k+1 hours.
	mean []float64
	// cum[k] is the sorted resampled use over the first k+1 hours.
	cum [][]float64
	// errs[k] is the calibration errors of use over the first k+1 hours,
	// newest origin first; nil when there were too few origins and the
	// quantiles were resampled from one-step residuals.
	errs [][]float64
}

// Calibration: origins are taken every calStride hours over the last
// calLookback hours, at most calOrigins of them; a horizon needs calMin
// errors to use its own, else the longest horizon that has them is widened by
// the square root of the horizon ratio.
const (
	calStride   = 3
	calLookback = 14 * 24
	calOrigins  = 48
	calMin      = 8
)

// Predict fits m to s and forecasts h hours.
//
// Quantiles of cumulative use are the point path plus calibrated errors: m is
// refitted at earlier origins of s, and each forecast of cumulative use is
// compared with what followed, hour by hour of horizon. An interval is then
// as wide as this series' forecasts have been wrong, including the regime
// changes (load moving onto or off an account) that one-step errors
// understate. With too few origins for that, Predict adds one-step residuals
// resampled in day-long blocks instead. Use is floored at 0. seed fixes the
// resampling, so a forecast of the same history is the same forecast.
func Predict(s Series, m Model, h int, seed uint64) Forecast {
	fit := m.Fit(s)
	f := Forecast{Model: m.Name(), Start: s.End(), mean: cumulative(fit.Path(h)), cum: make([][]float64, h)}
	if errs := calibrate(s, m, h); errs != nil {
		for k := range f.cum {
			c := make([]float64, len(errs[k]))
			for i, e := range errs[k] {
				c[i] = max(f.mean[k]+e, 0)
			}
			slices.Sort(c)
			f.cum[k] = c
		}
		f.errs = errs
		return f
	}
	f.bootstrap(fit, seed)
	return f
}

func cumulative(path []float64) []float64 {
	out := make([]float64, len(path))
	run := 0.0
	for k, v := range path {
		run += max(v, 0)
		out[k] = run
	}
	return out
}

// calibrate refits m at earlier origins of s and returns, for each horizon
// hour k < h, the errors (actual minus predicted) of cumulative use k+1 hours
// ahead. An hour with no observation adds no error. It returns nil when fewer
// than calMin origins fit.
func calibrate(s Series, m Model, h int) [][]float64 {
	n := len(s.Values)
	first := max(m.MinLength(), n-calLookback)
	var origins []int
	for o := n - 1; o >= first && len(origins) < calOrigins; o -= calStride {
		origins = append(origins, o)
	}
	errs := make([][]float64, h)
	fitted := 0
	for _, o := range origins {
		prefix := Series{Start: s.Start, Values: s.Values[:o]}
		if prefix.Observed() < m.MinLength() {
			continue
		}
		fitted++
		steps := min(h, n-o)
		pred := m.Fit(prefix).Path(steps)
		var cp, ca float64
		for k := range steps {
			if a := s.Values[o+k]; !math.IsNaN(a) {
				cp += max(pred[k], 0)
				ca += a
			}
			errs[k] = append(errs[k], ca-cp)
		}
	}
	if fitted < calMin {
		return nil
	}
	// Horizons past what the history can check borrow the longest checked
	// one's errors, widened as a random walk's would be.
	top := -1
	for k := range errs {
		if len(errs[k]) >= calMin {
			top = k
		}
	}
	for k := range errs {
		if len(errs[k]) >= calMin {
			continue
		}
		scale := math.Sqrt(float64(k+1) / float64(top+1))
		e := make([]float64, len(errs[top]))
		for i, v := range errs[top] {
			e[i] = v * scale
		}
		errs[k] = e
	}
	return errs
}

// bootstrap fills f.cum by adding resampled one-step residuals of fit to the
// point path, a day-long block at a time.
func (f *Forecast) bootstrap(fit Fitted, seed uint64) {
	path := fit.Path(len(f.mean))
	res := fit.Residuals()
	if len(res) == 0 {
		for k := range f.cum {
			f.cum[k] = []float64{f.mean[k]}
		}
		return
	}
	block := min(24, max(1, len(res)/2))
	rng := rand.New(rand.NewPCG(seed, uint64(len(res))))
	for k := range f.cum {
		f.cum[k] = make([]float64, samples)
	}
	for b := range samples {
		run, at, left := 0.0, 0, 0
		for k, v := range path {
			if left == 0 {
				at, left = rng.IntN(len(res)-block+1), block
			}
			run += max(v+res[at], 0)
			at++
			left--
			f.cum[k][b] = run
		}
	}
	for k := range f.cum {
		slices.Sort(f.cum[k])
	}
}

// Coverage is how often the q quantile of use over the next hours held out of
// sample: each calibration origin's error is checked against the q quantile
// of the errors at the origins before it. In sample, calibrated quantiles
// cover q by construction; this measures whether that carries forward, which
// it does not when the series' habits are changing. tests is how many origins
// had calMin earlier ones to check against: 0 when the forecast is not
// calibrated or its history is too short.
func (f Forecast) Coverage(q, hours float64) (share float64, tests int) {
	if len(f.errs) == 0 {
		return 0, 0
	}
	e := f.errs[min(max(int(math.Ceil(hours))-1, 0), len(f.errs)-1)]
	hits := 0
	for i := 0; len(e)-i-1 >= calMin; i++ {
		earlier := slices.Clone(e[i+1:])
		slices.Sort(earlier)
		if e[i] <= quantile(earlier, q) {
			hits++
		}
		tests++
	}
	if tests == 0 {
		return 0, 0
	}
	return float64(hits) / float64(tests), tests
}

// Horizon is how many hours the forecast covers.
func (f Forecast) Horizon() int { return len(f.mean) }

// Mean is the point forecast of use over the next hours. Fractional hours
// interpolate; past the horizon it is the horizon's.
func (f Forecast) Mean(hours float64) float64 {
	return interpolate(hours, len(f.mean), func(k int) float64 { return f.mean[k] })
}

// Use is the q quantile of use over the next hours.
func (f Forecast) Use(q, hours float64) float64 {
	path := f.path(q, min(int(math.Ceil(max(hours, 0))), len(f.cum)))
	return interpolate(hours, len(path), func(k int) float64 { return path[k] })
}

// path is the q quantile of use over each of the first n hours. Each hour's
// quantile is measured on its own, so it is carried forward where a later
// hour's comes out lower: use over more hours is never less.
func (f Forecast) path(q float64, n int) []float64 {
	out := make([]float64, n)
	hi := 0.0
	for k := range out {
		hi = max(hi, quantile(f.cum[k], q))
		out[k] = hi
	}
	return out
}

// Crossing is how many hours until the q quantile of use reaches level,
// interpolated within the hour; ok is false when it does not within the
// forecast. An upper quantile crosses first: Crossing(0.9, …) is the
// pessimistic time.
func (f Forecast) Crossing(q, level float64) (hours float64, ok bool) {
	if level <= 0 {
		return 0, true
	}
	prev := 0.0
	for k, v := range f.path(q, len(f.cum)) {
		if v >= level {
			return float64(k) + (level-prev)/(v-prev), true
		}
		prev = v
	}
	return 0, false
}

func interpolate(hours float64, n int, at func(int) float64) float64 {
	if hours <= 0 || n == 0 {
		return 0
	}
	if hours >= float64(n) {
		return at(n - 1)
	}
	k := int(hours)
	lo := 0.0
	if k > 0 {
		lo = at(k - 1)
	}
	return lo + (at(k)-lo)*(hours-float64(k))
}

// quantile of sorted values, by linear interpolation between ranks.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := min(max(q, 0), 1) * float64(len(sorted)-1)
	i := int(pos)
	if i >= len(sorted)-1 {
		return sorted[len(sorted)-1]
	}
	return sorted[i] + (sorted[i+1]-sorted[i])*(pos-float64(i))
}

// Band is the 10th, 50th and 90th percentiles of a simulated quantity.
type Band struct{ P10, P50, P90 float64 }
