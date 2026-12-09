package plan

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
)

// sampleLimit bounds MaxSamples.
const sampleLimit = 10_000

// EstimateUnits estimates a new agent's cost from the costs of recently
// completed agents, oldest first. With no history it returns DefaultUnits;
// below MinimumSamples it takes the larger of the default and the most
// expensive sample, so one costly agent raises the estimate at once.
// Otherwise it takes the nearest-rank quantile or the mean rounded up over
// the last MaxSamples costs.
func EstimateUnits(history []int, o EstimateOptions) (Estimate, error) {
	defaultUnits := cmp.Or(o.DefaultUnits, 10)
	mode := cmp.Or(o.Mode, Quantile)
	quantile := 0.9
	if o.Quantile != nil {
		quantile = *o.Quantile
	}
	minimum := cmp.Or(o.MinimumSamples, 5)
	maximum := cmp.Or(o.MaxSamples, 50)
	switch {
	case defaultUnits < 1:
		return Estimate{}, errors.New("plan: default units must be >= 1")
	case minimum < 1:
		return Estimate{}, errors.New("plan: minimum samples must be >= 1")
	case maximum < minimum || maximum > sampleLimit:
		return Estimate{}, fmt.Errorf("plan: max samples must be in minimum samples..%d", sampleLimit)
	case mode != Mean && mode != Quantile:
		return Estimate{}, fmt.Errorf("plan: unknown estimate mode %q", mode)
	case math.IsNaN(quantile) || quantile < 0 || quantile > 1:
		return Estimate{}, errors.New("plan: quantile must be in [0, 1]")
	}
	for _, c := range history {
		if c < 1 {
			return Estimate{}, errors.New("plan: completed costs must be >= 1")
		}
	}
	samples := history[max(0, len(history)-maximum):]
	out := Estimate{SampleCount: len(samples), Mode: mode}
	switch {
	case len(samples) == 0:
		out.Units, out.Source = defaultUnits, "fallback"
	case len(samples) < minimum:
		out.Units, out.Source = max(defaultUnits, slices.Max(samples)), "cold_start"
	case mode == Mean:
		// The sum can pass int64 for large costs, so round up in big integers.
		sum, n := new(big.Int), big.NewInt(int64(len(samples)))
		for _, c := range samples {
			sum.Add(sum, big.NewInt(int64(c)))
		}
		sum.Add(sum, n).Sub(sum, big.NewInt(1))
		out.Units, out.Source = int(sum.Quo(sum, n).Int64()), "history"
	default:
		sorted := slices.Sorted(slices.Values(samples))
		out.Units, out.Source = sorted[max(0, int(math.Ceil(quantile*float64(len(sorted))))-1)], "history"
	}
	return out, nil
}
