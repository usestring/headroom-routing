package forecast

import "math"

// DefaultRunout is the pool headroom, in account-windows, under which a pool
// counts as run out: with less than about a sixth of one account's window
// left across all of them, requests already fail on short-window limits and
// cooldowns.
const DefaultRunout = 0.15

// PoolDemand sums the hourly use of a pool's accounts, whose readings share
// one start and length, into the pool's demand. An hour that began with the
// pool run out (headroom under runout) is NaN: whatever demand there was went
// unserved and unmeasured. An account with no reading yet counts as unused.
func PoolDemand(rs [][]Reading, runout float64) []float64 {
	if len(rs) == 0 {
		return nil
	}
	n := len(rs[0])
	uses := make([][]float64, len(rs))
	for i, r := range rs {
		uses[i] = Increments(r)
	}
	out := make([]float64, n)
	last := make([]float64, len(rs))
	ranOut := false
	for t := range n {
		sum, seen := 0.0, 0
		head := 0.0
		for i := range rs {
			if v := uses[i][t]; !math.IsNaN(v) {
				sum += v
				seen++
			}
			if u := rs[i][t].U; !math.IsNaN(u) {
				last[i] = u
			}
			head += 1 - last[i]
		}
		out[t] = math.NaN()
		if seen > 0 && !ranOut {
			out[t] = sum
		}
		ranOut = head < runout
	}
	return out
}
