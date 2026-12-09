package forecast

import (
	"math"
	"testing"
	"time"
)

var defaultTiers = []LendTier{{6 * time.Hour, 0.15}, {24 * time.Hour, 0.25}, {48 * time.Hour, 0.4}, {72 * time.Hour, 0.6}}

// What a lender's owner keeps falls through its tiers as the long window's reset
// nears, never below their forecast need or their own floor, and never
// above the reserve; with no need forecast yet nothing is lent below the
// reserve. The short reserve drops to the short floor only inside a tier and
// within a day of the reset.
func TestLendKeepFollowsTheTiers(t *testing.T) {
	l := Lend{Reserve: 0.5, Tiers: defaultTiers, NeedPerHour: 0, Margin: 0.05, ShortReserve: 0.4, ShortFloor: 0.15, ShortWithin: 24 * time.Hour}
	for _, c := range []struct {
		until       time.Duration
		long, short float64
	}{
		{100 * time.Hour, 0.5, 0.4},
		{71 * time.Hour, 0.5, 0.4}, // the 0.6 tier keeps more than the reserve
		{47 * time.Hour, 0.4, 0.4},
		{23 * time.Hour, 0.25, 0.15},
		{5 * time.Hour, 0.15, 0.15},
		{0, 0.5, 0.4}, // unknown reset
	} {
		long, short := l.Keep(c.until)
		if math.Abs(long-c.long) > 1e-9 || math.Abs(short-c.short) > 1e-9 {
			t.Fatalf("%v to the reset: keeps %v/%v, want %v/%v", c.until, long, short, c.long, c.short)
		}
	}
	// An owner using 2% of the week an hour needs 0.4 over the last 20 h.
	busy := l
	busy.NeedPerHour = 0.02
	if long, _ := busy.Keep(20 * time.Hour); math.Abs(long-0.45) > 1e-9 {
		t.Fatalf("busy owner 20 h out keeps %v, want need 0.40 + margin 0.05", long)
	}
	// An account's own floor (0.7) under a full
	// reserve: it lends down to 0.7 in every tier.
	own := Lend{Reserve: 1, Floor: 0.7, Tiers: defaultTiers, Margin: 0.05, ShortReserve: 0.4, ShortFloor: 0.15, ShortWithin: 24 * time.Hour}
	for _, until := range []time.Duration{70 * time.Hour, 20 * time.Hour, 2 * time.Hour} {
		if long, _ := own.Keep(until); long != 0.7 {
			t.Fatalf("own floor 0.7, %v out: keeps %v", until, long)
		}
	}
	unknown := l
	unknown.NeedPerHour = -1
	if long, short := unknown.Keep(5 * time.Hour); long != 0.5 || short != 0.4 {
		t.Fatalf("no need forecast yet: keeps %v/%v, want the reserves", long, short)
	}
	off := l
	off.Tiers = nil
	if long, _ := off.Keep(5 * time.Hour); long != 0.5 {
		t.Fatalf("tiers off: keeps %v, want the reserve", long)
	}
}

// The pool: one main account that cannot keep up, a lender account that may
// lend above its owner's 0.5 reserve, and a credit key. Each one moves
// refusals later; a lender with nothing to lend moves nothing; the lender
// owner's own use is served but is no demand of the pool's.
func TestMonteCarloPoolBorrowsFromLendersAndCredit(t *testing.T) {
	mainModel := FitSeasonal(mcStart, [][]float64{synthetic(21, flat(0.05), 0.002, 3)}, Season{Mode: SeasonFlat}).Models[0]
	ownerModel := FitSeasonal(mcStart, [][]float64{synthetic(21, flat(0.005), 0.0005, 4)}, Season{Mode: SeasonFlat}).Models[0]
	now := mcStart.Add(21 * 24 * time.Hour)
	reset := now.Add(150 * time.Hour)
	main := MCAccount{Provider: "p1", Pool: "all", Origin: "all", Weight: 1, U: 0.8, Ceiling: 1, Reset: reset, Window: 168 * time.Hour, Model: mainModel}
	lend := &Lend{Reserve: 0.5, NeedPerHour: -1, ShortReserve: 0.4}
	lender := MCAccount{Provider: "p1", Pool: "all", Origin: "all", Weight: 1, U: 0.1, Ceiling: 0.5, Reset: reset, Window: 168 * time.Hour,
		Model: ownerModel, Lend: lend}
	credit := MCAccount{Provider: "p1", Pool: "all", Weight: 0.5, U: 0, Ceiling: 1, Reset: now.Add(500 * time.Hour), Window: 720 * time.Hour, Credit: true}
	cfg := MCConfig{Now: now, Hours: 72, Paths: 100, Seed: 1, NoFans: true}
	refuse := func(as ...MCAccount) float64 { return MonteCarlo(as, cfg).Pools[0].RefuseHours.P50 }

	alone := refuse(main)
	if alone < 3 || alone > 5 {
		t.Fatalf("main alone: refusals at %v h, want about 4 (0.2 left at 0.05 an hour)", alone)
	}
	// The lender keeps half its week and serves its owner's 0.005 an hour
	// first: about 0.4 - 0.005*h is left to lend, about 7 more hours.
	withLender := refuse(main, lender)
	if withLender < alone+6 || withLender > alone+9 {
		t.Fatalf("with lender lending: refusals at %v h, want about 7 h after %v", withLender, alone)
	}
	// A credit key with half a week's worth serves after the lender.
	withCredit := refuse(main, lender, credit)
	if withCredit < withLender+8 || withCredit > withLender+12 {
		t.Fatalf("with credit: refusals at %v h, want about 10 h after %v", withCredit, withLender)
	}
	// A lender whose owner keeps everything lends nothing.
	keepAll := lender
	keepAll.Lend = &Lend{Reserve: 1, NeedPerHour: -1}
	if got := refuse(main, keepAll); got != alone {
		t.Fatalf("lender keeping its whole week: refusals at %v h, want %v", got, alone)
	}
	// The owner's own use, more than the pool could lend, is no refusal.
	if r := MonteCarlo([]MCAccount{lender}, cfg).Pools[0]; r.PRefuse != 0 {
		t.Fatalf("a lender alone refuses with p %v: its owner's use is not the pool's demand", r.PRefuse)
	}
}

