package forecast

import (
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Monte Carlo outlook: many simulated futures of every account's window up
// to its reset, from the seasonal model (seasonal.go) and its replayed
// residuals. Each path draws one sequence of historical hours and replays
// them for every account at once, so a busy day is busy for every account in
// that path, as it was in history. Within a pool, each account first serves
// its own forecast use; whatever it cannot (it is at its ceiling), and the
// use of accounts moved out of the pool, spills to the pool's other
// accounts, soonest reset first, as routing spends expiring quota first. Use
// no account can take is the pool's shortfall. An account with a short
// (burst) window serves only up to the room in both windows (short.go), so a
// pool refuses requests while it still has long-window quota when its short
// windows are full.
//
// A pool's own subscription accounts serve first, then lenders (Lend set: a
// protected account above what its owner keeps, lend.go), then prepaid
// credit. A lender's own use is its owner's: it is served from the whole
// window first, never spills and is no demand of the pool's, so the pool
// refuses only when the borrowers' use outruns everything it may use.

// DefaultBlockHours is the mean length of a replayed block of history. A
// block keeps the hours' order, so an afternoon that ran hot stays hot for
// hours, not one hour at a time; geometric block lengths make the bootstrap
// stationary (Politis and Romano).
const DefaultBlockHours = 24.0

// HitSlack is how close to its ceiling an account counts as having reached
// it: readings are commonly rounded to a percent.
const HitSlack = 0.005

// MCAccount is one account of a Monte Carlo run.
type MCAccount struct {
	// Provider and Pool are opaque labels; pools are keyed by both.
	Provider, Pool string
	// Origin is the pool whose demand the account's model carries: the pool
	// it is in now. An account moved to another pool (Pool) takes its
	// capacity there; its use stays with Origin, whose other accounts then
	// serve it. "" with no model.
	Origin string
	// Weight is the account's size in its pool's unit.
	Weight float64
	// U is the long window's utilization now; Ceiling the most routing uses
	// of it.
	U, Ceiling float64
	// Reset is the window's next reset (zero when unknown) and Window its
	// length; each reset starts a whole new window. Without a Window, no
	// reset after Reset is known.
	Reset  time.Time
	Window time.Duration
	// Model is the account's use model; nil for an account with no use of
	// its own (too little history, or an account that is new).
	Model *SeasonalModel
	// Spread scales the model's noise (residuals and level error), as
	// BacktestResult.Spread calibrates it. 0 means 1.
	Spread float64
	// Scale multiplies the account's simulated use, as Demand does for every
	// account, so a caller can start a pool's use at the level it ran at
	// over the last hours. 0 means 1.
	Scale float64
	// ClaimAt, when set, is when a one-off reset is redeemed: the window's
	// use goes to zero then, and its natural reset still comes at Reset. The
	// short window starts afresh too, so a claim adds one short window's
	// worth of serving at once, not the whole long window.
	ClaimAt time.Time
	// Short is the account's short window, which limits it beside the long
	// one; a zero Cap leaves it out.
	Short ShortLimit
	// Lend, when set, makes the account a lender (see the pool above): its
	// own use may take the whole window, others' only what Lend leaves.
	// Ceiling is then only what the account lends now, for Capacity.
	Lend *Lend
	// Credit marks a prepaid allowance: served after every subscription
	// account.
	Credit bool
	// From is when the account can serve again after a hold or a cooldown;
	// before it it serves nothing, its own use spilling to the pool's
	// others, and a lender lends nothing (its owner's use goes on). Zero:
	// now.
	From time.Time
}

// spillRank orders a pool's accounts for others' use: its own
// subscriptions, then lenders, then prepaid credit.
func (a MCAccount) spillRank() int {
	switch {
	case a.Credit:
		return 2
	case a.Lend != nil:
		return 1
	}
	return 0
}

// MCConfig sets up a run.
type MCConfig struct {
	Now   time.Time
	Hours int
	Paths int
	Seed  uint64
	// Demand multiplies every account's simulated use (1 = as forecast).
	Demand float64
	// BlockHours is the mean replayed block; DefaultBlockHours when 0.
	BlockHours float64
	// NoFans skips the percentile fans (Fan stays nil), for runs that only
	// need the odds.
	NoFans bool
}

// MCAccountResult is one account's outlook.
type MCAccountResult struct {
	// Fan is the utilisation at Now + h hours, h = 0..Hours.
	Fan []Band
	// PHit is the share of paths in which the account reached its ceiling
	// before its first reset (before the horizon when it has none), and
	// HitHours when.
	PHit     float64
	HitHours Band
	// ResetIn is the hours to the first natural reset within the horizon, +Inf when none; Waste the expected share of the window
	// left unused below the ceiling then (lost: use it or lose it).
	ResetIn float64
	Waste   float64
}

// MCPoolResult is one pool's outlook. Amounts are in the pool's unit.
type MCPoolResult struct {
	Provider, Pool string
	// Fan is the capacity-weighted mean utilisation at Now + h hours.
	Fan []Band
	// Deadline is the hours to the pool's last reset (by which every
	// account has a fresh window), capped at the horizon.
	Deadline float64
	// PRunOut is the share of paths in which the pool's long-window
	// headroom fell under DefaultRunout of an average account before
	// Deadline, or its demand went unserved with no account left with long
	// window room, and RunOutHours when it first did.
	PRunOut     float64
	RunOutHours Band
	// PRefuse is the share of paths in which, within the horizon, more than
	// RefusalShare of an hour's demand went unserved because no account had
	// room in both its windows, and RefuseHours when that first happened:
	// the start of that hour, so 0 means refusing now.
	PRefuse     float64
	RefuseHours Band
	// Shortfall is the expected use no account could serve within the
	// horizon; Waste the expected capacity left unused at the accounts'
	// first resets.
	Shortfall float64
	Waste     float64
	// Capacity is the accounts' windows up to their ceilings.
	Capacity float64
}

// MCResult is a run's outlook. Accounts are in input order.
type MCResult struct {
	Accounts []MCAccountResult
	Pools    []MCPoolResult
	// Providers is, per provider, the share of paths in which any of its
	// pools ran out before its deadline.
	Providers map[string]float64
}

type poolKey struct{ provider, pool string }

// replay draws the historical hour each simulated hour replays: a new
// random day (at the same hour of day) with probability 1/block, else the
// hour after the last one. For flat models the new hour is random too, or
// the replayed residuals would carry the daily cycle the model left out.
type replay struct {
	days    []int64
	block   float64
	anyHour bool
	day     int64
	hour    int
	fresh   bool
	// z is the path's level draw, in standard errors: one for every
	// account, as a busy week is busy for the fleet.
	z float64
}

func newReplay(models []*SeasonalModel, block float64) *replay {
	seen := map[int64]bool{}
	anyHour := false
	for _, m := range models {
		if m == nil {
			continue
		}
		anyHour = m.Mode == SeasonFlat
		for d := range m.Resid {
			seen[d] = true
		}
	}
	days := make([]int64, 0, len(seen))
	for d := range seen {
		days = append(days, d)
	}
	slices.Sort(days)
	if block <= 0 {
		block = DefaultBlockHours
	}
	return &replay{days: days, block: block, anyHour: anyHour}
}

// begin starts a path.
func (r *replay) begin(rng *rand.Rand) {
	r.fresh, r.z = false, rng.NormFloat64()
}

// next moves to the hour replayed for a simulated hour starting at hour of
// day hod (UTC).
func (r *replay) next(rng *rand.Rand, hod int) {
	if len(r.days) == 0 {
		return
	}
	if !r.fresh || rng.Float64() < 1/r.block {
		r.day, r.hour, r.fresh = r.days[rng.IntN(len(r.days))], hod, true
		if r.anyHour {
			r.hour = rng.IntN(24)
		}
		return
	}
	r.hour++
	if r.hour == 24 {
		r.day, r.hour = r.day+1, 0
	}
}

// draw is m's simulated use in an hour of the week (weekday*24 + hour,
// UTC): its mean at the path's level plus the replayed hour's residual (a
// random one of its residuals where it has none), the noise times spread,
// all times demand, floored at 0.
func (r *replay) draw(rng *rand.Rand, m *SeasonalModel, slot int, demand, spread float64) float64 {
	e := math.NaN()
	if day := m.Resid[r.day]; day != nil && len(r.days) > 0 {
		e = day[r.hour]
	}
	if math.IsNaN(e) {
		e = 0
		if len(m.Pool) > 0 {
			e = m.Pool[rng.IntN(len(m.Pool))]
		}
	}
	shape := m.Shape[slot]
	return max(demand*((m.Level+spread*r.z*m.LevelSE)*shape+spread*e), 0)
}

// MonteCarlo runs cfg.Paths simulated futures of the accounts and returns
// each account's, pool's and provider's outlook. The same seed and input
// give the same result.
func MonteCarlo(accts []MCAccount, cfg MCConfig) MCResult {
	hours, paths := max(cfg.Hours, 1), max(cfg.Paths, 1)
	now := cfg.Now
	if cfg.Demand <= 0 {
		cfg.Demand = 1
	}
	models := make([]*SeasonalModel, len(accts))
	for i, a := range accts {
		models[i] = a.Model
	}

	// Pools, in first-seen order, with their members sorted by first reset
	// (the order spill is served in), and each account's index.
	var keys []poolKey
	members := map[poolKey][]int{}
	for i, a := range accts {
		k := poolKey{a.Provider, a.Pool}
		if _, ok := members[k]; !ok {
			keys = append(keys, k)
		}
		members[k] = append(members[k], i)
	}
	firstReset := func(a MCAccount) time.Time { return a.Reset }
	horizonEnd := now.Add(time.Duration(hours) * time.Hour)
	out := MCResult{Accounts: make([]MCAccountResult, len(accts)), Providers: map[string]float64{}}
	type poolState struct {
		res       *MCPoolResult
		idx       []int
		capacity  float64
		threshold float64
		deadline  float64
		weight    float64
		fan       [][]float32
		runout    []float64
		refuse    []float64
		shortfall float64
		waste     float64
	}
	pools := make([]*poolState, len(keys))
	for gi, k := range keys {
		idx := slices.Clone(members[k])
		slices.SortStableFunc(idx, func(a, b int) int {
			if d := accts[a].spillRank() - accts[b].spillRank(); d != 0 {
				return d
			}
			ra, rb := firstReset(accts[a]), firstReset(accts[b])
			switch {
			case ra.IsZero() && rb.IsZero():
				return 0
			case ra.IsZero():
				return 1
			case rb.IsZero():
				return -1
			}
			return ra.Compare(rb)
		})
		g := &poolState{res: &MCPoolResult{Provider: k.provider, Pool: k.pool}, idx: idx, runout: make([]float64, paths), refuse: make([]float64, paths)}
		last := time.Time{}
		unknown := false
		for _, i := range idx {
			a := accts[i]
			g.capacity += a.Weight * a.Ceiling
			g.weight += a.Weight
			if r := firstReset(a); r.IsZero() {
				unknown = true
			} else if r.After(last) {
				last = r
			}
		}
		g.threshold = DefaultRunout * g.weight / float64(len(idx))
		g.deadline = float64(hours)
		if !unknown && !last.IsZero() && last.Before(horizonEnd) {
			g.deadline = max(last.Sub(now).Hours(), 0)
		}
		if !cfg.NoFans {
			g.fan = make([][]float32, hours+1)
			for h := range g.fan {
				g.fan[h] = make([]float32, paths)
			}
		}
		pools[gi] = g
	}
	poolIndex := map[poolKey]int{}
	for gi, k := range keys {
		poolIndex[k] = gi
	}

	var fan [][][]float32
	if !cfg.NoFans {
		fan = make([][][]float32, len(accts))
	}
	hit := make([][]float64, len(accts))
	waste := make([]float64, len(accts))
	for i := range accts {
		if fan != nil {
			fan[i] = make([][]float32, hours+1)
			for h := range fan[i] {
				fan[i][h] = make([]float32, paths)
			}
		}
		hit[i] = make([]float64, paths)
		r := firstReset(accts[i])
		out.Accounts[i].ResetIn = math.Inf(1)
		if !r.IsZero() && r.Before(horizonEnd) {
			out.Accounts[i].ResetIn = max(r.Sub(now).Hours(), 0)
		}
	}
	// The hours' clock, computed once: when each starts and ends, its hour
	// of day and its hour of the week.
	at := make([]time.Time, hours)
	ends := make([]time.Time, hours)
	hod := make([]int, hours)
	slot := make([]int, hours)
	for h := range hours {
		at[h] = now.Add(time.Duration(h) * time.Hour)
		ends[h] = at[h].Add(time.Hour)
		t := at[h].UTC()
		hod[h], slot[h] = t.Hour(), weekHour(t)
	}
	shared := newReplay(models, cfg.BlockHours)

	// Paths run on several workers. Each path has its own random stream,
	// seeded by its number, and writes only its own column of the outputs;
	// each worker sums its paths' shortfall and waste, merged in worker
	// order, so a seed gives the same result whatever the scheduling.
	type worker struct {
		u                []float64
		short            []ShortLimit
		demand           []float64
		reset            []time.Time
		claimed, first   []bool
		use, excess      []float64
		ranOut           []bool
		rp               replay
		waste, shortfall []float64
		providerHits     map[string]int
	}
	workers := min(runtime.GOMAXPROCS(0), max(1, paths/32))
	ws := make([]*worker, workers)
	for w := range ws {
		ws[w] = &worker{
			u: make([]float64, len(accts)), short: make([]ShortLimit, len(accts)), demand: make([]float64, len(pools)), reset: make([]time.Time, len(accts)),
			claimed: make([]bool, len(accts)), first: make([]bool, len(accts)),
			use: make([]float64, len(accts)), excess: make([]float64, len(pools)), ranOut: make([]bool, len(pools)),
			rp: *shared, waste: make([]float64, len(accts)), shortfall: make([]float64, len(pools)), providerHits: map[string]int{},
		}
	}
	run := func(wk *worker, p int) {
		u, short, reset, claimed, first, use, excess, ranOut, rp := wk.u, wk.short, wk.reset, wk.claimed, wk.first, wk.use, wk.excess, wk.ranOut, &wk.rp
		rng := rand.New(rand.NewPCG(cfg.Seed, uint64(p)+1))
		rp.begin(rng)
		for i, a := range accts {
			u[i], reset[i], claimed[i], first[i] = a.U, a.Reset, a.ClaimAt.IsZero(), false
			short[i] = a.Short.at(now)
			// WHY: a claim made now empties the window before anything is
			// counted, or a pool that is out now reads as out even with it.
			if !claimed[i] && !a.ClaimAt.After(cfg.Now) {
				claimed[i], u[i] = true, 0
				short[i].U, short[i].Reset = 0, time.Time{}
			}
			hit[i][p] = math.Inf(1)
			if u[i] >= a.Ceiling-HitSlack && (out.Accounts[i].ResetIn > 0) {
				hit[i][p] = 0
			}
			if fan != nil {
				fan[i][0][p] = float32(u[i])
			}
		}
		for gi, g := range pools {
			ranOut[gi] = false
			g.runout[p], g.refuse[p] = math.Inf(1), math.Inf(1)
			left, used := 0.0, 0.0
			for _, i := range g.idx {
				left += accts[i].Weight * max(accts[i].Ceiling-u[i], 0)
				used += accts[i].Weight * u[i]
			}
			if left < g.threshold && g.deadline > 0 {
				ranOut[gi], g.runout[p] = true, 0
			}
			if g.fan != nil {
				g.fan[0][p] = float32(used / g.weight)
			}
		}
		for h := range hours {
			end := ends[h]
			rp.next(rng, hod[h])
			// Resets and claims due within the hour happen at its start. A
			// short window is a few hours long, so its reset is rounded to
			// the nearer hour instead.
			mid := at[h].Add(30 * time.Minute)
			for i, a := range accts {
				short[i] = short[i].at(mid)
				if !claimed[i] && !a.ClaimAt.After(end) {
					claimed[i], u[i] = true, 0
					short[i].U, short[i].Reset = 0, time.Time{}
				}
				for !reset[i].IsZero() && !reset[i].After(end) {
					if !first[i] {
						first[i] = true
						wk.waste[i] += a.Weight * max(a.Ceiling-u[i], 0)
					}
					u[i], reset[i] = 0, nextReset(reset[i], a.Window)
				}
			}
			clear(excess)
			clear(use)
			clear(wk.demand)
			for i, a := range accts {
				if a.Model == nil {
					continue
				}
				spread := a.Spread
				if spread <= 0 {
					spread = 1
				}
				scale := a.Scale
				if scale <= 0 {
					scale = 1
				}
				d := a.Weight * rp.draw(rng, a.Model, slot[h], cfg.Demand*scale, spread)
				if a.Origin == a.Pool {
					use[i] = d
					if a.Lend == nil {
						wk.demand[poolIndex[poolKey{a.Provider, a.Pool}]] += d
					}
				} else if gi, ok := poolIndex[poolKey{a.Provider, a.Origin}]; ok {
					excess[gi] += d
					wk.demand[gi] += d
				}
			}
			for gi, g := range pools {
				// An account serves up to the room in both its windows; a
				// lender serves others only above what its owner keeps.
				ceiling := func(i int) float64 {
					a := accts[i]
					if a.Lend == nil {
						return a.Ceiling
					}
					keep, _ := a.Lend.Keep(UntilReset(reset[i], at[h]))
					return 1 - keep
				}
				room := func(i int) float64 {
					a := accts[i]
					if at[h].Before(a.From) {
						return 0
					}
					if a.Lend != nil {
						return a.Weight * a.Lend.lendRoom(u[i], short[i], UntilReset(reset[i], at[h]))
					}
					return a.Weight * min(max(a.Ceiling-u[i], 0), short[i].room())
				}
				serve := func(i int, d float64) {
					u[i] += d / accts[i].Weight
					short[i].use(d/accts[i].Weight, at[h])
				}
				spill := excess[gi]
				for _, i := range g.idx {
					if accts[i].Lend != nil {
						// The owner's own use: no reserve limits it, and what
						// the account cannot take is not the pool's to serve.
						serve(i, min(use[i], accts[i].Weight*ownRoom(u[i], short[i])))
						continue
					}
					served := min(use[i], room(i))
					spill += use[i] - served
					serve(i, served)
				}
				left, longRoom := 0.0, false
				for _, i := range g.idx {
					if r := room(i); spill > 0 && r > 0 {
						served := min(spill, r)
						spill -= served
						serve(i, served)
					}
					a := accts[i]
					l := a.Weight * max(ceiling(i)-u[i], 0)
					left += l
					longRoom = longRoom || l > 1e-9
				}
				wk.shortfall[gi] += spill
				// WHY: demand a short window turns away while long-window
				// room is left is a refusal, not the long window running out.
				if !ranOut[gi] && (left < g.threshold || spill > 1e-12 && !longRoom) && float64(h+1) <= g.deadline+1e-9 {
					ranOut[gi], g.runout[p] = true, float64(h+1)
				}
				if math.IsInf(g.refuse[p], 1) && spill > 1e-12 && spill > RefusalShare*wk.demand[gi] {
					g.refuse[p] = float64(h)
				}
				if g.fan != nil {
					used := 0.0
					for _, i := range g.idx {
						used += accts[i].Weight * u[i]
					}
					g.fan[h+1][p] = float32(used / g.weight)
				}
			}
			for i, a := range accts {
				if fan != nil {
					fan[i][h+1][p] = float32(u[i])
				}
				if math.IsInf(hit[i][p], 1) && !first[i] && u[i] >= a.Ceiling-HitSlack {
					hit[i][p] = float64(h + 1)
				}
			}
		}
		var counted []string
		for gi, g := range pools {
			if ranOut[gi] && !slices.Contains(counted, g.res.Provider) {
				counted = append(counted, g.res.Provider)
				wk.providerHits[g.res.Provider]++
			}
		}
	}
	var wg sync.WaitGroup
	for w, wk := range ws {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := w; p < paths; p += workers {
				run(wk, p)
			}
		}()
	}
	wg.Wait()
	providerHits := map[string]int{}
	for _, wk := range ws {
		for i, v := range wk.waste {
			waste[i] += v
		}
		for gi, v := range wk.shortfall {
			pools[gi].shortfall += v
		}
		for prov, n := range wk.providerHits {
			providerHits[prov] += n
		}
	}

	for i, a := range accts {
		r := &out.Accounts[i]
		if fan != nil {
			r.Fan = bands(fan[i])
		}
		r.HitHours, r.PHit = timeBand(hit[i])
		r.Waste = math.NaN()
		if !math.IsInf(r.ResetIn, 1) && a.Weight > 0 {
			r.Waste = waste[i] / float64(paths) / a.Weight
		}
	}
	for _, g := range pools {
		res := g.res
		if g.fan != nil {
			res.Fan = bands(g.fan)
		}
		res.Deadline = g.deadline
		res.RunOutHours, res.PRunOut = timeBand(g.runout)
		res.RefuseHours, res.PRefuse = timeBand(g.refuse)
		res.Shortfall = g.shortfall / float64(paths)
		res.Capacity = g.capacity
		for _, i := range g.idx {
			res.Waste += waste[i] / float64(paths)
		}
		out.Pools = append(out.Pools, *res)
		if _, ok := out.Providers[res.Provider]; !ok {
			out.Providers[res.Provider] = float64(providerHits[res.Provider]) / float64(paths)
		}
	}
	return out
}

