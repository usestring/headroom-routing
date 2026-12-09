package quota

import (
	"slices"
	"testing"
	"time"
)

const freeMaxAge = 2 * time.Minute

func TestFreeTierRecoveryUsesActualFreeObservations(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	success := start.Add(180 * time.Minute)
	obs := []FreeTierObservation{
		{At: success.Add(time.Minute), Outcome: FreeSuccess},
		{At: success, Outcome: FreeSuccess},
		{At: start.Add(20 * time.Minute), Outcome: PaidSuccess},
		{At: start, Outcome: FreeLimit},
	}
	before := slices.Clone(obs)
	st := AssessFreeTier(obs, success.Add(time.Minute), freeMaxAge)
	if st.Availability != "available" || !st.Fresh || st.Reason != ReasonUncalibrated || !st.ObservedAt.Equal(success.Add(time.Minute)) {
		t.Fatalf("unexpected recovery standing: %+v", st)
	}
	if !st.RecoveredAfter.Equal(start) || !st.RecoveredBy.Equal(success) {
		t.Fatalf("recovery must use the first free success, not the paid fallback: %+v", st)
	}
	if !slices.Equal(obs, before) {
		t.Fatal("assessment changed the caller's history")
	}
}

func TestFreeTierEvidence(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	success := start.Add(180 * time.Minute)
	for _, tc := range []struct {
		name         string
		obs          []FreeTierObservation
		now          time.Time
		maxAge       time.Duration
		availability string
		reason       Reason
		recovered    bool
	}{
		{"paid fallback", []FreeTierObservation{{At: start, Outcome: FreeLimit}, {At: success, Outcome: PaidSuccess}}, success, freeMaxAge, "exhausted", ReasonStale, false},
		{"error", []FreeTierObservation{{At: start, Outcome: FreeLimit}, {At: success, Outcome: ProbeError}}, success, freeMaxAge, "unknown", ReasonProbeError, false},
		{"stale error", []FreeTierObservation{{At: start, Outcome: ProbeError}}, success, freeMaxAge, "unknown", ReasonStale, false},
		{"paid only", []FreeTierObservation{{At: success, Outcome: PaidSuccess}}, success, freeMaxAge, "unknown", ReasonUnread, false},
		{"nothing", nil, success, freeMaxAge, "unknown", ReasonUnread, false},
		{"fresh refusal", []FreeTierObservation{{At: success, Outcome: FreeLimit}}, success, freeMaxAge, "exhausted", ReasonLimit, false},
		{"new refusal", []FreeTierObservation{{At: start, Outcome: FreeLimit}, {At: success, Outcome: FreeSuccess}, {At: success.Add(time.Second), Outcome: FreeLimit}}, success.Add(time.Second), freeMaxAge, "exhausted", ReasonLimit, false},
		{"error after recovery", []FreeTierObservation{{At: start, Outcome: FreeLimit}, {At: success, Outcome: FreeSuccess}, {At: success.Add(time.Second), Outcome: ProbeError}}, success.Add(time.Second), freeMaxAge, "unknown", ReasonProbeError, true},
		{"stale success", []FreeTierObservation{{At: success, Outcome: FreeSuccess}}, success.Add(freeMaxAge + time.Second), freeMaxAge, "available", ReasonStale, false},
		{"longer max age", []FreeTierObservation{{At: success, Outcome: FreeSuccess}}, success.Add(freeMaxAge + time.Second), time.Hour, "available", ReasonUncalibrated, false},
		{"same outcome twice at once", []FreeTierObservation{{At: success, Outcome: FreeSuccess}, {At: success, Outcome: FreeSuccess}}, success, freeMaxAge, "available", ReasonUncalibrated, false},
		{"future", []FreeTierObservation{{At: success.Add(time.Second), Outcome: FreeSuccess}}, success, freeMaxAge, "unknown", ReasonInvalid, false},
		{"zero time", []FreeTierObservation{{Outcome: FreeLimit}}, success, freeMaxAge, "unknown", ReasonInvalid, false},
		{"unknown outcome", []FreeTierObservation{{At: start, Outcome: "unknown"}}, success, freeMaxAge, "unknown", ReasonInvalid, false},
		{"conflicting time", []FreeTierObservation{{At: start, Outcome: FreeLimit}, {At: start, Outcome: FreeSuccess}}, success, freeMaxAge, "unknown", ReasonInvalid, false},
		{"negative max age", []FreeTierObservation{{At: success, Outcome: FreeSuccess}}, success, -time.Second, "unknown", ReasonInvalid, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := AssessFreeTier(tc.obs, tc.now, tc.maxAge)
			if st.Availability != tc.availability || st.Reason != tc.reason || st.RecoveredBy.IsZero() == tc.recovered {
				t.Fatalf("AssessFreeTier = %+v, want %s / %s, recovered %v", st, tc.availability, tc.reason, tc.recovered)
			}
			if st.RecoveredAfter.IsZero() != st.RecoveredBy.IsZero() {
				t.Fatalf("half a recovery interval: %+v", st)
			}
		})
	}
}
