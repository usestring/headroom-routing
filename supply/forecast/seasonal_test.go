package forecast

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// synthWeek is days of hourly use from mcStart (a Monday): mean(weekday,
// hour) plus Gaussian noise of sd, floored at 0.
func synthWeek(days int, mean func(weekday, hour int) float64, sd float64, seed uint64) []float64 {
	rng := rand.New(rand.NewPCG(seed, 11))
	out := make([]float64, days*24)
	for t := range out {
		at := mcStart.Add(time.Duration(t) * time.Hour)
		out[t] = max(mean(int(at.Weekday()), at.Hour())+rng.NormFloat64()*sd, 0)
	}
	return out
}

// team works office hours on weekdays and a little on weekend afternoons.
func team(weekday, hour int) float64 {
	if weekday == 0 || weekday == 6 {
		if hour >= 14 && hour < 18 {
			return 0.004
		}
		return 0.0005
	}
	return office(hour)
}

func dayFactor(shape [168]float64, day int) float64 {
	s := 0.0
	for h := range 24 {
		s += shape[day*24+h]
	}
	return s / 24
}

func TestFitSeasonalLearnsTheWeekAndTheWeekendsOwnDay(t *testing.T) {
	ms := FitSeasonal(mcStart, [][]float64{synthWeek(28, team, 0.001, 1)}, Season{}).Models
	m := ms[0]
	// Weekdays carry the week: a Saturday is a fraction of a Tuesday.
	if r := dayFactor(m.Shape, 6) / dayFactor(m.Shape, 2); r > 0.4 {
		t.Fatalf("Saturday/Tuesday = %.2f, want the weekend well under the weekdays", r)
	}
	// And a weekend's busy hours are its own (afternoon), not a weekday's
	// office hours scaled down.
	sat := func(h int) float64 { return m.Shape[6*24+h] }
	if sat(15) < 2*sat(9) {
		t.Fatalf("Saturday 15:00 %.2f vs 09:00 %.2f: the weekend's own cycle was lost", sat(15), sat(9))
	}
	tue := func(h int) float64 { return m.Shape[2*24+h] }
	if tue(9) < 2*tue(3) {
		t.Fatalf("Tuesday 09:00 %.2f vs 03:00 %.2f", tue(9), tue(3))
	}

	daily := FitSeasonal(mcStart, [][]float64{synthWeek(28, team, 0.001, 1)}, Season{Mode: SeasonDaily}).Models[0]
	if d := dayFactor(daily.Shape, 6) / dayFactor(daily.Shape, 2); math.Abs(d-1) > 1e-9 {
		t.Fatalf("daily mode has a weekly pattern: Saturday/Tuesday %.3f", d)
	}
	flatM := FitSeasonal(mcStart, [][]float64{synthWeek(28, team, 0.001, 1)}, Season{Mode: SeasonFlat}).Models[0]
	for w, v := range flatM.Shape {
		if math.Abs(v-1) > 1e-9 {
			t.Fatalf("flat mode shape[%d] = %v", w, v)
		}
	}
}

// A fleet with three weekdays of history has never seen a weekend: with
// the prior it expects a quiet one, without it it cannot know. With four
// weeks of its own, its weekends are its own.
func TestFitSeasonalBorrowsTheWeekFromThePrior(t *testing.T) {
	var prior WeekPrior
	prior.Days = 100
	for w := range 168 {
		prior.Shape[w] = 1.25
		if d := w / 24; d == 0 || d == 6 {
			prior.Shape[w] = 0.375
		}
	}
	short := synthWeek(3, team, 0.001, 2)
	with := FitSeasonal(mcStart, [][]float64{short}, Season{Prior: &prior})
	without := FitSeasonal(mcStart, [][]float64{short}, Season{})
	if r := dayFactor(with.Models[0].Shape, 6) / dayFactor(with.Models[0].Shape, 2); r > 0.6 {
		t.Fatalf("with the prior, Saturday/Tuesday = %.2f; the prior's quiet weekend was not borrowed", r)
	}
	if r := dayFactor(without.Models[0].Shape, 6) / dayFactor(without.Models[0].Shape, 2); r < 0.9 {
		t.Fatalf("without a prior, Saturday/Tuesday = %.2f from no weekend seen", r)
	}
	if with.FleetDays != 3 {
		t.Fatalf("fleet days %d, want 3", with.FleetDays)
	}

	// Four weeks whose weekends are as busy as the weekdays outweigh the
	// prior's quiet weekend.
	busy := FitSeasonal(mcStart, [][]float64{synthWeek(28, func(_, h int) float64 { return office(h) }, 0.001, 3)}, Season{Prior: &prior})
	if r := dayFactor(busy.Models[0].Shape, 6) / dayFactor(busy.Models[0].Shape, 2); r < 0.75 {
		t.Fatalf("four busy weekends still give Saturday/Tuesday = %.2f", r)
	}
}

