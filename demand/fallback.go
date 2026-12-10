package demand

import (
	"cmp"
	"math"
	"slices"
)

// CanFallback is whether an attempt that ended in a may move on to stage.
// Only a failure of the credential moves on: a rate limit or a refusal is a
// property of where the work ran, so another destination may serve it, while
// work that failed for its own reasons fails the same everywhere and a retry
// only multiplies its cost. An attempt that started work moves on only to a
// stage that can Resume it, since anything else would repeat that work.
//
// A supplier that refuses for its own spent capacity, rather than an
// upstream's, is a rate limit too: the caller reports it as
// FailureRateLimited, so the chain moves on. A billed stage is entered only
// while Affordable.
func CanFallback(a Attempt, stage Stage) bool {
	if a.Failure != FailureRateLimited && a.Failure != FailureRefused {
		return false
	}
	return !a.StartedWork || stage.Resume
}

// OrderStages returns stages in the order a chain should try them. Free
// stages come first in the order given: a UnitPrice of 0 or less, or
// Lapsing credit, which costs nothing more to spend than to leave. Billed
// stages follow, cheapest first by expected cost, UnitPrice times units,
// the work's estimated size (plan.EstimateUnits); ties keep the order
// given, so a cheaper model passed as its own stage runs first. A units
// that is not positive and finite orders billed stages by UnitPrice alone,
// and a price that is not a number orders last. stages is not modified.
func OrderStages(stages []Stage, units float64) []Stage {
	if !(units > 0) || math.IsInf(units, 1) {
		units = 1
	}
	expected := func(s Stage) float64 {
		if c := s.UnitPrice * units; !math.IsNaN(c) {
			return c
		}
		return math.Inf(1)
	}
	free := func(s Stage) bool { return s.Lapsing || (!(s.UnitPrice > 0) && !math.IsNaN(s.UnitPrice)) }
	out := slices.Clone(stages)
	slices.SortStableFunc(out, func(a, b Stage) int {
		fa, fb := free(a), free(b)
		switch {
		case fa && fb:
			return 0
		case fa:
			return -1
		case fb:
			return 1
		}
		return cmp.Compare(expected(a), expected(b))
	})
	return out
}

// Affordable is whether a billed stage is worth entering with left of the
// run's budget, its total less what earlier stages spent: only while left
// covers minimum, the least a stage needs to finish anything, since a stage
// started on less dies at its cap having billed for nothing. The stage's own
// cap is then left. A run with no budget passes left as +Inf; a left that is
// not a number is never affordable.
func Affordable(left, minimum float64) bool {
	return left >= minimum
}
