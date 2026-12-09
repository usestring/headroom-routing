package reserve

import (
	"math"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// window is one window as the reserves read it.
type window struct {
	read bool
	u    float64
	// reset is when the window refills; zero when unknown, which never
	// comes.
	reset time.Time
}

// pending reports whether the window has not reset by now.
func (w window) pending(now time.Time) bool { return w.reset.IsZero() || w.reset.After(now) }

// until is the time to the reset; the longest duration when it is unknown.
func (w window) until(now time.Time) time.Duration {
	if w.reset.IsZero() {
		return time.Duration(math.MaxInt64)
	}
	return w.reset.Sub(now)
}

// readWindow is w at now. A window that has not started has its whole
// Length ahead of it.
func readWindow(w quota.Window, now time.Time) window {
	x := window{read: !math.IsNaN(w.Used) && !w.ObservedAt.IsZero(), u: w.Used, reset: w.ResetsAt}
	if x.reset.IsZero() && w.Length > 0 {
		x.reset = now.Add(w.Length)
	}
	if !x.read {
		x.u = 0
	}
	return x
}

// exhausted reports whether a read window of r is spent and has not reset.
func exhausted(r quota.Reading, now time.Time) bool {
	for _, w := range r.Windows {
		if x := readWindow(w, now); x.read && x.u >= 1 && x.pending(now) {
			return true
		}
	}
	return false
}

// windows are r's long and short windows at now, unread when unsteered.
func windows(r quota.Reading, unsteered bool, now time.Time) (long, short window) {
	var haveLong, haveShort bool
	for _, w := range r.Windows {
		switch {
		case w.Kind == quota.Budget && !haveLong:
			long, haveLong = readWindow(w, now), true
		case w.Kind == quota.Burst && !haveShort:
			short, haveShort = readWindow(w, now), true
		}
	}
	if unsteered {
		long, short = window{}, window{}
	}
	return long, short
}

// credit reports whether r is a prepaid credit account, which keeps no
// reserve and bills no overage.
func credit(r quota.Reading) bool {
	for _, w := range r.Windows {
		if w.Kind == quota.Credit {
			return true
		}
	}
	return false
}

// Evaluate is what account in may take at now under p.
//
// A protected account keeps its reserves: it is held once its long window
// reaches 1 - Reserve, or its short window 1 - ShortReserve. Inside a
// lose-it tier, with an owner need forecast, its long ceiling rises to
// 1 - Protected and, once the long reset is within ShortWithin, its short
// ceiling to 1 - ShortFloor. While starved, an account held at its long
// reserve serves the caller's class from the buffer, down to the class's
// floor and within its caps. Any account with a spent window that may bill
// overage is held unless its daily allowance has room. A credit account is
// never held.
//
// The caller marks an activation's requests with BufferState.Serve when it
// routes to an account Evaluate lent from the buffer.
func Evaluate(p Policy, in Input, now time.Time) Verdict {
	v := Verdict{LongCeiling: 1, ShortCeiling: 1, LongTarget: 1, ShortTarget: 1,
		TierFloor: math.NaN(), Scale: 1, OwnerNeed: math.NaN()}
	if credit(in.Reading) {
		return v
	}
	long, short := windows(in.Reading, in.Unsteered, now)
	// steer is the reading the caller routes by: none for an unsteered
	// account, whose windows are unread.
	steer := in.Reading
	if in.Unsteered {
		steer = quota.Reading{}
	}
	lv := p.levels(in)
	if in.Protected && lv.Reserve >= 1 && !long.read {
		// A reserve of the whole window holds an account not yet read too:
		// unread is not unused.
		v.Hold = HoldReserve
	}
	u := -1.0
	protected := 0.0
	if in.Protected && long.read {
		u, v.LongCeiling = long.u, 1-lv.Reserve
		v.Protected = lv.Reserve
		if floor, g, ok := p.glide(lv, long.until(now), in.OwnerNeed); ok {
			protected = g
			v.TierFloor, v.Protected = floor, g
			// Lose-it only lends more than the reserve does.
			if g < lv.Reserve && u < 1-g && !exhausted(steer, now) {
				v.Borrow, v.LongCeiling = BorrowLoseIt, 1-g
			}
		}
		if u >= v.LongCeiling {
			v.Hold = HoldReserve
		}
	}
	shortFloor := false
	if in.Protected {
		keep := lv.ShortReserve
		if v.Borrow == BorrowLoseIt && v.Hold == HoldNone && long.until(now) <= p.LoseIt.ShortWithin {
			shortFloor = true
			keep = math.Min(keep, p.shortFloor(in))
		}
		v.ShortCeiling = 1 - keep
		switch {
		case keep >= 1 || short.read && short.pending(now) && short.u >= v.ShortCeiling:
			// It replaces the long reserve's hold: an account held for its
			// short window is no spare the buffer may use.
			v.Hold = HoldShortReserve
		case !short.read && long.read:
			if !math.IsNaN(in.ShortEstimate) && in.ShortEstimate >= v.ShortCeiling {
				v.Hold = HoldShortUnknown
			}
		}
	}
	if v.Hold != HoldReserve && exhausted(in.Reading, now) && in.Reading.Overage != quota.OverageOff &&
		!(in.BillCap > 0 && in.Billed < in.BillCap) {
		// Named before the short reserve: the request would have been billed.
		v.Hold = HoldOverage
	}
	v.LongTarget, v.ShortTarget = v.LongCeiling, v.ShortCeiling
	if v.Borrow == BorrowLoseIt && v.Hold == HoldNone {
		slowForOwner(p, in, lv, long, short, protected, u, shortFloor, &v, now)
	}
	if in.Starved && v.Hold == HoldReserve && !exhausted(steer, now) {
		c := p.Buffer.class(in.Class)
		ceiling := math.Max(1-p.bufferFloor(c, in), 1-lv.Reserve)
		if u < ceiling && in.Buffer.Allow(c, p.Buffer, now) {
			v.Hold, v.Borrow = HoldNone, BorrowBuffer
			v.LongCeiling, v.LongTarget = ceiling, ceiling
		}
	}
	return v
}

// slowForOwner sets the owner slowdown's scale on v, which lose-it lends
// from, and with the slowdown on steers v below its ceilings by it.
// protected is the long share lose-it keeps and shortFloor is set while
// lose-it's short floor replaces the short reserve.
func slowForOwner(p Policy, in Input, lv Levels, long, short window, protected, u float64, shortFloor bool, v *Verdict, now time.Time) {
	rate := in.OwnerRate
	if p.Slowdown.Mode != SlowdownShadow && p.Slowdown.Mode != SlowdownOn {
		rate = math.NaN()
	}
	roomShort, untilShort := math.NaN(), 0.0
	if shortFloor && short.read && !short.reset.IsZero() && short.reset.After(now) {
		roomShort, untilShort = v.ShortCeiling-short.u, short.reset.Sub(now).Hours()
	}
	v.OwnerNeed, v.Scale = OwnerScale(p.Slowdown, rate, in.LongPerShort, long.until(now).Hours(), v.LongCeiling-u, untilShort, roomShort)
	if p.Slowdown.Mode != SlowdownOn || v.Scale >= 1 {
		return
	}
	// The scale shares out what lose-it lends beyond the reserve.
	held := 1 - v.Scale
	v.LongTarget = 1 - (protected + held*(lv.Reserve-protected))
	if shortFloor {
		keep := 1 - v.ShortCeiling
		v.ShortTarget = 1 - (keep + held*max(lv.ShortReserve-keep, 0))
	}
}
