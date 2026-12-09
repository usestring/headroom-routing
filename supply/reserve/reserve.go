package reserve

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Policy is the protection a group of accounts keeps. Shares are of the
// window.
type Policy struct {
	// Reserve is the long-window share kept; ShortReserve the short one. They
	// are the levels of an account with no Levels of its own.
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

// LoseIt is use-it-or-lose-it lending. It is off while Tiers is empty.
type LoseIt struct {
	// Tiers are the lose-it tiers, nearest the reset first. The first tier
	// whose Within the time to the reset falls in applies.
	Tiers []Tier
	// Margin is kept above the owner's forecast need.
	Margin float64
	// ShortFloor replaces ShortReserve once the long window resets within
	// ShortWithin.
	ShortFloor  float64
	ShortWithin time.Duration
}

// BufferClass is one caller class's floor and caps per buffer activation. A
// class with no request or no token allowance never borrows.
type BufferClass struct {
	Name     string
	Floor    float64
	Requests int
	Tokens   int64
}

// Buffer is emergency lending when nothing else can serve. It is off while
// Classes is empty.
type Buffer struct {
	Classes []BufferClass
	// Expiry bounds an activation and Rest is the pause after one that ran
	// its full Expiry.
	Expiry time.Duration
	Rest   time.Duration
}

// SlowdownMode is whether owner slowdown is enforced.
type SlowdownMode string

// The owner slowdown modes. The zero value is off.
const (
	SlowdownOff    SlowdownMode = "off"
	SlowdownShadow SlowdownMode = "shadow"
	SlowdownOn     SlowdownMode = "on"
)

// Slowdown scales lose-it lending down while the owner uses the account.
type Slowdown struct {
	// Mode off ignores the owner's pace; shadow reports the scale without
	// applying it; on steers lose-it's targets by it.
	Mode SlowdownMode
	// Window is the trailing span owner use is measured over, Quiet how long
	// a pace holds without a newer reading, and Horizon how far ahead a pace
	// is projected in the long window. Window and Quiet are for the caller
	// that measures the pace (OutsideUse).
	Window, Quiet, Horizon time.Duration
	// MinScale is the least share of lending kept, above 0 so lose-it never
	// stops lending.
	MinScale float64
}

// FloorMode is how a floor is set.
type FloorMode string

// The floor modes. The zero value is fixed.
const (
	FloorFixed    FloorMode = "fixed"
	FloorForecast FloorMode = "forecast"
)

// FloorModes chooses the mode of each floor and the forecast parameters.
// Reserve is the long window's reserve, Buffer the buffer classes' floors,
// and Short both the short reserve and lose-it's short floor.
type FloorModes struct {
	Reserve, Buffer, Short FloorMode
	// Quantile is the quantile of the owner's forecast the caller resolves
	// each FloorNeed at, and Margin what a forecast floor keeps above it.
	Quantile, Margin float64
	// MaxShift bounds how far a forecast may lower a floor below the fixed
	// one; it may raise a floor without bound.
	MaxShift float64
}

// Levels are one account's own shares in place of the group's.
type Levels struct {
	// Reserve and ShortReserve replace the Policy's; LoseItFloor is a share
	// lose-it never goes below on this account, whatever its tier.
	Reserve, LoseItFloor, ShortReserve float64
}

// Basis is what a forecast-mode floor follows.
type Basis uint8

// The floor bases. The zero value keeps the fixed floor.
const (
	// BasisFixed is no usable forecast: the fixed floor holds.
	BasisFixed Basis = iota
	// BasisOwner is the owner's own forecast, which passed its checks.
	BasisOwner
	// BasisConservative is a cautious need used when the owner's forecast
	// did not pass. It only ever raises a floor.
	BasisConservative
)

// FloorNeed is a window's forecast owner use to its reset, as a share of the
// window, and what it rests on.
type FloorNeed struct {
	Need  float64
	Basis Basis
}

// Hold is why an account takes no new work.
type Hold string

// The holds a Verdict reports.
const (
	HoldNone Hold = ""
	// HoldReserve is a long window at its ceiling, or an unread account whose
	// reserve is the whole window.
	HoldReserve Hold = "reserve"
	// HoldShortReserve is a short window at its ceiling. The buffer never
	// lends past it.
	HoldShortReserve Hold = "short_reserve"
	// HoldShortUnknown is a short window the reading leaves out, estimated
	// to have reached its ceiling. The buffer never lends past it.
	HoldShortUnknown Hold = "short_unknown"
	// HoldOverage is a spent window that would, or may, bill the request as
	// overage with no daily allowance left.
	HoldOverage Hold = "overage"
)

// Borrow is the lending state an account serves in.
type Borrow uint8

// The borrow states.
const (
	BorrowNone Borrow = iota
	BorrowLoseIt
	BorrowBuffer
)

// Input is one account at one instant. Evaluate reads the account's first
// Budget window as its long window and its first Burst window as its short
// one. A window whose Used is NaN or whose ObservedAt is zero is unread.
type Input struct {
	Reading quota.Reading
	// Protected says the account's group keeps reserves. The overage guard
	// applies either way.
	Protected bool
	// Unsteered says the caller routes the account without its quota: the
	// reserves read it as unread, while the overage guard still reads it.
	Unsteered bool
	// Levels are the account's own shares; nil takes the Policy's, with no
	// lose-it floor of its own.
	Levels *Levels
	// LongNeed and ShortNeed set each window's floors in forecast mode
	// (Policy.Floors). Their zero values keep the fixed floors.
	LongNeed, ShortNeed FloorNeed
	// OwnerNeed is the owner's forecast use to the long reset as a share of
	// the window, for lose-it; negative when no forecast has been built.
	OwnerNeed float64
	// OwnerRate is the owner's current pace in short window per hour; NaN
	// when unknown. A caller measures it as OutsideUse over Slowdown.Window,
	// less one reading's rounding, per hour, holding the highest pace of the
	// readings within Slowdown.Quiet of the latest.
	OwnerRate float64
	// LongPerShort is the long window's use per unit of the short window's
	// (LongPerShort fits it); NaN when unknown.
	LongPerShort float64
	// ShortEstimate stands in for a short window the reading leaves out;
	// NaN when there is none.
	ShortEstimate float64
	// Billed is the requests billed as overage on the account over the last
	// day, and BillCap how many it may bill in a day, 0 for none.
	Billed, BillCap int
	// Starved reports that no account the caller may use can serve now
	// without a refusal: each is held or has a spent window.
	Starved bool
	// Class is the caller class, for the buffer.
	Class string
	// Buffer is the account's buffer activation. Evaluate settles it in
	// place when it asks the buffer; nil is an account that never borrowed.
	Buffer *BufferState
}

// BufferState is one account's buffer activation. The caller keeps one per
// account and updates it with Serve, AddTokens and End.
type BufferState struct {
	// Started is when the running activation began; zero while none runs.
	Started time.Time
	// RestUntil is when the rest after an expired activation ends.
	RestUntil time.Time
	// Requests and Tokens are what each class has used of the running
	// activation.
	Requests map[string]int
	Tokens   map[string]int64
}

// Verdict is what an account may take now.
type Verdict struct {
	Hold   Hold
	Borrow Borrow
	// LongCeiling and ShortCeiling are the utilization the account may be
	// taken to; past one it is held.
	LongCeiling  float64
	ShortCeiling float64
	// LongTarget and ShortTarget are where the account is steered, at most
	// its ceilings: lower while lose-it slows for an owner at work. Past a
	// target it takes no new sessions but keeps the ones it has.
	LongTarget  float64
	ShortTarget float64
	// Protected is the long share kept for the owner: inside a lose-it tier
	// the largest of the tier's floor, the owner's need plus the margin and
	// the account's own floor (1 while no need is forecast), otherwise the
	// reserve. 0 for an account whose reserves do not apply or whose long
	// window is unread.
	Protected float64
	// TierFloor is the floor of the lose-it tier the long window is in; NaN
	// outside every tier.
	TierFloor float64
	// Scale is the owner slowdown factor on lose-it, 1 when none. In shadow
	// mode it is reported but not applied.
	Scale float64
	// OwnerNeed is what the owner's pace uses of the long window by its
	// reset or the slowdown's Horizon, whichever is sooner; NaN without one.
	OwnerNeed float64
}
