package forecast

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// mcStart is a Monday 00:00 UTC, so synthetic days line up with UTC days.
var mcStart = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

// synthetic is days of hourly use: mean(hour) plus Gaussian noise of sd,
// floored at 0.
func synthetic(days int, mean func(hour int) float64, sd float64, seed uint64) []float64 {
	rng := rand.New(rand.NewPCG(seed, 7))
	out := make([]float64, days*24)
	for t := range out {
		out[t] = max(mean(t%24)+rng.NormFloat64()*sd, 0)
	}
	return out
}

func flat(v float64) func(int) float64 { return func(int) float64 { return v } }

func office(hour int) float64 {
	if hour >= 8 && hour < 20 {
		return 0.012
	}
	return 0.002
}

func TestFitSeasonalPoolsTheShapeIntoAThinAccount(t *testing.T) {
	long := synthetic(21, office, 0.001, 1)
	// The thin account was read for its last 8 hours only, all at night.
	thin := make([]float64, len(long))
	for i := range thin {
		thin[i] = math.NaN()
	}
	for i := len(thin) - 8; i < len(thin); i++ {
		thin[i] = 0.002
	}
	none := make([]float64, len(long))
	for i := range none {
		none[i] = math.NaN()
	}
	ms := FitSeasonal(mcStart, [][]float64{long, thin, none}, Season{}).Models
	if ms[0] == nil || ms[1] == nil || ms[2] != nil {
		t.Fatalf("models: %v %v %v", ms[0], ms[1], ms[2])
	}
	noon := mcStart.Add(12 * time.Hour)
	night := mcStart.Add(3 * time.Hour)
	if got := ms[0].Mean(noon); math.Abs(got-0.012) > 0.0015 {
		t.Fatalf("long account at noon: %v, want about 0.012", got)
	}
	if got := ms[0].Mean(night); math.Abs(got-0.002) > 0.001 {
		t.Fatalf("long account at night: %v, want about 0.002", got)
	}
	// The thin account never saw a day; it borrows the fleet's shape.
	if r := ms[1].Mean(noon) / ms[1].Mean(night); r < 2 {
		t.Fatalf("thin account's noon/night ratio %v: the pooled shape was not borrowed", r)
	}
	if ms[1].Observed != 8 {
		t.Fatalf("thin account observed %d hours", ms[1].Observed)
	}
}

func oneAccount(m *SeasonalModel, u float64, reset time.Time) []MCAccount {
	return []MCAccount{{Provider: "p1", Pool: "main", Origin: "main", Weight: 1, U: u, Ceiling: 1, Reset: reset, Model: m}}
}

func TestMonteCarloIsDeterministicForASeed(t *testing.T) {
	ms := FitSeasonal(mcStart, [][]float64{synthetic(14, office, 0.003, 2)}, Season{}).Models
	now := mcStart.Add(14 * 24 * time.Hour)
	accts := oneAccount(ms[0], 0.3, now.Add(100*time.Hour))
	cfg := MCConfig{Now: now, Hours: 72, Paths: 200, Seed: 9}
	a, b := MonteCarlo(accts, cfg), MonteCarlo(accts, cfg)
	for h := range a.Accounts[0].Fan {
		if a.Accounts[0].Fan[h] != b.Accounts[0].Fan[h] {
			t.Fatalf("hour %d differs between runs of one seed: %v vs %v", h, a.Accounts[0].Fan[h], b.Accounts[0].Fan[h])
		}
	}
	cfg.Seed = 10
	c := MonteCarlo(accts, cfg)
	if c.Accounts[0].Fan[72] == a.Accounts[0].Fan[72] {
		t.Fatal("another seed gave the identical band")
	}
}

// With independent hourly noise the simulated use over a day is the sum of
// 24 draws: Normal(24 mu, sd sqrt(24)). The bands must match its quantiles.
func TestMonteCarloBandsMatchKnownQuantiles(t *testing.T) {
	const mu, sd = 0.01, 0.003
	ms := FitSeasonal(mcStart, [][]float64{synthetic(28, flat(mu), sd, 3)}, Season{}).Models
	now := mcStart.Add(28 * 24 * time.Hour)
	res := MonteCarlo(oneAccount(ms[0], 0, time.Time{}), MCConfig{Now: now, Hours: 24, Paths: 2000, Seed: 1})
	got := res.Accounts[0].Fan[24]
	daySD := sd * math.Sqrt(24)
	want := Band{24*mu - 1.2816*daySD, 24 * mu, 24*mu + 1.2816*daySD}
	for _, c := range []struct {
		name      string
		got, want float64
	}{{"p10", got.P10, want.P10}, {"p50", got.P50, want.P50}, {"p90", got.P90, want.P90}} {
		if math.Abs(c.got-c.want) > 0.35*daySD {
			t.Errorf("%s = %.4f, want %.4f ± %.4f", c.name, c.got, c.want, 0.35*daySD)
		}
	}
	if res.Accounts[0].PHit != 0 || !math.IsInf(res.Accounts[0].ResetIn, 1) || !math.IsNaN(res.Accounts[0].Waste) {
		t.Fatalf("a quarter-full account with no reset: %+v", res.Accounts[0])
	}
}

