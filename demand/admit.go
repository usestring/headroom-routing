package demand

import (
	"math"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Admit is whether to launch on d now under p, or hold the work, and until
// when. An admitted launch carries no Reason. A held one gives why and, when
// it is known, the time the hold lifts; RetryAt is zero for a hold that lifts
// only on a fresh reading or report.
//
// A destination is held while it is benched; an Account or a prepaid Key
// while its Standing is unusable, until the refusing window that returns
// last resets, unless the Account still serves on overage; and a
// Pool while the consumer is refused or near its cap (NewSessionShare of any
// limit), while the supplier's p90 run-out is closer than MinRunout, or
// while any burst window has less headroom per account than
// MinBurstHeadroom, until that window's first account resets. A zero
// MinRunout or MinBurstHeadroom turns its check off, and a NewSessionShare
// outside (0, 1] holds new work only at the cap itself. A Pool with no report
// or budget is admitted: its supplier places the work or refuses it.
func Admit(p AdmitPolicy, d Destination, now time.Time) Admission {
	if d.BenchedUntil.After(now) {
		return hold(ReasonBenched, d.BenchedUntil)
	}
	if unusable(d) {
		return hold(standingReason(d.Standing), refusedUntil(d.Standing, now))
	}
	if d.Kind == Pool {
		if a, held := admitPool(p, d, now); held {
			return a
		}
	}
	return Admission{Admit: true}
}

func admitPool(p AdmitPolicy, d Destination, now time.Time) (Admission, bool) {
	if b := d.Budget; b != nil && !b.Unlimited {
		if b.RetryAt.After(now) {
			return hold(ReasonBudget, b.RetryAt), true
		}
		share := p.NewSessionShare
		if !(share > 0 && share <= 1) {
			share = 1
		}
		if b.Enforcing {
			for _, w := range b.Windows {
				if w.Limit >= 0 && !math.IsInf(w.Limit, 1) && w.Used >= share*w.Limit {
					return hold(ReasonBudget, b.RetryAt), true
				}
			}
		}
	}
	r := d.Report
	if r == nil {
		return Admission{}, false
	}
	if f := r.Forecast; p.MinRunout > 0 && f != nil && !f.RunoutP90.IsZero() && f.RunoutP90.Sub(now) < p.MinRunout {
		return hold(ReasonRunout, time.Time{}), true
	}
	if p.MinBurstHeadroom > 0 && r.Accounts > 0 {
		for _, w := range r.Windows {
			if w.Kind == quota.Burst && w.Headroom/float64(r.Accounts) < p.MinBurstHeadroom {
				return hold(ReasonNoCapacity, after(w.NextReset, now)), true
			}
		}
	}
	return Admission{}, false
}

func hold(r Reason, until time.Time) Admission {
	return Admission{Reason: r, RetryAt: until}
}

// standingReason is how a destination reports an unusable account: protected
// or reserved capacity as reserve, anything else as no capacity.
func standingReason(s quota.Standing) Reason {
	if s.Reason == quota.ReasonReserve || s.Reason == quota.ReasonReservedCapacity {
		return ReasonReserve
	}
	return ReasonNoCapacity
}

// refusedUntil is when an unusable account's refusing windows have all reset:
// the latest reset among them, since the one whose quota returns last keeps
// the account shut longest. Zero when no refusing window gives a reset still
// ahead, as for an unread, stale or expired account.
func refusedUntil(s quota.Standing, now time.Time) time.Time {
	var until time.Time
	for _, w := range s.Windows {
		switch w.Reason {
		case quota.ReasonLimit, quota.ReasonReserve, quota.ReasonReservedCapacity:
			if w.ResetsAt.After(now) && w.ResetsAt.After(until) {
				until = w.ResetsAt
			}
		}
	}
	return until
}

// after is t when it lies after now, else zero.
func after(t, now time.Time) time.Time {
	if t.After(now) {
		return t
	}
	return time.Time{}
}
