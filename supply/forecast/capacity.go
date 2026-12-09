package forecast

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Account is one account of a pool as Simulate serves demand from it. Times
// are in hours from now.
type Account struct {
	// Headroom is what is left of the window, less any reserve kept.
	Headroom float64
	// Reset is when the window resets and Length its length; after a reset
	// the account has a whole window again.
	Reset, Length float64
}

// Outcome is how a pool fares against a demand forecast.
type Outcome struct {
	// Shortfall is the demand the pool could not serve within the horizon,
	// in account-windows.
	Shortfall float64
	// ExhaustedIn is when demand first went unserved, in hours; Exhausted is
	// false (and ExhaustedIn +Inf) when it never did within the horizon.
	ExhaustedIn float64
	Exhausted   bool
}

// Simulate serves a pool's cumulative demand (use(hours), in windows) hour by
// hour over horizon hours, each hour from the accounts that reset soonest
// first, as routing spends expiring quota first. Quota an account does not
// use before its reset is lost, so a pool can fall short while its total
// headroom looks ample.
//
// All accounts are taken to be the same size. A pool mixing plan sizes is
// measured in its own accounts' units, so its shortfall is approximate.
func Simulate(use func(hours float64) float64, accts []Account, horizon int) Outcome {
	acc := slices.Clone(accts)
	var out Outcome
	prev := 0.0
	for k := 1; k <= horizon; k++ {
		start := float64(k - 1)
		for i := range acc {
			for acc[i].Length > 0 && acc[i].Reset <= start {
				acc[i].Headroom, acc[i].Reset = 1, acc[i].Reset+acc[i].Length
			}
		}
		slices.SortStableFunc(acc, func(a, b Account) int {
			switch {
			case a.Reset < b.Reset:
				return -1
			case a.Reset > b.Reset:
				return 1
			}
			return 0
		})
		cur := use(float64(k))
		need := max(cur-prev, 0)
		prev = cur
		want := need
		for i := range acc {
			take := min(need, max(acc[i].Headroom, 0))
			acc[i].Headroom -= take
			need -= take
		}
		if need > 1e-9 {
			if !out.Exhausted {
				out.Exhausted = true
				out.ExhaustedIn = start + (want-need)/want
			}
			out.Shortfall += need
		}
	}
	if !out.Exhausted {
		out.ExhaustedIn = math.Inf(1)
	}
	return out
}

// ServeAccount is one account of a deterministic serve: its long window
// (Weight in the pool's unit, U and Ceiling, the next Reset and Window
// length) and its short window. A lender (Lend set) first serves its own
// owner's use, OwnRate of its long window an hour, from the whole window,
// then the demand only above what Lend keeps; prepaid credit (Credit) serves
// last. See MCAccount.
type ServeAccount struct {
	Weight, U, Ceiling float64
	Reset              time.Time
	Window             time.Duration
	Short              ShortLimit
	Lend               *Lend
	OwnRate            float64
	Credit             bool
	// From is when the account can serve again after a hold or a cooldown;
	// it serves nothing before it (zero: now).
	From time.Time
}

func (a ServeAccount) rank() int { return MCAccount{Lend: a.Lend, Credit: a.Credit}.spillRank() }

// serveStep is the deterministic serve's resolution.
const serveStep = 10 * time.Minute

// RefusalShare is the share of an hour's demand that must go unserved for
// the hour to count as refusing: readings are commonly rounded to a percent,
// so a sliver short is noise.
const RefusalShare = 0.01

// RefusalStart serves a constant demand (in the pool's unit per hour) from
// the accounts, from now until until, in ten-minute steps, each from the
// account whose long window resets soonest first, as routing spends expiring
// quota first, and none before its From. An account without a Window has no
// known reset after its Reset. It returns the first
// time a step's demand could not all be served (refusals start), and false
// when that never happens before until.
func RefusalStart(now, until time.Time, accts []ServeAccount, demand float64) (time.Time, bool) {
	if demand <= 0 || len(accts) == 0 {
		return time.Time{}, false
	}
	as := slices.Clone(accts)
	for i := range as {
		as[i].Short = as[i].Short.at(now)
		for !as[i].Reset.IsZero() && !as[i].Reset.After(now) {
			as[i].U, as[i].Reset = 0, nextReset(as[i].Reset, as[i].Window)
		}
	}
	order := make([]int, len(as))
	for i := range order {
		order[i] = i
	}
	for t := now; t.Before(until); t = t.Add(serveStep) {
		for i := range as {
			a := &as[i]
			if !a.Reset.IsZero() && !a.Reset.After(t) {
				a.U, a.Reset = 0, nextReset(a.Reset, a.Window)
			}
			a.Short = a.Short.at(t)
		}
		slices.SortStableFunc(order, func(x, y int) int {
			return cmp.Or(as[x].rank()-as[y].rank(), compareReset(as[x].Reset, as[y].Reset))
		})
		for i := range as {
			if a := &as[i]; a.Lend != nil && a.OwnRate > 0 {
				own := min(a.OwnRate*serveStep.Hours(), ownRoom(a.U, a.Short))
				a.U += own
				a.Short.use(own, t)
			}
		}
		need := demand * serveStep.Hours()
		for _, i := range order {
			a := &as[i]
			if need <= 0 || a.Weight <= 0 || t.Before(a.From) {
				continue
			}
			room := a.Weight * min(max(a.Ceiling-a.U, 0), a.Short.room())
			if a.Lend != nil {
				room = a.Weight * a.Lend.lendRoom(a.U, a.Short, UntilReset(a.Reset, t))
			}
			served := min(need, room)
			if served <= 0 {
				continue
			}
			need -= served
			a.U += served / a.Weight
			a.Short.use(served/a.Weight, t)
		}
		if need > RefusalShare*demand*serveStep.Hours() {
			return t, true
		}
	}
	return time.Time{}, false
}

// compareReset orders resets soonest first, unknown last.
func compareReset(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}
