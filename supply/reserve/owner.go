package reserve

import (
	"math"
	"time"
)

// Owner slowdown. A forecast cannot see an owner who sits down to work now.
// While the owner uses a lending account directly, lose-it lends less of it
// in proportion to the risk the owner runs short: what they are on pace to
// use before the reset, against the room lose-it has above what it keeps
// for them. It never stops lending: at most it scales lose-it's extra
// lending down to MinScale of itself.
//
// Owner use is the rise of the short window that the caller's own served
// units do not explain, summed over successive readings:
//
//	outside = Σ Δu - κ · Σ served
//
// κ is the short-window share one served unit uses, fitted on the account's
// own history; without a trusted κ a span the caller served says nothing.
// Summed over a span the readings telescope, so each reading's rounding
// cancels, and so does use that lands a reading late. From the owner's pace
// (OutsideUse per hour):
//
//	need  = rate · ρ · min(hours to the long reset, Horizon)   (long window)
//	need5 = rate · hours to the short reset                     (short window)
//	risk  = max(need / room, need5 / room5)
//	scale = clamp(1 - risk, MinScale, 1)
//
// where room is the long window left above what lose-it keeps and room5 the
// short window left above lose-it's short floor, while that floor applies. ρ
// is the long window's use per unit of the short window's (LongPerShort). A
// pace says what the next few hours hold, not the days to a long reset: past
// Horizon the owner's forecast need, already kept, covers them. Lose-it then
// steers the account to
//
//	keep = Protected + (1 - scale) · (reserve - Protected)
//
// and the short window the same way between its floor and its reserve.

// Constants of reading a pair of short-window samples.
const (
	// maxPair is the longest gap between two samples whose rise is read:
	// over a longer one the readings say nothing about when the use fell.
	maxPair = 6 * time.Hour
	// newWindow is how far a sample's reset may move before it is a new
	// window.
	newWindow = time.Hour
	// fall is the drop without a reset that is read as a lost reading once,
	// and as a reset only when the next sample holds it.
	fall = 0.02
	// settleAfter is how long after a span that cannot be told an idle
	// span's rise is still not read: served use lands a reading late, and
	// with no κ to offset it in the span before, it would read as the owner's.
	settleAfter = 5 * time.Minute
	// minRhoUse is the short window's use, summed over hours with both
	// windows read, that ρ needs: one full short window.
	minRhoUse = 1.0
)

// Sample is one short-window reading for the owner slowdown.
type Sample struct {
	At       time.Time
	Used     float64
	ResetsAt time.Time
	// Served is the caller's cumulative served units on the account when the
	// reading was taken, in the units κ is fitted in.
	Served float64
	// Gaps counts, cumulatively, spans whose served units are not all known:
	// a pair of samples with a gap between them says nothing.
	Gaps int
}

// OutsideUse is the rise of the samples ending after from that the caller's
// served units do not explain at kappa (the short-window share per served
// unit; NaN when unknown), at least 0. It is NaN when no span can be told. A
// fall without a reset is skipped once (an empty reading, a poll that lost
// its windows), and read as a reset only when the next sample holds it.
func OutsideUse(samples []Sample, from time.Time, kappa float64) float64 {
	if len(samples) == 0 {
		return math.NaN()
	}
	total, pairs := 0.0, 0
	base, dropped := samples[0], false
	var untold time.Time // the end of the last span that could not be told
	for _, cur := range samples[1:] {
		if cur.At.Sub(base.At) > maxPair {
			base, dropped = cur, false
			continue
		}
		du := cur.Used - base.Used
		switch {
		case cur.ResetsAt.After(base.ResetsAt.Add(newWindow)):
			// A new window: its use so far is all of its utilization.
			du = cur.Used
		case cur.Used < base.Used-fall && !dropped:
			dropped = true
			continue
		case cur.Used < base.Used-fall:
			du = cur.Used
		}
		served, gap, start := cur.Served-base.Served, cur.Gaps != base.Gaps, base.At
		base, dropped = cur, false
		if gap || served > 0 && math.IsNaN(kappa) {
			untold = cur.At
			continue
		}
		if !cur.At.After(from) || !untold.IsZero() && start.Sub(untold) < settleAfter {
			continue
		}
		if served > 0 {
			du -= kappa * served
		}
		total += du
		pairs++
	}
	if pairs == 0 {
		return math.NaN()
	}
	return max(total, 0)
}

// OwnerScale is the share of lose-it's extra lending kept for an owner on
// pace to use rate of the short window an hour (NaN when unknown), and need,
// what that pace uses of the long window by its reset, untilLong hours away,
// or within s.Horizon, whichever is sooner (NaN without longPerShort).
// roomLong and roomShort are each window left above what lose-it keeps, and
// untilShort the hours to the short reset; a NaN roomShort leaves the short
// window out. OwnerScale ignores s.Mode.
func OwnerScale(s Slowdown, rate, longPerShort, untilLong, roomLong, untilShort, roomShort float64) (need, scale float64) {
	need = math.NaN()
	if math.IsNaN(rate) {
		return need, 1
	}
	risk := 0.0
	if !math.IsNaN(longPerShort) {
		need = rate * longPerShort * min(untilLong, s.Horizon.Hours())
		risk = need / roomLong
	}
	if !math.IsNaN(roomShort) {
		risk = max(risk, rate*untilShort/roomShort)
	}
	if math.IsNaN(risk) {
		// 0/0: no pace and no room.
		risk = 0
	}
	return need, min(max(1-risk, s.MinScale), 1)
}

// LongPerShort is ρ, the long window's use per unit of the short window's,
// from an account's hourly increments of each (NaN for an hour not read;
// the short one without the hours it sat at a cap). ok is false until the
// hours read in both sum to one full short window.
func LongPerShort(long, short []float64) (rho float64, ok bool) {
	var sl, ss float64
	for i := range min(len(long), len(short)) {
		if !math.IsNaN(long[i]) && !math.IsNaN(short[i]) {
			sl, ss = sl+long[i], ss+short[i]
		}
	}
	if ss >= minRhoUse && sl > 0 {
		return sl / ss, true
	}
	return math.NaN(), false
}