// nextReset is the reset after one at r of a window of length w; zero
// (unknown) when w is.
func nextReset(r time.Time, w time.Duration) time.Time {
	if w <= 0 {
		return time.Time{}
	}
	return r.Add(w)
}

// UntilReset is the time from t to reset; 0 (the reserve holds) when the
// reset is unknown.
func UntilReset(reset, t time.Time) time.Duration {
	if reset.IsZero() {
		return 0
	}
	return reset.Sub(t)
}

// bands is each hour's percentiles across paths.
func bands(byHour [][]float32) []Band {
	out := make([]Band, len(byHour))
	buf := make([]float64, 0)
	for h, vs := range byHour {
		buf = buf[:0]
		for _, v := range vs {
			buf = append(buf, float64(v))
		}
		slices.Sort(buf)
		out[h] = Band{quantile(buf, 0.1), quantile(buf, 0.5), quantile(buf, 0.9)}
	}
	return out
}

// timeBand is the percentiles of event times (+Inf for paths where it did
// not happen) and the share of paths where it did.
func timeBand(ts []float64) (Band, float64) {
	s := slices.Clone(ts)
	slices.Sort(s)
	n := 0
	for _, t := range s {
		if !math.IsInf(t, 1) {
			n++
		}
	}
	at := func(q float64) float64 {
		k := int(math.Ceil(q*float64(len(s)))) - 1
		return s[min(max(k, 0), len(s)-1)]
	}
	return Band{at(0.1), at(0.5), at(0.9)}, float64(n) / float64(len(s))
}

