package forecast

import (
	"math"
	"time"
)

// Lending. Routing serves a pool's overflow from other quota: a protected
// account lends what its owner does not keep, and prepaid credit serves until
// its allowance is spent. The owner's share kept falls as the long window
// nears its reset (tiers that lend what would otherwise be lost), so lending
// grows through the window. Lend is that rule as the forecast needs it: what
// an account keeps at any time to its reset, not only now.

// LendTier lets a protected account be used down to Floor left once its long
// window resets within Within.
type LendTier struct {
	Within time.Duration
	Floor  float64
}

// Lend is how a protected account lends to other pools. Shares are of the
// window.
type Lend struct {
	// Reserve is the long-window share kept outside any tier, and Floor the
	// account's own floor, kept under every tier.
	Reserve, Floor float64
	// Tiers are nearest the reset first; none when lending below the reserve
	// is off.
	Tiers []LendTier
	// NeedPerHour is the owner's forecast use per hour outside the supplier
	// to the reset (a need over the hours left, spread evenly), and Margin
	// what is kept above it. A negative NeedPerHour is no forecast yet:
	// nothing below the reserve is lent until one is built.
	NeedPerHour, Margin float64
	// ShortReserve is the short-window share kept, and ShortFloor what is
	// kept of it instead once the long window resets within ShortWithin.
	ShortReserve, ShortFloor float64
	ShortWithin              time.Duration
}

// Keep is the long and short window shares the owner keeps when the long
// window resets in until: the reserve, or inside a tier the largest of the
// tier's floor, the owner's need to the reset plus the margin, and the
// account's own floor, when that keeps less than the reserve.
func (l Lend) Keep(until time.Duration) (long, short float64) {
	if l.NeedPerHour < 0 {
		return l.Reserve, l.ShortReserve
	}
	return l.KeepFor(until, l.NeedPerHour*until.Hours())
}

// KeepFor is Keep for an owner forecast to use need of the long window
// before it resets, in place of NeedPerHour; a negative or NaN need is no
// forecast yet. It lets a caller that forecasts the whole need, such as
// supply/reserve, keep exactly what Keep would without dividing it by the
// hours and multiplying back.
func (l Lend) KeepFor(until time.Duration, need float64) (long, short float64) {
	long, short = l.Reserve, l.ShortReserve
	if until <= 0 || !(need >= 0) {
		return long, short
	}
	for _, t := range l.Tiers {
		if until > t.Within {
			continue
		}
		g := min(max(t.Floor, need+l.Margin, l.Floor), 1)
		if g < l.Reserve {
			long = g
			if until <= l.ShortWithin {
				short = math.Min(short, l.ShortFloor)
			}
		}
		break
	}
	return long, short
}

// lendRoom is what a lender with long window use u and short window s may
// lend when its long window resets in until, as a share of its long window.
func (l Lend) lendRoom(u float64, s ShortLimit, until time.Duration) float64 {
	keepLong, keepShort := l.Keep(until)
	room := max(1-keepLong-u, 0)
	if s.has() {
		room = min(room, s.Cap*max(1-keepShort-s.U, 0))
	}
	return room
}

// Room is what a lender with long window use u and short window s (as last
// read) may lend at now, its long window resetting at reset.
func (l Lend) Room(u float64, s ShortLimit, reset, now time.Time) float64 {
	return l.lendRoom(u, s.at(now), UntilReset(reset, now))
}

// ownRoom is what an account's owner can still use of it: the whole of both
// windows, as no reserve limits its owner.
func ownRoom(u float64, s ShortLimit) float64 {
	room := max(1-u, 0)
	if s.has() {
		room = min(room, s.Cap*max(1-s.U, 0))
	}
	return room
}
