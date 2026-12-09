// Package headroom ranks subscription accounts for an agent launch by the
// weekly quota each would lose unspent at its next reset.
//
// It is a facade over the quota, demand and supply packages, kept so that
// existing importers compile until v1. It works in percentage points and
// knows two windows by name; the packages it wraps work in shares of a window
// and read each window's kind and length instead.
//
// Deprecated: use quota.Assess, demand.Rank and supply.RecommendReset. This
// package is removed at v1.0.0.
package headroom

import (
	"maps"
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/demand"
	"github.com/usestring/headroom-routing/quota"
)

// The windows a reading must carry. FiveHour is a rate cap that refills all
// day; SevenDay, and any other window, is weekly quota that expires.
const (
	FiveHour = "five_hour"
	SevenDay = "seven_day"
)

// ObservedFreshness is how old a reading may be at its source before the
// account counts as having none.
const ObservedFreshness = 2 * time.Minute

// MinHorizon floors the time to a reset the urgency divides by, so an account
// minutes from its reset scores high rather than infinite.
const MinHorizon = demand.MinHorizon

// SwitchMargin is how much better another account must score before a
// running session is moved onto it: a move costs a restart and the cache,
// and two accounts scoring alike would otherwise trade it back and forth.
const SwitchMargin = demand.SwitchMargin

// The periods of the windows: FiveHour refills over five hours and every
// other window over a week.
const (
	fiveHourPeriod = 5 * time.Hour
	weekPeriod     = 7 * 24 * time.Hour
)

// Usage is one account's quota as last observed.
type Usage struct {
	// ExpiresAt is the subscription's fixed end, when remaining quota is lost
	// without renewal. Zero means no fixed expiration is known.
	ExpiresAt time.Time
	// ObservedAt is when the reading was taken at its source; zero is as
	// fresh as the call. A reading observed in the future, or more than
	// ObservedFreshness before it is used, makes the account ineligible.
	ObservedAt time.Time
	// Windows are the account's rate-limit windows by name. Scoring needs
	// FiveHour and SevenDay; any other window also counts.
	Windows map[string]Window
}

// Window is one rate-limit window.
type Window struct {
	// Utilization is the percentage used, 0 to 100; nil is unknown, which
	// makes the account ineligible.
	Utilization *float64
	// ResetsAt is when the window resets; zero only for an unused window.
	ResetsAt time.Time
}

// Options protects additional capacity for services authorized by the caller.
// Its caller-chosen critical levels follow the admission mechanism described by
// Topkis (1968), https://doi.org/10.1287/mnsc.15.3.160; it does not estimate optimal levels.
type Options struct {
	// ReservedCapacity is percentage points per window, in addition to Ceiling's
	// safety reserve. Omitted windows protect no additional capacity.
	ReservedCapacity map[string]float64
	// UseReservedCapacity permits this assessment to use protected capacity.
	// Ceiling's safety reserve still applies.
	UseReservedCapacity bool
}

// Standing is how one account stands for a launch now.
type Standing struct {
	FiveHourHeadroom float64
	// Usable says the account may take a launch: a fresh reading of every
	// window, none of them at its ceiling.
	Usable bool
	// Score is how urgently the account's quota must be spent for none of it
	// to expire unused: WindowScore for the scoring window, Headroom over the
	// square of the hours to ResetsAt.
	Score float64
	// Headroom is the points left before the scoring window's ceiling: its
	// limit less the reserve kept at that point of the period.
	Headroom float64
	// Window names the scoring window -- the weekly window that scores
	// lowest, or the one that made the account unusable -- and ResetsAt is
	// when it resets or the subscription expires, whichever comes first;
	// zero for an unused window or an unread account.
	Window   string
	ResetsAt time.Time
	// Margin is the least headroom any window has left, the five-hour one
	// included, and MarginWindow names it: how close the account is to the
	// point where it stops taking work.
	Margin       float64
	MarginWindow string
	// Reason says why an account is not usable: "unread", "stale",
	// "limit", "reserve", "reserved_capacity", "expired" or "invalid_options".
	Reason string
}