// BacktestResult measures the model out of sample: how its forecasts of a
// pool's use over the next Horizon hours did against what followed, at
// Origins past points. Amounts are fractions of the pool's capacity.
type BacktestResult struct {
	Origins int
	Horizon int
	// Coverage is how often the actual use fell inside the model's raw
	// p10–p90 band (0.8 when calibrated).
	Coverage float64
	// Spread is the factor that widens (or narrows) the band around the
	// median so it holds 80% of the origins (split conformal calibration),
	// and Calibrated the coverage of the widened band, each origin judged
	// by the factor the other origins give (leave one out), so it is out
	// of sample. Spread is 1 and Calibrated equals Coverage with too few
	// origins.
	Spread     float64
	Calibrated float64
	// Within is the error of the median forecast that 80% of origins came
	// within; CRPS the mean continuous ranked probability score of the
	// horizon's total, and HourCRPS that of each hour's use (the timing).
	Within   float64
	CRPS     float64
	HourCRPS float64
	// Seasonality scores the same origins without the weekly pattern
	// (daily) and with no season at all (flat), weekly (this model) first.
	// Empty when Origins is 0.
	Seasonality []SeasonScore
}

// SeasonScore is the backtest of one season mode.
type SeasonScore struct {
	Mode     string
	CRPS     float64
	HourCRPS float64
}

