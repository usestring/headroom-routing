package demand

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// minWeight keeps a spent destination in the rotation at a trickle. A zero
// weight never wins, so a field of spent destinations would stop choosing
// anything, and dispatching onto a full account beats refusing to dispatch.
const minWeight = 0.01

// paceGain is how hard selection corrects toward a budget window's linear
// plan: each point of the window burned under the time elapsed is worth this
// many points of headroom. Half a window left with a day to go then clearly
// outpulls a full one with the week ahead, while a small deviation does not
// drown a large headroom gap.
const paceGain = 3.0

// NewSelector returns a Selector with no running weights.
func NewSelector(w Weights) *Selector {
	return &Selector{w: w.resolved(), current: map[string]float64{}}
}

// Choose picks the destination for one launch among dests, whose IDs must be
// unique.
//
// Benched destinations, unusable Accounts and prepaid Keys, and Pools whose
// supplier refuses the consumer are not eligible, except that an Account
// whose spent windows still serve on overage stays eligible as paid. The
// rest fall in three tiers, tried in order: free destinations with room;
// free ones at or past MaxUtilization in any window, or working inside their
// reserve; and paid ones. A prepaid Key, one whose Standing carries a
// quota.Credit window, is free: its credit lapses unspent at the refresh, so
// it ranks with the Accounts by its standing. Any other Key is paid.
//
// Within a tier it is smooth weighted round-robin: every candidate accrues its weight, the
// highest running total wins and pays back the tier's total weight, so a
// destination with twice the weight wins twice as often without taking two
// turns in a row from a comparable sibling. Concurrent launches read the same
// stale readings, so a greedy choice would send all of them to one
// destination; the round-robin keeps the proportions without the herd, and
// with equal weights it is plain round-robin in the order given.
//
// A destination's weight is the room it has left, so the field drains toward
// its limits together rather than one at a time:
//
//   - an Account or a prepaid Key weighs one less its fullest live window's
//     share used, plus paceGain times how far its fullest budget window sits under the linear
//     plan for its Length (negative when over plan), times a burst factor
//     that is 1 up to BurstKnee on its fullest burst window and falls
//     quadratically to 0 at the cap; one with nothing read weighs 1;
//   - a Pool weighs its report's least window headroom in account-windows,
//     times the same burst factor on the pool's mean use; one with no report
//     weighs 1;
//   - each is scaled by Bias and never falls below a trickle.
//
// With nothing eligible, ID is empty and RetryAt is the earliest time a
// destination frees, with that destination's reason.
func (s *Selector) Choose(dests []Destination, now time.Time) Choice {
	type candidate struct {
		id     string
		tier   int
		weight float64
		at     int
	}
	var cands []candidate
	var blocked Choice
	known := make(map[string]bool, len(dests))
	for i, d := range dests {
		known[d.ID] = true
		if reason, until, ok := s.blocked(d, now); ok {
			if blocked.Reason == "" || (!until.IsZero() && (blocked.RetryAt.IsZero() || until.Before(blocked.RetryAt))) {
				blocked.Reason, blocked.RetryAt = reason, until
			}
			continue
		}
		cands = append(cands, candidate{id: d.ID, tier: s.tier(d, now), weight: s.weight(d, now), at: i})
	}
	// A destination no longer offered gives up its running weight.
	for id := range s.current {
		if !known[id] {
			delete(s.current, id)
		}
	}
	if len(cands) == 0 {
		if blocked.Reason == "" {
			blocked.Reason = ReasonNoCapacity
		}
		return blocked
	}

	top := slices.MinFunc(cands, func(a, b candidate) int { return cmp.Compare(a.tier, b.tier) }).tier
	var total float64
	best := -1
	for i, c := range cands {
		if c.tier != top {
			continue
		}
		total += c.weight
		s.current[c.id] += c.weight
		// Ties go to the earlier destination, so equal weights walk dests in
		// the order given.
		if best < 0 || s.current[c.id] > s.current[cands[best].id] {
			best = i
		}
	}
	s.current[cands[best].id] -= total

	winner := cands[best]
	rest := slices.Delete(slices.Clone(cands), best, best+1)
	slices.SortStableFunc(rest, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(b.weight, a.weight))
	})
	order := []string{winner.id}
	for _, c := range rest {
		order = append(order, c.id)
	}
	return Choice{ID: winner.id, Reason: ReasonSelected, Order: order}
}

// blocked reports whether d cannot take a launch now, why, and until when.
func (s *Selector) blocked(d Destination, now time.Time) (Reason, time.Time, bool) {
	switch {
	case d.BenchedUntil.After(now):
		return ReasonBenched, d.BenchedUntil, true
	case unusable(d):
		return standingReason(d.Standing), refusedUntil(d.Standing, now), true
	case d.Kind == Pool && d.Budget != nil && !d.Budget.Unlimited && d.Budget.RetryAt.After(now):
		return ReasonBudget, d.Budget.RetryAt, true
	}
	return "", time.Time{}, false
}

// tier is 0 for a free destination with room, 1 for a free one near its
// limit or inside its reserve, and 2 for a paid one.
func (s *Selector) tier(d Destination, now time.Time) int {
	if d.Paid || (d.Kind == Key && !prepaid(d)) || (d.Kind == Account && !d.Standing.Usable) {
		return 2
	}
	peak, known := math.Inf(-1), false
	switch {
	case d.Kind == Pool && d.Report != nil:
		for _, w := range d.Report.Windows {
			if !math.IsNaN(w.Used) {
				peak, known = max(peak, w.Used), true
			}
		}
	case d.Kind == Account, d.Kind == Key:
		if d.Standing.InReserve {
			return 1
		}
		for _, w := range d.Standing.Windows {
			if live(w.Window, now) {
				peak, known = max(peak, w.Used), true
			}
		}
	}
	if known && peak >= s.w.MaxUtilization {
		return 1
	}
	return 0
}