func TestBacktestIsCalibratedOnStationaryData(t *testing.T) {
	series := [][]float64{synthetic(28, office, 0.004, 4), synthetic(28, office, 0.004, 5)}
	bt := Backtest(mcStart, series, []float64{1, 1}, 2, 24, 300, 1, nil)
	if bt.Origins < 10 {
		t.Fatalf("only %d origins in four weeks", bt.Origins)
	}
	if bt.Coverage < 0.5 {
		t.Fatalf("p10–p90 covered %.0f%% of origins; want about 80%%", bt.Coverage*100)
	}
	// Conformal calibration widens the band until it holds; judged out of
	// sample (leave one out) it covers about 80%, conservatively.
	if bt.Calibrated < 0.7 || bt.Spread < minBandScale || bt.Spread > 2 {
		t.Fatalf("calibrated coverage %.2f with spread %.2f", bt.Calibrated, bt.Spread)
	}
	// Daily use is 0.168 a window; the error is a small share of the
	// pool's two windows.
	if bt.Within <= 0 || bt.Within > 0.03 || bt.CRPS <= 0 || bt.CRPS > bt.Within {
		t.Fatalf("backtest: %+v", bt)
	}
	if short := Backtest(mcStart, [][]float64{synthetic(3, office, 0.004, 6)}, []float64{1}, 1, 24, 100, 1, nil); short.Origins != 0 {
		t.Fatalf("three days of history backtested %d origins", short.Origins)
	}
}

// Over many synthetic histories, the calibrated spread brings the
// simulated day's p10–p90 band to about 80% coverage of what followed.
func TestCalibratedBandsCoverOutOfSample(t *testing.T) {
	held, n := 0, 0
	for s := range uint64(20) {
		full := synthetic(29, office, 0.004, 200+s)
		hist, next := full[:28*24], full[28*24:]
		bt := Backtest(mcStart, [][]float64{hist}, []float64{1}, 1, 24, 200, 1, nil)
		ms := FitSeasonal(mcStart, [][]float64{hist}, Season{}).Models
		now := mcStart.Add(28 * 24 * time.Hour)
		a := oneAccount(ms[0], 0, time.Time{})
		a[0].Spread = bt.Spread
		band := MonteCarlo(a, MCConfig{Now: now, Hours: 24, Paths: 400, Seed: s}).Accounts[0].Fan[24]
		actual := 0.0
		for _, v := range next {
			actual += v
		}
		if actual >= band.P10 && actual <= band.P90 {
			held++
		}
		n++
	}
	if share := float64(held) / float64(n); share < 0.6 {
		t.Fatalf("calibrated bands held the next day in %d of %d histories", held, n)
	}
}

func TestSampleCRPS(t *testing.T) {
	// A point forecast's CRPS is its absolute error.
	if got := sampleCRPS([]float64{2, 2, 2}, 5); math.Abs(got-3) > 1e-12 {
		t.Fatalf("point CRPS %v", got)
	}
	// Uniform samples on {0,1} against 0: E|X| = 0.5, E|X-X'|/2 = 0.25.
	if got := sampleCRPS([]float64{0, 1}, 0); math.Abs(got-0.25) > 1e-12 {
		t.Fatalf("two-point CRPS %v", got)
	}
}