// The deterministic serve with a lender and a credit key: the lender serves
// its owner first and lends above its reserve, then credit takes over.
func TestRefusalStartBorrowsFromLendersAndCredit(t *testing.T) {
	main := ServeAccount{Weight: 1, U: 0.8, Ceiling: 1, Reset: fhAt(150), Window: 168 * time.Hour}
	lender := ServeAccount{Weight: 1, U: 0.1, Ceiling: 1, Reset: fhAt(150), Window: 168 * time.Hour,
		Lend: &Lend{Reserve: 0.5, NeedPerHour: -1}, OwnRate: 0.01}
	credit := ServeAccount{Weight: 0.5, Ceiling: 1, Reset: fhAt(500), Window: 720 * time.Hour, Credit: true}
	hours := func(as ...ServeAccount) float64 {
		at, ok := RefusalStart(fhNow, fhAt(72), as, 0.1)
		if !ok {
			return math.Inf(1)
		}
		return at.Sub(fhNow).Hours()
	}
	if got := hours(main); got < 1.8 || got > 2.2 {
		t.Fatalf("main alone: %v h, want 2", got)
	}
	// 0.4 to lend, less the owner's 0.01 an hour: 0.4 = 0.1*(h-2) + 0.01*h.
	if got := hours(main, lender); got < 5.2 || got > 5.8 {
		t.Fatalf("with lender: %v h, want about 5.5", got)
	}
	if got := hours(main, lender, credit); got < 10.2 || got > 11 {
		t.Fatalf("with credit: %v h, want about 10.5", got)
	}
}

// Held or cooling down, an account serves nothing until it is back: a main
// account back later than the other runs dry does not move refusals, one
// back sooner does; a lender held past then lends nothing.
func TestMonteCarloWaitsForAccountsComingBack(t *testing.T) {
	model := FitSeasonal(mcStart, [][]float64{synthetic(21, flat(0.05), 0.002, 3)}, Season{Mode: SeasonFlat}).Models[0]
	now := mcStart.Add(21 * 24 * time.Hour)
	reset := now.Add(150 * time.Hour)
	main := MCAccount{Provider: "p1", Pool: "all", Origin: "all", Weight: 1, U: 0.8, Ceiling: 1, Reset: reset, Window: 168 * time.Hour, Model: model}
	spare := MCAccount{Provider: "p1", Pool: "all", Weight: 1, U: 0.5, Ceiling: 1, Reset: reset, Window: 168 * time.Hour}
	lender := MCAccount{Provider: "p1", Pool: "all", Weight: 1, U: 0.1, Ceiling: 0.5, Reset: reset, Window: 168 * time.Hour,
		Lend: &Lend{Reserve: 0.5, NeedPerHour: -1}}
	cfg := MCConfig{Now: now, Hours: 72, Paths: 100, Seed: 1, NoFans: true}
	refuse := func(as ...MCAccount) float64 { return MonteCarlo(as, cfg).Pools[0].RefuseHours.P50 }

	alone := refuse(main)
	free := refuse(main, spare)
	if free < alone+8 {
		t.Fatalf("with a spare account: refusals at %v h, alone %v", free, alone)
	}
	late, soon := spare, spare
	late.From, soon.From = now.Add(30*time.Hour), now.Add(2*time.Hour)
	if got := refuse(main, late); got != alone {
		t.Fatalf("spare back in 30 h: refusals at %v h, want %v as alone", got, alone)
	}
	if got := refuse(main, soon); got != free {
		t.Fatalf("spare back in 2 h: refusals at %v h, want %v", got, free)
	}
	held := lender
	held.From = now.Add(30 * time.Hour)
	if got, lent := refuse(main, held), refuse(main, lender); got != alone || lent <= alone {
		t.Fatalf("lender held 30 h: refusals at %v h, want %v (lending, %v)", got, alone, lent)
	}
}

// The deterministic serve: a lender held past the borrower's run-out lends
// nothing before it.
func TestRefusalStartWaitsForALender(t *testing.T) {
	main := ServeAccount{Weight: 1, U: 0.8, Ceiling: 1, Reset: fhAt(150), Window: 168 * time.Hour}
	lender := ServeAccount{Weight: 1, U: 0.1, Ceiling: 1, Reset: fhAt(150), Window: 168 * time.Hour,
		Lend: &Lend{Reserve: 0.5, NeedPerHour: -1}, From: fhAt(10)}
	at, ok := RefusalStart(fhNow, fhAt(72), []ServeAccount{main, lender}, 0.1)
	if !ok || !at.Equal(fhAt(2)) {
		t.Fatalf("lender back in 10 h: refusals at %v (%v), want 2 h in", at.Sub(fhNow), ok)
	}
}
