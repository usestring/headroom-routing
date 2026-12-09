package forecast

import (
	"maps"
	"math"
	"slices"
	"time"
)

// The seasonal model behind the Monte Carlo outlook (montecarlo.go).
//
// An account's hourly use (the increments Increments returns) is a level
// times an hour-of-week shape, plus a residual:
//
//	x[t] = level * hod[daytype(t)][hour(t)] * dow[weekday(t)] + r[t]
//
// hod is the daily cycle, kept apart for weekdays and weekends since a
// Saturday's busy hours are not a Tuesday's; dow the weekly one, each day's
// share of the week. The shape is partially pooled in three tiers: each
// account's own ratios shrink toward the fleet's (every account fitted
// together), the fleet's toward a long-history prior the caller supplies
// (WeekPrior), and that toward no season at all. Each pull has
// weight n/(n+k), so an account with weeks of history keeps its own
// habits, a new one borrows the fleet's, and a fleet with a few days
// borrows the months. The level is an exponentially weighted mean of
// deseasonalised use, so a change in how busy the account is shows within
// days. The residuals are kept by UTC day and hour, so simulation can
// replay them in blocks (stationary block bootstrap) and the same
// historical hours for every account, which keeps the accounts'
// correlation.

// Fitting constants: how much history is used, the level's half-life, and
// the pseudo-counts each tier of pooling pulls with.
const (
	seasonLookback = 28 * 24
	levelHalfLife  = 72.0
	// poolHOD and poolDOW pull an account's factors toward the fleet's,
	// in the account's observed hours.
	poolHOD = 7.0
	poolDOW = 48.0
	// The fleet's factors are pulled toward the prior (or with none, a
	// weekend's hours toward the weekday's and everything else toward 1),
	// in days the fleet observed: the accounts' hours are not independent
	// draws, one person's busy afternoon shows on all of them.
	priorHODDays = 2.0
	priorDOWDays = 4.0
	flatHODDays  = 1.0
	flatDOWDays  = 4.0
	// levelDays bounds the days the level's error shrinks with: the
	// half-life weighs about nine days' worth of hours.
	levelDays = 2 * levelHalfLife / math.Ln2 / 24
	// minShape floors a shape factor so deseasonalising a quiet hour does
	// not blow up its level contribution.
	minShape = 0.05
	// MinHistory is the fewest observed hours an account needs for a model
	// of its own; with fewer its use is not simulated.
	MinHistory = 6
	// ThinHistory is the observed hours under which a model is flagged as
	// low confidence: less than three days of the account's own habits.
	ThinHistory = 72
)

// SeasonMode is which seasonal patterns a fit models. The backtest fits
// each, to measure what the daily and weekly patterns add.
type SeasonMode int

const (
	// SeasonWeekly models the daily cycle (weekdays and weekends apart)
	// and each day's share of the week.
	SeasonWeekly SeasonMode = iota
	// SeasonDaily models the daily cycle only, the same every day.
	SeasonDaily
	// SeasonFlat models no season: every hour is alike.
	SeasonFlat
)

func (m SeasonMode) String() string {
	switch m {
	case SeasonDaily:
		return "daily"
	case SeasonFlat:
		return "flat"
	}
	return "weekly"
}

// Season configures a fit.
type Season struct {
	Mode SeasonMode
	// Prior is the long-history shape the fleet's is pooled toward; nil
	// pools toward no season.
	Prior *WeekPrior
}

// WeekPrior is an hour-of-week shape learned from a longer history than the
// accounts' own, such as months of a team's use. It need not map to any
// account: it is only the shape a fleet with little history of its own
// borrows. The module ships none; FitWeekPrior learns one.
type WeekPrior struct {
	// Shape is the factor for each hour of the week, weekday*24 + hour
	// (UTC, Sunday first); its mean is 1.
	Shape [168]float64
	// From and To are the history it was learned on, Days its length.
	// Backtest uses it only at origins from To on, so it never carries the
	// future in.
	From, To time.Time
	Days     int
	Source   string
}

