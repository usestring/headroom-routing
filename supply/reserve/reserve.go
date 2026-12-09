package reserve

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Policy is the protection a group of accounts keeps. Shares are of the
// window.
type Policy struct {
	// Reserve is the long-window share kept; ShortReserve the short one.
	Reserve      float64
	ShortReserve float64
	LoseIt       LoseIt
	Buffer       Buffer
	Slowdown     Slowdown
	// Floors chooses, per floor, the fixed share or the owner forecast.
	Floors FloorModes
}

// Tier lets an account be used down to Floor left once its long window
// resets within Within.
type Tier struct {
	Within time.Duration
	Floor  float64
}

// LoseIt is use-it-or-lose-it lending.
type LoseIt struct {
	Tiers []Tier
	// Margin is kept above the owner's forecast need.
	Margin float64
	// ShortFloor replaces ShortReserve once the long window resets within
	// ShortWithin.
	ShortFloor  float64
	ShortWithin time.Duration
}

// BufferClass is one caller class's floor and caps per buffer activation.
type BufferClass struct {
	Name     string
	Floor    float64
	Requests int
	Tokens   int64
}

// Buffer is emergency lending when nothing else can serve.
type Buffer struct {
	Classes []BufferClass
	// Expiry bounds an activation and Rest is the pause after one.
	Expiry time.Duration
	Rest   time.Duration
}

// SlowdownMode is whether owner slowdown is enforced.
type SlowdownMode string

// The owner slowdown modes.
const (
	SlowdownOff    SlowdownMode = "off"
	SlowdownShadow SlowdownMode = "shadow"
	SlowdownOn     SlowdownMode = "on"
)

// Slowdown scales lose-it lending down while the owner uses the account.
type Slowdown struct {
	Mode SlowdownMode
	// Window is the trailing span owner use is measured over, Quiet how long
	// a pace holds without a newer reading, and Horizon how far ahead a pace
	// is projected.
	Window, Quiet, Horizon time.Duration
	// MinScale is the least share of lending kept.
	MinScale float64
}

// FloorMode is how a floor is set.
type FloorMode string

// The floor modes.
const (
	FloorFixed    FloorMode = "fixed"
	FloorForecast FloorMode = "forecast"
)

// FloorModes chooses the mode of each floor and the forecast parameters.
type FloorModes struct {
	Reserve, Buffer, Short FloorMode
	Quantile, Margin       float64
	// MaxShift bounds how far a forecast may lower a floor below the fixed
	// one; it may raise a floor without bound.
	MaxShift float64
}

// Levels are one account's own overrides of the group's shares.
type Levels struct {
	Reserve, LoseItFloor, ShortReserve float64
}

// Hold is why an account takes no new work.
type Hold string

// The holds a Verdict reports.
const (
	HoldNone         Hold = ""
	HoldReserve      Hold = "reserve"
	HoldShortReserve Hold = "short_reserve"
	HoldShortUnknown Hold = "short_unknown"
	HoldOverage      Hold = "overage"
)

// Borrow is the lending state an account serves in.
type Borrow uint8

// The borrow states.
const (
	BorrowNone Borrow = iota
	BorrowLoseIt
	BorrowBuffer
)

// Input is one protected account at one instant.
type Input struct {
	Reading quota.Reading
	Levels  Levels
	// OwnerNeed is the owner's forecast use to the long reset as a share of
	// the window; negative when no forecast has been built.
	OwnerNeed float64
	// OwnerRate is the owner's current pace per hour; NaN when unknown.
	OwnerRate float64
	// ShortEstimate stands in for a short window the reading leaves out;
	// NaN when there is none.
	ShortEstimate float64
	// Starved reports that no unprotected account can serve now.
	Starved bool
	// Class is the caller class, for the buffer.
	Class  string
	Buffer BufferState
}

// BufferState is one account's buffer activation.
type BufferState struct {
	Started   time.Time
	RestUntil time.Time
	Requests  map[string]int
	Tokens    map[string]int64
}

// Verdict is what an account may take now.
type Verdict struct {
	Hold   Hold
	Borrow Borrow
	// LongCeiling and ShortCeiling are the utilization the account may be
	// taken to; Protected is the long share kept for the owner.
	LongCeiling  float64
	ShortCeiling float64
	Protected    float64
	// Scale is the owner slowdown factor applied to lose-it, 1 when none.
	Scale float64
}
