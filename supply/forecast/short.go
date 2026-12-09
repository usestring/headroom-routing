package forecast

import (
	"math"
	"slices"
	"time"
)

// The short window. Some accounts have a short (burst) window beside the long
// one, and a request is refused once either is full. An account with long
// window quota left but a full short window serves nothing until that window
// ends, so a pool can refuse requests long before its long-window quota runs
// out: one full short window holds only a fraction of a long one (Cap), and a
// freshly reset account absorbs about one short window before the short
// window limits it.

// ShortLimit is an account's short (burst) window as the forecast models it.
type ShortLimit struct {
	// Cap is how much of the long window one full short window holds, as a
	// share of the long window (0.25: four full short windows use a long
	// one). 0 means the account has no short window and only its long one
	// limits it.
	Cap float64
	// U is the window's utilization now and Ceiling the most routing uses
	// of it (0 means 1).
	U, Ceiling float64
	// Reset is when the current window ends; zero when none has started. A
	// window starts with the first use after the last one ended and lasts
	// Length. Length is required with Cap: without it the account is
	// modelled with no short window.
	Reset  time.Time
	Length time.Duration
}

// has reports whether the account has a short window to model.
func (s ShortLimit) has() bool { return s.Cap > 0 && s.Length > 0 }

func (s ShortLimit) ceiling() float64 {
	if s.Ceiling <= 0 {
		return 1
	}
	return s.Ceiling
}

// at is the window as it stands at t: one whose reset has passed is empty
// and not started.
func (s ShortLimit) at(t time.Time) ShortLimit {
	if !s.Reset.IsZero() && !s.Reset.After(t) {
		s.U, s.Reset = 0, time.Time{}
	}
	return s
}

// room is what the short window still lets the account serve now, in the
// long window's share; +Inf without a short window.
func (s ShortLimit) room() float64 {
	if !s.has() {
		return math.Inf(1)
	}
	return s.Cap * max(s.ceiling()-s.U, 0)
}

// use records long-window use d (a share of the long window) at t: the
// short window fills by d/Cap, starting a window when none runs.
func (s *ShortLimit) use(d float64, t time.Time) {
	if !s.has() || d <= 0 {
		return
	}
	if s.Reset.IsZero() {
		s.Reset = t.Add(s.Length)
	}
	s.U += d / s.Cap
}

// Usable reports whether an account can take a request now: its long window
// below its ceiling and its short window, as it stands at now, below its
// own.
func Usable(longU, longCeiling float64, s ShortLimit, now time.Time) bool {
	if longCeiling-longU <= HitSlack {
		return false
	}
	s = s.at(now)
	return !s.has() || s.ceiling()-s.U > HitSlack
}

// ShortUseFromLong estimates the utilization of a short window of the given
// length that the readings leave out, from the long window's: the long
// window's rise since the last hourly reading at least length before now,
// over capacity (ShortLimit.Cap). long[i] and short[i] are the last readings of
// each window in the hour starting start+i (NaN when unread); u is the long
// reading now. WHY a rolling rise: a short window running now started within
// its length, so it holds no more of the long window than that, and the
// estimate errs high without knowing when the window started. It falls as
// older use leaves it, so an account held on it serves again at the rate its
// short window allows, not one window later. A rise across a long-window
// reset counts from the new window. A short reading of a window still running
// is a floor: it may hold use from before the readings start. 0 when
// capacity or length is 0: no short window.
func ShortUseFromLong(long, short []Reading, start time.Time, u, capacity float64, length time.Duration, now time.Time) float64 {
	if capacity <= 0 || length <= 0 {
		return 0
	}
	// The last hour that ended at or before the window's earliest start.
	last := min(int(math.Floor(now.Add(-length).Sub(start).Hours()))-1, len(long)-1)
	prev, from := math.NaN(), 0
	for i := last; i >= 0; i-- {
		if !math.IsNaN(long[i].U) {
			prev, from = long[i].U, i+1
			break
		}
	}
	rise := 0.0
	step := func(x float64) {
		if math.IsNaN(x) {
			return
		}
		if x > prev {
			rise += x - prev
		}
		prev = x
	}
	for _, r := range long[from:] {
		step(r.U)
	}
	step(u)
	est := rise / capacity
	for i := min(len(short), len(long)) - 1; i >= 0; i-- {
		s := short[i]
		if math.IsNaN(s.U) {
			continue
		}
		if s.Reset.After(now) && !math.IsNaN(long[i].U) {
			est = max(est, s.U+max(u-long[i].U, 0)/capacity)
		}
		break
	}
	return est
}