// SeasonalModel is one account's fitted model.
type SeasonalModel struct {
	Level float64
	// Shape is the factor for each hour of the week, indexed by
	// weekday*24 + hour (UTC, Sunday first); its mean is 1.
	Shape [168]float64
	// Resid is the residual of each observed hour, by UTC day number
	// (Unix days) and hour; NaN when the hour was not observed.
	Resid map[int64]*[24]float64
	// Pool is every residual, for hours a replayed day did not observe.
	Pool []float64
	// LevelSE is the standard error of Level, from how much whole days'
	// residuals varied; simulation draws each path's level from it.
	LevelSE float64
	// Observed counts the hours the model was fitted on.
	Observed int
	// Mode is the fit's season; a flat model's residuals are replayed
	// without regard to the hour of day, which would bring the daily
	// cycle back in.
	Mode SeasonMode
}

// Mean is the model's expected use in the hour starting at t.
func (m *SeasonalModel) Mean(t time.Time) float64 {
	t = t.UTC()
	return m.Level * m.Shape[weekHour(t)]
}

// SeasonFit is a fit of several accounts together.
type SeasonFit struct {
	// Models are the accounts' models, nil for one with fewer than
	// MinHistory observed hours.
	Models []*SeasonalModel
	// Fleet is the pooled shape the accounts were pulled toward, and
	// FleetDays the distinct days any account was observed.
	Fleet     [168]float64
	FleetDays int
}

// unixDay is t's UTC day number.
func unixDay(t time.Time) int64 { return int64(math.Floor(float64(t.UTC().Unix()) / 86400)) }

// weekend is the day type of a weekday: 1 for Saturday and Sunday.
func weekend(day int) int {
	if day == 0 || day == 6 {
		return 1
	}
	return 0
}

// factors are a shape split into its daily cycles (weekday, weekend) and
// each day's share of the week.
type factors struct {
	hod [2][24]float64
	dow [7]float64
}

// split factors an hour-of-week shape: a day's factor is its hours' mean,
// a day type's hour its days' mean of that hour over their day factors.
func split(shape *[168]float64) factors {
	var f factors
	for d := range 7 {
		s := 0.0
		for h := range 24 {
			s += shape[d*24+h]
		}
		f.dow[d] = s / 24
	}
	var n [2]float64
	for d := range 7 {
		n[weekend(d)]++
	}
	for d := range 7 {
		if f.dow[d] <= 0 {
			continue
		}
		for h := range 24 {
			f.hod[weekend(d)][h] += shape[d*24+h] / f.dow[d] / n[weekend(d)]
		}
	}
	return f
}

// flatFactors are no season.
func flatFactors() factors {
	var f factors
	for t := range 2 {
		for h := range 24 {
			f.hod[t][h] = 1
		}
	}
	for d := range 7 {
		f.dow[d] = 1
	}
	return f
}

// compose is the shape of factors under mode, floored at minShape and
// scaled to mean 1.
func compose(f factors, mode SeasonMode) [168]float64 {
	var out [168]float64
	var days [2]float64
	for d := range 7 {
		days[weekend(d)]++
	}
	sum := 0.0
	for w := range 168 {
		d, h := w/24, w%24
		v := 1.0
		switch mode {
		case SeasonWeekly:
			v = f.hod[weekend(d)][h] * f.dow[d]
		case SeasonDaily:
			v = (days[0]*f.hod[0][h]*meanOf(f.dow[1:6]) + days[1]*f.hod[1][h]*(f.dow[0]+f.dow[6])/2) / 7
		}
		out[w] = max(v, minShape)
		sum += out[w]
	}
	for w := range 168 {
		out[w] *= 168 / sum
	}
	return out
}

func meanOf(vs []float64) float64 {
	s := 0.0
	for _, v := range vs {
		s += v
	}
	return s / float64(len(vs))
}

// tally is one series' sums by hour of the week.
type tally struct {
	sum, n [168]float64
	total  float64
	count  int
}

