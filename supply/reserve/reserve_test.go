package reserve

import (
	"math"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

var t0 = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// tiers are synthetic lose-it tiers, nearest the reset first.
var tiers = []Tier{{6 * time.Hour, 0.10}, {24 * time.Hour, 0.20}, {48 * time.Hour, 0.45}, {72 * time.Hour, 0.65}}

func near(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

// policy is a group policy with lose-it and the buffer on.
func policy() Policy {
	p := DefaultPolicy()
	p.Reserve, p.ShortReserve = 0.5, 0.4
	p.LoseIt = LoseIt{Tiers: tiers, Margin: 0.05, ShortFloor: 0.15, ShortWithin: day}
	p.Buffer.Classes = []BufferClass{
		{Name: "priority", Floor: 0.35, Requests: 200, Tokens: 6_000_000},
		{Name: "default", Floor: 0.45, Requests: 2, Tokens: 1000},
	}
	return p
}

// account is a protected account read at t0: its long window at u
// resetting in reset, and its short window at short resetting in 3h. A
// negative short leaves the short window out.
func account(u float64, reset time.Duration, short float64) Input {
	ws := []quota.Window{{Name: "long", Kind: quota.Budget, Used: u, ResetsAt: t0.Add(reset), Length: 7 * day, ObservedAt: t0}}
	if short >= 0 {
		ws = append(ws, quota.Window{Name: "short", Kind: quota.Burst, Used: short, ResetsAt: t0.Add(3 * time.Hour), Length: 5 * time.Hour, ObservedAt: t0})
	}
	return Input{Reading: quota.Reading{Account: "a", Windows: ws, Overage: quota.OverageOff}, Protected: true,
		OwnerNeed: 0, OwnerRate: math.NaN(), LongPerShort: math.NaN(), ShortEstimate: math.NaN(), Class: "default"}
}

func TestUnprotectedAccountsKeepNoReserve(t *testing.T) {
	in := account(0.8, 4*day, 0.9)
	in.Protected = false
	v := Evaluate(policy(), in, t0)
	if v.Hold != HoldNone || v.LongCeiling != 1 || v.ShortCeiling != 1 || v.Protected != 0 || v.Borrow != BorrowNone {
		t.Fatalf("unprotected: %+v", v)
	}
}

func TestReserveHoldsProtectedAccount(t *testing.T) {
	p := policy()
	if v := Evaluate(p, account(0.1, 4*day, 0), t0); v.Hold != HoldNone || !near(v.LongCeiling, 0.5) || v.Protected != 0.5 {
		t.Fatalf("under its reserve: %+v", v)
	}
	if v := Evaluate(p, account(0.6, 4*day, 0), t0); v.Hold != HoldReserve || v.Borrow != BorrowNone {
		t.Fatalf("at its reserve: %+v", v)
	}
	own := account(0.6, 4*day, 0)
	own.Levels = &Levels{Reserve: 0.3, ShortReserve: 0.4}
	if v := Evaluate(p, own, t0); v.Hold != HoldNone || !near(v.LongCeiling, 0.7) {
		t.Fatalf("its own, smaller reserve: %+v", v)
	}
}

func TestLoseItSpendsExpiringQuota(t *testing.T) {
	p := policy()
	unforecast := account(0.55, 10*time.Hour, 0)
	unforecast.OwnerNeed = -1
	if v := Evaluate(p, unforecast, t0); v.Borrow != BorrowNone || v.Hold != HoldReserve || v.Protected != 1 || v.TierFloor != 0.2 {
		t.Fatalf("before any forecast lose-it lends nothing: %+v", v)
	}
	for _, c := range []struct {
		name    string
		u       float64
		reset   time.Duration
		borrow  Borrow
		hold    Hold
		ceiling float64
	}{
		{"expiring", 0.55, 10 * time.Hour, BorrowLoseIt, HoldNone, 0.8},
		{"past its tier's floor", 0.85, 10 * time.Hour, BorrowNone, HoldReserve, 0.5},
		{"under the floor again", 0.65, 10 * time.Hour, BorrowLoseIt, HoldNone, 0.8},
		{"at the floor", 0.81, 10 * time.Hour, BorrowNone, HoldReserve, 0.5},
		{"outside every tier", 0.55, 4 * day, BorrowNone, HoldReserve, 0.5},
	} {
		v := Evaluate(p, account(c.u, c.reset, 0), t0)
		if v.Borrow != c.borrow || v.Hold != c.hold || !near(v.LongCeiling, c.ceiling) {
			t.Fatalf("%s: %+v", c.name, v)
		}
	}
	off := p
	off.LoseIt.Tiers = nil
	if v := Evaluate(off, account(0.55, 10*time.Hour, 0), t0); v.Borrow != BorrowNone || !math.IsNaN(v.TierFloor) {
		t.Fatalf("lose-it off: %+v", v)
	}
	spent := account(0.55, 10*time.Hour, 1)
	if v := Evaluate(p, spent, t0); v.Borrow != BorrowNone {
		t.Fatalf("a spent short window lends nothing: %+v", v)
	}
}

func TestLoseItTiers(t *testing.T) {
	p := policy()
	for _, c := range []struct {
		reset   time.Duration
		floor   float64 // 0 outside every tier
		ceiling float64 // of the long window at 10% used
		borrow  Borrow
	}{
		{80 * time.Hour, 0, 0.5, BorrowNone},
		{71 * time.Hour, 0.65, 0.5, BorrowNone}, // the reserve already lends more
		{47 * time.Hour, 0.45, 0.55, BorrowLoseIt},
		{23 * time.Hour, 0.20, 0.80, BorrowLoseIt},
		{5 * time.Hour, 0.10, 0.90, BorrowLoseIt},
	} {
		v := Evaluate(p, account(0.1, c.reset, 0), t0)
		if c.floor == 0 && !math.IsNaN(v.TierFloor) || c.floor != 0 && v.TierFloor != c.floor {
			t.Fatalf("%v: tier floor %v, want %v", c.reset, v.TierFloor, c.floor)
		}
		if v.Borrow != c.borrow || !near(v.LongCeiling, c.ceiling) {
			t.Fatalf("%v: %+v", c.reset, v)
		}
	}

	full := policy()
	full.Reserve = 1
	full.LoseIt.Tiers = []Tier{{12 * time.Hour, 0.3}, {72 * time.Hour, 0.65}}
	if v := Evaluate(full, account(0.1, 71*time.Hour, 0), t0); v.Borrow != BorrowLoseIt || v.Protected != 0.65 {
		t.Fatalf("a full reserve lends in its first tier: %+v", v)
	}
	if v := Evaluate(full, account(0.1, 20*time.Hour, 0), t0); v.TierFloor != 0.65 {
		t.Fatalf("20h out: %+v", v)
	}
	if v := Evaluate(full, account(0.1, 11*time.Hour, 0), t0); v.TierFloor != 0.3 {
		t.Fatalf("11h out: %+v", v)
	}
}

func TestLoseItKeepsTheOwnersNeed(t *testing.T) {
	in := account(0.4, 5*time.Hour, 0)
	in.OwnerNeed = 0.3
	v := Evaluate(policy(), in, t0)
	if v.Borrow != BorrowLoseIt || !near(v.Protected, 0.35) || !near(v.LongCeiling, 0.65) {
		t.Fatalf("need 0.3 plus the margin: %+v", v)
	}
	in.Levels = &Levels{Reserve: 0.5, LoseItFloor: 0.4, ShortReserve: 0.4}
	if v := Evaluate(policy(), in, t0); !near(v.Protected, 0.4) {
		t.Fatalf("the account's own floor: %+v", v)
	}
	in.OwnerNeed = 0.6
	if v := Evaluate(policy(), in, t0); v.Borrow != BorrowNone || !near(v.Protected, 0.65) || !near(v.LongCeiling, 0.5) {
		t.Fatalf("a need past the reserve keeps the reserve's rule: %+v", v)
	}
}

func TestLoseItShortFloorStartsADayOut(t *testing.T) {
	p := policy()
	for _, c := range []struct {
		reset time.Duration
		short float64
		want  float64
	}{
		{47 * time.Hour, 0.5, 0.6}, // lose-it, but the short reserve holds
		{23 * time.Hour, 0.5, 0.85},
		{5 * time.Hour, 0.5, 0.85},
	} {
		v := Evaluate(p, account(0.1, c.reset, c.short), t0)
		if v.Borrow != BorrowLoseIt || !near(v.ShortCeiling, c.want) || !near(v.ShortTarget, c.want) {
			t.Fatalf("%v: %+v", c.reset, v)
		}
	}
}

func TestShortReserveHoldsInEveryBorrowState(t *testing.T) {
	p := policy()
	if v := Evaluate(p, account(0.1, 4*day, 0.6), t0); v.Hold != HoldShortReserve || !near(v.ShortCeiling, 0.6) || !near(v.ShortTarget, 0.6) {
		t.Fatalf("at its short reserve: %+v", v)
	}
	if v := Evaluate(p, account(0.55, 10*time.Hour, 0.86), t0); v.Hold != HoldShortReserve {
		t.Fatalf("lose-it at its short floor: %+v", v)
	}
	if v := Evaluate(p, account(0.55, 10*time.Hour, 0.7), t0); v.Hold != HoldNone || !near(v.ShortCeiling, 0.85) {
		t.Fatalf("lose-it under its short floor: %+v", v)
	}
	starved := account(0.52, 4*day, 0.6)
	starved.Starved, starved.Class = true, "priority"
	if v := Evaluate(p, starved, t0); v.Hold != HoldShortReserve || v.Borrow != BorrowNone {
		t.Fatalf("the buffer never lends past the short reserve: %+v", v)
	}
	starved = account(0.52, 4*day, 0.3)
	starved.Starved, starved.Class = true, "priority"
	if v := Evaluate(p, starved, t0); v.Hold != HoldNone || v.Borrow != BorrowBuffer || !near(v.LongCeiling, 0.65) || !near(v.LongTarget, 0.65) {
		t.Fatalf("under its short reserve the buffer lends: %+v", v)
	}
	none := p
	none.ShortReserve = 0
	if v := Evaluate(none, account(0.1, 4*day, 0.9), t0); v.Hold != HoldNone {
		t.Fatalf("no short reserve: %+v", v)
	}
}

func TestShortUnknown(t *testing.T) {
	in := account(0.1, 4*day, -1)
	if v := Evaluate(policy(), in, t0); v.Hold != HoldNone {
		t.Fatalf("no estimate: %+v", v)
	}
	in.ShortEstimate = 0.6
	if v := Evaluate(policy(), in, t0); v.Hold != HoldShortUnknown {
		t.Fatalf("estimated at the short reserve: %+v", v)
	}
	in.ShortEstimate = 0.59
	if v := Evaluate(policy(), in, t0); v.Hold != HoldNone {
		t.Fatalf("estimated under it: %+v", v)
	}
}

func TestFullReserveLeavesOnlyBorrowStates(t *testing.T) {
	p := policy()
	p.Reserve = 1
	unread := account(0, 4*day, 0)
	unread.Reading.Windows[0].Used = math.NaN()
	if v := Evaluate(p, unread, t0); v.Hold != HoldReserve {
		t.Fatalf("unread is not unused: %+v", v)
	}
	lender := account(0, 4*day, 0)
	if v := Evaluate(p, lender, t0); v.Hold != HoldReserve {
		t.Fatalf("outside every tier: %+v", v)
	}
	lender.Starved, lender.Class = true, "priority"
	if v := Evaluate(p, lender, t0); v.Borrow != BorrowBuffer || !near(v.LongCeiling, 0.65) {
		t.Fatalf("the buffer lends from a full reserve: %+v", v)
	}
	excluded := account(0, 10*time.Hour, 0)
	excluded.Levels = &Levels{Reserve: 1, LoseItFloor: 1, ShortReserve: 1}
	excluded.Starved, excluded.Class = true, "priority"
	if v := Evaluate(p, excluded, t0); v.Borrow != BorrowNone || v.Hold != HoldShortReserve {
		t.Fatalf("an account that keeps everything: %+v", v)
	}
}

func TestOverageIsNeverSpentSilently(t *testing.T) {
	spent := func(o quota.Overage) Input {
		in := account(0.2, 4*day, 1)
		in.Protected, in.Reading.Overage = false, o
		return in
	}
	p := policy()
	for _, c := range []struct {
		name    string
		overage quota.Overage
		billed  int
		cap     int
		hold    Hold
	}{
		{"overage on, no allowance", quota.OverageAvailable, 0, 0, HoldOverage},
		{"in use", quota.OverageInUse, 0, 0, HoldOverage},
		{"not known to be off", quota.OverageUnknown, 0, 0, HoldOverage},
		{"off: the refusal costs nothing", quota.OverageOff, 0, 0, HoldNone},
		{"under its allowance", quota.OverageInUse, 1, 2, HoldNone},
		{"at its allowance", quota.OverageInUse, 2, 2, HoldOverage},
	} {
		in := spent(c.overage)
		in.Billed, in.BillCap = c.billed, c.cap
		if v := Evaluate(p, in, t0); v.Hold != c.hold {
			t.Fatalf("%s: %+v", c.name, v)
		}
	}
	fresh := account(0.2, 4*day, 0.5)
	fresh.Protected, fresh.Reading.Overage = false, quota.OverageAvailable
	if v := Evaluate(p, fresh, t0); v.Hold != HoldNone {
		t.Fatalf("nothing spent: %+v", v)
	}
	reset := spent(quota.OverageAvailable)
	if v := Evaluate(p, reset, t0.Add(4*time.Hour)); v.Hold != HoldNone {
		t.Fatalf("the spent window has reset: %+v", v)
	}
	held := account(1, 4*day, 0.3)
	held.Reading.Overage = quota.OverageAvailable
	if v := Evaluate(p, held, t0); v.Hold != HoldReserve {
		t.Fatalf("the long reserve names the hold first: %+v", v)
	}
	held = account(0.6, 4*day, 1)
	held.Reading.Overage = quota.OverageAvailable
	if v := Evaluate(p, held, t0); v.Hold != HoldOverage {
		t.Fatalf("overage names the hold before the short reserve: %+v", v)
	}
}

func TestCreditAndUnsteeredAccounts(t *testing.T) {
	p := policy()
	in := account(0.9, 4*day, 1)
	in.Reading.Windows = append(in.Reading.Windows, quota.Window{Name: "credit", Kind: quota.Credit, Used: 1, ObservedAt: t0})
	in.Reading.Overage = quota.OverageAvailable
	if v := Evaluate(p, in, t0); v.Hold != HoldNone || v.LongCeiling != 1 || v.ShortCeiling != 1 {
		t.Fatalf("credit: %+v", v)
	}

	in = account(0.9, 10*time.Hour, 0.9)
	in.Unsteered = true
	if v := Evaluate(p, in, t0); v.Hold != HoldNone || v.LongCeiling != 1 || !near(v.ShortCeiling, 0.6) || v.Borrow != BorrowNone {
		t.Fatalf("unsteered: the reserves read no window: %+v", v)
	}
	in.Levels = &Levels{Reserve: 1, ShortReserve: 0.4}
	if v := Evaluate(p, in, t0); v.Hold != HoldReserve {
		t.Fatalf("unsteered with a full reserve: %+v", v)
	}
	in = account(0.2, 4*day, 1)
	in.Unsteered, in.Reading.Overage = true, quota.OverageAvailable
	if v := Evaluate(p, in, t0); v.Hold != HoldOverage {
		t.Fatalf("unsteered overage is still guarded: %+v", v)
	}
}

func TestForecastFloors(t *testing.T) {
	p := policy()
	p.Floors.Reserve, p.Floors.Short, p.Floors.Buffer = FloorForecast, FloorForecast, FloorForecast
	for _, c := range []struct {
		name    string
		need    FloorNeed
		ceiling float64
	}{
		{"no forecast keeps the fixed floor", FloorNeed{Need: 0.1}, 0.5},
		{"an owner forecast lowers it at most MaxShift", FloorNeed{Need: 0.0, Basis: BasisOwner}, 0.7},
		{"an owner forecast", FloorNeed{Need: 0.3, Basis: BasisOwner}, 0.65},
		{"an owner forecast raises it without bound", FloorNeed{Need: 0.9, Basis: BasisOwner}, 0.05},
		{"a conservative need only raises it", FloorNeed{Need: 0.1, Basis: BasisConservative}, 0.5},
		{"a conservative need", FloorNeed{Need: 0.6, Basis: BasisConservative}, 0.35},
	} {
		in := account(0, 4*day, 0)
		in.LongNeed = c.need
		if v := Evaluate(p, in, t0); !near(v.LongCeiling, c.ceiling) {
			t.Fatalf("%s: %+v", c.name, v)
		}
	}
	in := account(0, 4*day, 0)
	in.ShortNeed = FloorNeed{Need: 0.5, Basis: BasisOwner}
	if v := Evaluate(p, in, t0); !near(v.ShortCeiling, 0.45) {
		t.Fatalf("short reserve: %+v", v)
	}
	in = account(0.1, 5*time.Hour, 0)
	in.ShortNeed = FloorNeed{Need: 0.3, Basis: BasisOwner}
	if v := Evaluate(p, in, t0); v.Borrow != BorrowLoseIt || !near(v.ShortCeiling, 0.65) {
		t.Fatalf("lose-it short floor: %+v", v)
	}
	buffer := policy()
	buffer.Floors.Buffer = FloorForecast
	in = account(0.6, 4*day, 0)
	in.Starved, in.Class = true, "priority"
	in.LongNeed = FloorNeed{Need: 0.5, Basis: BasisConservative}
	if v := Evaluate(buffer, in, t0); v.Borrow != BorrowNone || v.Hold != HoldReserve {
		t.Fatalf("a conservative need raises the buffer floor to the reserve: %+v", v)
	}
	in.LongNeed = FloorNeed{Need: 0.1, Basis: BasisOwner}
	if v := Evaluate(buffer, in, t0); v.Borrow != BorrowBuffer || !near(v.LongCeiling, 0.85) {
		t.Fatalf("an owner forecast lowers the buffer floor at most MaxShift: %+v", v)
	}
}

func TestLoseItSlowsForAnOwnerAtWork(t *testing.T) {
	p := policy()
	p.Slowdown.Mode = SlowdownOn
	in := account(0.1, 23*time.Hour, 0.2)
	in.OwnerRate, in.LongPerShort = 0.1, 0.13
	v := Evaluate(p, in, t0)
	wantNeed, wantScale := OwnerScale(p.Slowdown, 0.1, 0.13, 23, 0.8-0.1, 3, 0.85-0.2)
	if v.Borrow != BorrowLoseIt || v.Hold != HoldNone || !near(v.Scale, wantScale) || !near(v.OwnerNeed, wantNeed) || v.Scale >= 1 {
		t.Fatalf("an owner at work: %+v", v)
	}
	held := 1 - v.Scale
	if !near(v.LongTarget, 1-(0.2+held*0.3)) || !near(v.ShortTarget, 1-(0.15+held*0.25)) {
		t.Fatalf("targets: %+v", v)
	}
	if !near(v.LongCeiling, 0.8) || !near(v.ShortCeiling, 0.85) {
		t.Fatalf("the ceilings stay lose-it's: %+v", v)
	}

	p.Slowdown.Mode = SlowdownShadow
	if v := Evaluate(p, in, t0); !near(v.Scale, wantScale) || v.LongTarget != v.LongCeiling || v.ShortTarget != v.ShortCeiling {
		t.Fatalf("shadow reports the scale only: %+v", v)
	}
	p.Slowdown.Mode = SlowdownOff
	if v := Evaluate(p, in, t0); v.Scale != 1 || !math.IsNaN(v.OwnerNeed) {
		t.Fatalf("off: %+v", v)
	}
}

func TestKeepFollowsTheTiers(t *testing.T) {
	p := policy()
	lv := Levels{Reserve: 0.5, ShortReserve: 0.4}
	for _, c := range []struct {
		until       time.Duration
		long, short float64
	}{
		{100 * time.Hour, 0.5, 0.4},
		{71 * time.Hour, 0.5, 0.4}, // the tier keeps more than the reserve
		{47 * time.Hour, 0.45, 0.4},
		{23 * time.Hour, 0.20, 0.15},
		{5 * time.Hour, 0.10, 0.15},
		{0, 0.5, 0.4}, // unknown reset
	} {
		long, short := p.Keep(lv, c.until, 0)
		if !near(long, c.long) || !near(short, c.short) {
			t.Fatalf("%v to the reset: keeps %v/%v, want %v/%v", c.until, long, short, c.long, c.short)
		}
	}
	if long, _ := p.Keep(lv, 20*time.Hour, 0.4); !near(long, 0.45) {
		t.Fatalf("busy owner 20h out keeps %v, want need 0.40 + margin 0.05", long)
	}
	own := Levels{Reserve: 1, LoseItFloor: 0.7, ShortReserve: 0.4}
	for _, until := range []time.Duration{70 * time.Hour, 20 * time.Hour, 2 * time.Hour} {
		if long, _ := p.Keep(own, until, 0); long != 0.7 {
			t.Fatalf("own floor 0.7, %v out: keeps %v", until, long)
		}
	}
	if long, short := p.Keep(lv, 5*time.Hour, -1); long != 0.5 || short != 0.4 {
		t.Fatalf("no need forecast yet: keeps %v/%v", long, short)
	}
	off := p
	off.LoseIt.Tiers = nil
	if long, _ := off.Keep(lv, 5*time.Hour, 0); long != 0.5 {
		t.Fatalf("lose-it off: keeps %v", long)
	}
}