func (s *Selector) weight(d Destination, now time.Time) float64 {
	var w float64
	if d.Kind == Pool {
		w = poolWeight(d.Report, s.w.BurstKnee)
	} else {
		w = accountWeight(d.Standing.Windows, now, s.w.BurstKnee)
	}
	if d.Bias != 0 {
		w *= d.Bias
	}
	return max(w, minWeight)
}

// unusable reports whether d's own Standing refuses new work: an unusable
// Account that does not serve on overage, or an unusable prepaid Key.
func unusable(d Destination) bool {
	switch d.Kind {
	case Account:
		return !d.Standing.Usable && !onOverage(d)
	case Key:
		return prepaid(d) && !d.Standing.Usable
	}
	return false
}

// prepaid reports whether a Key's standing carries a credit allowance.
func prepaid(d Destination) bool {
	return slices.ContainsFunc(d.Standing.Windows, func(w quota.WindowStanding) bool { return w.Kind == quota.Credit })
}

// onOverage reports whether an Account refused only for a spent window still
// serves, billed as overage.
func onOverage(d Destination) bool {
	return d.Standing.Reason == quota.ReasonLimit &&
		(d.Overage == quota.OverageAvailable || d.Overage == quota.OverageInUse)
}

func accountWeight(ws []quota.WindowStanding, now time.Time, knee float64) float64 {
	var peak float64
	for _, w := range ws {
		if live(w.Window, now) {
			peak = max(peak, w.Used)
		}
	}
	burst := 1.0
	if b, ok := fullest(ws, now, quota.Burst); ok {
		burst = burstFactor(b.Used, knee)
	}
	return (1 - peak + paceGain*paceSlack(ws, now)) * burst
}

// paceSlack is how far under its linear plan the account's fullest budget
// window sits: the share of its Length elapsed less the share used. Zero when
// no plan line can be drawn: no budget window read, no reset, or a reset
// further out than the window runs. A burst window refills within hours and
// is never a plan line.
func paceSlack(ws []quota.WindowStanding, now time.Time) float64 {
	w, ok := fullest(ws, now, quota.Budget, quota.Credit)
	if !ok || w.ResetsAt.IsZero() || w.Length <= 0 {
		return 0
	}
	ttl := w.ResetsAt.Sub(now)
	if ttl <= 0 || ttl > w.Length {
		return 0
	}
	return 1 - float64(ttl)/float64(w.Length) - w.Used
}

// burstFactor is 1 up to the knee, then ((1-used)/(1-knee))², 0 at the cap:
// steep near the wall, so a destination nearing its burst cap sheds work
// faster than any pace advantage can win it back.
func burstFactor(used, knee float64) float64 {
	if used <= knee {
		return 1
	}
	r := max(0, 1-used) / (1 - knee)
	return r * r
}

func poolWeight(r *quota.PoolReport, knee float64) float64 {
	if r == nil || len(r.Windows) == 0 {
		return 1
	}
	room, burst := math.Inf(1), 1.0
	for _, w := range r.Windows {
		if !math.IsNaN(w.Headroom) {
			room = min(room, w.Headroom)
		}
		if w.Kind == quota.Burst && !math.IsNaN(w.Used) {
			burst = min(burst, burstFactor(w.Used, knee))
		}
	}
	if math.IsInf(room, 1) {
		room = 1
	}
	return room * burst
}

// fullest is the most used live window of the given kinds.
func fullest(ws []quota.WindowStanding, now time.Time, kinds ...quota.Kind) (quota.Window, bool) {
	var out quota.Window
	found := false
	for _, w := range ws {
		if slices.Contains(kinds, w.Kind) && live(w.Window, now) && (!found || w.Used > out.Used) {
			out, found = w.Window, true
		}
	}
	return out, found
}

// live reports whether a window's reading still describes it: its share is
// known and its reset, if any, has not passed.
func live(w quota.Window, now time.Time) bool {
	return !math.IsNaN(w.Used) && (w.ResetsAt.IsZero() || w.ResetsAt.After(now))
}

// Bench is when a destination an attempt failed on may be tried again; zero
// when the failure does not bench it. A rate limit benches it until the reset
// it reported, or for 15 minutes when it reported none still ahead. A refused
// credential sits out 30 minutes: nothing about a refusal expires by itself,
// but a repaired credential should rejoin without a restart. A prepaid key
// refused for an empty balance sits out until its refresh when the caller
// knows it and reports it as ResetsAt. MaxBench caps every bench, so a
// distant reset does not shrink the field for days.
//
// An Account that keeps serving on overage past its spent windows has not
// failed, so the caller reports no failure and it is not benched; only its
// overage running out is a rate limit or a refusal.
func Bench(a Attempt, w Weights, now time.Time) time.Time {
	longest := now.Add(w.resolved().MaxBench)
	var until time.Time
	switch a.Failure {
	case FailureRateLimited:
		until = a.ResetsAt
		if !until.After(now) {
			until = now.Add(15 * time.Minute)
		}
	case FailureRefused:
		until = a.ResetsAt
		if !until.After(now) {
			until = now.Add(30 * time.Minute)
		}
	default:
		return time.Time{}
	}
	if until.After(longest) {
		return longest
	}
	return until
}

func (w Weights) resolved() Weights {
	if !(w.BurstKnee > 0 && w.BurstKnee < 1) {
		w.BurstKnee = 0.5
	}
	if !(w.MaxUtilization > 0) {
		w.MaxUtilization = 0.85
	}
	if w.MaxBench <= 0 {
		w.MaxBench = time.Hour
	}
	return w
}