// Ceiling is the utilization a window may reach before the account stops
// taking launches: 100 less a reserve of 15% of the period's quota just
// after a reset, tapering to 5% just before the next one. untilReset is
// clamped to the period.
func Ceiling(untilReset, period time.Duration) float64 {
	return points(1 - quota.DefaultPolicy().Taper.Reserve(untilReset, period))
}

// Urgency is the weight on a window's headroom: one over the square of the
// hours to its reset, floored at MinHorizon. Squaring the hours makes the
// account whose unspent quota is closest to being lost win even over one
// with more headroom that resets much later: ten times nearer its reset, the
// same headroom scores a hundred times higher.
// The exponent is a heuristic; ../docs/related-algorithms.md explains why this
// differs from first-expiry allocation and Littlewood's reserve-sizing rule.
func Urgency(untilReset time.Duration) float64 {
	hours := max(untilReset, MinHorizon).Hours()
	return 1 / (hours * hours)
}

// WindowScore is one weekly window's score: its headroom, in points of
// utilization, weighted by the Urgency of its reset.
func WindowScore(headroom float64, untilReset time.Duration) float64 {
	return headroom * Urgency(untilReset)
}

// WorthSwitching is whether a session on an account scoring from should move
// to one scoring to: only for a score SwitchMargin times higher, since a
// close score buys nothing a restart pays for. It never moves a session to an
// account scoring no higher than its own.
func WorthSwitching(from, to float64) bool {
	return demand.WorthSwitching(from, to)
}

// Assess is how an account stands on a reading: its score, or why the
// reading cannot authorize a launch -- stale, missing a required window,
// unknown, expired, at its limit, or inside the reserve Ceiling keeps.
//
// Every window must be clear of its ceiling for the account to be usable,
// but only the weekly windows score: the five-hour window is a rate cap
// that refills all day, while weekly quota left at a reset is gone. With
// several weekly windows the lowest score counts, since the tightest one
// bounds what can still be spent.
func Assess(u Usage, now time.Time) Standing {
	return AssessWithOptions(u, now, Options{})
}

// AssessWithOptions applies optional capacity protection without changing Assess's defaults.
// A reserve for an absent window or outside 0..100 points makes the options invalid.
func AssessWithOptions(u Usage, now time.Time, options Options) Standing {
	observed := u.ObservedAt
	if observed.IsZero() {
		observed = now
	}
	st := quota.Assess(reading(u, observed, now), now, policy(options))
	switch {
	case st.Reason == quota.ReasonInvalidOptions:
		return Standing{Reason: string(st.Reason)}
	case st.Reason == quota.ReasonExpired:
		return Standing{Reason: string(st.Reason), ResetsAt: st.ResetsAt}
	case observed.After(now) || now.Sub(observed) > ObservedFreshness:
		// A stale reading is stale before any of its windows is judged,
		// including one it is missing.
		return Standing{Reason: "stale"}
	case st.Windows == nil:
		// The reading carries no window, lacks a required one or repeats
		// one.
		return Standing{Reason: "unread"}
	}

	// The first window by name that cannot be judged names the reason. Of
	// the windows that refuse, the one whose quota returns last does, since
	// it keeps the account shut longest.
	var refusing *quota.WindowStanding
	for i := range st.Windows {
		ws := &st.Windows[i]
		switch ws.Reason {
		case quota.ReasonUnread, quota.ReasonStale:
			return Standing{Reason: string(ws.Reason), Window: ws.Name}
		case quota.ReasonOK:
		default:
			if refusing == nil || deadline(u, ws.Name).After(deadline(u, refusing.Name)) {
				refusing = ws
			}
		}
	}
	if refusing != nil {
		return Standing{Reason: string(refusing.Reason), Window: refusing.Name, ResetsAt: deadline(u, refusing.Name)}
	}

	// Compare in points, in name order, so that equal points tie the way
	// they always have rather than on a share's rounding error.
	out := Standing{Usable: true, Score: math.Inf(1), Margin: math.Inf(1)}
	for _, ws := range st.Windows {
		head := points(ws.Headroom)
		if head < out.Margin {
			out.Margin, out.MarginWindow = head, ws.Name
		}
		if ws.Name == FiveHour {
			out.FiveHourHeadroom = head
			continue
		}
		if score := WindowScore(head, lost(ws.Window, u.ExpiresAt, now).Sub(now)); score < out.Score {
			out.Score, out.Headroom, out.Window, out.ResetsAt = score, head, ws.Name, deadline(u, ws.Name)
		}
	}
	return out
}

