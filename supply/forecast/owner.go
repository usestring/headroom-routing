package forecast

import (
	"math"
	"slices"
	"time"
)

// The owner baseline: what a protected account's owner is likely to use
// outside the supplier over the hours left before a reset. It needs no
// minimum history of the account's own, so lending does not wait a week for
// one: every piece is pooled across a group of accounts and scaled to each
// owner.
//
//   - Shape: the pool's mean use by hour of the week, each hour shrunk toward
//     its hour of the day and that toward flat, so a pool with a few days is
//     nearly flat and one with weeks shows its week.
//   - Level: the owner's mean use per hour, shrunk toward the pool's.
//   - Need: the quantile of every observed run of that many hours (up to
//     ownerSpan) in the pool, each rescaled to this owner's level and to the
//     coming hours' share of the shape. Hours past ownerSpan add ownerTail
//     times their expected use. An owner with ownerOwnRuns runs of their own
//     never gets less than their own quantile.
const (
	// ownerShapeHours is the pseudo-count each tier of the shape shrinks
	// with, in observed hours.
	ownerShapeHours = 50.0
	// ownerLevelHours is the pseudo-count an owner's level shrinks toward the
	// pool's mean with.
	ownerLevelHours = 24.0
	// ownerSpan is the longest run of hours a need is measured over.
	ownerSpan = 24
	// ownerTail scales the expected use of the hours past ownerSpan: a long
	// horizon has too few observed runs for a quantile of its own.
	ownerTail = 1.5
	// ownerOwnRuns is how many runs of their own make an owner's own
	// quantile a lower bound.
	ownerOwnRuns = 24
	// ownerNoRuns scales the expected use into a need when the pool has no
	// full run of the span to take a quantile from.
	ownerNoRuns = 3.0
)

// OwnerSeries is one protected account's hourly use outside the supplier
// (OwnerUsage), oldest first; NaN where it is unknown.
type OwnerSeries struct {
	Start time.Time
	Use   []float64
}

// OwnerBaseline is an owner-use forecast pooled across a group of protected
// accounts, so an account needs no history of its own to be lent safely.
type OwnerBaseline struct {
	// Mean is the pool's mean use per observed hour.
	Mean float64
	// Shape is the factor of each hour of the week (UTC, Sunday first); its
	// mean is 1.
	Shape [168]float64
	// Levels are the accounts' use per hour at a shape factor of 1, in the
	// order they were given.
	Levels []float64
	series []OwnerSeries
}

// FitOwnerBaseline fits the baseline to a group's accounts. prior is the use
// per hour, as a share of the window, assumed when the pool has no observed
// hour at all; it should be above zero, so an account is not lent down to
// its floor on no evidence.
func FitOwnerBaseline(series []OwnerSeries, prior float64) *OwnerBaseline {
	b := &OwnerBaseline{series: series, Levels: make([]float64, len(series))}
	var how, hod struct {
		sum [168]float64
		n   [168]float64
	}
	total, count := 0.0, 0.0
	for _, s := range series {
		for i, v := range s.Use {
			if math.IsNaN(v) {
				continue
			}
			at := s.Start.Add(time.Duration(i) * time.Hour).UTC()
			how.sum[weekHour(at)] += v
			how.n[weekHour(at)]++
			hod.sum[at.Hour()] += v
			hod.n[at.Hour()]++
			total += v
			count++
		}
	}
	b.Mean = prior
	if count > 0 {
		b.Mean = total / count
	}
	sum := 0.0
	for w := range 168 {
		day := shrink(ratioOr(hod.sum[w%24], hod.n[w%24], b.Mean), hod.n[w%24], b.Mean, ownerShapeHours)
		b.Shape[w] = shrink(ratioOr(how.sum[w], how.n[w], day), how.n[w], day, ownerShapeHours)
		sum += b.Shape[w]
	}
	for w := range 168 {
		if sum > 0 {
			b.Shape[w] *= 168 / sum
		} else {
			b.Shape[w] = 1
		}
	}
	for k, s := range series {
		use, mass := 0.0, 0.0
		for i, v := range s.Use {
			if !math.IsNaN(v) {
				use += v
				mass += b.Shape[weekHour(s.Start.Add(time.Duration(i)*time.Hour).UTC())]
			}
		}
		b.Levels[k] = (use + ownerLevelHours*b.Mean) / (mass + ownerLevelHours)
	}
	return b
}

// Need is the q quantile of account k's use outside the supplier over the
// hours after from (the start of the current hour).
func (b *OwnerBaseline) Need(k int, from time.Time, hours, q float64) float64 {
	if hours <= 0 || k < 0 || k >= len(b.series) {
		return 0
	}
	from = from.UTC().Truncate(time.Hour)
	span := min(max(int(math.Ceil(hours)), 1), ownerSpan)
	ahead := b.mass(from, float64(span))
	var pooled, own []float64
	for j, s := range b.series {
		if b.Levels[j] <= 0 {
			continue
		}
		for _, r := range spanRuns(s.Use, span) {
			past := b.mass(s.Start.Add(time.Duration(r.at)*time.Hour), float64(span))
			if past <= 0 {
				continue
			}
			v := r.sum * ahead / past
			pooled = append(pooled, v*b.Levels[k]/b.Levels[j])
			if j == k {
				own = append(own, v)
			}
		}
	}
	need := b.Levels[k] * ahead * ownerNoRuns
	if len(pooled) > 0 {
		need = quantileOf(pooled, q)
	}
	if len(own) >= ownerOwnRuns {
		need = max(need, quantileOf(own, q))
	}
	if hours < float64(span) {
		need *= hours / float64(span)
	}
	if hours > ownerSpan {
		need += ownerTail * b.Levels[k] * b.mass(from.Add(ownerSpan*time.Hour), hours-ownerSpan)
	}
	return max(need, 0)
}

// Expected is account k's expected use outside the supplier over the hours
// after from.
func (b *OwnerBaseline) Expected(k int, from time.Time, hours float64) float64 {
	if hours <= 0 || k < 0 || k >= len(b.series) {
		return 0
	}
	return b.Levels[k] * b.mass(from.UTC().Truncate(time.Hour), hours)
}

// mass is the shape's sum over the hours (a fraction counts the last hour in
// part) from the hour of from.
func (b *OwnerBaseline) mass(from time.Time, hours float64) float64 {
	total := 0.0
	for k := 0; hours > 1e-9; k++ {
		w := min(1, hours)
		total += w * b.Shape[weekHour(from.Add(time.Duration(k)*time.Hour).UTC())]
		hours -= w
	}
	return total
}

// weekHour is t's hour of the week (Sunday first), in t's location.
func weekHour(t time.Time) int { return int(t.Weekday())*24 + t.Hour() }

// shrink pulls an observed ratio toward the pooled one: with n observations
// against a pseudo-count k, the own ratio weighs n/(n+k).
func shrink(own, n, pooled, k float64) float64 {
	return (own*n + pooled*k) / (n + k)
}

func ratioOr(sum, n, def float64) float64 {
	if n <= 0 {
		return def
	}
	return sum / n
}

// quantileOf is the q quantile of vs: the smallest value at least a share q
// of them do not exceed.
func quantileOf(vs []float64, q float64) float64 {
	vs = slices.Sorted(slices.Values(vs))
	return vs[min(max(int(math.Ceil(q*float64(len(vs))))-1, 0), len(vs)-1)]
}
