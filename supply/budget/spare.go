package budget

import (
	"cmp"
	"slices"
	"time"
)

// ExpiringSpare is E_tau over lots at demand rate (floored at s.RateFloor),
// in account-windows, and the time to the reset of the lot that sets it: the
// latest reset extra demand must be served by to recover the spare. Lots
// that have reset, or reset beyond s.Horizon, are left out. Both are 0 when
// no lot holds more than demand by its reset.
//
// Tau prices the consumers within their caps against those at one:
// releasing more than the true spare moves quota from the first to the
// second, and releasing less loses it outright.
func ExpiringSpare(lots []Lot, rate float64, s Spare) (spare float64, binding time.Duration) {
	type lot struct {
		hours, room float64
		in          time.Duration
	}
	var ls []lot
	for _, l := range lots {
		if l.ResetsIn > 0 && (s.Horizon <= 0 || l.ResetsIn <= s.Horizon) {
			ls = append(ls, lot{l.ResetsIn.Hours(), l.Room, l.ResetsIn})
		}
	}
	slices.SortFunc(ls, func(a, b lot) int { return cmp.Compare(a.hours, b.hours) })
	rate = max(rate, s.RateFloor)
	supply := 0.0
	for _, l := range ls {
		if l.room > 0 {
			supply += l.room
		}
		if e := supply - rate*s.Calibration.demandHours(s.Tau, l.hours); e > spare {
			spare, binding = e, l.in
		}
	}
	return spare, binding
}

// WaterFill is the level lambda at which the consumers' shares
// (lambda - drawn_j)+ add up to spare: max-min, so one that has drawn less
// gets more, one that has drawn more than lambda gets none, and one that
// stops drawing leaves its share to the others. With no consumers it is
// spare.
func WaterFill(spare float64, drawn []float64) (level float64) {
	drawn = slices.Sorted(slices.Values(drawn))
	sum := 0.0
	for i, d := range drawn {
		sum += d
		level := (spare + sum) / float64(i+1)
		if i+1 == len(drawn) || level <= drawn[i+1] {
			return level
		}
	}
	return spare
}

// Refresh is the release at one refresh, given the previous one, the lots,
// the pool's demand rate and what each consumer at a cap has drawn above it.
//
// The spare is recomputed from live readings each refresh, so a draw lowers
// the lots' room and the spare with it: the loop has no integrator, and
// s.Open and s.Close keep it from flapping.
func Refresh(prev Release, lots []Lot, rate float64, drawn []float64, s Spare) Release {
	r := Release{}
	r.Expiring, r.Binding = ExpiringSpare(lots, rate, s)
	r.Open = r.Expiring >= s.Open || prev.Open && r.Expiring >= s.Close
	if r.Open {
		r.Spare = r.Expiring
	}
	r.Level = WaterFill(r.Spare, drawn)
	r.Newcomer = WaterFill(r.Spare, append([]float64{0}, drawn...))
	return r
}

// Share is what a consumer may still draw of the released spare: Level less
// what it has drawn above its cap when it is at one, else Newcomer.
func (r Release) Share(drawn float64, atCap bool) float64 {
	if r.Spare <= 0 {
		return 0
	}
	if atCap {
		return max(r.Level-drawn, 0)
	}
	return r.Newcomer
}

// demandHours is demand over the next h hours at quantile tau, in hours of
// the current rate. It interpolates the measured ratio times the hours
// between the calibrated horizons, which keeps it nondecreasing in h when
// that product is, grows at the last ratio beyond them, and interpolates
// linearly between the calibrated quantiles.
func (c Calibration) demandHours(tau, h float64) float64 {
	if len(c.Quantiles) == 0 || len(c.Hours) == 0 {
		return h
	}
	knot := func(q int) float64 {
		r, hs := c.Ratios[q], c.Hours
		last := len(hs) - 1
		switch {
		case h <= hs[0]:
			return r[0] * h
		case h >= hs[last]:
			return r[last] * h
		}
		i := 1
		for hs[i] < h {
			i++
		}
		return lerp(h, hs[i-1], hs[i], r[i-1]*hs[i-1], r[i]*hs[i])
	}
	qs := c.Quantiles
	if len(qs) == 1 {
		return knot(0)
	}
	tau = min(max(tau, qs[0]), qs[len(qs)-1])
	i := 1
	for qs[i] < tau {
		i++
	}
	return lerp(tau, qs[i-1], qs[i], knot(i-1), knot(i))
}

// lerp is the line through (x0, y0) and (x1, y1) at x.
func lerp(x, x0, x1, y0, y1 float64) float64 {
	return y0 + (y1-y0)*(x-x0)/(x1-x0)
}