// reading is u as a quota reading observed at observed. FiveHour is a burst
// window and every other window a weekly budget. Windows are sorted by name,
// the order headroom has always judged them in.
//
// Two rules headroom has always applied survive the conversion: a used window
// with no reset has passed its reset, so it is stale until read again, and a
// reset more than a period after the call counts as one period away rather
// than refusing the reading.
func reading(u Usage, observed, now time.Time) quota.Reading {
	r := quota.Reading{ExpiresAt: u.ExpiresAt, Windows: make([]quota.Window, 0, len(u.Windows))}
	for _, name := range slices.Sorted(maps.Keys(u.Windows)) {
		w := u.Windows[name]
		qw := quota.Window{Name: name, Kind: quota.Budget, Length: weekPeriod, Used: math.NaN(),
			ResetsAt: w.ResetsAt, ObservedAt: observed, BurnPerHour: math.NaN()}
		if name == FiveHour {
			qw.Kind, qw.Length = quota.Burst, fiveHourPeriod
		}
		if w.Utilization != nil {
			qw.Used = *w.Utilization / 100
		}
		switch {
		case qw.ResetsAt.IsZero() && qw.Used != 0:
			qw.ResetsAt = now
		case qw.ResetsAt.After(now.Add(qw.Length)):
			qw.ResetsAt = now.Add(qw.Length)
		}
		r.Windows = append(r.Windows, qw)
	}
	return r
}

// policy is the quota policy headroom has always applied, with options'
// protected capacity: the default taper, both windows required, and a reading
// stale once it is older than ObservedFreshness. MaxSkew lets a reset clamped
// to a period from the call lie that far from a reading up to
// ObservedFreshness old; headroom refuses a reading observed after the call
// itself, before quota sees it.
func policy(options Options) quota.Policy {
	p := quota.DefaultPolicy()
	p.Freshness = quota.Freshness{MaxAge: ObservedFreshness, MaxSkew: ObservedFreshness}
	p.Required = []string{FiveHour, SevenDay}
	p.UseReserved = options.UseReservedCapacity
	if len(options.ReservedCapacity) > 0 {
		p.Reserved = make(map[string]float64, len(options.ReservedCapacity))
		for name, reserve := range options.ReservedCapacity {
			p.Reserved[name] = reserve / 100
		}
	}
	return p
}

// lost is when quota.Assess counts w's quota as lost: its reset, the end of
// its period for a window not yet started, or the subscription's end if that
// comes first.
func lost(w quota.Window, expires, now time.Time) time.Time {
	at := w.ResetsAt
	if at.IsZero() {
		at = now.Add(w.Length)
	}
	if !expires.IsZero() && expires.Before(at) {
		return expires
	}
	return at
}

// deadline is when the named window's quota is lost as Standing.ResetsAt
// reports it: its reset as read, or the subscription's end when that comes
// first or the window has not started.
func deadline(u Usage, name string) time.Time {
	at := u.Windows[name].ResetsAt
	if !u.ExpiresAt.IsZero() && (at.IsZero() || u.ExpiresAt.Before(at)) {
		return u.ExpiresAt
	}
	return at
}

// points converts a share to percentage points, rounded to a billionth of a
// point so that a share's binary rounding error does not show in a value
// that is whole in points.
func points(share float64) float64 {
	return math.Round(share*1e11) / 1e9
}