// ratios are a tally's own factors and the hours behind each: a day's
// mean use over the overall mean, and an hour's mean use over its day
// type's mean. A factor with nothing behind it is 1.
func (t *tally) ratios() (f factors, hodN [2][24]float64, dowN [7]float64) {
	f = flatFactors()
	if t.count == 0 || t.total <= 0 {
		return f, hodN, dowN
	}
	mean := t.total / float64(t.count)
	var typeS, typeN [2]float64
	var hodS [2][24]float64
	for w := range 168 {
		d, h := w/24, w%24
		dowN[d] += t.n[w]
		typeS[weekend(d)] += t.sum[w]
		typeN[weekend(d)] += t.n[w]
		hodS[weekend(d)][h] += t.sum[w]
		hodN[weekend(d)][h] += t.n[w]
	}
	for d := range 7 {
		s := 0.0
		for h := range 24 {
			s += t.sum[d*24+h]
		}
		if dowN[d] > 0 {
			f.dow[d] = s / dowN[d] / mean
		}
	}
	for dt := range 2 {
		if typeN[dt] == 0 || typeS[dt] <= 0 {
			continue
		}
		typeMean := typeS[dt] / typeN[dt]
		for h := range 24 {
			if hodN[dt][h] > 0 {
				f.hod[dt][h] = hodS[dt][h] / hodN[dt][h] / typeMean
			}
		}
	}
	return f, hodN, dowN
}

// FitSeasonal fits a model to each series of hourly use (same start, oldest
// first), pooling their shapes.
func FitSeasonal(start time.Time, series [][]float64, season Season) SeasonFit {
	start = start.UTC()
	first := make([]int, len(series))
	tallies := make([]tally, len(series))
	days := map[int64]int{}
	for i, s := range series {
		first[i] = max(0, len(s)-seasonLookback)
		t := &tallies[i]
		for k := first[i]; k < len(s); k++ {
			v := s[k]
			if math.IsNaN(v) {
				continue
			}
			at := start.Add(time.Duration(k) * time.Hour)
			w := weekHour(at)
			t.sum[w] += v
			t.n[w]++
			t.total += v
			t.count++
			days[unixDay(at)] = int(at.Weekday())
		}
	}
	// The fleet's raw factors: the observation-weighted mean of the
	// accounts' ratios, over the accounts that used anything.
	own := make([]factors, len(series))
	ownHODN := make([][2][24]float64, len(series))
	ownDOWN := make([][7]float64, len(series))
	var fleetS factors
	var wHOD [2][24]float64
	var wDOW [7]float64
	for i := range tallies {
		own[i], ownHODN[i], ownDOWN[i] = tallies[i].ratios()
		if tallies[i].total <= 0 {
			continue
		}
		for dt := range 2 {
			for h := range 24 {
				fleetS.hod[dt][h] += own[i].hod[dt][h] * ownHODN[i][dt][h]
				wHOD[dt][h] += ownHODN[i][dt][h]
			}
		}
		for d := range 7 {
			fleetS.dow[d] += own[i].dow[d] * ownDOWN[i][d]
			wDOW[d] += ownDOWN[i][d]
		}
	}
	// The days behind each fleet factor: distinct days observed, by
	// weekday and by day type.
	var dayN [7]float64
	var typeDays [2]float64
	for _, wd := range days {
		dayN[wd]++
		typeDays[weekend(wd)]++
	}
	target, kHOD, kDOW := flatFactors(), flatHODDays, flatDOWDays
	if season.Prior != nil {
		target, kHOD, kDOW = split(&season.Prior.Shape), priorHODDays, priorDOWDays
	}
	var fleet factors
	for h := range 24 {
		fleet.hod[0][h] = shrink(ratioOr1(fleetS.hod[0][h], wHOD[0][h]), typeDays[0], target.hod[0][h], kHOD)
	}
	if season.Prior == nil {
		// With no prior, a weekend's hours borrow the weekday's cycle:
		// a fleet with two weekends has seen too few to stand alone.
		target.hod[1] = fleet.hod[0]
	}
	for h := range 24 {
		fleet.hod[1][h] = shrink(ratioOr1(fleetS.hod[1][h], wHOD[1][h]), typeDays[1], target.hod[1][h], kHOD)
	}
	for d := range 7 {
		fleet.dow[d] = shrink(ratioOr1(fleetS.dow[d], wDOW[d]), dayN[d], target.dow[d], kDOW)
	}

	out := SeasonFit{Models: make([]*SeasonalModel, len(series)), Fleet: compose(fleet, season.Mode), FleetDays: len(days)}
	for i, s := range series {
		if tallies[i].count < MinHistory {
			continue
		}
		var f factors
		for dt := range 2 {
			for h := range 24 {
				f.hod[dt][h] = shrink(own[i].hod[dt][h], ownHODN[i][dt][h], fleet.hod[dt][h], poolHOD)
			}
		}
		for d := range 7 {
			f.dow[d] = shrink(own[i].dow[d], ownDOWN[i][d], fleet.dow[d], poolDOW)
		}
		m := &SeasonalModel{Resid: map[int64]*[24]float64{}, Observed: tallies[i].count, Mode: season.Mode, Shape: compose(f, season.Mode)}
		// Level: exponentially weighted mean of deseasonalised use, the
		// newest hours weighing most.
		var num, den float64
		last := len(s) - 1
		for t := first[i]; t < len(s); t++ {
			if math.IsNaN(s[t]) {
				continue
			}
			at := start.Add(time.Duration(t) * time.Hour)
			w := math.Exp2(-float64(last-t) / levelHalfLife)
			num += w * s[t]
			den += w * m.Shape[weekHour(at)]
		}
		if den > 0 {
			m.Level = num / den
		}
		for t := first[i]; t < len(s); t++ {
			if math.IsNaN(s[t]) {
				continue
			}
			at := start.Add(time.Duration(t) * time.Hour)
			d := unixDay(at)
			day := m.Resid[d]
			if day == nil {
				day = new([24]float64)
				for h := range day {
					day[h] = math.NaN()
				}
				m.Resid[d] = day
			}
			e := s[t] - m.Mean(at)
			day[at.Hour()] = e
			m.Pool = append(m.Pool, e)
		}
		m.LevelSE = levelSE(m)
		out.Models[i] = m
	}
	return out
}