// Backtest origins: every backtestStride hours back from the end, at most
// backtestOrigins, each with at least backtestMinHistory hours before it.
const (
	backtestStride     = 24
	backtestOrigins    = 14
	backtestMinHistory = 72
	// MinBacktestOrigins is the fewest origins a backtest needs to say
	// anything.
	MinBacktestOrigins = 3
)

// Backtest replays the forecast of a pool's total use (each account's
// series times its weight) over the next horizon hours from past origins,
// fitting the model on the hours before each origin only. capacity scales
// the errors; an origin whose following hours are mostly unobserved is
// skipped. The prior is used only at origins after it was learned, so it
// never carries the future in. Each origin is also forecast by the daily
// and flat modes, on the same hours and random streams.
func Backtest(start time.Time, series [][]float64, weights []float64, capacity float64, horizon, paths int, seed uint64, prior *WeekPrior) BacktestResult {
	out := BacktestResult{Horizon: horizon, Spread: 1}
	if len(series) == 0 || capacity <= 0 {
		return out
	}
	modes := []SeasonMode{SeasonWeekly, SeasonDaily, SeasonFlat}
	scores := make([]SeasonScore, len(modes))
	n := len(series[0])
	var covered int
	var errs, need []float64
	for k := range backtestOrigins {
		o := n - horizon - k*backtestStride
		if o < backtestMinHistory {
			break
		}
		train := make([][]float64, len(series))
		for i, s := range series {
			train[i] = s[:o]
		}
		origin := start.Add(time.Duration(o) * time.Hour)
		season := Season{}
		if prior != nil && !origin.Before(prior.To) {
			season.Prior = prior
		}
		models := FitSeasonal(start, train, season).Models
		// What happened, hour by hour; an unread hour counts the weekly
		// model's mean for it.
		actual := make([]float64, horizon)
		observed, possible := 0, 0
		for i, m := range models {
			if m == nil {
				continue
			}
			for h := range horizon {
				possible++
				v := series[i][o+h]
				if math.IsNaN(v) {
					v = m.Mean(start.Add(time.Duration(o+h) * time.Hour))
				} else {
					observed++
				}
				actual[h] += weights[i] * v
			}
		}
		if possible == 0 || float64(observed) < 0.8*float64(possible) {
			continue
		}
		total := 0.0
		for _, v := range actual {
			total += v
		}
		for mi, mode := range modes {
			if mode != SeasonWeekly {
				season.Mode = mode
				models = FitSeasonal(start, train, season).Models
			}
			sims, hourly := simulateTotal(start, models, weights, o, horizon, paths, seed)
			slices.Sort(sims)
			scores[mi].CRPS += sampleCRPS(sims, total) / capacity
			hc := 0.0
			for h := range horizon {
				slices.Sort(hourly[h])
				hc += sampleCRPS(hourly[h], actual[h])
			}
			scores[mi].HourCRPS += hc / float64(horizon) / capacity
			if mode != SeasonWeekly {
				continue
			}
			lo, mid, hi := quantile(sims, 0.1), quantile(sims, 0.5), quantile(sims, 0.9)
			if total >= lo && total <= hi {
				covered++
			}
			errs = append(errs, math.Abs(total-mid)/capacity)
			need = append(need, spreadNeeded(lo, mid, hi, total))
		}
		out.Origins++
	}
	if out.Origins == 0 {
		return out
	}
	for mi, mode := range modes {
		scores[mi].Mode = mode.String()
		scores[mi].CRPS /= float64(out.Origins)
		scores[mi].HourCRPS /= float64(out.Origins)
	}
	out.Seasonality = scores
	out.CRPS, out.HourCRPS = scores[0].CRPS, scores[0].HourCRPS
	slices.Sort(errs)
	out.Coverage = float64(covered) / float64(out.Origins)
	out.Calibrated = out.Coverage
	if out.Origins >= MinBacktestOrigins {
		out.Spread = conformal(need)
		held := 0
		for i := range need {
			others := append(slices.Clone(need[:i]), need[i+1:]...)
			if need[i] <= conformal(others) {
				held++
			}
		}
		out.Calibrated = float64(held) / float64(out.Origins)
	}
	out.Within = quantile(errs, 0.8)
	return out
}