// A two-account pool using 2% of a window an hour between them, with 30%
// left and a week to its reset, runs out; each what-if moves the odds the
// way it should.
func TestMonteCarloPoolWhatIfs(t *testing.T) {
	ms := FitSeasonal(mcStart, [][]float64{synthetic(14, flat(0.01), 0.002, 7), synthetic(14, flat(0.01), 0.002, 8)}, Season{}).Models
	now := mcStart.Add(14 * 24 * time.Hour)
	reset := now.Add(120 * time.Hour)
	base := []MCAccount{
		{Provider: "p1", Pool: "main", Origin: "main", Weight: 1, U: 0.7, Ceiling: 1, Reset: reset, Model: ms[0]},
		{Provider: "p1", Pool: "main", Origin: "main", Weight: 1, U: 0.7, Ceiling: 1, Reset: reset, Model: ms[1]},
		{Provider: "p1", Pool: "lender", Origin: "lender", Weight: 1, U: 0.1, Ceiling: 1, Reset: reset},
	}
	cfg := MCConfig{Now: now, Hours: 130, Paths: 300, Seed: 1}
	run := func(accts []MCAccount, demand float64) MCPoolResult {
		c := cfg
		c.Demand = demand
		return MonteCarlo(accts, c).Pools[0]
	}
	g := run(base, 1)
	if g.Pool != "main" || g.PRunOut < 0.95 || g.RunOutHours.P50 < 20 || g.RunOutHours.P50 > 40 || g.Deadline != 120 {
		t.Fatalf("baseline main: %+v", g)
	}
	if math.Abs(g.Fan[0].P50-0.7) > 1e-6 || g.Fan[10].P50 <= 0.7 || g.Shortfall <= 0 || g.Capacity != 2 {
		t.Fatalf("baseline fan/shortfall: %+v %v", g.Fan[10], g.Shortfall)
	}
	if tenth := run(base, 0.1); tenth.PRunOut > 0.05 {
		t.Fatalf("a tenth of the demand still runs out: %+v", tenth.PRunOut)
	}
	// Two fresh accounts with no use of their own take the spill.
	fresh := append(append([]MCAccount{}, base...),
		MCAccount{Provider: "p1", Pool: "main", Weight: 1, Ceiling: 1, Reset: now.Add(168 * time.Hour)},
		MCAccount{Provider: "p1", Pool: "main", Weight: 1, Ceiling: 1, Reset: now.Add(168 * time.Hour)})
	if more := run(fresh, 1); more.PRunOut > 0.05 || more.Capacity != 4 {
		t.Fatalf("two more accounts: %+v", more)
	}
	// Claiming a one-off reset on one account now frees its 70%.
	claim := append([]MCAccount{}, base...)
	claim[0].ClaimAt = now
	cl := run(claim, 1)
	if cl.RunOutHours.P50 < g.RunOutHours.P50+20 {
		t.Fatalf("a claimed reset moved the run-out from %v to %v h", g.RunOutHours.P50, cl.RunOutHours.P50)
	}
	// A pool already out now is not out at hour 0 once a reset is claimed now.
	full := append([]MCAccount{}, base...)
	full[0].U, full[1].U = 1, 1
	if out := run(full, 1); out.RunOutHours.P50 != 0 {
		t.Fatalf("a full pool runs out at %v h, want now", out.RunOutHours.P50)
	}
	full[0].ClaimAt = now
	if rescued := run(full, 1); rescued.RunOutHours.P50 < 20 {
		t.Fatalf("claiming now on a full pool still runs out at %v h", rescued.RunOutHours.P50)
	}
	// Moving an account out takes its capacity, not its demand.
	moved := append([]MCAccount{}, base...)
	moved[1].Pool = "lender"
	res := MonteCarlo(moved, cfg)
	if res.Pools[0].Capacity != 1 || res.Pools[0].RunOutHours.P50 >= g.RunOutHours.P50 {
		t.Fatalf("main after moving an account out: %+v", res.Pools[0])
	}
	if res.Providers["p1"] < 0.95 {
		t.Fatalf("provider run-out %v", res.Providers["p1"])
	}
}

func TestMonteCarloAccountHitAndWaste(t *testing.T) {
	ms := FitSeasonal(mcStart, [][]float64{synthetic(14, flat(0.02), 0.002, 9)}, Season{}).Models
	now := mcStart.Add(14 * 24 * time.Hour)
	accts := []MCAccount{
		// Fills in about 15 hours, resets in 40.
		{Provider: "p2", Pool: "main", Origin: "main", Weight: 1, U: 0.7, Ceiling: 1, Reset: now.Add(40 * time.Hour), Model: ms[0]},
		// Idle at 20% and resets in 10 hours: 80% of its window is lost.
		{Provider: "p2", Pool: "spare", Weight: 1, U: 0.2, Ceiling: 1, Reset: now.Add(10 * time.Hour)},
	}
	res := MonteCarlo(accts, MCConfig{Now: now, Hours: 48, Paths: 200, Seed: 2})
	busy, idle := res.Accounts[0], res.Accounts[1]
	if busy.PHit < 0.99 || busy.HitHours.P50 < 12 || busy.HitHours.P50 > 18 || busy.ResetIn != 40 {
		t.Fatalf("busy: hit %v at %+v, reset in %v", busy.PHit, busy.HitHours, busy.ResetIn)
	}
	if math.Abs(busy.Waste) > 1e-9 {
		t.Fatalf("a full account wastes %v", busy.Waste)
	}
	if idle.PHit != 0 || math.Abs(idle.Waste-0.8) > 1e-9 || !math.IsInf(idle.HitHours.P50, 1) {
		t.Fatalf("idle: %+v", idle)
	}
	if math.Abs(res.Pools[1].Waste-0.8) > 1e-9 {
		t.Fatalf("spare pool waste %v", res.Pools[1].Waste)
	}
	// After the busy account's reset the fan drops back to zero use.
	if f := busy.Fan[41]; f.P50 > 0.05 {
		t.Fatalf("after the reset: %+v", f)
	}
}