// FitWeekPrior learns a WeekPrior from hourly use from start (NaN where
// unread): each hour of the week's mean use over the overall mean. It
// returns nil with under two weeks of observed hours.
func FitWeekPrior(start time.Time, hours []float64, source string) *WeekPrior {
	var t tally
	for k, v := range hours {
		if math.IsNaN(v) {
			continue
		}
		w := weekHour(start.Add(time.Duration(k) * time.Hour))
		t.sum[w] += v
		t.n[w]++
		t.total += v
		t.count++
	}
	if t.count < 14*24 || t.total <= 0 {
		return nil
	}
	end := start.Add(time.Duration(len(hours)) * time.Hour)
	p := &WeekPrior{From: start, To: end, Days: int(math.Round(end.Sub(start).Hours() / 24)), Source: source}
	mean := t.total / float64(t.count)
	for w := range 168 {
		p.Shape[w] = 1
		if t.n[w] > 0 {
			p.Shape[w] = t.sum[w] / t.n[w] / mean
		}
	}
	return p
}

// levelSE is the level's standard error: the spread of whole days' mean
// residual over the root of the days the level averages. Whole days carry
// the hours' autocorrelation, which an hourly standard error would miss.
// With fewer than two well-read days it is the hourly residuals' spread.
func levelSE(m *SeasonalModel) float64 {
	// Days in order: a map's random order would change the sums' last bits
	// from run to run, and a seed must give the same result.
	var sums []float64
	for _, d := range slices.Sorted(maps.Keys(m.Resid)) {
		day := m.Resid[d]
		s, n := 0.0, 0
		for _, e := range day {
			if !math.IsNaN(e) {
				s += e
				n++
			}
		}
		if n >= 20 {
			sums = append(sums, s/float64(n))
		}
	}
	if len(sums) < 2 {
		return stddev(m.Pool)
	}
	return stddev(sums) / math.Sqrt(min(float64(len(sums)), levelDays))
}

func stddev(vs []float64) float64 {
	if len(vs) < 2 {
		return 0
	}
	mean := 0.0
	for _, v := range vs {
		mean += v
	}
	mean /= float64(len(vs))
	ss := 0.0
	for _, v := range vs {
		ss += (v - mean) * (v - mean)
	}
	return math.Sqrt(ss / float64(len(vs)-1))
}

func ratioOr1(sum, w float64) float64 {
	if w <= 0 {
		return 1
	}
	return sum / w
}
