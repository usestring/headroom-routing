package headroom

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
)

const (
	FreeSuccess = "free_success"
	FreeLimit   = "free_limit"
	PaidSuccess = "paid_success"
	ProbeError  = "error"
)

// FreeTierObservation records the actual billed tier, rather than the model requested before fallback.
type FreeTierObservation struct {
	At      time.Time
	Outcome string
}

// RecoveryInterval bounds recovery after a refusal and by the first subsequent free success.
type RecoveryInterval struct {
	After time.Time
	By    time.Time
}

// FreeTierStanding preserves observed availability without inventing a numerical quota or reset.
// Usable is always false; unknown capacity cannot authorize a scored subscription launch.
type FreeTierStanding struct {
	Availability    string
	ObservedAt      time.Time
	Fresh           bool
	Reason          string
	Usable          bool
	HeadroomPercent *float64
	ResetsAt        time.Time
	Recovery        *RecoveryInterval
}

// AssessFreeTier uses actual observations, independent of the intended probe cadence.
// All observations must refer to one allowance scope; it does not infer session-scoped enforcement.
func AssessFreeTier(observations []FreeTierObservation, now time.Time) FreeTierStanding {
	obs := make([]quota.FreeTierObservation, len(observations))
	for i, o := range observations {
		obs[i] = quota.FreeTierObservation{At: o.At, Outcome: quota.FreeTierOutcome(o.Outcome)}
	}
	st := quota.AssessFreeTier(obs, now, ObservedFreshness)
	out := FreeTierStanding{Availability: st.Availability, ObservedAt: st.ObservedAt, Fresh: st.Fresh, Reason: string(st.Reason)}
	if !st.RecoveredBy.IsZero() {
		out.Recovery = &RecoveryInterval{After: st.RecoveredAfter, By: st.RecoveredBy}
	}
	return out
}
