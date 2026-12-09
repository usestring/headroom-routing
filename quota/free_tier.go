package quota

import (
	"slices"
	"time"
)

// AssessFreeTier is what a history of probes says about one free tier now.
// Every observation must refer to the same allowance; the assessment infers
// no per-session enforcement. It never authorizes a scored launch: a success
// proves the tier answered, not how much is left or when it resets.
//
// The latest free success or refusal sets the availability. A probe error
// leaves it unknown, and a paid success is ignored, since a fallback to a
// paid tier says nothing about the free one. The reading is fresh while the
// latest check is at most maxAge old.
//
// After a refusal, the first later free success bounds the recovery:
// RecoveredAfter is the refusal and RecoveredBy the success. A later refusal
// clears it. An observation in the future or at the zero time, an unknown
// outcome, two different outcomes at the same instant, or a negative maxAge
// make the history invalid.
func AssessFreeTier(obs []FreeTierObservation, now time.Time, maxAge time.Duration) FreeTierStanding {
	invalid := FreeTierStanding{Availability: "unknown", Reason: ReasonInvalid}
	if maxAge < 0 {
		return invalid
	}
	checks := make([]FreeTierObservation, 0, len(obs))
	for _, o := range obs {
		if o.At.IsZero() || o.At.After(now) {
			return invalid
		}
		switch o.Outcome {
		case FreeSuccess, FreeLimit, ProbeError:
			checks = append(checks, o)
		case PaidSuccess:
		default:
			return invalid
		}
	}
	slices.SortStableFunc(checks, func(a, b FreeTierObservation) int { return a.At.Compare(b.At) })

	st := FreeTierStanding{Availability: "unknown", Reason: ReasonUnread}
	var refusal time.Time
	for i, c := range checks {
		if i > 0 && c.At.Equal(checks[i-1].At) && c.Outcome != checks[i-1].Outcome {
			return invalid
		}
		switch {
		case c.Outcome == FreeLimit:
			refusal = c.At
			st.RecoveredAfter, st.RecoveredBy = time.Time{}, time.Time{}
		case c.Outcome == FreeSuccess && !refusal.IsZero() && st.RecoveredBy.IsZero():
			st.RecoveredAfter, st.RecoveredBy = refusal, c.At
		}
	}
	if len(checks) == 0 {
		return st
	}
	latest := checks[len(checks)-1]
	st.ObservedAt = latest.At
	switch latest.Outcome {
	case FreeSuccess:
		st.Availability, st.Reason = "available", ReasonUncalibrated
	case FreeLimit:
		st.Availability, st.Reason = "exhausted", ReasonLimit
	default:
		st.Reason = ReasonProbeError
	}
	st.Fresh = now.Sub(latest.At) <= maxAge
	if !st.Fresh {
		st.Reason = ReasonStale
	}
	return st
}
