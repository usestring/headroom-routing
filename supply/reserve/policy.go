package reserve

import (
	"time"

	"github.com/usestring/headroom-routing/supply/forecast"
)

// DefaultPolicy keeps half of each window and lends none of it: lose-it has
// no tiers, the buffer no classes, and owner slowdown is off. Its other
// values only act once a caller turns those on.
func DefaultPolicy() Policy {
	return Policy{
		Reserve:      0.5,
		ShortReserve: 0.5,
		LoseIt:       LoseIt{Margin: 0.05},
		Buffer:       Buffer{Expiry: time.Hour, Rest: time.Hour},
		Slowdown: Slowdown{Mode: SlowdownOff, Window: time.Hour, Quiet: time.Hour,
			Horizon: 5 * time.Hour, MinScale: 0.25, Rounding: 0.01},
		Floors: FloorModes{Reserve: FloorFixed, Buffer: FloorFixed, Short: FloorFixed,
			Quantile: 0.9, Margin: 0.05, MaxShift: 0.2},
	}
}

// Keep is the long and short window shares an account with levels l keeps
// when its long window resets in until and its owner is forecast to use
// ownerNeed of it by then (negative for no forecast yet): the reserves, or
// inside a lose-it tier the largest of the tier's floor, the need plus the
// margin and the account's own floor, when that keeps less than the reserve.
// The short reserve then falls to lose-it's short floor within ShortWithin.
// Keep uses the levels and floors as given; Evaluate applies forecast mode.
// It is forecast.Lend.KeepFor, the rule a lender applies, so what an
// account keeps from its own pool and what it keeps back from lending agree.
func (p Policy) Keep(l Levels, until time.Duration, ownerNeed float64) (long, short float64) {
	tiers := make([]forecast.LendTier, len(p.LoseIt.Tiers))
	for i, t := range p.LoseIt.Tiers {
		tiers[i] = forecast.LendTier{Within: t.Within, Floor: t.Floor}
	}
	lend := forecast.Lend{Reserve: l.Reserve, Floor: l.LoseItFloor, Tiers: tiers, Margin: p.LoseIt.Margin,
		ShortReserve: l.ShortReserve, ShortFloor: p.LoseIt.ShortFloor, ShortWithin: p.LoseIt.ShortWithin}
	return lend.KeepFor(until, ownerNeed)
}

// tierFloor is the floor of the first tier until falls in; ok is false
// further out than every tier, or past the reset.
func (p Policy) tierFloor(until time.Duration) (floor float64, ok bool) {
	if until <= 0 {
		return 0, false
	}
	for _, t := range p.LoseIt.Tiers {
		if until <= t.Within {
			return t.Floor, true
		}
	}
	return 0, false
}

// glide is the tier floor and the long share lose-it keeps for an owner
// forecast to need need (negative for none: lose-it keeps all of it) when the
// long window resets in until; ok is false outside every tier.
func (p Policy) glide(l Levels, until time.Duration, need float64) (floor, protected float64, ok bool) {
	floor, ok = p.tierFloor(until)
	if !ok {
		return 0, 0, false
	}
	if !(need >= 0) {
		return floor, 1, true
	}
	return floor, min(max(floor, need+p.LoseIt.Margin, l.LoseItFloor), 1), true
}

// floor is the floor forecast mode sets in place of fixed. An owner forecast
// sets its need plus the margin, at most MaxShift below fixed: a forecast
// wrong low costs the owner, one wrong high only capacity. A conservative
// need only ever raises the floor.
func (f FloorModes) floor(fixed float64, n FloorNeed) float64 {
	switch n.Basis {
	case BasisOwner:
		return min(max(n.Need+f.Margin, fixed-f.MaxShift, 0), 1)
	case BasisConservative:
		return max(fixed, min(n.Need+f.Margin, 1))
	}
	return fixed
}

// levels are in's levels with forecast mode applied. The lose-it floor never
// exceeds the reserve.
func (p Policy) levels(in Input) Levels {
	lv := Levels{Reserve: p.Reserve, ShortReserve: p.ShortReserve}
	if in.Levels != nil {
		lv = *in.Levels
	}
	if p.Floors.Short == FloorForecast {
		lv.ShortReserve = p.Floors.floor(lv.ShortReserve, in.ShortNeed)
	}
	if p.Floors.Reserve == FloorForecast {
		lv.Reserve = p.Floors.floor(lv.Reserve, in.LongNeed)
	}
	lv.LoseItFloor = min(lv.LoseItFloor, lv.Reserve)
	return lv
}

// shortFloor is the short share lose-it keeps.
func (p Policy) shortFloor(in Input) float64 {
	if p.Floors.Short != FloorForecast {
		return p.LoseIt.ShortFloor
	}
	return p.Floors.floor(p.LoseIt.ShortFloor, in.ShortNeed)
}

// bufferFloor is class c's buffer floor.
func (p Policy) bufferFloor(c BufferClass, in Input) float64 {
	if p.Floors.Buffer != FloorForecast {
		return c.Floor
	}
	return p.Floors.floor(c.Floor, in.LongNeed)
}

// class is the buffer class named name; the zero class, which never
// borrows, when there is none.
func (b Buffer) class(name string) BufferClass {
	for _, c := range b.Classes {
		if c.Name == name {
			return c
		}
	}
	return BufferClass{Name: name}
}