// ServeRate is the most an account can serve per hour, sustained, as a
// share of its long window: one short window every short-window length, and
// never more than the long window's room. An account without a short
// window can serve all its room within the hour.
func ServeRate(longRoom float64, s ShortLimit) float64 {
	longRoom = max(longRoom, 0)
	if !s.has() {
		return longRoom
	}
	return min(longRoom, s.Cap*s.ceiling()) / s.Length.Hours()
}

// ShortSeenWithin is how recently an account's readings must have shown a
// short window for it to be limited by one. WHY: not every account has a
// short window, and an upstream may drop it; an account whose readings stop
// showing one is forecast without it once this long has passed, with no
// configuration to change. Two days covers an idle account, whose window
// reads as absent until its next use.
const ShortSeenWithin = 48 * time.Hour

// ShortSeen reports whether hourly short-window readings, the last one the
// latest hour, show a window within ShortSeenWithin.
func ShortSeen(short []Reading) bool {
	n := int(ShortSeenWithin / time.Hour)
	for _, r := range short[max(len(short)-n, 0):] {
		if !math.IsNaN(r.U) {
			return true
		}
	}
	return false
}

// ShortCapOf measures how much of the long window one full short window
// holds, from paired hourly readings of both windows: the long window's rise
// over the short window's, in hours where both were read, neither reset or
// fell, and the short window was not full (its rise would be cut off).
// evidence is the short window's total rise counted, in full windows.
func ShortCapOf(long, short []Reading) (capacity, evidence float64) {
	var sumLong, sumShort float64
	for t := 1; t < min(len(long), len(short)); t++ {
		l0, l1, s0, s1 := long[t-1], long[t], short[t-1], short[t]
		if math.IsNaN(l0.U) || math.IsNaN(l1.U) || math.IsNaN(s0.U) || math.IsNaN(s1.U) {
			continue
		}
		if s1.U >= Full || s0.U >= Full {
			continue
		}
		ds, dl := s1.U-s0.U, l1.U-l0.U
		if ds <= 0 || dl < 0 || newWindow(s0, s1) || newWindow(l0, l1) {
			continue
		}
		sumLong += dl
		sumShort += ds
	}
	if sumShort <= 0 {
		return 0, 0
	}
	return sumLong / sumShort, sumShort
}

// newWindow reports whether a later reading is of a new window.
func newWindow(a, b Reading) bool {
	return !a.Reset.IsZero() && b.Reset.After(a.Reset.Add(resetSlack))
}

// ShortCaps picks each account's Cap: its own measure when it has any,
// else the median of the measured accounts', else fallback. Accounts that
// have no short window (has false) get 0. WHY: a few readings of the
// account's own are closer to its plan than other accounts' ratios, and an
// evidence-weighted pool is the heaviest users' ratio, not a typical one.
func ShortCaps(caps, evidence []float64, has []bool, fallback float64) []float64 {
	var measured []float64
	for i := range caps {
		if evidence[i] > 0 && caps[i] > 0 {
			measured = append(measured, caps[i])
		}
	}
	pooled := fallback
	if len(measured) > 0 {
		slices.Sort(measured)
		n := len(measured)
		pooled = (measured[(n-1)/2] + measured[n/2]) / 2
	}
	out := make([]float64, len(caps))
	for i := range caps {
		switch {
		case !has[i]:
		case evidence[i] > 0 && caps[i] > 0:
			out[i] = caps[i]
		default:
			out[i] = pooled
		}
	}
	return out
}
