package quota

import (
	"math"
	"slices"
	"time"
)

// Assess is how r stands for new work at now under p.
//
// An account is usable only when every window it reports is read, fresh and
// clear of its ceiling. Before any window is read, p must be valid for r
// (invalid_options, see Policy.Reserved), the subscription must not have
// ended at or before now (expired, with ResetsAt its end), and r must report
// at least one window, every Required one and no name twice (unread).
//
// A reset more than one Length after the window's observation is read as
// exactly one Length after it, since the window refills at least that often;
// the window's standing carries that reset. Each window then gets the first
// of these reasons that applies, in order:
//
//   - unread: its share is unknown, it carries no observation time, or it
//     has started but gives no reset.
//   - stale: it was observed outside p.Freshness, or its reset passed after
//     it was observed, so its use now is unknown.
//   - limit, reserve, reserved_capacity: it is spent, inside the Taper's
//     reserve, or inside the capacity p.Reserved protects.
//
// The account is unread if any window is, else stale if any window is. Else
// a refusing window refuses it, and with several the one whose quota returns
// last gives the reason, since it keeps the account shut longest. Under a
// non-strict Policy a window inside only the Taper's reserve does not refuse:
// the account stays usable with InReserve set and Reason reserve. Protected
// capacity refuses either way unless UseReserved is set.
//
// A subscription end before a window's reset takes the reset's place for
// that window: the reserve tapers toward it and the quota is lost there.
// Margin and Expiring cover every window whose headroom is known, so they
// describe a refused account too; they are NaN when no window's is.
func Assess(r Reading, now time.Time, p Policy) Standing {
	st := Standing{Account: r.Account, Margin: math.NaN(), Expiring: math.NaN()}
	switch {
	case !p.valid(r):
		st.Reason = ReasonInvalidOptions
		return st
	case !r.ExpiresAt.IsZero() && !r.ExpiresAt.After(now):
		st.Reason, st.ResetsAt = ReasonExpired, r.ExpiresAt
		return st
	case !complete(r, p.Required):
		st.Reason = ReasonUnread
		return st
	}

	st.Windows = make([]WindowStanding, len(r.Windows))
	var unread, stale, inReserve bool
	var refusal Reason
	var refusalAt time.Time
	pressure := math.Inf(1)
	for i, w := range r.Windows {
		ws, deadline := p.window(w, r.ExpiresAt, now)
		st.Windows[i] = ws
		switch ws.Reason {
		case ReasonUnread:
			unread = true
			continue
		case ReasonStale:
			stale = true
			continue
		}
		if math.IsNaN(st.Margin) || ws.Headroom < st.Margin {
			st.Margin, st.MarginWindow = ws.Headroom, w.Name
		}
		// The window that binds is the one with the least headroom for the
		// time left before its quota is lost: a window with little left that
		// resets later bounds what the account can still spend more than a
		// roomy one about to reset.
		if w.Kind == Budget || w.Kind == Credit {
			hours := deadline.Sub(now).Hours()
			if v := ws.Headroom / (hours * hours); v < pressure {
				pressure = v
				st.Expiring, st.ExpiringWindow, st.ResetsAt = ws.Headroom, w.Name, deadline
			}
		}
		switch {
		case ws.Reason == ReasonReserve && !p.Strict:
			inReserve = true
		case ws.Reason != ReasonOK && (refusal == "" || deadline.After(refusalAt)):
			refusal, refusalAt = ws.Reason, deadline
		}
	}
	switch {
	case unread:
		st.Reason = ReasonUnread
	case stale:
		st.Reason = ReasonStale
	case refusal != "":
		st.Reason = refusal
	case inReserve:
		st.Usable, st.InReserve, st.Reason = true, true, ReasonReserve
	default:
		st.Usable, st.Reason = true, ReasonOK
	}
	return st
}

// complete reports whether r reports at least one window, every required
// one, and no name twice.
func complete(r Reading, required []string) bool {
	if len(r.Windows) == 0 {
		return false
	}
	names := make([]string, 0, len(r.Windows))
	for _, w := range r.Windows {
		if slices.Contains(names, w.Name) {
			return false
		}
		names = append(names, w.Name)
	}
	for _, name := range required {
		if !slices.Contains(names, name) {
			return false
		}
	}
	return true
}

// window assesses one window of a reading whose subscription ends at
// expires (zero for none). deadline is when the window's unused quota is
// lost: its reset, the end of its whole Length for a window not yet
// started, or the subscription's end if that comes first.
func (p Policy) window(w Window, expires, now time.Time) (ws WindowStanding, deadline time.Time) {
	started := !w.ResetsAt.IsZero()
	if started && w.Length > 0 && !w.ObservedAt.IsZero() && w.ResetsAt.Sub(w.ObservedAt) > w.Length {
		// A window refills at least once a period, so a later reset, such as
		// one an upstream rounds up, cannot be the one that comes first.
		w.ResetsAt = w.ObservedAt.Add(w.Length)
	}
	ws = WindowStanding{Window: w, Ceiling: math.NaN(), Headroom: math.NaN(), ProjectedUnused: math.NaN()}
	switch {
	case math.IsNaN(w.Used) || math.IsInf(w.Used, 0) || w.Used < 0, w.ObservedAt.IsZero(), w.Length < 0,
		!started && (w.Used != 0 || w.Length == 0):
		ws.Reason = ReasonUnread
		return ws, time.Time{}
	case w.ObservedAt.After(now.Add(p.Freshness.MaxSkew)), now.Sub(w.ObservedAt) > p.Freshness.MaxAge,
		started && !w.ResetsAt.After(now):
		ws.Reason = ReasonStale
		return ws, time.Time{}
	}

	deadline = w.ResetsAt
	if !started {
		deadline = now.Add(w.Length)
	}
	if !expires.IsZero() && expires.Before(deadline) {
		deadline = expires
	}
	tapered := w
	tapered.ResetsAt = deadline
	ceiling := p.taperCeiling(tapered, now)
	ws.Ceiling = max(0, ceiling-p.protected(w.Name))
	ws.Headroom = ws.Ceiling - w.Used
	switch {
	case w.Used >= 1:
		ws.Reason = ReasonLimit
	case w.Used >= ceiling:
		ws.Reason = ReasonReserve
	case w.Used >= ws.Ceiling:
		ws.Reason = ReasonReservedCapacity
	default:
		ws.Reason = ReasonOK
	}

	// A window not yet started has no pace to project. Otherwise project
	// from the observation, not from now, so use since the reading counts.
	if started {
		ahead := deadline.Sub(w.ObservedAt).Hours()
		rate := w.BurnPerHour
		if math.IsNaN(rate) && w.Length > 0 {
			if elapsed := (w.Length - w.ResetsAt.Sub(w.ObservedAt)).Hours(); elapsed >= 1 {
				rate = w.Used / elapsed
			}
		}
		if rate >= 0 && !math.IsInf(rate, 0) {
			ws.ProjectedUnused = max(0, 1-w.Used-rate*ahead)
		}
	}
	return ws, deadline
}