// simulateTotal draws paths of the weighted total use over horizon hours
// from hour o: each path's total, and each hour's use across paths.
func simulateTotal(start time.Time, models []*SeasonalModel, weights []float64, o, horizon, paths int, seed uint64) (sims []float64, hourly [][]float64) {
	rp := newReplay(models, 0)
	sims = make([]float64, paths)
	hourly = make([][]float64, horizon)
	for h := range hourly {
		hourly[h] = make([]float64, paths)
	}
	for p := range sims {
		rng := rand.New(rand.NewPCG(seed+uint64(o), uint64(p)+1))
		rp.begin(rng)
		for h := range horizon {
			at := start.Add(time.Duration(o+h) * time.Hour).UTC()
			rp.next(rng, at.Hour())
			slot := weekHour(at)
			for i, m := range models {
				if m != nil {
					v := weights[i] * rp.draw(rng, m, slot, 1, 1)
					sims[p] += v
					hourly[h][p] += v
				}
			}
		}
	}
	return sims, hourly
}

// Spread bounds: the band is never narrowed below 0.8 of the model's nor
// widened beyond 4 times it.
const (
	minBandScale = 0.8
	maxBandScale = 4.0
)

// spreadNeeded is the factor the band's half (lo to mid, or mid to hi, on
// the side the outcome fell) must be scaled by to reach the outcome.
func spreadNeeded(lo, mid, hi, y float64) float64 {
	half := hi - mid
	if y < mid {
		half = mid - lo
	}
	d := math.Abs(y - mid)
	if half <= 0 {
		if d == 0 {
			return 0
		}
		return math.Inf(1)
	}
	return d / half
}

// conformal is the split conformal factor for an 80% band: the
// ceil(0.8(n+1))-th smallest of the factors the origins needed, clamped.
func conformal(need []float64) float64 {
	s := slices.Clone(need)
	slices.Sort(s)
	k := int(math.Ceil(0.8*float64(len(s)+1))) - 1
	f := maxBandScale
	if k < len(s) {
		f = s[max(k, 0)]
	}
	return min(max(f, minBandScale), maxBandScale)
}

// sampleCRPS is the continuous ranked probability score of sorted samples
// against an outcome: E|X-y| - E|X-X'|/2.
func sampleCRPS(sorted []float64, y float64) float64 {
	n := float64(len(sorted))
	var a, b float64
	for i, x := range sorted {
		a += math.Abs(x - y)
		b += (2*float64(i) - n + 1) * x
	}
	return a/n - b/(n*n)
}