func TestBacktestScoresTheWeeklyPatternAgainstNone(t *testing.T) {
	series := [][]float64{synthWeek(42, team, 0.001, 4)}
	bt := Backtest(mcStart, series, []float64{1}, 1, 24, 200, 1, nil)
	if len(bt.Seasonality) != 3 || bt.Seasonality[0].Mode != "weekly" || bt.Seasonality[2].Mode != "flat" {
		t.Fatalf("seasonality: %+v", bt.Seasonality)
	}
	weekly, daily, none := bt.Seasonality[0], bt.Seasonality[1], bt.Seasonality[2]
	if weekly.CRPS != bt.CRPS || weekly.HourCRPS != bt.HourCRPS {
		t.Fatalf("headline scores are not the weekly model's: %+v vs %+v", bt, weekly)
	}
	if weekly.CRPS > 0.8*none.CRPS || weekly.HourCRPS > 0.8*none.HourCRPS {
		t.Fatalf("on a weekly pattern, weekly %+v should beat flat %+v clearly", weekly, none)
	}
	if daily.HourCRPS > 0.9*none.HourCRPS {
		t.Fatalf("the daily cycle should beat flat hour by hour: daily %+v flat %+v", daily, none)
	}

	// On use with no season the patterns buy nothing, and cost little.
	plain := Backtest(mcStart, [][]float64{synthetic(42, flat(0.01), 0.002, 5)}, []float64{1}, 1, 24, 200, 1, nil)
	if w, f := plain.Seasonality[0].CRPS, plain.Seasonality[2].CRPS; w > 1.15*f {
		t.Fatalf("on seasonless use, weekly CRPS %.4f vs flat %.4f", w, f)
	}
}

// The backtest only pools toward a prior learned before the origin, so a
// prior from the future cannot flatter it.
func TestBacktestIgnoresAPriorLearnedAfterTheOrigin(t *testing.T) {
	series := [][]float64{synthWeek(28, team, 0.001, 6)}
	var future WeekPrior
	future.Days, future.To = 100, mcStart.Add(60*24*time.Hour)
	for w := range 168 {
		future.Shape[w] = 1
	}
	a := Backtest(mcStart, series, []float64{1}, 1, 24, 100, 1, nil)
	b := Backtest(mcStart, series, []float64{1}, 1, 24, 100, 1, &future)
	if a.CRPS != b.CRPS {
		t.Fatalf("a prior learned after every origin changed the backtest: %v vs %v", a.CRPS, b.CRPS)
	}
}

// A prior is each hour of the week's mean use over the overall mean, learned
// only from two weeks or more.
func TestFitWeekPrior(t *testing.T) {
	sunday := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	hours := make([]float64, 21*24)
	for k := range hours {
		hours[k] = 1
		if k%168 == 24+10 { // Mondays at 10:00
			hours[k] = 3
		}
	}
	hours[5] = math.NaN()
	p := FitWeekPrior(sunday, hours, "synthetic")
	if p == nil || p.Source != "synthetic" || p.Days != 21 || !p.To.Equal(sunday.Add(21*24*time.Hour)) {
		t.Fatalf("prior %+v", p)
	}
	mean := (503.0 + 3*2) / 503 // 503 read hours, three of them 2 above the rest
	if math.Abs(p.Shape[34]-3/mean) > 1e-9 || math.Abs(p.Shape[35]-1/mean) > 1e-9 {
		t.Fatalf("Monday 10:00 %v, 11:00 %v", p.Shape[34], p.Shape[35])
	}
	if FitWeekPrior(sunday, hours[:13*24], "short") != nil {
		t.Fatal("under two weeks of hours must give no prior")
	}
}
